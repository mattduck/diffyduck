# Plan: fix the Astra correctness review (rvw-20261212-1103)

Source: `tdb list --all-branches --scope rvw-20261212-1103`. This was a whole-repo
correctness review at `46b0daa` by codex-astra, with 81 findings, none of them
validated. The summary issue is `182`.
Each finding below is listed by its tdb short ID. `tdb list -v --all-branches --grep <text>`
or the JSON export gives the full body. Each body names a reproduction, and the
implementer should run it before fixing.

These are correctness fixes, not changes to behaviour, so none should need
discussion. Some will turn out not to be bugs, or to cost more than they are worth.
The implementer decides. An item marked **judge** below is one I expect to be a
likely won't-fix. Resolve every finding either way: `tdb resolve <id>`, and for a
won't-fix put the reason in the round's handover or the commit message.

Not in scope: the older, smaller review scopes still open
(`rvw-20261212-0607/0803/0924/0958/1019/1042`, about 17 entries). Triage them
separately.

## Severity scale

- **H**: data loss or corruption, a write to the wrong place, a security issue, or
  a gate that reports clean when it isn't.
- **M**: wrong output shown or returned without any error, or a command failing
  in an ordinary situation.
- **L**: an edge case, a cosmetic problem, or one that only an exotic setup can trigger.
- **T**: a test that doesn't test what it claims. Fix it while that code is open.

## Themes

### 1. Security and git environment isolation

| ID | Sev | Finding |
|---|---|---|
| 400 | H | Bash completion passes ref names and rule codes to `compgen -W`, which expands them. A tag containing `$(…)` runs a command. This is in both `cmd/dfd/complete.go` and `cmd/rpt/complete.go`. |
| 685 | H | `cleanGitEnv` doesn't strip `GIT_COMMON_DIR`. A test can write to, or `Clear`, the real repo's refs. This breaks CLAUDE.md's rule that tests stay isolated. It also affects `ticketdb/store.go:201` and `store_test.go:53`. |
| 586 | H | `GIT_INDEX_FILE` is appended to a nil `Env`. That replaces the whole inherited environment, so HOME/XDG are lost and `add -A` ignores the global excludes. Snapshots can then commit files the user meant to ignore. |
| 5237 | M | `NewStore("")` strips `GIT_DIR`/`GIT_WORK_TREE` after the commit was resolved with them. The ticket gets written to a different repo. |
| 978 | T | The conflict tests assume the default branch is `master`. They break under `init.defaultBranch=main`. |

One root cause covers most of these: env construction. A single helper for building
git's environment (inherit everything, strip the `GIT_*` repo-location vars as one
list, then add overrides) fixes 685, 586 and 5237 together.

### 2. Ticket store integrity (`pkg/ticketdb`, `tdb edit/resolve`)

| ID | Sev | Finding |
|---|---|---|
| 896 | H | IDs are `UnixMilli`, so two adds in the same millisecond collide. The later write silently overwrites the earlier one even after the CAS retry. |
| 540 | H | `tdb edit` that changes FILE leaves the ID in both index buckets. After that, even the full ID is "ambiguous". |
| 851 | H | An empty editor buffer is accepted. It wipes the body and metadata. |
| 591 | H | A target line starting `++` is serialised as `+++…`, which the parser takes for a patch header and skips. The context gets corrupted, and a later resolve writes the corruption back. |
| 239 | M | A stale editor buffer overwrites a resolve or delete made while the editor was open. Fix: compare the blob that was edited against the current one, not only the ref. |
| 387 | M | Resolve and unresolve don't reconcile an explicit STATUS, so the JSON status contradicts RESOLVED. |
| 1230 | M | `Store.Clear` swallows the `update-ref -d` failure. |
| 58285 | M | When git is killed, the error is classed as "ref missing", which gives an empty successful listing. That makes `--exit-code` a false clean. The same applies to `ReadIndex`. Fix: decide missing-ref from the stderr text or exit code, not from any `ExitError`. |
| 935 | M | `tdb add --commit <old>` runs EvalSymlinks against the current checkout. It fails on a deleted file and gets the path wrong for a file that is now a symlink. |
| 348 | M | `FindCommentPosition` rejects a blank target line before it tries the exact-anchor match. |
| 637 | L | The fallback matcher seeds `bestDistance` from the new file length. After a large deletion, a real match further away than that is missed. |
| 490 | L, judge | A newline in a filename breaks the index format. Possibly just reject such paths. |
| 7988 | L, judge | The blob cache ignores `git replace`. Exotic. Possibly just document it. |
| 252 | T | The held-lock test can pass without a single CAS retry. Make the test wait for the lock attempt rather than a fixed 30 ms. |
| 569 | T | The concurrent delete test doesn't check for orphaned data blobs. |
| 877 | T | The colon-path test has no colon in the path. |

### 3. File listing and gate correctness for `rpt` and `tdb list`

Most of the H items here make a CI gate report clean when it isn't (false clean), or
fail outright when nothing is wrong (false fail).

| ID | Sev | Finding |
|---|---|---|
| 211 | H | `ls-files` output is split on newlines without `-z`. Under `core.quotePath`, a path like `café.go` comes back quoted, so its markers are lost in both tools. |
| 507 | H | A tracked file deleted but not staged makes `ScanFiles` fail, which aborts the whole `tdb list` and `rpt check`. A sparse checkout does the same. |
| 417 | H | A relative `-config` path fails `filepath.Rel` against absolute filenames, so the include globs drop every file and the check reports clean. This also affects diff, show and ls. |
| 804 | H | A plain db listing ignores `--ticket` and `--exclude-prefix`. The JSON path applies both. So `--exit-code` gives the wrong answer. |
| 097 | M | In merged and JSON listings, an invalid `--since` is silently ignored, so nothing is filtered. The plain path rejects it. |
| 831 | M | When a valid and a malformed RPT annotation share a line, the valid one hides the malformed one (the line key is file/line). |
| 577 | M | A `NORPT` on the line before never applies to the next annotated line. Pending suppressions only flush on lines without matches. |
| 149 | M | During a merge conflict, `ls-files --cached` lists the path once per index stage, so one violation is counted three times. |
| 455 | M | `rpt ls` lists tracked files that have been deleted from the working tree. |
| 427 | M | `rpt show <root commit>` finds nothing. It needs `diff-tree --root`. |
| 961 | M | `rpt diff -a` in an unborn repo fails before it reaches the untracked fallback. |
| 872 | L | A symlink to a FIFO blocks `os.Open`, which hangs the scan. Skip non-regular files with an lstat check. |
| 753 | L | `rpt check -select` completion offers config rule codes that the command rejects. |
| 366 | L, judge | A warm marker cache combined with an asymmetric smudge/clean filter returns the other path's text. |
| 695 | L, judge | A race between staging and the scan gives a stale marker. Both of these are contrived. |

One fix covers most of 211, 507, 149, 455 and 872: a shared "list working-tree
files" helper that uses `-z`, removes duplicate stages, and skips paths that are
missing or not regular files. Both `pkg/git.ListFiles` and `cmd/rpt/main.go:1486`
would use it.

### 4. Snapshot ref safety (`pkg/git` snapshots)

| ID | Sev | Finding |
|---|---|---|
| 898 | H | Concurrent snapshot writers update the ref without an old-value check. One chain is silently lost. |
| 491 | H | Startup expiry deletes refs it chose earlier without an old-value check. That can delete a tip saved since. |
| 795 | H | `update-ref -d` and publish follow symbolic refs, so a symbolic ref under `refs/dfd/snapshots` can delete or move a local branch. Use `--no-deref`. |
| 197 | H | A transient failure listing snapshots is treated as "no history". The next snapshot then replaces the chain. Fail, or skip auto-snapshot, instead. |
| 276 | M | The temporary index name is per PID only. Two snapshot commands in one TUI share it and delete it from under each other. |
| 194 | M | Reopening `--snapshots` diffs the snapshot tree against the real index, so an unchanged untracked file shows as deleted. Startup should compare the same way the in-app path does. |
| 530 | L, judge | One goroutine per changed file, each a git process. Failed starts are dropped. Bound the concurrency and surface the errors. |

One fix covers 898, 491 and 795: every ref write and delete passes the expected old
value and `--no-deref`.

### 5. Comment persistence in the TUI

| ID | Sev | Finding |
|---|---|---|
| 251 | H | Editing a comment's text in the TUI rebuilds the record from scratch and loses Resolved, Status, Author, Prefix, Scope, Type, Ticket and Title. Fix: start from the stored comment and change only the text. |
| 052 | H | A comment entered after the last hunk in full-file view is never saved. `getFileLinesForMatching` stops at the last pair. |
| 547 | H | When a save fails, the draft is cleared with no error shown. |
| 846 | M | A failed resolve write still shows the comment as resolved. |
| 138 | M | A failed delete still removes the comment from the TUI. |
| 032 | M | An unreadable comment index is shown as a real count, either zero or stale. |
| 734 | M | Deleting one displayed copy of a comment leaves the other copy, and toggling that copy rewrites the deleted ID. |
| 430 | M | The ID is marked loaded before matching succeeds. Expanding the wrong commit first hides the comment for the rest of the log review. |
| 350 | M | Vertical cursor movement uses byte columns. It can split UTF-8 and corrupt the draft. |
| 656 | T | `TestDeleteCommentUpdatesIndex` passes even when the index isn't updated. |

Most of the M items here (547, 846, 138, 032) are one pattern: store errors are
dropped. Follow the repo's truthful-state approach: report through the status bar,
and change local state only after the write succeeds.

### 6. TUI async state across reload (R) and view swaps

| ID | Sev | Finding |
|---|---|---|
| 827 | H | `swapToView` keeps comment threads keyed by file index. A comment moves onto a different file, and an edit then persists it there. |
| 522 | H | `swapToView` doesn't bump the generation. A pending load installs a.go's content on b.go. |
| 061 | H | After a branch switch, R keeps the old branch, baseSHA and snapshot chain. S then saves under the old branch's ref. |
| 440 | M | The snapshot content command always returns generation 0. After any R, it is dropped as stale. |
| 224 | M | A late history result swaps the timeline back in after the user has toggled out. |
| 0945 | M | R keeps `loadingFiles` while resetting the queue, so the spinner never stops. |
| 354 | M | R keeps the old branch filter for comments. |
| 644 | M | R leaves a cached snapshot comparison, which is restored on the next `s`. |
| 916 | M | A failed first snapshot leaves `--snapshots` on a blank screen that can't be toggled out of. |
| 762 | M | In-app snapshot history and S ignore the CLI pathspec. |
| 116 | M | Full-file loads for a historical snapshot use the persistent working-tree fetcher. |
| 107 | T | The async history test passes without a history build being scheduled. |
| 821 | T | The no-change snapshot test never sees an empty incremental diff. |

The shared cause: async results have no epoch that is bumped on both R and view
swaps, and R doesn't re-derive everything that came from the checkout (branch, base,
filter, caches). A single "reset derived state" path plus one generation counter,
checked by every async message, should cover 522, 440, 224, 0945, 061, 354 and 644.
827 needs the threads cleared and the IDs rematched on swap.

### 7. Git, log and forge correctness in dfd

| ID | Sev | Finding |
|---|---|---|
| 7310 | M | A `DIFFYDUCK_SHA:` line in a commit body overrides the parsed hash, so expansion loads a different commit. |
| 936 | M | A failed `git show` during expansion marks the commit as loaded for good. A failed merge-resolution query is treated as a clean merge. |
| 833 | M | `dfd diff --all main` ignores the ref and compares against HEAD. |
| 611 | M | `dfd status` drops all three git errors and prints "No changes". |
| 297 | M | Run from a subdirectory, untracked files are opened relative to the cwd instead of the repo root, so they drop out of `--all` and status. |
| 6237 | M | The working-tree fetch follows symlinks, so it shows the target's content (or blocks on a FIFO) where git shows the link text. |
| 389 | M | For a numeric branch name, `PRForBranch` runs the same `gh pr view N` as `PR(N)`, so it can cache the wrong PR. Check `headRefName`. |
| 627 | L | The merge-resolution diff ORs the user's pathspec with the conflict files. |
| 242 | L | The range count `rev-list --count HEAD main..topic` includes HEAD-only commits. |
| 938 | L | The byte cap in `ReadLimitedLinesWithLimits` drops complete lines that were already within the limit. |
| 901 | L | A default branch containing a slash is truncated to its last path component. |
| 094 | L | The PR fetch overwrites `FETCH_HEAD`. Use `--no-write-fetch-head`. |
| 947 | L, judge | Paging a log that is changing duplicates or skips a commit. Pin the first page's tip SHA. |
| 681 | L, judge | Concurrent PR refreshes leave the head ref and the metadata out of step. |
| 6988 | L, judge | A renamed GitHub repo misses the cache under its old remote name. |

## Proposed rounds (for md-rounds)

Order: highest severity first, and shared helpers before their users. Each round is
self-contained and builds on its own. Rounds 1–4 sit mostly in `pkg/` and the CLIs;
rounds 5–7 are in `internal/tui` and `cmd/dfd`.

| Round | Themes | Items | Notes |
|---|---|---|---|
| 1 | §1 security and git env | 5 | Small. Start with 400. Every later round's tests benefit from the env fix. |
| 2 | §2 ticket store | 16 | Mostly small, local fixes. 896 needs a choice of ID scheme. Keep IDs numeric and sortable, for example by retrying on collision under the CAS. |
| 3 | §3 rpt/tdb listing and gates | 15 | Build the shared `-z` listing helper first. |
| 4 | §4 snapshot refs | 7 | All in `pkg/git` plus the startup path in `cmd/dfd`. |
| 5 | §5 TUI comment persistence | 10 | Relies on round 2's store being correct. |
| 6 | §6 TUI reload and view-swap state | 13 | The largest and most entangled round. Do the generation counter and the reset path first, then the items. Snapshot refs are fixed by round 4. |
| 7 | §7 dfd git, log and forge | 15 | Independent small fixes. |

Seven rounds is more than md-rounds' usual 3–6. If one should go, merge round 1 into
round 2: both touch `pkg/ticketdb/store.go`'s env handling.

Each round should resolve its RVW items in tdb. For a won't-fix, give the reason in
the round's handover.

Open before starting: this repo has no ATLAS ticket. md-rounds needs a ticket ref
for its `RND` items. Use a local tag such as `astra-1103`.

## Working the items

- Read a finding's body by its ID suffix (short IDs can grow as tdb fills):
  `tdb list --all-branches --scope rvw-20261212-1103 --json -n | jq -r '.[] | select(.id|endswith("400")) | .body'`
- The RVW items live on `main`, so tdb commands on them need `--all-branches`;
  `tdb resolve <full id>` works from any branch.
- No ticket in commit titles (this repo's convention): `fix: <summary>`. Name the
  RVW IDs fixed or judged in the commit's Context, as earlier review-fix commits do.
- Verify with `go test` on the touched packages plus `gofmt -l`/`go vet`; there is
  no CI and no push, so the final finish runs `make check` as the gate.
- Leave `plans/review-flow.md` untracked and out of every commit.

## Rounds

- Ticket: `astra-1103` (local tag; RND items `--prefix RND --ticket astra-1103`,
  scopes `astra-1103-r1`…`r7`)
- Branch: `matt/astra-1103/review-fixes`, off local `main` at `46b0daa`; not pushed
- Round reviews: correctness with sol
- Final review (md-finish, no PR): correctness with astra. It must read the
  `rvw-20261212-1103` RVW items resolved as won't-fix (reasons in the handovers
  below and the commits' DECISION lines) and not re-raise them unless the stated
  reasoning is wrong.

- r1 — security and git environment — done
- r2 — ticket store integrity — done
- r3 — rpt/tdb listing and gates — done
- r4 — snapshot ref safety — done
- r5 — TUI comment persistence — done
- r6 — TUI reload and view-swap state — done
- r7 — dfd git, log and forge — done

### r1 handover

- Commits: 690a1d1 (completion), 710119a (`pkg/gitenv` helper), b35b45c (sol review fixes). Review rvw-20261212-1543.
- All five RVW items fixed (400, 685, 586, 5237, 978); none won't-fix. 400 also fixed tdb's completion script.
- 685: on git 2.44 GIT_COMMON_DIR redirects objects, not refs; fixed as the same defect.
- DECISION: new `pkg/gitenv` (`For`/`Strip`, `RepoVars` incl. GIT_QUARANTINE_PATH). `NewStore("")` keeps a user-set GIT_DIR, like pkg/git. The scanner always strips, since it always runs `git -C dir`.
- Moved to r3 as new RND items: rpt's direct git calls don't use gitenv yet; completion inserts candidates unquoted (RVW 1797090437020, pre-existing).

### r2 handover

- Commits: f51ebad (store fixes), f8cf388 (sol review fixes). Review rvw-20261212-1600: 12 findings, 10 fixed, 1 judged wrong (1797091442535: alias path order was already right; test added), 1 moved to r5.
- Fixed 15 of 16 RVW items. Won't-fix: 7988 (nothing replaces comment blobs; documented on blobCache).
- DECISION 896: a taken ID bumps to the next millisecond, so IDs stay numeric and sortable. 239: `tdb edit` refuses the save if the comment changed while open and keeps the buffer on disk; `tdb resolve` is a locked read-modify-write via `Store.UpdateComment`. 387: resolve clears an explicit non-closed STATUS; unresolve clears closed. 490: paths containing a newline are rejected.
- DECISION: an exact anchor match also requires the target line to be unchanged, so a blank-line comment whose surrounding lines shifted is no longer found. `--commit` path resolution follows leading directories only until one lands in the repo.
- Beyond the brief: an unchanged `tdb edit` buffer is a no-op (used to bump UPDATED).
- r5 note: the TUI resolve toggle already uses the 387 status rule; new RND item in r5 moves it onto UpdateComment (RVW 1797091408091).

### r3 handover

- Commits: 3289689 (tdb list filters), 18c9806 (rpt/tdb listing and scanning), 5bfcfbb (completion quoting), 8ad64fc (sol review fixes). Review rvw-20261212-1620: 11 findings, 8 fixed, 3 left open.
- Fixed 14 RVW items, plus the r1 follow-up (rpt's git calls now go through gitenv via `gitCmd`). Won't-fix: 366 (needs a shared blob plus a one-path smudge/clean filter; fix means per-path caching and a new cache format), 695 (staging must land between ls-files and diff at startup; next run is correct).
- DECISION: new `pkg/gitls` reads `-z` output and drops merge-stage repeats. rpt's listing skips missing/non-regular files; for tdb the scanner skips them (no stat per file). `rpt check` reports a tracked file it can't stat. `markerCacheVersion` is 4 (NORPT change), so caches rebuild once.
- DECISION: only rpt's diff/show listing keeps the caller's GIT_INDEX_FILE (pre-commit hooks); the scan listing still strips it. (Widened in review-leftovers r2, decision D1: the diff/show listing now keeps the whole inherited GIT_DIR/GIT_WORK_TREE/GIT_INDEX_FILE environment; the scan listing still strips.) `/* a */ f()` is not a comment-only line, so a preceding NORPT applies to it.
- Beyond the brief: plain `tdb list --grep` also matches TITLE; dfd's ListUntrackedFiles and rpt's diff/show listings use `-z`.
- Left open, out of scope: 1797092725275 (Tab after an escaped shared prefix like `release\&` finds nothing), 1797092725570 (newline in a filename prints as two entries). Moved to r7: 1797092725866 (`--since` overflow).

### r4 handover

- Commits: 981f97e (snapshot ref safety), f7eb669 (sol review fixes). Review rvw-20261212-1640: 10 findings, 5 fixed, 1 judged wrong (3092: a broken loose ref holds no readable chain, so nothing is lost), 4 moved to r6.
- Fixed 898, 491, 795, 197, 276, 194. 530 half fixed: content loads capped at 16 concurrent (FetchAllFileContent too); won't-fix the error reporting, since a failed fetch is handled like any content load and the diff still shows.
- DECISION 898: ref writes/deletes use old-value + --no-deref; a ref moved by another session fails with ErrSnapshotRefMoved and a status-bar error. The other session's chain wins; this session keeps its snapshot in memory and stops saving, rather than rebasing (which mixes histories). On rejection it re-reads the ref and retries if the ref is gone or holds its own snapshot (new `SnapshotRefTip` on the Git interface). On git 2.44 "unable to resolve reference" is treated as ref moved. A deleted ref is recreated.
- DECISION 197: startup turns snapshots off with a status error if the chain can't be read. 194: startup diffs the working tree against the snapshot tree, like the in-app view.
- Not tested: startup turning snapshots off on a read failure. One full-package `-race` run of internal/tui failed TestHardReset_CursorPreservation_HunkSeparator once; it passed on every rerun (looks flaky, uninvestigated).
- r6 note: new RND item for the four untracked-filter / temporary-snapshot findings from the r4 review.

### r5 handover

- Commits: 9cf852b (TUI comment persistence), b678445 (sol review fixes). Review rvw-20261212-1656: 13 findings, 10 fixed, 3 left open.
- Fixed all 11 RVW items (547, 846, 138, 032, 656, 251, 052, 734, 430, 350, and 1797091408091 from r2's review). No won't-fix.
- DECISION: a TUI text edit changes only Text and Updated (no re-anchoring to the current view's line/branch/PR). Edit and resolve go through Store.UpdateComment. A failed write keeps the input open with the draft; the error replaces the prompt's help line. A stale text edit is refused with "cancel and reload (R)". A failed match (430) is retried as later files load. Vertical cursor movement counts runes. Store.DeleteComment wraps ErrCommentNotFound.
- Left open for Matt (judgement, not small fixes): 1797094787339 (a text-only match on the wrong revision marks the comment loaded, hiding its later exact match; revisits the 430 decision), 1797094820539 (blank-line comments with older context hashes can stop matching once full content is used; follows from 052), 1797094787664 (a comment moved to another file via tdb edit stays under the old file until reload; display only).
- Not tested directly: synchronous-content rematch; R keeping an index error.

### r6 handover

- Commits: ecc6a0c (reload/view-swap state and snapshot view), 2cf3320 (sol review fixes). Review rvw-20261212-1721: 15 findings, 12 fixed, 3 left open.
- Fixed all 17 RVW items (13 from the plan, 4 moved in from r4's review). No won't-fix.
- DECISION: one view generation bumped on R and view swaps, checked by async results; R re-derives checkout state. S builds the timeline only after the snapshot is saved; S on a working-tree timeline entry rebuilds it (resets folds/scroll); a build that missed a newer snapshot is shown and a second build requested. A failed temporary snapshot warns and keeps the history. Snapshot insertion carries an "inserted ahead" count on content/highlight results instead of bumping the generation (a bump would strand in-flight loads).
- TestHardReset_CursorPreservation_HunkSeparator flake was a real bug: separator cursor identity didn't say which separator; fixed by ordinal (40/40 under -race).
- Left open for Matt: 1797096314627 (A→B→A with two R's while the startup snapshot is pending lets an old snapshot overwrite the newer; needs an R counter), 1797096315361 (over the file cap, untracked files can push out every tracked edit and the entry disappears with no truncation notice; disagrees with r6's cap decision), 1797096395754 (a new hunk above the cursor shifts separator ordinals, so R lands on the wrong separator; proper fix keys separators by hunk line numbers).

### r7 handover

- Commits: fb514fc (dfd git, log, content and forge), 45c8edb (sol review fixes). Review rvw-20261212-1745: 14 findings, 8 fixed, 6 left open.
- Fixed 14 RVW items (7310, 936, 627, 242, 833, 611, 297, 901, 6237, 938, 389, 094, 6988, and 1797092725866 from r3's review). Won't-fix: 947 (pinning the log tip means resolving every log revision to a SHA; only wrong if the repo changes mid-session, and R fixes it), 681 (the race leaves a stale entry that Load treats as a miss; one refetch, self-repairing).
- DECISION: `diff --all <ref>` compares against the ref; two refs are an error, and a ref containing ".." is treated as a range. 389: a gh PR on another branch means "no PR" (no fallback search); a cached branch mapping whose PR has another head is a miss. 6988: optional lookup_repo field in the PR cache, no version bump. Status diffs use --no-relative. A single line longer than the byte cap comes back cut and marked truncated (was dropped).
- Left open for Matt: 2564 (`diff --all <ref>` shows a file tracked in the ref but untracked here as both deleted and added; reachable since r7, needs design), 2861 (merge conflict filenames used relative to cwd; pre-existing, fix is `:(top,literal)` + -z), 4065/5203 (marker text in a commit message still breaks parsing; MISSING in fb514fc), 4363 (PR lookup via two remotes refetches each; speed only), 4974 (`dfd status -S` follows a symlink to a FIFO and can hang; MISSING in fb514fc). IDs are suffixes in scope rvw-20261212-1745.
