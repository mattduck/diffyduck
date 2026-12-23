# Plan: make dfd fast on large diffs

Status: built in five rounds, except step 7a (see Rounds). The sections before Rounds describe the
code as it was before the work, measured 2026-12-23 at `6fe5865`.

## Summary

Moving around is cheap when the row cache is valid: 1-2ms per keypress, even at 79k rows.
It gets slow in four cases:

1. **After `r`, or after toggling move detection**, the row cache stays invalid and every
   keypress rebuilds all rows about five times: ~235ms instead of ~0.7ms. It lasts until
   something else rebuilds the cache.
2. **While files load**, each file triggers up to two full rebuilds on the UI thread. With hunks
   expanded, loading took 46s and a keypress waited ~390ms.
3. **Folding and unfolding.** Shift-Tab before loading has finished freezes the UI: 28.6s in the
   test case. Folding one file while the others are expanded takes 45-155ms.
4. **With a large untracked tree**, snapshots and `dfd status` process every file in it.

Fix 1 is small. A rough prototype of fix 2 cut the load to 8s and the median key wait to 4ms.

## Test case

`atlas.workbench.c`, merge base with `origin/master` to `HEAD`: 385 files, +33,039/-21,739,
3.6MB of diff, 73,524 line pairs. That is 385 rows folded and 79,398 with all hunks expanded.
Terminal 200x60, 8 cores.

The harness drove the real `Update` and `View` in-process. It did not cover terminal or tmux
drawing, split windows, or a comment store, so those costs are unknown.

The harness is in `plans/large-diff-performance-harness/`, as `.txt` so Go ignores it. It has
hard-coded paths, and the latency and fold tests need `prototype.patch.txt` applied. Use it as a
reference for the real benchmarks, not as code to ship.

## Measurements

| What | Folded | Hunks expanded |
|---|---|---|
| `git diff` + parse + transform | ~0.4s | ~0.4s |
| `j` + `View`, cache valid | 0.7ms | 1.5ms |
| `j` + `View`, cache invalid | 24ms | 233ms |
| One `buildRows` | 4.6ms | 45ms, allocating 476MB for a 55MB result |
| Background load of 379 files | 7.8s | 46.6s |
| UI thread busy during that load | 4.8s | 46.2s |
| Full search with no match | 0.08ms | 12ms |

Folding, time until the key is handled:

| Key | All files loaded | Nothing loaded yet |
|---|---|---|
| Tab on one file, others folded | 5ms | 225ms for the first unfold, then 5ms |
| Tab on one file, others expanded | 45-155ms | - |
| Shift-Tab, headers to structure | 574ms | **28.6s**, 332 full rebuilds |
| Shift-Tab, structure to hunks | 211ms | 125ms (loaded by the step above) |
| Shift-Tab, hunks to headers | 5ms | 5ms |

Prototypes, with a `j` sent every 150ms during load. Runs were capped at 12s:

| Variant (hunks expanded) | Files loaded | Key wait p50 / p90 |
|---|---|---|
| Today | 107 in 12s | 392 / 486ms |
| Preallocated row slices | 204 in 12s | 192 / 237ms |
| Preallocated + at most one rebuild per 100ms | all 379 in 8.1s | 4 / 25ms |

Folded, both changes together took the load from 9.0s to 7.1s and p50 from 10ms to 1ms.

## Causes

**A. The invalid cache is never refilled.** `RefreshLayout` (`model.go:2040`) and
`ActionMoveDetect` (`update.go:871`) set `rowsCacheValid = false` and stop. `View` and helpers
such as `fileAtLine` then call `buildRows()` and discard the result. `j`/`k` never call
`getRows()`, which is the path that stores it. `CommitStatsLoadedMsg` (`update.go:221`) has the
same pattern in log mode.

**B. Every load message rebuilds everything.** `FileContentLoadedMsg` always calls
`calculateTotalLines()`. `HighlightReadyMsg` does so when the layout changed. The cost is files x
total rows. Bubble Tea's message channel is unbuffered, so a key queues behind those messages.

**C. `buildRows` is expensive.** `displayRow` is 728 bytes. `buildHunkRows` grows a slice per
file, which is then copied into another growing slice. Most of the time is allocation, clearing
and GC. When folded, the cost is mostly lipgloss styles and header widths recomputed per file.

**D. One git process per file side.** `GetFileContentReader` runs `git show ref:path`. For 200
files that took 5.2s one at a time, against 0.09s through one `git cat-file --batch`.

**E. Folding loads files on the UI thread.** `handleFoldToggleAll` (`update.go:1731`) calls
`loadAndHighlightFileSync` for every unloaded file, one after another: git processes, then
tree-sitter, then usually a full rebuild through `storeHighlightSpans`. `expandAllBudget` does not
limit this in diff view (`skipFolded`). Files with no supported language are never preloaded, so
they are still loaded here even after the background load ends. With rows preallocated and
rebuilds limited, the freeze was still 24.7s, so the work has to leave the UI thread. Folding one
file also rebuilds every row, which is why it costs more when the others are expanded.

**F. Whole-file scans per visible line.** `getLineSpansFromFullContent` walks from the start of
the file for each line drawn. At line 14,899 of `_public_routes.py`, a frame took 2.2ms against
1.2ms mid-diff. Low priority.

## Tree-sitter

Both sides of the test diff (19MB, 85% Python): about 5.1s of CPU in all. Parsing is 2.2s, the
highlight query 1.5s, and Python structure 0.95s. The rest is mostly sorting, merging and joining.

| Setup, 8 workers | Wall time |
|---|---|
| Today: one parser per language behind one lock | 2.3s |
| One parser per worker | 1.2s |
| One parser per worker, C allocator | 1.0s |

1. **Use a pool of parsers.** See "Parser pool" below.
2. **Query only the lines on show.** Limiting the query to the hunks took 0.3s against 1.5s, and
   keeps far fewer than today's 1.85M spans. Full-file view (`F`) and context expansion would
   query the rest on demand. The whole file must still be parsed, and structure still needs it.
3. **Stop the binding calling back into Go for every C allocation.** go-tree-sitter always
   installs Go callbacks. Resetting them to libc cut parsing from 2.2s to 1.7s, but needs a small
   cgo shim that works on macOS and Linux.
4. **Collect captures in one C call.** `QueryCaptures.Next` crosses into C several times per token.
   It also allocates a 16-byte match each time and never frees it: at least 28MB leaked per load
   here. Point 2 shrinks both, so do that first. Worth reporting upstream.
5. **Drop the repeated sort.** `runQuery` returns sorted spans and `HighlightWithStructure` sorts
   them again, with an unstable sort that can undo the "last match wins" order.
6. **Don't walk every node for structure.** `pythonExtractor.walkNode` makes several cgo calls for
   each node, down to single tokens. Definitions only sit inside blocks and compound statements,
   so it can skip expressions and simple statements. Saving not measured; it is part of the 0.95s.

Not worth it: reusing the old side's tree to parse the new side. With one edit per file it took
0.8s for the new sides, against roughly 1.1s for a full parse.

### Parser pool

The lock is there because a parser can't be used by two threads. It dates from the first
highlighting commit (`7320fdb`); loading 8 files at once came later (`dfc22e8`). It is one lock for
all languages, so a Markdown file waits for a Python one.

- Each job borrows a parser for its language, parses, and returns it. Parsers are created only when
  needed. No parser is ever used by two jobs at once.
- **The limit is half the cores**: `max(1, runtime.GOMAXPROCS(0)/2)` highlight jobs at a time, in
  total across all languages, not per language. No config setting.
- The limit covers the whole job (parse, query, structure), since all three use CPU. It lives in
  `Highlighter`, because snapshot and batch loads request highlights for many files at once.
- `MaxStartupConcurrent` (fixed at 8) uses the same number.
- A file the user is waiting for (Tab) doesn't queue behind background jobs: it runs outside the
  limit, borrowing or creating a parser.
- Compiled queries stay shared, one per language, and are built once.
- The lock covers only borrowing, returning and building a query. `Close` must wait for jobs in
  flight.

Tested with 8 cores: 4 workers took 1.5s and 8 took 1.2s, against 2.3s today. So half the cores gets
most of the gain and leaves room for the UI.

Tests: highlight many files at once under `-race`, and check the results equal one-at-a-time
results. The race detector doesn't see inside the C library, so the comparison matters.

## Untracked files

Plain `dfd diff` does not show untracked files; only `-a` does. They still cost time by default:

| Path | Behaviour | Measured |
|---|---|---|
| Snapshots (on by default until this plan) | `git add -A` hashes and stores every untracked file, whatever `-a` says | 0.3s on `.c` (none untracked); 4.5s with 6,000 files / 47MB |
| `dfd status` (default `-u all`) | one `git diff --no-index` process per file | 5.7s for 400 files; ~85s for 6,000 if linear |
| `dfd status -unormal` | lists every path | 0.09s for 400 files |
| `dfd diff -a` | diffs everything | git part 1.1s for 6,000 files, 28MB of output |

`diff -a` also has a correctness risk, from reading the code: the parser keeps the first 1,000
files in git's order, so `node_modules/` can push out tracked edits that sort after it. The
snapshot timeline already guards against this (`snapshotDiffFiles`); `diff -a` does not.

No atlas worktree has a large untracked tree today, so this does not explain the slowness on
`.c`. The numbers above come from synthetic repos.

### Proposal

One function decides which untracked files count, used by `diff -a` and `status`. Snapshots are off
by default and may be removed, so leave them alone.

1. Skip untracked paths under known dependency or cache directories: `node_modules`, `.venv`,
   `venv`, `__pycache__`, `.tox`, `.mypy_cache`, `.pytest_cache`, `.ruff_cache`. Leave out
   ambiguous names such as `vendor`, `build`, `dist` and `target`.
2. Collapse any other untracked directory over a limit (500 files or 20MB) into one entry. This
   catches names not on the list, such as a data dump or build output. Collapse the deepest
   directory that is over the limit by itself, so one large folder doesn't hide its siblings.
3. Always say what was skipped: `node_modules/ (6,000 untracked files skipped)`.
4. Add config for extra patterns and the limits, and a flag to include everything.
5. In `diff -a`, keep tracked files first when over the 1,000-file cap.

Tracked files are never skipped, even inside `node_modules`.

The size limit can hide a large new directory worth reviewing, so the notice must name the
directory, and the flag must bring it back.

## Work

Suggested split for `md-rounds`, in this order. Each round builds, passes its tests and is useful
alone.

| Round | Step | Change | Fixes | Size | Risk |
|---|---|---|---|---|---|
| **1. Row rebuilds** | 0 | Go benchmarks on a synthetic 400-file diff, plus a test that no key leaves the cache invalid | regressions | S | none |
| | 1 | Refill an invalid cache once at the end of `Update`, for every visible window | A | S | low |
| | 2 | Preallocate rows and append hunks straight into the shared slice; cache header widths and styles | C | S | low |
| | 3 | Load messages mark rows dirty; rebuild at most every 100ms, and once when loading ends | B | M | medium |
| **2. Folding** | 4 | Shift-Tab changes the fold at once and loads in the background | E | M | medium |
| **3. Faster loading** | 5 | Read content through `git cat-file --batch`; `pkg/ticketdb/catfile.go` already does this for comments | D | M | low |
| | 6 | Parser pool, limited to half the cores; drop the repeated sort | load time | S | medium |
| **4. Less highlighting** | 7 | Highlight only the hunks, the rest on demand; prune the Python structure walk; index line offsets per file | load time, F | M | medium |
| **5. Untracked files** | 8 | The untracked policy; `status` diffs untracked files in one git call | untracked | M | medium |

Left out, to revisit after measuring:
- Keeping rows per file, so a fold rebuilds one file. Large and risky.
- The C allocator shim, and collecting captures in one C call.

Step 3 needs care. Until the rebuild runs, the rows on screen are older than `m.files`. Anything
that acts on a row (comment, yank, fold, search) must rebuild first, and the cursor must stay on
the same logical row. The prototype did not check either.

Step 4 depends on step 3: without it, the queued files bring back the rebuild storm.

Step 4 includes (agreed with Matt):
- Files on screen and near the cursor load first.
- A file that is still loading is marked, so a bare header in structure view doesn't read as "no
  structural changes".
- The cursor stays on its row while rows arrive.
- Tab on a single file may still load before it unfolds (225ms the first time).

Until a file loads, its hunks show without syntax colours, breadcrumbs or the extra scope context
lines, and structure view shows only its header. Search can't find structure rows not yet loaded.

Rows per file is only worth doing if folding a file among expanded ones is still slow after step 2,
which halved `buildRows` in the prototype. Scroll, search and cursor code all index one flat slice.
Shrinking `displayRow` would also help, but touches every row type.

## Targets

On the test case above:
- Any movement key under 16ms at p90, including during load and after `r`.
- All files loaded in under 3s with hunks expanded (a goal for rounds 1 and 3, not yet shown).
- Shift-Tab responds in under 50ms, loaded or not. So does Tab, except the first unfold of a file
  that has not loaded yet.
- `dfd status` with 6,000 untracked dependency files in under 0.5s.

## Decisions

- **Agreed:** skip untracked dependency directories by default, with a notice.
- **Agreed, done:** snapshots are off by default. `--snapshots`, `auto_snapshots = true` or
  `show_snapshots = true` turns them on.
- **Snapshots may be removed entirely.** Matt isn't using them much, so don't spend performance work
  on them. Removal would also cover the `S`/`s` keys, the timeline view, config, `dfd clean` and
  existing `refs/dfd/snapshots/*`.
- **Agreed:** Shift-Tab loads in the background, with the step 4 behaviour above.
- **Agreed:** parser concurrency is half the cores, not a fixed number.
- **Agreed:** collapse other untracked directories over a size limit. 500 files or 20MB is a starting
  guess.

## Before starting

- Base the work on `matt/leftovers-1213/review-leftovers`, not `origin/main`. It is 24 commits ahead
  of `main`, unmerged, and the measurements and line numbers come from it. The skills default to
  `origin/master`, which this repo doesn't have.
- The snapshot-default change, this plan and the harness are committed there.
- Leave `plans/review-flow.md` untracked.
- There is no Notion ticket. Commit titles take no ticket, e.g. `perf: <summary>`.
- The repo has no CI workflow, so `make check` is the gate.
- After each round, run the benchmarks and record before and after in the round's handover.

## Rounds

- Ticket: `large-diff-1223` (local tag, not for commit titles; RND items `--prefix RND --ticket large-diff-1223`,
  scopes `large-diff-1223-r1`…`r5`)
- Branch: `matt/large-diff-1223/performance`, off `matt/leftovers-1213/review-leftovers` at `b8770f7`; not pushed
- Round reviews: correctness with sol
- Final review (md-finish, no PR): correctness with sol. Run `make check` once at the end; no push.

- r1 — row rebuilds (steps 0-3) — done
- r2 — folding in the background (step 4) — done
- r3 — batched git reads and the parser pool (steps 5-6) — done
- r4 — less highlighting (step 7) — done, except 7a
- r5 — untracked files (step 8) — done

### r1 handover

- Commits: 89aa15a (benchmarks, refill after each message), 139daa4 (one allocation per build), 987de73 (timed rebuilds while loading), 87e0189 (sol review fixes). Review rvw-20261223-0544: 8 findings, all fixed.
- Synthetic 379-file diff, 80,726 rows, before -> after: row build 46 -> 8.4ms (442 -> 61MB before the review fixes); `j` after `r` 203 -> 1.1ms; `r` 654 -> 36ms; fold one file 44 -> 9.3ms; `j` during load p90 390 -> 6.4ms, max 489 -> 22ms; whole load 35.9 -> 2.0s (mock git).
- DECISION: any key or message not listed as safe rebuilds stale rows before it runs. The interval is 100ms, stretching to 500ms when rebuilds are slow. View returns the last frame after a load message until the next rebuild, key or other message.
- DECISION: move colours are stored on each row when built. Full-file view no longer shows move colours; what it showed before was wrong.
- Risk: loaded content, and changes in the unfocused window, can show up to 500ms late during a load.
- Not checked: a real terminal, a real large repo, the race detector. Pre-existing, not fixed: methods under a class can swap order between rebuilds when change counts tie (`structure.TopChanges`).
- For r2 (new RND item): `handleFoldToggleAll` can leave the cursor on a different line.

### r2 handover

- Commits: 8d85038 (background loading for Shift-Tab), 0a76a6c (sol review fixes). Review rvw-20261223-0611: 4 findings, all fixed, plus wrong-file loads found while fixing. The cursor bug from r1 was real and is fixed.
- Key and redraw with nothing loaded, synthetic diff, before -> after: headers to structure 11.4s -> about 1ms; structure to hunks 7.8s -> 11-14ms. Real `atlas.workbench.c` diff, one run before the review fixes: 1.3ms and 11ms, files on screen loaded after 0.55s, all after 6.5s.
- Marker: dim `◐ loading…` at the end of an unfolded file's header until its rows are drawn.
- DECISION: log mode's commit diffs load in the background too, sharing the limit of 8 with files in `processStartupQueue`; r3 plugs in there. Tab on a commit still blocks on its one diff read. F on a file whose commit diff isn't loaded waits for that diff.
- DECISION: `fileMoves` lists index changes and translates or drops late results. `TestConcurrentLoads_ReachTheirOwnFiles` checks this with loads in goroutines under `-race`.
- Still on the UI thread: unfolding a narrowed commit, reload (R), some files at the first window size.
- Known gap: if a background commit diff read fails, Tab on one of its files loads only that file; its unfolded siblings stay blank until another Shift-Tab.
- For r3 (new RND item): `Highlighter.Close` doesn't wait for jobs, and highlighting after it panics.

### r3 handover

- Commits: 548656f (content through one `git cat-file --batch`), f6bee0f (parser pool), f20f87b (sol review fixes). Review rvw-20261223-0641: 9 findings, 7 fixed, 1 judged wrong (1798008313090: `RealGit.Dir` never changes after creation; now documented), 1 moved to r4.
- Real `atlas.workbench.c` diff, 385 files, before -> after: full load with hunks 6.9-8.2s -> 1.4-1.6s (target 3s); content for 200 files 7.5 -> 0.11s before the review fixes; highlighting 638 sides 2.17 -> 1.34s. Spans and structure of 2,894 real files were identical before and after the pool.
- DECISION: the batch process answers only for existing files up to 4MB; `git show` handles the rest, so errors are unchanged. It restarts on an index change and on R, and stops after 5s idle. A read that waits over 100ms runs `git show` instead, so a stuck read doesn't hold up others. The reader is `pkg/gitcat`, shared with tdb.
- DECISION: `MaxStartupConcurrent` is half the cores; tui tests pin it to 4. Every load on the UI thread (Tab, F) runs outside the highlight limit. After `Close`, highlight calls return nothing.
- Not checked: a real partial clone; Ctrl-C from an editor.
- For r4 (new RND item): `MergeSpans` can return two spans for one token.

### r4 handover

- Commits: 6918638 (one highlight span per token), ac8b917 (7b, pruned Python structure walk), a65ac41 (7c, line offsets), 1ced4af (tests after sol's review). Review rvw-20261223-0710: 2 findings, 1 fixed, 1 judged wrong (1798010036302: `SpansForLine` requires ordered, non-overlapping spans, and both callers pass merged ones).
- Real diff, before -> after: full load with hunks 1.40-1.59 -> 1.16-1.40s; Python structure walk 0.80 -> 0.22s CPU; highlights for line 14,990 of a 15,000-line file 53 -> 0.2µs. Live heap unchanged; peak memory 492-519 -> 504-560MB, cause not established.
- Pruned and full structure walks were identical on 10,687 real Python files. `TestPythonParents_MatchGrammar` fails if a grammar update adds a node that can hold a definition.
- Visible change: the span fix alters some colours, mostly Python ALL_CAPS names, now coloured as constants. Not looked at in a real terminal.
- OPEN, for Matt: 7a (1798003425099, highlight only the hunks) was prototyped and left out. It gets the load to 0.92-1.08s and saves 21MB, for about 180 more lines, a second background load after F or context expansion, and lines without colour until that finishes. Colours matched in 6,829 real files. The patch, against a65ac41, is `plans/large-diff-performance-harness/hunk-highlight-prototype.patch.txt`; it still needs TUI tests and a race check.

### r5 handover

- Commits: e4e3e5b (untracked policy, one git call), 5c66897 (sol review fixes). Review rvw-20261223-0731: 13 findings, all fixed.
- Before -> after, synthetic repos: `status` with 6,000 dependency files 75.7 -> 0.13s (about 1.7s with everything shown); `status` with 400 ordinary files 5.0 -> 0.2s; `diff -a` with 6,000 files 2.0 -> 0.2s to the first frame.
- Flag `--include-skipped` (status, `diff --all`); config `[features]` `untracked_skip_dirs`, `untracked_max_files` (500), `untracked_max_mb` (20). Notices show in status's Untracked section, as rows at the end of `diff -a`, and on stderr when nothing else changed.
- DECISION: the size limits only collapse directories with no tracked file below, so `data/.gitkeep` beside thousands of new files still lists them all. Files the base ref tracks are never skipped in `diff -a`.
- DECISION: `diff.relative` still limits `diff --all` to the current directory. `status` diffs untracked files in 8MB batches; `diff --all` still holds its whole diff in memory.
- DECISION, made in the review fixes, for Matt to confirm: `status -u all` now names each untracked nested git repo.
- Also fixed: `diff -a` could miss a same-size edit made within a second of `git add`. `CreateSnapshot` has the same gap, left alone.
- Not checked: Linux, sha256 repos, git versions other than 2.44.

### Final review

- Commits: ba7a2d4 (sol review fixes), 7fdef89 (first snapshot when only skipped files changed). Review rvw-20261223-0748 over b8770f7..17af14a: 7 findings, all fixed.
- Targets on the final code, `atlas.workbench.c` diff, in-process, 3 runs: movement keys p90 at most 1.1ms during load and 0.7ms after `r`; full load with hunks 1.38-1.80s; Shift-Tab at most 14ms with nothing loaded and 38ms with everything loaded; Tab among expanded files at most 25ms. `dfd status` with 6,000 dependency files: 0.82s on the first run, 0.12s after.
- `r` itself takes 72-81ms; no target was set.
- Smoke test in tmux on a small repo: folding, movement, `r`, `F`, split, `R` and quit work. Not tried in a terminal on the large diff.
- `make check` parts and `go test -race` pass; lint was skipped because staticcheck isn't installed.
- Open: 7a (see r4), and confirming the nested repo line in `status` (see r5).
