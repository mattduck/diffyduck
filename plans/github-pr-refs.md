# Plan: view a GitHub PR in dfd by passing it as a ref

Goal: `dfd log pr:123` / `dfd diff pr:123` show a GitHub PR's commits / combined
diff in the current repo, including merged PRs whose branch is deleted, and
comments made there are tagged with the PR rather than whatever branch happens to
be checked out.

Status: v1 implemented (branch matt/pr-refs). Follow-ups below are not started.

---

## Findings (Dec 2026, tested against a real GitHub repo)

- `dfd log` hands `refs[0]` (+ pathspec) straight to `git log` with pagination
  (`cmd/dfd/main.go` `runLogMode`); `dfd diff a b` and `dfd show <ref>` likewise
  pass refs to git. Everything needs the commit objects locally; content is
  fetched lazily from git.
- dfd has no `-C`/repo-path flag: all git calls run in cwd. "The current repo"
  means cwd, and the GitHub side must follow the same rule.
- `gh pr view N --json baseRefOid,headRefOid,headRefName,commits,mergeCommit`
  gives everything needed; `gh` handles auth for private repos.
- In a repo that squash-merges and deletes branches on merge, a merged PR's
  original commits are **not** local: only the squash commit is.
  `refs/pull/N/head` survives on the remote and is fetchable, merged or not.
- `git rev-list base..head` after fetching matched GitHub's commit list (a
  28-commit PR: 28 = 28), and merge-base == `baseRefOid`. No merge commits inside
  sampled PR branches; no force-pushes in 15 recent PRs' timelines.
- tdb `Comment` (`pkg/ticketdb/comment.go`) stores `CommitSHA`, `Branch`,
  `BranchHead`; `Branch` comes from the checked-out branch. tdb's `-b` filter and
  the default current-branch filter match on `Branch` (`pkg/ticketcli/list.go`,
  `pkg/ticketcli/commands.go`). Fields are key/value text, stored additively, so
  a new field is cheap and old readers ignore it.

---

## Decisions

### Scope

- Current repo only (cwd). No argument to point at another repo.
- Merged PRs show the **original** commits (via the pull ref), not the squash
  commit.
- Pre-force-push commits are out of scope.

### GitHub access

- Shell out to `gh`, in a **shared package** (`pkg/forge`, with a GitHub
  implementation) so tdb can use it later. Behind an interface so tests use a
  mock, like `pkg/git/mock.go`.
- v1 surface: resolve a PR to {base OID, head OID, head ref name, head ref path
  on the remote, repo identity}; resolve the current branch's PR.
- Repo resolution is ours, not `gh`'s: take the current branch's upstream remote,
  else `origin`, parse its URL to host/owner/repo, and pass `gh -R owner/repo`.
  Avoids `gh` prompting or picking the wrong repo when there are several remotes.
- Error clearly when `gh` is missing or not authenticated.
- Keep the package CGO-free (it may be imported by tdb).

### Commit list

- Fetch the head (and the base OID, which may be ahead of local
  `<remote>/master`), then use git: `<merge-base>..<head ref>`. Reuses log
  pagination and avoids GitHub's commit-list cap.
- Optionally cross-check against GitHub's commit count; fall back to an explicit
  SHA list (`git log --no-walk`) only if they disagree. Not needed for v1.

### Storing fetched commits

- Mirror the remote's own ref path under a dfd namespace:
  `refs/dfd/remotes/<remote>/pull/123/head`, the way `refs/remotes/<remote>/*`
  mirrors branches. Provider-neutral: each provider only says which remote ref
  holds the head (GitLab `merge-requests/N/head`, Gerrit `changes/…`). Works
  offline once fetched; shared across worktrees.
- Keeping a ref matters: a comment's `CommitSHA` may only be reachable from it,
  and an unreferenced fetch would eventually be gc'd.
- Fetch on entry and again on reload (`R`), since open PRs move.
- Cleanup of these refs is deferred (see Follow-ups); v1 never deletes them.

### Entry syntax

- Accept `pr:N` and a PR URL wherever a ref is accepted. `pr:` is the only
  prefix (no provider-neutral alias). Not `#N` (bash, and zsh
  with `interactive_comments`, drop it as a comment) and not `!N` (bash history
  expansion).
- Expansion, done in arg parsing before `deriveMode()`:
  - `pr:N` alone → `<merge-base>..<head ref>`. Works for `log` (the PR's commits)
    and for `diff` (GitHub's "Files changed"), since `git diff A..B` ≡
    `git diff A B`.
  - `pr:N` inside a user-written expression (`main..pr:123`) → replaced by the
    head ref.
  - `show pr:N` → the head commit, as `show <branch>` does.
  - bare `pr:` → the current branch's PR.
- Downstream (content fetcher, log pagination) then sees ordinary SHAs/refs.
- The PR context is threaded into the TUI through a new option alongside the
  existing `tui.With…` ones, so comment creation can tag it.

### Comment tagging

When a comment is made while viewing a PR:

1. `Branch` = the PR's `headRefName`, `BranchHead` = its `headRefOid`. `-b
   <branch>` then finds it, and the name matches what a checkout would give.
   Update the `Branch` docstring: "the branch the comment was made against", not
   "the branch checked out".
2. Add two fields saying where it came from, serialised as `PR_REMOTE:` and
   `PR:` (keys follow the existing upper-case/underscore convention, e.g.
   `BRANCH_HEAD:`; add them to the known-header list in
   `pkg/ticketdb/comment.go`):
   - `PR_REMOTE`: the repo identity, normalised `host/owner/repo` (e.g.
     `github.com/owner/repo`), not the remote name, since `origin` differs
     between clones.
   - `PR`: the PR number.
3. If the PR is the current local branch (upstream is `<remote>/<headRefName>`,
   or the local name equals `headRefName`), `Branch` is the local branch and the
   PR field is set too.

Reverse case (a normal comment on a local branch that has an open PR): **don't**
tag at write time (no network call per comment). Resolve at read time instead:
filtering by PR maps the PR to its `headRefName` and also matches on `Branch`.
That filter is the tdb `--pr` follow-up; v1 only avoids the write-time tag.

---

## Open questions

None outstanding.

---

## Work breakdown

1. `pkg/forge`: interface + GitHub implementation via `gh` + mock; remote → repo
   identity parsing; PR lookup (by number, URL, current branch). Unit tests on
   the parsing and the mock.
2. Fetch + ref management: fetch head and base OIDs into
   `refs/dfd/remotes/<remote>/…`; compute merge-base. Tests in a temp repo with a
   fake remote (respect the git-isolation-in-tests rule).
3. Ref expansion in `cmd/dfd/main.go` arg parsing for `log`, `diff`, `show`
   (`pr:N`, URL, bare `pr:`, `pr:N` inside a range); refetch on reload.
4. Comment tagging: `PR_REMOTE`/`PR` fields + serialisation; PR context via a
   TUI option; `Branch`/`BranchHead` rules above.
5. Help text, completion (`cmd/dfd/complete.go`), README.

---

## Follow-ups (not v1)

- tdb `--pr N` filter, with read-time matching: map the PR to its
  `headRefName` and also match comments on `Branch` (covers comments made on
  the local branch before going through the PR).
- Cleanup of `refs/dfd/remotes/…` PR refs (today `dfd clean` removes snapshots
  only). Must keep any ref a comment's `CommitSHA`/`BranchHead` is reachable
  from, or those comments lose their commit.
- Ctrl+click on `#123`-like text to open the PR.
- Find the PR that introduced a commit (`gh api repos/{o}/{r}/commits/{sha}/pulls`).
- Pull GitHub review comments into the view.
- Export tdb comments as GitHub review comments (also in
  `plans/inline-comments.org`); the hard part is mapping lines to positions in
  the PR's diff.
- Other providers (GitLab, Gerrit) behind the same `pkg/forge` interface.
