# Plan: close out the open review findings

Source: `tdb list --prefix RVW --all-branches --kind comment -n`. On `main` at `b183b73`
there are 41 open findings:

- 30 left open by the astra-1103 work: 16 from the final review (rvw-20261212-1755),
  and 14 that rounds 3, 5, 6 and 7 left open (rvw-…-1620/1656/1721/1745).
- 11 from the older, smaller review scopes (rvw-20261212-0607…1042), which the
  astra-1103 plan put out of scope.

Each finding is listed below by the last 7 digits of its ID. To read the full body,
run `tdb list --all-branches --json -n | jq -r '.[] | select(.id|endswith("<suffix>")) | .body'`.
Run the finding's reproduction before you fix it.

Conventions from astra-1103 still apply. Commit titles are `fix: <summary>`, with no
ticket, and the commit's Context names the RVW IDs it covers. Verify with `go test` on
the packages you touched, plus `gofmt -l` and `go vet`. Run `make check` once at the
end. Keep `plans/review-flow.md` untracked. Resolve every finding: either fix it, or
give the reason it won't be fixed in the round's handover.

## Decisions

Matt has agreed the recommendation for every decision (D1–D7).
For D1 the rule is to honour whatever git itself would honour. For D2, the
`[N files truncated]` notice must also survive when the cap leaves an entry with
no files to show.

| # | Decision | Findings | Recommendation |
|---|---|---|---|
| D1 (agreed) | Which git environment we support. Rounds 1 and 3 strip GIT_DIR, GIT_WORK_TREE and GIT_INDEX_FILE. That breaks a GIT_DIR and GIT_WORK_TREE that point at different repos (rpt), and an inherited alternate index (snapshots). | 8284885, 8794914 | Honour both. rpt keeps a GIT_DIR or GIT_WORK_TREE the user set, as pkg/git already does, and strips them only when it runs `git -C` against another directory. CreateSnapshot seeds its temporary index from the inherited GIT_INDEX_FILE. |
| D2 (agreed) | What a snapshot does when it's over the file cap. At the moment, untracked files can push out every tracked edit, and the entry disappears with no notice. | 6315361 | Keep tracked paths first, fill up to the cap with untracked paths, and mark the entry as truncated. |
| D3 (agreed) | Whether a text-only comment match counts as final. A fallback match on the wrong revision marks the comment loaded, which hides its exact match later. | 4787339 | Make it provisional, so a later exact match moves the comment. |
| D4 (agreed) | What to do about blank-line anchors saved before 052. Their old context hash no longer matches once the full file content is used. | 4820539 | Also accept the old window's hash. Don't migrate the stored anchors. |
| D5 (agreed) | What `diff --all <ref>` shows for a file that the ref tracks but is untracked here. Today it shows a deletion and an addition. | 7762564 | Merge the two into one entry: the ref's content against the working file. |
| D6 (agreed) | How far the PR cache supports several remotes, renamed repos and concurrent refreshes. | 7764363, 2925033, 2925623, 2925902 | Keep a set of lookup repos for each entry, and on load accept any remote's head ref that matches. Under the CAS, record the head that was actually fetched. The extra fetch through a second remote costs speed only: won't-fix. |
| D7 (agreed) | What happens to a replace ref over a cached comment blob. A warm cache ignores the replace ref. | 2388625 | Won't-fix, for the same reason as 7988: nothing replaces comment blobs. Document it next to blobCache. |

## Groups

### A. Log and commit parsing: markers in messages and filenames (pkg/git)
Text in a commit message or a filename can still be read as one of the `DIFFYDUCK_*`
markers. One fix covers all four findings: change the log, show and paths-only formats
to NUL-delimited fields and records (`%x00`, `-z`), and stop matching markers in
free text.
- 7764065: a marker in a message splits one log entry into two.
- 7815203: BODY_END in a message turns a patch quoted in the message into the commit's diff.
- 8442518: a file named `DIFFYDUCK_PARENTS:…` overwrites the parent list and hides the commit's files.
- 7734337: a filename that starts with a marker shifts the stats onto the wrong file.

### B. Log and show counts after a concurrent commit or a reload (cmd/dfd, tui)
- 7734030: if HEAD moves between the paths read and numstat, rows keep `+?` / `-?` permanently.
- 7733718: R in a filtered `dfd show` replaces its counts with counts from other files.
- 8794314: R in log mode loses the hunks of an expanded commit.

### C. Blocking on FIFOs and non-regular files
A shared fix: check the file with Lstat/Stat and read regular files only, or open them
with O_NONBLOCK. Make sure scan errors get through even when another worker is blocked.
- 7764974: `dfd status -S` hangs on a symlink to a FIFO.
- 9816501: in the scanner, a worker blocked on a FIFO hides an error another worker has already found.
- 0867841: in `tdb list`, a blocked marker scan hides a comment-store error.

### D. Paths and pathspecs
- 7762861: merge-conflict filenames are reinterpreted as pathspecs relative to the current directory. Fix with `:(top,literal)` and `-z`.
- 8442824: `dfd diff --all <ref> -- .` from a subdirectory drops untracked files.
- 8285191: with an rpt config directory alias, a path from history that's missing from the checkout is dropped.
- 2725570: a filename with a newline prints as two entries (rpt diff/show, dfd status).
- 2725275: in bash completion, Tab after an escaped common prefix such as `release\&` finds nothing.
- 7762564: decision D5.

### E. PR cache and forge (pkg/forge): decision D6
- 7764363, 2925033, 2925623, 2925902: see D6.
- 5855566: in a shallow clone, the PR fetch succeeds but no merge base is found. Deepen
  the base, or fetch it, when the merge base is missing.

### F. Snapshot timeline: index shifts, anchors and drafts (tui)
When S inserts a snapshot, file and commit indices move under state that's still open.
Do this in one pass: shift every index together (narrow scope, the editor's
commentKey), and give each snapshot entry a stable identity for anchors.
- 7727710: after a prepend, the narrow scope points at the wrong commit or file and the view is blank.
- 8568923: the open editor's commentKey.fileIndex isn't shifted, so the draft saves against another file.
- 8569284: swapToView erases an open draft.
- 8728312: a comment on an incremental S entry anchors on HEAD with an empty CommitSHA.
- 8726708: T's pairs are labelled with U's SHA, so a comment saves against the wrong commit.
- 8570938: the batch content path skips the comment rematch.
- 8758296: a failed ls-files quietly behaves like `--all` and lets untracked files in.
- 8757363: highlight requests after an insert get past MaxStartupConcurrent.

### G. Snapshot timeline: build races and reload identity (tui)
- 8727104: `s` during an S rebuild caches the old working-tree row.
- 8727404: an empty build result exits snapshot mode and rejects the new timeline.
- 6314627: switching A → B → A with R lets an old snapshot overwrite the newer one. Needs an R counter.
- 6395754: R lands on the wrong hunk separator when a new hunk appears above it. Key separators by hunk line, not by ordinal.
- 2967697: a status result expires behind the search prompt without ever showing.
- 6315361: decision D2.

### H. TUI comment matching: decisions D3 and D4, plus one small fix
- 4787339: D3.
- 4820539: D4.
- 4787664: after a comment moves file in `tdb edit`, a TUI edit or resolve keeps it under the old file. Fix by re-keying from the stored path after the write.

### I. Git environment contract: decision D1
- 8284885, 8794914.

### J. Won't-fix candidate
- 2388625: D7.

## Proposed rounds (for md-rounds)

| Round | Groups | Items | Notes |
|---|---|---|---|
| 1 | A, B | 7 | pkg/git and cmd/dfd. The NUL format change comes first, and B builds on it. |
| 2 | C, D, I | 11 | Small, independent fixes on files and paths. Needs D1 and D5. |
| 3 | E | 5 | pkg/forge only. Needs D6. |
| 4 | F | 8 | The largest round. Write the shared index shift first. |
| 5 | G, H, J | 10 | Needs D2, D3, D4 and D7. |

Round reviews: correctness with sol. Final review: correctness with astra, told not to
re-raise a won't-fix whose recorded reasoning holds.

## Rounds

- Ticket: `leftovers-1213` (local tag; RND items `--prefix RND --ticket leftovers-1213`,
  scopes `leftovers-1213-r1`…`r5`)
- Branch: `matt/leftovers-1213/review-leftovers`, off local `main` at `602ffd1`; not pushed
- Round reviews: correctness with sol
- Final review (md-finish, no PR): correctness with astra. Don't re-raise a finding
  resolved as won't-fix (the reasons are in the handovers below and in the commits'
  DECISION lines) unless the recorded reasoning is wrong. Run `make check` once at
  the end; no push.

- r1 — log parsing and log/show counts (A, B) — done
- r2 — FIFOs, paths and the git environment (C, D, I) — done
- r3 — PR cache (E) — done
- r4 — snapshot index shifts, anchors and drafts (F) — done
- r5 — snapshot races, reload identity, comment matching (G, H, J) — done

### r1 handover

- Commits: af0e41e (NUL-delimited log/show records, SHA-pinned stats reads), 1cc2900 (sol review fixes). Review rvw-20261213-0846: 7 findings, 6 fixed, 1 moved to r2.
- Fixed all 7 RVW items (7764065, 7815203, 8442518, 7734337, 7734030, 7733718, 8794314). No won't-fix.
- DECISION: log and show use NUL-separated fields read by position, with -z; filenames come back unquoted, and the header escapes control characters when shown (stored paths stay raw for comment keys). Stats reads name the listed SHAs with the log's pathspec; commits built from a parsed diff take counts from their files. R reloads diffs only for commits shown at structure or hunk level; fold state is looked up by commit and path, with path-only as the fallback.
- Risk: a NUL in a commit message (hash-object only), or NUL NUL DIFFYDUCK_COMMIT NUL inside a patch forced to diff as text, still starts a false record. Newline filenames not checked in a live terminal.
- Moved to r2 as a new RND item: 1797151830913 (search highlight panics when lowercasing changes byte length; pre-existing).

### r2 handover

- Commits: 5753279 (search highlight panic), 69dd479 (FIFOs), 755c695 (git environment, D1), 5f2bd34 (merge-file pathspecs, `diff --all`, D5), 8c7ec4e (newline names, completion, alias paths), f17cad6 (sol review fixes). Review rvw-20261213-0912: 11 findings, all fixed.
- Fixed all 12 RVW items plus r1's 1797151830913. 9816501 and 0867841 no longer reproduced at the base (8ad64fc had made scanner opens non-blocking); regression tests added and resolved as fixed. No won't-fix.
- DECISION D5: `dfd diff --all` runs one `git diff <ref>` with untracked files intent-to-add in a temporary index (`--sparse` only in sparse checkouts), not a merge in Go; dfd's filterFiles is gone, so untracked files follow git's pathspec rules (a bare `foo.go` no longer matches `sub/foo.go`). Needs git 2.25, or 2.34 for sparse.
- DECISION D1: rpt's diff/show listing keeps the inherited GIT_DIR, GIT_WORK_TREE, GIT_INDEX_FILE and GIT_COMMON_DIR, made absolute; CLAUDE.md and the astra r3 DECISION updated. `:(top,literal)` calls set GIT_LITERAL_PATHSPECS=0.
- DECISION: `dfd status -S` reads a symlink as its link text (as git diffs it) and opens files O_NOFOLLOW; control characters in printed paths are Go-quoted; search folds text once with an offset map (linear).
- Not tested: the O_NOFOLLOW symlink-swap race.
- Moved to r3 as a new RND item: an untracked symlink to a FIFO still hangs `dfd status` inside git's `diff --no-index`.

### r3 handover

- Commits: 147247f (untracked symlink to a FIFO), ea86f2f (PR cache, D6, shallow clone), 50126f6 (sol review fixes). Review rvw-20261213-0932: 9 findings, 7 fixed, 2 left open.
- Fixed 7764363, 2925033, 2925623, 2925902, 5855566 and r2's FIFO symlink item. Won't-fix per D6: the extra fetch through a second remote (reason in ea86f2f).
- DECISION D6: `lookup_repos` optional cache field (no version bump); Load accepts the recorded head/base from any remote's PR refs. A racing refresh ends as a cache miss rather than a record mixing two fetches' head and base. Other names of a repo match only when the forge redirected; a repo that took an old name gets its own entry.
- DECISION: `DiffNewFile` builds an untracked symlink's diff from its link text (git's `diff --no-index` itself hangs on a symlink to a FIFO). Shallow clones deepen by 64, 512, 4096, then fail with an `--unshallow` hint.
- Not checked: deepening against real GitHub (file:// only), a real gh rename redirect.
- Left open for Matt: 1797154589376 (a part-way deepen, or any shallow clone, can find an older common ancestor than the real merge base; pre-existing, needs design), 1797154590124 (swapping a file for a FIFO symlink between Lstat and git's read still hangs `dfd status`; needs reading in Go or a timeout). IDs in scope rvw-20261213-0932.

### r4 handover

- Commits: 9a17b93 (snapshot index shifts, anchors, drafts), c6912d5 (sol review fixes). Review rvw-20261213-0950: 4 findings, all fixed.
- Fixed all 8 RVW items (7727710, 8568923, 8569284, 8728312, 8726708, 8570938, 8758296, 8757363). No won't-fix.
- DECISION: one shared `shiftForPrepend` moves narrow scope, editor commentKey, thread maps, fold overrides and move detection on an S insert; negative keys (separator rows) never shift. An active visual selection ends on insert rather than moving its anchor.
- DECISION 8569284: a new timeline arriving while a comment editor is open waits until the last editor closes; a stale one is dropped before it's deferred. Alternative (moving the draft by path and line) has no target when S turns the working-tree entry into a snapshot.
- DECISION 8726708/8728312: the startup snapshot no longer relabels the shown entry (TestSnapshotCreatedMsg_ShortSHA deleted); S's entry carries the snapshot's short SHA. 8758296: a failed ls-files outside --all fails S/timeline with the error. 8757363: startup slots tracked per file, freed only by that file's highlight.
- Not checked in a live terminal.

### r5 handover

- Commits: 9f379ec (snapshot builds, reload identity, file cap), c399961 (comment matching), 5b8a805 (sol review fixes). Review rvw-20261213-1009: 7 findings, 6 fixed, 1 left open.
- Fixed 8727104, 8727404, 6314627, 6395754, 2967697, 6315361, 4787339, 4820539, 4787664. Won't-fix (D7): 2388625, noted at the cache-hit site in catfile.go (blobcache.go already documents it from 7988).
- DECISION D2: outside --all only tracked paths count toward the cap; in --all untracked fill the rest. Long path lists are diffed in batches rather than falling back to the whole diff. An entry emptied by the cap is kept as a header, so its truncation stays visible.
- DECISION: s doesn't cache the old timeline while a rebuild is pending. 6314627: results dropped by a chain counter bumped whenever R replaces the chain. 6395754: separators found by the first old/new line of the hunk below, then either, then ordinal.
- DECISION D3/D4: provisional matches are a set of comment IDs (untouched by index shifts); the old pairs-only window is retried for non-blank lines too, so old anchors match exactly. `ticketdb.AnchorMatchesAt` exported. A comment edit keeps the text it opened on (`commentEditShown`) once a rematch moves it off the editor's line.
- Risk: a comment whose file changed is rematched from the store, and disappears until its anchor matches somewhere.
- Left open for Matt: 1797156762879 (under --all with >1000 files a tracked rename takes two cap slots, so truncation overcounts; needs `--name-status` parsing). Scope rvw-20261213-1009.
