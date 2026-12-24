# Open findings and leftovers

A copy of what was still open in the `tdb` store on 2026-12-24, plus the loose
ends from the plans, as of `0b5fb4f`. `tdb` stays the source of truth: resolving
an entry there doesn't update this file.

Bodies are verbatim. Paths and line numbers are from when each entry was
recorded and may have moved. The findings come from model reviews. They were
compared with later commits, but not reproduced: run a finding's reproduction
before fixing it.

Related plans: `review-leftovers.md` and `large-diff-performance.md` hold the
decisions behind these; `review-flow.md` is the unfinished rpt/tdb review loop;
`tdb-review-runs.md` lists every finding from each review run.

## Suggested order

1. `376`, then the reload bugs `180`, `128` and `796`: they affect normal use.
2. Check `0124` against the current code, and close `940`.
3. The other PR cache, search and `rpt show` bugs.
4. Leave the snapshot bugs if snapshots are going to be removed.

## Bugs that look live

### PR views

#### 376 `pkg/forge/resolve.go:189`

ID 1797154589376, branch `matt/leftovers-1213/review-leftovers`, scope `rvw-20261213-0932`, 2026-12-13

[codex-sol · gpt-6.2-sol/high · correctness] A partial deepen can make dfd show base-branch commits as part of the PR.

Start with a depth-1 clone at a base tip that merges a short side branch from X into a mainline that forked from X at A, with A more than 64 commits behind the base tip. The PR head descends from A. The first deepen exposes X via the short side branch while the mainline is still cut off before A, so this return accepts X and dfd shows the changes between X and A as part of the PR (cmd/dfd/prref.go:153).

#### 3126 `pkg/forge/resolve.go:224`

ID 1797157193126, branch `matt/leftovers-1213/review-leftovers`, scope `rvw-20261213-1018`, 2026-12-13

[codex-astra · gpt-6.3-astra/high · correctness] Two refreshes can still cache a head and base that never belonged together.

Pause A after fetching H1 for B1. Let B fetch and record H2/B2 on the same remote, then resume A. A reads H2 from the shared ref, writes B1 at line 228 and passes H2/B1 to record. The moved-head check at cache.go:196 sees H2 on both sides, so Load accepts the mixed pair and dfd can show commits already in B2. TestRecordNeverPairsHeadAndBaseOfTwoFetches starts after this race with the original H1 already in hand.

#### 3493 `pkg/forge/cache.go:181`

ID 1797157193493, branch `matt/leftovers-1213/review-leftovers`, scope `rvw-20261213-1018`, 2026-12-13

[codex-astra · gpt-6.3-astra/high · correctness] A second rename can leave the old alias serving a stale PR even after a successful refresh through that alias.

Cache #7 through A redirected to B and through B at H1. After B moves to C, resolve through C at H2 and then through A redirected to C. Since C already exists, this condition skips the lookup match on B. B stays first with alias A, so find(A,7) selects B and Load accepts B's still-present H1 refs even though A just fetched H2.

### Reload (R) in log

#### 180 `internal/tui/model.go:3525`

ID 1797157742180, branch `matt/leftovers-1213/review-leftovers`, scope `rvw-20261213-1018`, 2026-12-13

[codex-astra · gpt-6.3-astra/high · correctness] R still loses expanded hunks in the inactive split.

Split a folded dfd log, expand a commit to hunks in the left pane only, focus the right pane and press R. handleHardReset captures cursor and narrow state per window but calls captureFoldState only for the right pane. resetViewState clears both panes' fold maps, so loadExpandedCommitDiffs skips the left pane's commit and it comes back folded.

#### 128 `internal/tui/model.go:3425`

ID 1797157468128, branch `matt/leftovers-1213/review-leftovers`, scope `rvw-20261213-1018`, 2026-12-13

[codex-astra · gpt-6.3-astra/high · correctness] Loading a merge during R can hide an individually expanded file in the next commit.

Expand a one-file merge to hunks and open just the file in the following commit at CommitFileHeaders. The merge skeleton occupies zero slots, so restoreFoldState puts the second file's override at index 0. Loading the merge inserts its file there. shiftFileIndexMapsFrom leaves window fold maps untouched, and setCommitsToLevel overwrites index 0. The second commit now has no override at index 1, so its diff is skipped.

#### 796 `internal/tui/model.go:3419`

ID 1797157467796, branch `matt/leftovers-1213/review-leftovers`, scope `rvw-20261213-1018`, 2026-12-13

[codex-astra · gpt-6.3-astra/high · correctness] R loses the resolution files of an expanded two-parent merge at file-header level, including individually opened hunks.

Tab on a merge loads the conflict diff even at CommitFileHeaders (update.go:2890), and Tab on its file can open hunks without advancing the commit level. On reload cmd/dfd/main.go:1784 supplies no file names for merges. The loop here therefore sees no file overrides, skips loadCommitDiff and leaves the expanded merge with zero files.

### Search

#### 655 `internal/tui/view_stats.go:39`

ID 1797157680655, branch `matt/leftovers-1213/review-leftovers`, scope `rvw-20261213-1018`, 2026-12-13

[codex-astra · gpt-6.3-astra/high · correctness] Pressing n on an overlapping header match leaves no current match highlighted.

Search for aa on an aaa.go header. search.go:184 requests overlaps, so n advances searchMatchIdx to 1. view_header.go:240 passes that index here, where only match 0 is emitted. TestFindSearchMatches_LowercaseChangesByteLength asserts both counts separately and misses the disagreement.

#### 2831 `internal/tui/search_test.go:1682`

ID 1797157742831, branch `matt/leftovers-1213/review-leftovers`, scope `rvw-20261213-1018`, 2026-12-13

[codex-astra · gpt-6.3-astra/high · correctness] TestSearch_NextMatch_LandsOnCorrectCommentLine requires the cursor to land on a blank row.

The fixture's second text line is at commentLineIndex 3. buildCommentRows reserves 0 for metadata and 1 for the spacer (view.go:973–978), which view_line.go:286 renders as spaces. searchableText indexes the raw paragraphs directly, so the test passes while n misses the displayed target, with a further offset when paragraphs wrap.

#### 5234 `internal/tui/search.go:126`

ID 1797157515234, branch `matt/leftovers-1213/review-leftovers`, scope `rvw-20261213-1018`, 2026-12-13

[codex-astra · gpt-6.3-astra/high · correctness] Overlapping matches still make the search quadratic for a long repetitive line.

In full-file mode a 1,000,000-byte line of a's fits the content reader. Paste a query of 500,000 a's. findMatchColsOnRowSide requests overlaps, so each of 500,001 strings.Index calls compares the entire query at offset zero before advancing one byte, roughly 250 GB of comparisons on the UI thread. TestFindSearchMatches_LongRepetitiveTextIsLinear ends its query with b so there is only one successful comparison.

### rpt show

#### 504 `cmd/rpt/main.go:1671`

ID 1797157742504, branch `matt/leftovers-1213/review-leftovers`, scope `rvw-20261213-1018`, 2026-12-13

[codex-astra · gpt-6.3-astra/high · correctness] rpt show can still omit a historical path when the config is reached through a directory alias.

Use alias → . and include src/**, then show a commit touching src/deep/a.go in a checkout where src has since become a symlink to vendor. evalExistingSymlinks resolves today's src before appending the missing deep directory, so ruleFileGroups checks vendor/deep/a.go and drops it. Using the same config without the alias keeps src/deep/a.go.

### Snapshots (off by default)

#### 6041 `internal/tui/update.go:266`

ID 1797157636041, branch `matt/leftovers-1213/review-leftovers`, scope `rvw-20261213-1018`, 2026-12-13

[codex-astra · gpt-6.3-astra/high · correctness] Two S presses can silently drop the newer snapshot from persisted history.

Let both commands capture parent P at line 3163, with different working trees. If B completes before A, both pass this generation check. A's stale write retries against B because ownsSnapshotRefTip accepts it (3082–3085). A has only P as parent, so the next launch following the ref loses B. Even in the current timeline both incremental diffs were taken against P.

#### 025 `internal/tui/snapshot_history.go:234`

ID 1797157429025, branch `matt/leftovers-1213/review-leftovers`, scope `rvw-20261213-1018`, 2026-12-13

[codex-astra · gpt-6.3-astra/high · correctness] A tracked file replaced by a directory still lets untracked children push tracked edits out of the snapshot.

Replace tracked file a with a directory containing 1,000 unrelated untracked files, and edit tracked z.go. The kept paths outside --all are a and z.go, but Git's :(top,literal)a also selects a/* in the new tree. diff.Parse hits the cap before z.go, then FilterUntrackedFiles drops the children. The tracked edit is missing and the truncation count includes excluded files.

#### 879 `internal/tui/snapshot_history.go:175`

ID 1797156762879, branch `matt/leftovers-1213/review-leftovers`, scope `rvw-20261213-1009`, 2026-12-13

[codex-sol · gpt-6.2-sol/high · correctness] A tracked rename consumes two slots in the --all cap, leaving a visible slot empty and overstating truncation.

With diff.renames=true, one staged rename and 1,000 unrelated untracked additions with short paths produce 1,001 patch entries. The capped name query disables rename detection and charges two paths for that rename. Both halves fit in the same patch batch, where rename detection recombines them. The timeline shows 999 entries and reports two omissions, although the 1,000-entry cap can show the rename plus 999 additions.

## Probably just need closing

#### 940 `pkg/git/git.go:1148`

ID 1797157255940, branch `matt/leftovers-1213/review-leftovers`, scope `rvw-20261213-1018`, 2026-12-13

**Status:** fixed by e4e3e5b, 5c66897 and ba7a2d4, which keep tracked changes ahead of untracked files at the cap. Not yet resolved in tdb.

[codex-astra · gpt-6.3-astra/high · correctness] The combined --all diff can now drop every tracked edit from the ordinary diff view at the file limit.

With one modified tracked z.go and 1,000 new untracked aNNNN files, Git orders the intent-to-add paths before z.go. cmd/dfd/main.go passes that output straight to diff.Parse, which keeps only the first 1,000. Previously the tracked diff came first. The tracked-first selection in snapshot_history.go only runs in the snapshot view.

#### 0124 `pkg/git/git.go:877`

ID 1797154590124, branch `matt/leftovers-1213/review-leftovers`, scope `rvw-20261213-0932`, 2026-12-13

**Status:** names code that e4e3e5b replaced: status now diffs untracked files in batches through `DiffUntracked`. The new code has not been tested for this.

[codex-sol · gpt-6.2-sol/high · correctness] Status can still block on a symlink substituted while it is scanning.

If a listed path is a regular file when Lstat runs and another process replaces it with a symlink to a FIFO before Git checks the path at line 891, Git takes the same blocking pipe-read path this change is fixing. The status loop at cmd/dfd/main.go:1538 waits for that command, and pkg/git/diffnewfile_unix_test.go:24 only checks a symlink that was already in place.

## Undecided

#### 5099

ID 1798003425099, branch `matt/large-diff-1223/performance`, scope `large-diff-1223-r4`, 2026-12-23

**Status:** prototyped and left out. It saves about 0.2-0.3s of load and 21MB, for about 180 more lines and briefly uncoloured lines after F. Recommendation: skip. Patch: `large-diff-performance-harness/hunk-highlight-prototype.patch.txt`.

Step 7a. Run the highlight query only over the lines in the hunks, and query the rest on demand for full-file view (F) and context expansion. The whole file is still parsed, and structure still needs it. Colours in hunks must match a full-file query, including multi-line tokens that start before a hunk, 'last match wins', and injected or merged spans. Avoid blocking the UI on the on-demand query, and don't show stale spans after a reload. Done: tests compare hunk spans with full-file spans for several languages; load time and memory recorded before and after. Plan: Tree-sitter point 2; Work, step 7.

## Known gaps recorded only in plans or commits

- If a background commit diff read fails, Tab on one of its files loads only
  that file. Its unfolded siblings stay blank until another Shift-Tab.
- `CreateSnapshot` can miss a same-size edit made within a second of `git add`,
  and snapshots don't skip untracked dependency folders.
- `diff --all` still holds git's whole diff output in memory.
- A directory with one tracked file and thousands of untracked files directly in
  it is still shown in full.
- `structure.TopChanges`: methods under a class can swap order between rebuilds
  when their change counts tie.
- The first `dfd status` run took 0.82s against a 0.5s target, cause unknown.
- Lint is skipped by `make check` when staticcheck isn't installed.
- Confirm that `dfd status` should name untracked nested git repositories.

## Minor and old

#### 317 `pkg/content/reader.go:51`

ID 1784101632317, branch `main`, scope `comment-terminal-punctuation`, 2026-07-15

inline comment missing terminal punctuation

#### 038 `pkg/content/reader.go:43`

ID 1784101630038, branch `main`, scope `comment-terminal-punctuation`, 2026-07-15

inline comment missing terminal punctuation

#### 7690 `pkg/content/reader.go:31`

ID 1784101627690, branch `main`, scope `comment-terminal-punctuation`, 2026-07-15

inline comment missing terminal punctuation

#### 4987 `pkg/content/reader.go:27`

ID 1784101624987, branch `main`, scope `comment-terminal-punctuation`, 2026-07-15

inline comment missing terminal punctuation

#### 418881 `pkg/comments/store_test.go:944`

ID 1779209418881, branch `main`, scope `none`, 2026-05-19

**Status:** looks out of date: the test is now in `pkg/ticketdb/store_test.go` and tolerates some failures.

`TestCASRetryConvergesUnderHeavyContention` uses 30 concurrent writers and *requires zero retry exhaustion* (`if fails > 0 { t.Errorf(...) }`). On a loaded CI machine, with `maxUpdateAttempts=32` and only 1-5ms backoff jitter, it's plausible to see a writer hit the cap and fail — making this test flaky on slow runners.

Two ways to harden it:
- Loosen the assertion: allow some retries (e.g. assert `fails < N/2` and that the final index size matches `N - fails`), so the test verifies "the CAS path eventually converges" without demanding perfection.
- Or bump `maxUpdateAttempts` (say to 64) and keep the strict assertion, but document the relationship between contention level and cap.

As-written this is a flake risk under load.

#### 6126 `pkg/comments/store.go:495`

ID 1779209406126, branch `main`, scope `none`, 2026-05-19

**Status:** looks out of date: `pkg/comments` and `Exists()` are gone.

A grep across the repo shows `Exists()` has no remaining production callers — only two test files (`comment_persist_test.go`, plus the new `TestConcurrentWritesOnFreshRefAllSucceed` precondition here in `store_test.go`). The method's docstring even warns "callers MUST NOT use this to gate a write."

Two reasonable options:
1. Delete the method entirely; the test in `comment_persist_test.go` can call `resolveRef` directly (it's package-private but the test is in the same package), and the new test's precondition check can be inlined.
2. Keep it but mark it `// Deprecated:` so future callers reach for `resolveRef` instead.

I'd lean toward (1) — the warning in the docstring is a smell that the API shouldn't exist.

## Local state on the original machine

- `stash@{0}` (2026-03-17) resolves symlinks in `normalizeFilePath`. The version
  in `pkg/ticketcli/commands.go` already does that, so it looks safe to drop.
