# Plan: view a GitHub PR in dfd by passing it as a ref

Goal: `dfd log pr:123` / `dfd diff pr:123` show a GitHub PR's commits / combined
diff in the current repo, including merged PRs whose branch is deleted, and
comments made there are tagged with the PR rather than whatever branch happens to
be checked out.

Status: v1 and round 2 (2.1–2.6) implemented (branch matt/pr-refs, PR #3).
Follow-ups below are not started.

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

## Round 2

Agreed after v1 review. Same branch/PR.

### 2.1 Load PRs from a local cache; R refetches

v1 runs `gh pr view` + `git fetch` before the TUI draws, on every start, which
adds seconds of lag. Instead:

- **First load of a PR blocks** as today (gh lookup + fetch), then records it.
- **Later loads use the recorded state immediately**, with no network before
  the TUI draws.
- **On load, check for a newer version in the background**: one `gh pr view`
  comparing head and base OIDs with the recorded ones. No fetch. If either
  changed, put a message in the status bar such as "PR #N has new commits —
  press R to load". The status bar message auto-clears like any other; accepted
  for now (see Follow-ups).
- **If the background check fails** (offline, gh not authenticated), show it
  as an error message in the status bar. It never blocks or fails the load.
- **R always refetches** (gh lookup + fetch), updates the record, and reloads
  the view.
- **Cache miss = first load**: no record, or its commits are no longer
  present (gc, a future cleanup). Block and fetch as today.

What is recorded:

- **Commits** stay in per-PR refs: `refs/dfd/remotes/<remote>/pull/N/head` as
  now, plus a sibling `…/pull/N/base` holding the base OID. They have to be
  commit refs: a ref to a tree or blob does not keep commits from gc.
- **PR details** go in **one ref for all PRs**: `refs/dfd/prs` → a single JSON
  blob holding, per PR, repo identity, number, head/base OIDs and head branch
  name, plus a branch → PR map for bare `pr` / `pr:` (so the current-branch form
  also loads without a gh call; its background check also confirms the branch
  still maps to that PR). Nothing else for now (no fetched-at time, no PR body;
  see Follow-ups).
- Reads are one `git cat-file`. Writes (first load and R only; the background
  check never writes) are read-modify-write with compare-and-swap on
  `update-ref` and a bounded retry, following `pkg/ticketdb/store.go`
  (`casUpdateRef`, `--create-reflog`). A read error must fail the write, never
  be treated as empty (the lesson of ba7f6a2).
- Lost or corrupt details are a cache miss, not data loss: they are rebuilt
  from GitHub on the next load.

Alternatives not taken: a JSON file in `.git` (outside the refs/dfd/ state
everything else uses); one details ref per PR (independent writes, but the
branch → PR map needs escaped ref names because a branch `feat` and `feat/x`
clash, and the data is a rebuildable cache so the smaller blast radius buys
little); a tree with an index like the comment store (unneeded for a small
cache).

### 2.2 Pin each view to SHAs

Expand PR specs to the commit SHAs read from the refs at load time, not to the
ref names. A fetch from another worktree then can't change an open view; new
commits appear on R. Closes review finding 1797055810407.

### 2.3 `pr` as a ref on its own

- Bare `pr` is shorthand for the current branch's PR, like bare `pr:` (kept as
  an alias). Only the exact word `pr` counts; `prfoo` is an ordinary ref.
- If `pr` also resolves as a git ref (branch, tag, …), error and say to use
  `pr:` or `refs/heads/pr`. Neither side silently wins.
- Update help text, completion and README.

### 2.4 `dfd diff A..B` / `A...B` as one argument

A single range argument to `diff` is currently passed whole as ref1 with an
empty ref2, so file contents are read from the working tree. Split it: `A..B`
→ ref1 `A`, ref2 `B`; `A...B` → ref1 `merge-base(A, B)`, ref2 `B` (git's
meaning). Not PR-specific: `dfd diff main..feature` has the same bug. Closes
review finding 1797055853080.

### 2.5 A comment's COMMIT is the commit holding the line

`internal/tui/comment_persist.go` sets `CommitSHA` from `m.commits[0]`, so in a
multi-commit log every comment records the first commit. Use the commit of the
comment's file (`commitForFile(key.fileIndex)`). Affects all `dfd log`
comments, not just PRs. Closes review finding 1797055853945.

### 2.6 Drop stale log pages after R (if easy)

`MoreCommitsLoadedMsg` carries no generation, so a page requested before R can
append old commits to the reloaded view. Tag it with the reload generation and
drop mismatches. More likely now that R is how PR updates arrive. Closes review
finding 1797055855853. Skip and note it if it turns out not to be small.

Still out of scope: shallow clones finding no merge base (1797055855566).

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
- A persistent "stale" indicator somewhere in the UI saying that R would load
  newer PR content (round 2's status bar message auto-clears).
- Load the PR body and other PR details, for deeper GitHub integration.
