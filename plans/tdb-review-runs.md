# Review run summaries from tdb

The summary entry for each review run, copied verbatim from `tdb` on 2026-12-24,
oldest first. "Unvalidated" is from when a run was recorded. Findings whose ID
isn't in `open-findings.md` were no longer open in `tdb` on that date.

## Review rvw-20261212-0607 — matt/pr-refs 2bab5f1..f2d2048 (dfd pr: refs)

tdb 047 (1797056190047), branch `matt/pr-refs`, 2026-12-12

Reviewers: correctness codex-sol (gpt-6.2-sol/high). 13 findings recorded, unvalidated.

correctness
- 1797055810407 — cmd/dfd/prref.go:115 — shared mutable pull ref lets another session's fetch change an open view
- 1797055853080 — cmd/dfd/prref.go:140 — diff main..pr:N reads file content from wrong revisions
- 1797055853368 — cmd/dfd/main.go:1110 — --all/--unstaged tag local edits with the PR
- 1797055853659 — cmd/dfd/prref.go:170 — log pr:N..main tags main-only commits with the PR
- 1797055853945 — internal/tui/comment_persist.go:329 — COMMIT is the newest displayed commit
- 1797055854230 — internal/tui/comment_persist.go:341 — editing outside a PR view erases PR metadata
- 1797055854519 — pkg/ticketdb/comment.go:201 — legacy text line "PR:" truncates comment
- 1797055854809 — pkg/git/git.go:1576 — fetch ignores the lookup timeout
- 1797055855196 — cmd/dfd/prref.go:107 — PR URL with ".." in query parsed as range
- 1797055855566 — pkg/forge/resolve.go:96 — shallow clone finds no merge base
- 1797055855853 — cmd/dfd/main.go:1621 — in-flight log page appended after R
- 1797055856141 — pkg/forge/github_test.go:27 — test passes with baseRefOid dropped
- 1797055856431 — pkg/forge/parse.go:46 — remote URL errors print credentials
- coverage — checked: all 23 changed files, CLI parsing through fetcher/pagination/reload, comment persistence and legacy parsing · not checked: runtime with GitHub, shell completion, test suite (static review)

## Review rvw-20261212-0803 — a24519a..6bbf297 (matt/pr-refs round 2: pr: refs from a local cache)

tdb 2388 (1797063172388), branch `matt/pr-refs`, 2026-12-12

Reviewers: correctness codex-sol (gpt-6.2-sol/high). 11 findings recorded, unvalidated.

correctness
- 1797062925033 — pkg/forge/resolve.go:195 — concurrent refreshes leave cache entry behind the head ref
- 1797062925332 — cmd/dfd/main.go:1116 — empty cached view exits before the check, stale "No changes"
- 1797062925623 — pkg/forge/cache.go:164 — repo rename makes every load miss the cache
- 1797062925902 — pkg/forge/cache.go:168 — refresh through one remote breaks offline loads through another
- 1797062926190 — cmd/dfd/prref.go:119 — preceding pr: bypasses the bare pr clash check
- 1797062926479 — cmd/dfd/main.go:577 — range split breaks HEAD^{/fix..bug}
- 1797062926766 — cmd/dfd/main.go:597 — range side starting with - becomes a git option
- 1797062927056 — cmd/dfd/prref.go:267 — one failed check hides another PR's update
- 1797062927343 — internal/tui/background_check_test.go:110 — stale-page test passes with Gen always 0
- 1797062967403 — cmd/dfd/main.go:1105 — blobless partial clone still fetches blobs on a cache hit
- 1797062967697 — internal/tui/update.go:363 — check result can expire unseen behind search
- coverage — checked: cache hit/miss, ref/cache write ordering, PR resolution, range expansion, COMMIT metadata, generation checks · not checked: runtime tests, live GitHub, interactive terminal/completion

## Review rvw-20261212-0924 — ddee08d..50535d6 (perf: move dfd's comment and stats reads off the first-paint path)

tdb 807 (1797068005807), branch `main`, 2026-12-12

Reviewers: correctness codex-sol (gpt-6.2-sol/high). 10 findings recorded, unvalidated.

correctness
- 1797067733718 — internal/tui/model.go:3191 — R in filtered dfd show overwrites counts with an excluded file's
- 1797067734030 — internal/tui/model.go:1136 — HEAD advancing between reads leaves rows on +?/-?
- 1797067734337 — cmd/dfd/main.go:1765 — a filename starting with a log metadata marker shifts counts
- 1797067734651 — cmd/dfd/main.go:1766 — modified binary file loses its change indicator
- 1797067734955 — pkg/ticketdb/store.go:131 — batch read omits IDs with spaces or quoted bytes
- 1797067736646 — pkg/ticketdb/store.go:104 — batch read reports empty store when git can't start
- 1797067735255 — internal/tui/comment_persist.go:84 — failed startup read shows ¶ 0 0
- 1797067735718 — internal/tui/startup_load_test.go:99 — replay test passes if replay is dropped
- 1797067736238 — internal/tui/startup_load_test.go:58 — startup test passes if Init never schedules the load
- 1797067782758 — internal/tui/update_test.go:5980 — reload test passes if R never schedules stats
- coverage — checked: startup/reload wiring, moving-ref interleavings, filtered and binary stats, replay and stale results, failed store reads, test strength · not checked: runtime behaviour, timing, test execution (static review)

## Review rvw-20261212-0958 — 940758f..0c306c1 (perf: cache and parallelise the code-marker scan)

tdb 815 (1797070140815), branch `main`, 2026-12-12

Reviewers: correctness codex-sol (gpt-6.2-sol, high). 15 findings recorded, unvalidated.

correctness
- 1797069815010 — pkg/scanner/cache.go:120 — diff.relative=true makes rpt check miss unstaged edits under a subdir
- 1797069815310 — pkg/scanner/cache.go:281 — same blob, different working-tree-encoding overwrite each other's results
- 1797069815602 — pkg/scanner/cache.go:309 — concurrent staging stores new content under the old blob SHA
- 1797069815900 — pkg/scanner/cache.go:241 — symlink followed by .. reuses another file's cached result
- 1797069816202 — pkg/scanner/cache.go:220 — null entry in the cache file panics in Save
- 1797069816501 — pkg/scanner/scanner.go:576 — FIFO after a failed file can hang the parallel scan
- 1797069816797 — pkg/scanner/cache.go:277 — gitlink in index hides a regular file that replaced it
- 1797069817093 — pkg/scanner/cache.go:234 — distinct marker sets can share a key
- 1797069817395 — pkg/scanner/cache.go:371 — JSON changes non-UTF-8 message bytes on warm scans
- 1797069817693 — pkg/scanner/cache.go:385 — plaintext from an encrypted-filter worktree lands in the shared cache
- 1797069817990 — pkg/scanner/cache_test.go:350 — conflict test passes without a conflict
- 1797069818285 — pkg/scanner/cache_test.go:317 — concurrent-writer test passes with non-atomic writes
- 1797069818576 — pkg/scanner/cache_test.go:120 — warm-cache tests don't cover ticket references
- 1797069818881 — pkg/scanner/cache_test.go:35 — inherited GIT_OBJECT_DIRECTORY reaches the real repo
- 1797069819172 — pkg/scanner/cache_test.go:382 — version-pin test fails on a CRLF checkout
- coverage — checked: cold/warm parity vs uncached scan, index/worktree races, git path and checkout semantics, cache JSON, worker ordering/errors, test assertions · not checked: runtime reproductions and test execution (excluded by instruction)

## Review rvw-20261212-1019 — 10753f965d..f168e8cc0d (tdb list: concurrent comment-store read and marker scan)

tdb 008 (1797070910008), branch `main`, 2026-12-12

Reviewers: correctness codex-sol (gpt-6.2-sol/high). 1 finding recorded, unvalidated.

correctness
- 1797070867841 — pkg/ticketcli/list.go:504 — comment-store error is not reported while the marker scan blocks (e.g. on a FIFO), since gatherRows always waits for the scan
- coverage — checked: source selection, db-before-marker order, error precedence, channel sync, tests vs a blocked scan; traced tdb/dfd dispatch, store reads, scanner and cache writes · not checked: runtime reproduction, race detection, benchmarks, byte-for-byte CLI comparisons

## Review rvw-20261212-1042 — f168e8c..4d4f195 (comment store cat-file/blob cache, linear ShortSuffixes)

tdb 749 (1797072663749), branch `main`, 2026-12-12

Reviewers: correctness codex-sol (gpt-6.2-sol/high). 6 findings recorded, unvalidated.

correctness
- 1797072388322 — pkg/ticketdb/blobcache.go:117 — oversized record size overflows bounds check and panics
- 1797072388625 — pkg/ticketdb/catfile.go:273 — cache hit bypasses git replace refs
- 1797072388920 — pkg/ticketdb/blobcache.go:224 — Chmod 0644 widens private comment bodies
- 1797072389241 — pkg/ticketdb/blobcache.go:80 — whole cache loaded for a one-comment read
- 1797072424909 — pkg/ticketdb/catfile.go:195 — newline in common dir path breaks rev-parse parsing
- 1797072389579 — pkg/ticketdb/comment_test.go:907 — equivalence test misses dropped/extra keys
- coverage — checked: ref resolution, batch framing, cleanup, cache validation/pruning/atomic replace, branch selection, suffix equivalence · not checked: SHA-256 repos, partial clones, concurrent processes; no tests run

## Review rvw-20261212-1103 — whole repo at 46b0daa (general correctness review: git calls, state reads/writes, concurrency)

tdb 182 (1797074042182), branch `main`, 2026-12-12

Reviewers: correctness codex-astra (gpt-6.3-astra/high). 81 findings recorded, unvalidated.

correctness
- 1797073479896 — pkg/ticketdb/comment.go:145 — Concurrent adds in the same millisecond silently overwrite each other.
- 1797073481591 — pkg/ticketdb/comment.go:518 — Target lines beginning with `++` disappear from saved comment context.
- 1797073480540 — pkg/ticketdb/store.go:131 — Editing a comment’s file leaves its ID indexed twice.
- 1797073875237 — pkg/ticketdb/store.go:201 — One add can read a commit from one repository and write into another.
- 1797073481230 — pkg/ticketdb/store.go:532 — Clear reports success when Git fails to delete the comments ref.
- 1797073558285 — pkg/ticketdb/catfile.go:190 — A killed Git process can produce a successful empty ticket listing.
- 1797073557988 — pkg/ticketdb/catfile.go:277 — Cached comments disagree with direct Git reads after blob replacement.
- 1797073759490 — pkg/ticketdb/index.go:79 — Newlines in filenames destroy index entries during serialization.
- 1797073955348 — pkg/ticketdb/matcher.go:30 — Comments on blank lines cannot be matched after reopening.
- 1797073955637 — pkg/ticketdb/matcher.go:63 — Large deletions above a comment defeat fallback matching.
- 1797073482569 — pkg/ticketdb/store_test.go:886 — Concurrent deletion test misses orphaned comment blobs.
- 1797073482252 — pkg/ticketdb/store_test.go:1034 — Held-lock regression test can pass without exercising CAS retries.
- 1797073482877 — pkg/ticketdb/index_test.go:217 — Colon-path test passes with a first-colon parser.
- 1797073481935 — pkg/ticketcli/commands.go:908 — Historical comment anchors depend on the current checkout’s files.
- 1797073560387 — pkg/ticketcli/commands.go:1179 — Resolving a ticket can leave its explicit JSON status open.
- 1797073480851 — pkg/ticketcli/commands.go:1232 — An empty editor buffer silently wipes an existing ticket.
- 1797073480239 — pkg/ticketcli/commands.go:1238 — Stale edits undo concurrent resolutions or resurrect deleted comments.
- 1797073559804 — pkg/ticketcli/list.go:430 — Plain database listings ignore `--ticket` and `--exclude-prefix`.
- 1797073560097 — pkg/ticketcli/list.go:804 — Invalid `--since` silently disables filtering in merged and JSON listings.
- 1797073559507 — pkg/ticketcli/list.go:960 — An unstaged deletion can abort the entire marker and ticket listing.
- 1797073557695 — pkg/scanner/cache.go:322 — Concurrent staging can return markers removed before the scan started.
- 1797073557366 — pkg/scanner/cache.go:329 — Warm marker caches can return another checkout’s pre-filter text.
- 1797073558872 — pkg/scanner/scanner.go:236 — A source symlink to a blocking stream can hang the entire scan.
- 1797073558577 — pkg/scanner/scanner.go:287 — Preceding `NORPT` suppressions never apply to the next annotated code line.
- 1797073952427 — cmd/rpt/main.go:1399 — `rpt show` misses every file in a root commit.
- 1797073952961 — cmd/rpt/main.go:1427 — `rpt diff -a` fails before listing untracked files in an unborn repository.
- 1797073954455 — cmd/rpt/main.go:1496 — `rpt ls` includes files deleted from the working tree.
- 1797073954149 — cmd/rpt/main.go:1523 — Merge conflict stages can triple-count one violation.
- 1797073953417 — cmd/rpt/main.go:1571 — Relative `-config` paths can produce a falsely clean check.
- 1797073953831 — cmd/rpt/main.go:1632 — A valid annotation masks a malformed annotation on the same line.
- 1797073954753 — cmd/rpt/complete.go:126 — Check completion suggests rule codes the command rejects.
- 1797073754586 — pkg/git/git.go:52 — Snapshots can include files excluded by global Git configuration.
- 1797073560685 — pkg/git/git.go:61 — Inherited `GIT_COMMON_DIR` can redirect test writes into the real repository.
- 1797073874242 — pkg/git/git.go:332 — Range counts include unrelated local HEAD commits.
- 1797073757310 — pkg/git/git.go:392 — Commit message text can redirect log expansion to another commit.
- 1797073559211 — pkg/git/git.go:862 — Git-quoted paths silently drop markers from both CLIs.
- 1797073754276 — pkg/git/git.go:925 — Concurrent snapshot commands share and remove the same temporary index.
- 1797073754898 — pkg/git/git.go:1049 — Concurrent snapshot writers silently discard saved history.
- 1797073755795 — pkg/git/git.go:1158 — Cleaning a symbolic snapshot ref can delete a local branch.
- 1797073755491 — pkg/git/git.go:1217 — Startup expiry can delete a freshly updated snapshot ref.
- 1797073758901 — pkg/git/git.go:1437 — Default branches containing slashes can disappear from branch listings.
- 1797073756094 — pkg/git/git.go:1576 — Opening a PR overwrites the user’s `FETCH_HEAD`.
- 1797073560978 — pkg/git/git_test.go:1528 — Conflict tests fail before exercising conflicts when the default branch is main.
- 1797073756988 — pkg/forge/cache.go:164 — Renamed GitHub repositories miss the PR cache through their old remote URL.
- 1797073756389 — pkg/forge/github.go:39 — Numeric branch names can open and cache the wrong PR.
- 1797073756681 — pkg/forge/resolve.go:195 — Concurrent successful PR refreshes can invalidate the offline cache.
- 1797073957400 — cmd/dfd/complete.go:397 — Bash completion expands repository-controlled text as shell input.
- 1797073755197 — cmd/dfd/main.go:1101 — A transient snapshot listing failure can wipe out the previous timeline.
- 1797073870061 — cmd/dfd/main.go:1217 — Reloading after a branch switch can save snapshots under the previous branch.
- 1797073757833 — cmd/dfd/main.go:1255 — `diff --all main` silently compares against HEAD.
- 1797073874627 — cmd/dfd/main.go:1326 — Merge resolution diffs include files outside explicit path filters.
- 1797073758611 — cmd/dfd/main.go:1501 — Status reports no changes when Git cannot read the index.
- 1797073759194 — cmd/dfd/main.go:1804 — Reopening snapshots shows unchanged untracked files as deleted.
- 1797073758297 — cmd/dfd/main.go:1948 — Running below the repository root drops untracked files from diff and status.
- 1797073869116 — internal/tui/commands.go:13 — Historical snapshot expansion can display current working-tree contents.
- 1797073956530 — internal/tui/commands.go:248 — Large snapshot loads can exhaust process limits and silently lose content.
- 1797073869440 — internal/tui/commands.go:287 — Reload causes subsequent snapshot content messages to be discarded.
- 1797073871846 — internal/tui/comment.go:202 — Failed Git writes still display comments as resolved.
- 1797073872734 — internal/tui/comment.go:225 — A surviving duplicate thread can resurrect a deleted comment.
- 1797073873350 — internal/tui/comment.go:668 — Vertical cursor movement can split UTF-8 characters and corrupt drafts.
- 1797073870354 — internal/tui/comment_persist.go:196 — Reload retains the previous checkout’s comment branch filter.
- 1797073873032 — internal/tui/comment_persist.go:212 — Unreadable comment indexes produce zero or stale counts.
- 1797073872430 — internal/tui/comment_persist.go:281 — Expanding the wrong commit first can hide a comment throughout a log review.
- 1797073955052 — internal/tui/comment_persist.go:388 — Comments entered after the last hunk in full-file view are never saved.
- 1797073871251 — internal/tui/comment_persist.go:398 — Text edits strip ticket metadata and reopen resolved comments.
- 1797073871547 — internal/tui/comment_persist.go:454 — Failed comment saves silently discard drafts.
- 1797073872138 — internal/tui/comment_persist.go:474 — Failed deletions remove still-persisted comments from the TUI.
- 1797073873656 — internal/tui/comment_persist_test.go:538 — Index deletion test passes with the in-memory index update removed.
- 1797073868522 — internal/tui/model.go:2747 — Pending loads can overwrite another file after a view switch.
- 1797073868827 — internal/tui/model.go:2783 — Snapshot toggles can attach persisted comments to unrelated files.
- 1797073870644 — internal/tui/model.go:3101 — Reload can leave a stale snapshot comparison cached.
- 1797073870945 — internal/tui/model.go:3162 — Reloading during a file load can leave the spinner running indefinitely.
- 1797073869762 — internal/tui/model.go:3368 — In-app snapshot comparisons ignore requested path filters.
- 1797073873947 — internal/tui/pagination.go:105 — Paging a moving Git log can duplicate and omit commits.
- 1797073867916 — internal/tui/update.go:212 — Initial snapshot failure can leave the TUI blank.
- 1797073868224 — internal/tui/update.go:331 — Late snapshot history results can undo a toggle back to normal view.
- 1797073874936 — internal/tui/update.go:2737 — Failed Git reads permanently mark log entries as loaded.
- 1797073956821 — internal/tui/update_test.go:4788 — No-change snapshot test never exercises an empty incremental diff.
- 1797073957107 — internal/tui/update_test.go:4925 — Async history test passes without scheduling a history build.
- 1797073956237 — pkg/content/fetcher.go:271 — Changed symlinks can display unrelated target-file contents.
- 1797073955938 — pkg/content/reader.go:44 — Byte limits discard complete lines already buffered within the limit.
- coverage — checked: git env isolation, ref updates/deletion, CAS retries, worktree sharing, cache keys/serialisation, git path handling, PR refresh interleavings, scanner workers, TUI message ordering, CLI filters · not checked: rest of TUI model/update/render tests, diff transformation, tree-sitter, move detection, branch tree, config internals, integration suites; nothing run

## Review rvw-20261212-1543 — db7d07a..710119a (astra-1103 round 1)

tdb 364 (1797090591364), branch `matt/astra-1103/review-fixes`, 2026-12-12

Reviewers: correctness codex-sol (gpt-6.2-sol/high). 5 findings recorded, unvalidated.

correctness
- 1797090437020 — cmd/dfd/complete.go:399 — bash inserts accepted candidates unquoted (e.g. tag with &)
- 1797090437367 — pkg/gitenv/gitenv.go:18 — GIT_QUARANTINE_PATH not stripped; blocks ref writes in a pinned repo
- 1797090437685 — pkg/scanner/cache.go:174 — OpenRepoCache("") follows inherited GIT_DIR/GIT_WORK_TREE
- 1797090437998 — pkg/ticketdb/store_env_test.go:48 — test inherits GIT_OBJECT_DIRECTORY, can write to a real repo
- 1797090438312 — pkg/git/gitenv_test.go:50 — failure messages dump the full environment
- coverage — checked: all 20 changed files, completion paths, env inheritance through snapshot/fetch/store/scanner · not checked: no tests or runtime repro run; interactive shell and hook behaviour assessed from source

## Review rvw-20261212-1600 — round 2 of astra-1103 review fixes (7e87ffd..f51ebad)

tdb 349 (1797091778349), branch `matt/astra-1103/review-fixes`, 2026-12-12

Reviewers: correctness codex-sol (gpt-6.2-sol/high). 12 findings recorded, unvalidated.

correctness
- 1797091408091 — internal/tui/comment.go:197 — resolving in a stale dfd window overwrites a CLI edit
- 1797091441601 — pkg/ticketdb/store.go:195 — retrying a failed fresh write can overwrite the owner of its ID
- 1797091441901 — pkg/ticketdb/matcher.go:53 — blank-line comment reported as exact match on a nonblank line
- 1797091460546 — pkg/ticketdb/matcher.go:35 — comment on a one-blank-line file disappears
- 1797091442207 — pkg/ticketcli/commands.go:952 — absolute alias path follows an in-repo symlink with --commit
- 1797091442535 — pkg/ticketcli/commands.go:976 — alias paths reverse consecutive deleted directories
- 1797091442863 — pkg/ticketcli/commands.go:1107 — --commit accepts a directory and reads its tree listing
- 1797091443157 — pkg/ticketdb/store.go:215 — legacy CR filenames can no longer be resolved
- 1797091443457 — pkg/ticketdb/store.go:321 — UpdateComment fn can change the ID
- 1797091443757 — pkg/ticketdb/store_test.go:1463 — ReplaceComment test doesn't check the edit persisted
- 1797091444063 — pkg/ticketcli/commands_test.go:122 — resolve tests don't cover a stale-read retry
- 1797091444416 — pkg/ticketdb/store_test.go:1037 — held-lock test leaks a goroutine on regression
- coverage — checked: all 13 changed files in full, ID allocation, index/blob consistency, editor/resolve interleavings, ref failures, blank/far matching, historical paths · not checked: test execution, a real $EDITOR, cross-process contention

## Review rvw-20261212-1620 — af58c51..5bfcfbb (astra-1103 round 3)

tdb 557 (1797093058557), branch `matt/astra-1103/review-fixes`, 2026-12-12

Reviewers: correctness codex-sol (gpt-6.2-sol/high). 11 findings recorded, unvalidated.

correctness
- 1797092723592 — cmd/rpt/main.go:1522 — rpt check passes over a tracked file it can't stat
- 1797092723926 — cmd/rpt/main.go:1454 — rpt diff --cached ignores the caller's GIT_INDEX_FILE
- 1797092724222 — cmd/rpt/main.go:1464 — relative -config through a directory symlink drops every file from scope
- 1797092724545 — pkg/scanner/scanner.go:250 — FIFO swapped in between stat and open can still block
- 1797092724969 — pkg/scanner/scanner.go:306 — leading block comment moves NORPT to the following line
- 1797092725275 — cmd/rpt/complete.go:305 — bash completion stuck on the escaped common prefix it inserted
- 1797092725570 — cmd/rpt/main.go:986 — filename with a newline shown as two paths
- 1797092725866 — pkg/ticketcli/filter.go:30 — --since 586y overflows to a short cutoff
- 1797092726171 — pkg/git/git_test.go:701 — conflict fixtures pass without a conflict under merge.ff=only
- 1797092726471 — pkg/ticketcli/commands_test.go:254 — filter test has no positive case
- 1797092726803 — pkg/scanner/scanner_test.go:364 — NORPT test doesn't check which line survives
- coverage — checked: -z parsing/dedupe, root/unborn listings, permissions and file replacement, relative config roots, strict/loose matching, cache version, filter parity, repeated bash completion · not checked: no tests or interactive shells run (read-only)

## Review rvw-20261212-1640 — b9c8780..981f97e (astra-1103 round 4)

tdb 798 (1797094107798), branch `matt/astra-1103/review-fixes`, 2026-12-12

Reviewers: correctness codex-sol (gpt-6.2-sol/high). 10 findings recorded, unvalidated.

correctness
- 1797093871199 — internal/tui/update.go:2874 — startup snapshot and S on the same parent stop all later saves
- 1797093871540 — cmd/dfd/main.go:1053 — startup expiry deletes the read tip, later saves fail
- 1797093871838 — cmd/dfd/main.go:1830 — untracked additions fill the 1000-file parse limit
- 1797093872141 — cmd/dfd/main.go:1832 — rename into an untracked path hides the deletion
- 1797093872457 — cmd/dfd/main.go:1829 — temp snapshot failure silently drops WT edits
- 1797093872791 — internal/tui/model.go:3467 — git-quoted untracked names bypass the filter
- 1797093873092 — pkg/git/git.go:1087 — broken loose ref read as empty history
- 1797093873389 — cmd/dfd/main.go:1107 — clean tree hides the history-read error
- 1797093873690 — pkg/git/git.go:1256 — expiry skips branches with Unicode spaces
- 1797093873991 — pkg/git/snapshot_r4_test.go:59 — symbolic-delete test passes if ref kept
- coverage — checked: all 12 changed files, ref CAS/expiry vs callers, startup and S interleavings, filtering, batch loaders · not checked: runtime behaviour and test execution

## Review rvw-20261212-1656 — a36a7ef6b2..9cf852b630 (astra-1103 round 5, TUI comment persistence)

tdb 9026 (1797095159026), branch `matt/astra-1103/review-fixes`, 2026-12-12

Reviewers: correctness codex-sol (gpt-6.2-sol/high). 13 findings recorded, unvalidated.

correctness
- 1797094785126 — internal/tui/comment.go:247 — write errors invisible while the comment prompt is open
- 1797094821162 — internal/tui/comment.go:264 — delete of an already-deleted comment leaves a phantom row and a stuck draft
- 1797094786714 — internal/tui/comment.go:273 — edit of an externally deleted comment leaves it in the count
- 1797094820866 — internal/tui/comment.go:309 — quick successful retry shows the previous save error
- 1797094786091 — internal/tui/comment_persist.go:217 — r/R overwrite the index read error with a success message
- 1797094785778 — internal/tui/comment_persist.go:301 — comment past the last hunk hidden when the diff is reopened and expanded
- 1797094787339 — internal/tui/comment_persist.go:326 — text-only match on the wrong revision suppresses the exact one
- 1797094785469 — internal/tui/comment_persist.go:364 — truncated content blocks saves on late hunk lines
- 1797094820539 — internal/tui/comment_persist.go:364 — refresh can hide older blank-line comments
- 1797094786406 — internal/tui/comment_persist.go:485 — unchanged stale draft overwrites a tdb text edit
- 1797094787664 — internal/tui/model.go:165 — comment moved by tdb edit stays under the old file in the TUI
- 1797094787026 — internal/tui/model.go:174 — delete leaves a duplicate copy in the same thread
- 1797094787990 — internal/tui/comment_write_test.go:39 — permission-based tests fail under root
- coverage — checked: all five changed files, key dispatch, rendering, reload, lazy loading, store/index/matcher paths · not checked: no tests or live TUI run

## Review rvw-20261212-1721 — astra-1103 round 6 (cc9b192..ecc6a0c)

tdb 372 (1797096840372), branch `matt/astra-1103/review-fixes`, 2026-12-12

Reviewers: correctness codex-sol (gpt-6.2-sol/high). 15 findings recorded, unvalidated.

correctness
- 1797096314627 — internal/tui/update.go:219 — A→B→A with R lets an abandoned snapshot replace the newer saved one
- 1797096313903 — internal/tui/update.go:319 — a second S shifts indices before the first snapshot's content lands
- 1797096314246 — internal/tui/update.go:356 — an older timeline build wins and hides the snapshot S just took
- 1797096395421 — internal/tui/update.go:319 — S in the timeline leaves its edits duplicated under Working tree changes
- 1797096396660 — internal/tui/model.go:3395 — a failed ref write hides the in-memory snapshot when refs hold an older tip
- 1797096315063 — internal/tui/model.go:2879 — a swap matches comments after the row cache is built
- 1797096316277 — cmd/dfd/main.go:1235 — a transient chain-read failure keeps snapshots off for the key
- 1797096315361 — internal/tui/snapshot_history.go:150 — above MaxFiles untracked paths can crowd out every tracked edit
- 1797096316575 — internal/tui/snapshot_history.go:161 — long kept paths can exceed the OS argument limit
- 1797096315668 — internal/tui/update.go:365 — an empty timeline hides the working-tree warning
- 1797096315971 — internal/tui/commands.go:54 — full-file view can't load C-quoted snapshot paths
- 1797096395754 — internal/tui/update.go:1096 — an earlier new hunk moves R's separator restore
- 1797096396057 — internal/tui/update_test.go:6282 — separator test can pick the first gap
- 1797096396351 — internal/tui/view_generation_test.go:176 — pathspec test misses the name query
- 1797096421427 — cmd/dfd/snapshot_history_test.go:93 — real-git tests need a git identity
- coverage — checked: R/s/S ordering against file indices and refs, status-bar paths, comment rematch, pathspec/untracked/quoting/truncation, fixtures vs claims · not checked: runtime behaviour (inspection only)

## Review rvw-20261212-1745 — b2586d9..fb514fc (astra-1103 round 7)

tdb 488 (1797097886488), branch `matt/astra-1103/review-fixes`, 2026-12-12

Reviewers: correctness codex-sol (gpt-6.2-sol/high). 14 findings recorded, unvalidated.

correctness
- 1797097762233 — cmd/dfd/main.go:1292 — diff --all main..topic accepts a range
- 1797097762564 — cmd/dfd/main.go:1935 — diff --all <ref> shows path deleted and added
- 1797097762861 — pkg/git/git.go:163 — merge filenames reinterpreted as pathspecs
- 1797097763166 — internal/tui/update.go:797 — move detect hides load failure
- 1797097763464 — pkg/content/reader.go:33 — line filling byte cap errors
- 1797097763766 — pkg/content/reader.go:73 — probe hides I/O error at boundary
- 1797097764065 — pkg/git/git.go:359 — commit-start marker in body splits log entry
- 1797097764363 — pkg/forge/cache.go:123 — canonical-remote refresh evicts old-remote lookup
- 1797097764673 — pkg/forge/cache.go:181 — old cache entry opens wrong PR for numeric branch
- 1797097764974 — cmd/dfd/main.go:1556 — status -S hangs on symlink to FIFO
- 1797097814703 — cmd/dfd/main.go:1584 — diff.relative=true reads wrong path in status
- 1797097815203 — pkg/git/git.go:422 — body-end marker lets quoted patch become diff
- 1797097815559 — internal/tui/commit_load_r7_test.go:61 — merge pathspec test can't fail on dropped files
- 1797097815859 — cmd/dfd/main.go:1493 — dfd branch accepts overflowing --since on unborn repo
- coverage — checked: all 20 changed files, ref/pathspec propagation, framing, load errors, byte cap, symlinks, cache, durations · not checked: no tests, live GitHub, fetches or TUI sessions run

## Review rvw-20261212-1755 — matt/astra-1103/review-fixes 46b0daa..94778aa

tdb 952 (1797098892952), branch `matt/astra-1103/review-fixes`, 2026-12-12

Reviewers: correctness codex-astra (gpt-6.3-astra, high). 43 findings recorded, unvalidated.

correctness
- 1797098822475 — internal/tui/model.go:2845 — Enable move detection on commit 0, then switch with s to a different timeline. The reset drops moveDetectResul
- 1797098794005 — internal/tui/model.go:3237 — Open the diff during a merge conflict, resolve it, then add a documentation example starting with "<<<<<<< HEA
- 1797098794314 — internal/tui/model.go:3278 — Expand a commit to hunks in dfd log and press R without changing the repo. main.go:1802 returns skeletons with
- 1797098794615 — internal/tui/update.go:2745 — A transient git show failure on the first Tab advances the commit from folded to file headers anyway. Restore 
- 1797098794914 — pkg/git/git.go:976 — With an unpinned git.New() and GIT_INDEX_FILE selecting an alternate index, force-add an ignored file only to 
- 1797098793697 — cmd/dfd/main.go:1599 — The new -z listing sends raw terminal control characters to dfd status -unormal. An untracked filename contain
- 1797098758296 — internal/tui/snapshot_history.go:118 — A failure of git ls-files silently enables the equivalent of --all. For example, if that subprocess is interru
- 1797098758595 — internal/tui/snapshot_history.go:142 — Run dfd diff from sub/ with diff.relative=true, a tracked edit and an untracked sub/new.go. ListUntrackedFiles
- 1797098757048 — internal/tui/update.go:426 — After s loads a historical diff, leave a file with an unsupported extension unexpanded so shouldQueueFile skip
- 1797098757363 — internal/tui/update.go:168 — When S finishes inserting one file while eight slow startup loads are running, line 426 requests highlights fo
- 1797098757677 — internal/tui/highlight.go:23 — The command reads m.files[fileIndex
- 1797098757986 — internal/tui/snapshot_history.go:60 — A failed historical diff is indistinguishable from an empty diff. With one saved snapshot, a matching working 
- 1797098728006 — internal/tui/model.go:2794 — Insert an S diff of 1,001 tracked files into an existing timeline with no working-tree row and no previous tru
- 1797098728312 — internal/tui/update.go:3051 — An incremental S entry has a SnapshotNewRef but no Info.SHA. Comment on a line introduced by that snapshot and
- 1797098727104 — internal/tui/model.go:3328 — Press S on a working-tree timeline entry, then s after SnapshotDiffReadyMsg saves the new SHA but before its r
- 1797098727404 — internal/tui/update.go:372 — The chain-length check at line 389 misses empty builds. Let s build an empty timeline from a clean chain, then
- 1797098727710 — internal/tui/model.go:2790 — Narrow to the second file of the first historical commit, then take S with one changed file and no working-tre
- 1797098726708 — internal/tui/update.go:254 — With persisted history, --snapshots builds the working-tree row from a temporary snapshot T before Init (main.
- 1797098570281 — internal/tui/comment_persist.go:322 — A new comment can be appended twice to the same thread. Save it on a hunk while that file's content request is
- 1797098570604 — internal/tui/comment_persist.go:453 — Git's quoted header for café.go is stored literally, including the quotes, b/ and octal escapes. commands.go u
- 1797098570938 — internal/tui/update.go:412 — The batch content path skips the new comment rematch. In an existing timeline press S to insert a change near 
- 1797098569284 — internal/tui/model.go:2864 — Press S on a visible working-tree timeline entry and start typing a comment before the rebuild finishes. Snaps
- 1797098569621 — internal/tui/model.go:3243 — The retry after a failed snapshot history read discards the recovered chain. Switch A to B, let the first R fa
- 1797098569950 — internal/tui/comment.go:270 — Submitting an empty draft deletes a concurrent text edit without the stale-edit check. Open "old" in the TUI, 
- 1797098568923 — internal/tui/model.go:2790 — In a timeline without a working-tree entry, press S, then start a new comment on file 0 while the snapshot run
- 1797098456199 — pkg/git/git.go:1214 — DeleteSnapshotRefs("main", base) reports success even if the single snapshot ref is locked and Git failed to d
- 1797098456502 — pkg/ticketdb/store.go:731 — Clear deletes the target of a symbolic refs/dfd/comments. If it points to refs/heads/main, update-ref -d follo
- 1797098455528 — pkg/git/snapshot_r4_test.go:21 — The fixture supplies identity only to the initial commit. With user.useConfigOnly=true and no configured name/
- 1797098455854 — pkg/git/log_r7_test.go:152 — With merge.ff=only in the user's config this divergent merge exits before creating MERGE_HEAD. runGitAllowFail
- 1797098444063 — pkg/scanner/scanner.go:246 — A tracked service.go symlink to a live Unix socket aborts the entire tdb marker listing on Linux. Opening the 
- 1797098443137 — cmd/dfd/main.go:1607 — An error expanding the only untracked file still produces a successful "No changes". For example, let ls-files
- 1797098443448 — pkg/git/git.go:908 — An untracked file named "-" is treated as stdin by git diff --no-index even after "--". With a nonempty file a
- 1797098443753 — pkg/content/reader.go:75 — The one-byte probe treats (0, nil) as EOF. An io.Reader returning "abc", then (0, nil), then "d" at a three-by
- 1797098442518 — pkg/git/git.go:455 — A filename can overwrite the parent list in dfd log. Add a root file called "DIFFYDUCK_PARENTS:x y z" in an or
- 1797098442824 — cmd/dfd/main.go:1939 — Run dfd diff --all main -- . from sub/ with just sub/new.go untracked. Git interprets "." from sub/ for tracke
- 1797098285191 — cmd/rpt/main.go:1634 — A config directory alias still loses historical paths. With alias -> . at the repo root, include = ["src/**"],
- 1797098285494 — pkg/scanner/scanner.go:337 — A leading block suppression on a code line is sent to the following line. With "/* NORPT(x) */ f() // RPT fix(
- 1797098284573 — cmd/rpt/main.go:1444 — Any failure of the HEAD probe silently switches rpt diff to staged-only mode. In a normal repository with one 
- 1797098284885 — cmd/rpt/main.go:1381 — With GIT_DIR pointing at repo A and GIT_WORK_TREE pointing at checkout B (which has its own .git), gitTopLevel
- 1797098240388 — pkg/ticketcli/commands.go:1009 — The new file-type check fails open. For tdb add pkg:1 --commit HEAD where pkg is a directory, kill just the gi
- 1797098240694 — pkg/ticketcli/commands.go:1218 — Changing only RESOLVED from false to true in the editor on an in-progress entry bypasses SetResolved. ReplaceC
- 1797098221486 — pkg/ticketdb/matcher.go:40 — An appended line can still move a blank-line comment to the wrong line and mark it exact. Anchor line 2 of [""
- 1797098207448 — pkg/ticketdb/store.go:169 — A failed first blob write still leaves a fresh comment with an occupied ID. If two adds draw 1000 and the seco
- coverage — checked: all 72 changed files; comment writes, git env, scanner, snapshots, async TUI state, reload · not checked: runtime reproduction, tests, race detector

## Review rvw-20261213-0846 — efd8977..af0e41e (NUL log records, SHA-pinned stats reads)

tdb 382 (1797152191382), branch `matt/leftovers-1213/review-leftovers`, 2026-12-13

Reviewers: correctness codex-sol (gpt-6.2-sol/high). 7 findings recorded, unvalidated.

correctness
- 1797151830913 — pkg/git/git.go:427 — search on a raw Unicode filename can panic (lowercase changes byte length)
- 1797151847582 — pkg/git/git.go:402 — patch parsing collapses adjacent NULs
- 1797151819058 — internal/tui/model.go:1154 — mode-only dfd show commit stays on +?/-?
- 1797151836502 — internal/tui/model.go:3249 — R loses an individually opened deletion
- 1797151841996 — internal/tui/model.go:3263 — R copies fold levels between commits touching the same path
- 1797151824971 — pkg/git/git.go:426 — newline in a filename adds an untracked screen row
- 1797151884771 — pkg/git/log_records_test.go:89 — marker test misses an exact-marker filename after the first path
- coverage — checked: NUL framing for metadata, paths, numstat, patches; SHA-pinned stats, late stats, reload fold identity · not checked: test execution, live terminal rendering

## Review rvw-20261213-0912 — d5ea7aa..8c7ec4e on matt/leftovers-1213/review-leftovers

tdb 732 (1797153509732), branch `matt/leftovers-1213/review-leftovers`, 2026-12-13

Reviewers: correctness codex-sol (gpt-6.2-sol/high). 11 findings recorded, unvalidated.

correctness
- 1797153373624 — pkg/git/git.go:1013 — untracked file outside sparse cone aborts dfd diff --all even when excluded by pathspec
- 1797153374174 — pkg/git/git.go:146 — GIT_LITERAL_PATHSPECS=1 drops merge-resolution patches from dfd show/log
- 1797153374544 — pkg/git/git.go:964 — trailing space in GIT_INDEX_FILE trimmed, staged files dropped from snapshot
- 1797153439556 — cmd/rpt/main.go:1378 — only GIT_WORK_TREE set: rpt show lists files from wrong repo
- 1797153439896 — cmd/rpt/main.go:952 — src/** rule drops newline filenames
- 1797153374878 — pkg/status/render.go:706 — pure rename keeps C-quoted path
- 1797153375209 — pkg/status/render.go:114 — mode-only change to newline filename shows "."
- 1797153376233 — pkg/status/render.go:682 — file swapped for symlink between Lstat and open reads target
- 1797153375561 — internal/tui/search.go:122 — long query on repetitive text stalls TUI
- 1797153375897 — internal/tui/search_test.go:1710 — Unicode regression test can pass with wrong behaviour
- 1797153376553 — pkg/ticketcli/list_fifo_unix_test.go:32 — hard-coded SHA-1 tree breaks under GIT_DEFAULT_HASH=sha256
- coverage — checked: all 27 changed files, pathspec/env/index handling, quoting, completion, unicode offsets · not checked: no runtime reproductions (read-only)

## Review rvw-20261213-0932 — 2b4ea8d..ea86f2f (leftovers round 3: PR cache D6, symlink diff)

tdb 499 (1797154714499), branch `matt/leftovers-1213/review-leftovers`, 2026-12-13

Reviewers: correctness codex-sol (gpt-6.2-sol/high). 9 findings recorded, unvalidated.

correctness
- 1797154588153 — pkg/forge/cache.go:154 — concurrent refreshes can record a new head with an old base
- 1797154588518 — pkg/forge/cache.go:160 — a pre-rename entry can shadow the refreshed one for the old URL
- 1797154588838 — pkg/forge/cache.go:166 — reuse of a renamed repo's old name can replace the renamed repo's cached PR
- 1797154589376 — pkg/forge/resolve.go:189 — a partial deepen can expose an older common ancestor than the true merge base
- 1797154589801 — pkg/git/git.go:940 — a multi-line symlink target gives a malformed patch
- 1797154590124 — pkg/git/git.go:877 — status can still hang if a file becomes a FIFO symlink between Lstat and git
- 1797154590451 — pkg/git/diffnewfile_unix_test.go:58 — raw git in the test inherits GIT_DIR
- 1797154610162 — pkg/forge/d6_test.go:106 — concurrency test passes if refs are read only on the first CAS attempt
- 1797154590809 — README.md:49 — README says deepen continues until a merge base is found; it stops after three steps
- coverage — checked: legacy cache decoding, alias collisions and rename order, cross-remote ref validation, CAS retry, shallow merge-base, symlink patch format, test isolation · not checked: static review only, no test runs or live remotes

## Review rvw-20261213-0950 — range f1bdec7..9a17b93 (S prepend keeps timeline state on its files)

tdb 014 (1797155821014), branch `matt/leftovers-1213/review-leftovers`, 2026-12-13

Reviewers: correctness codex-sol (gpt-6.2-sol/high). 4 findings recorded, unvalidated.

correctness
- 1797155615091 — internal/tui/update.go:363 — a stale history result can replace a current deferred one
- 1797155614689 — internal/tui/model.go:3685 — cached move results keep old file indices after a prepend
- 1797155615417 — internal/tui/model.go:2873 — a prepend changes which rows an active visual selection copies
- 1797155678850 — internal/tui/model.go:3684 — a separator's move toggle (key -1) shifts onto the new snapshot
- coverage — checked: index shifts through queued/in-flight loads, deferred history, snapshot SHA anchoring, batch rematch, untracked-list errors · not checked: test execution and live terminal behaviour

## Review rvw-20261213-1009 — 195dcd7..c399961 (matt/leftovers-1213/review-leftovers)

tdb 245 (1797156817245), branch `matt/leftovers-1213/review-leftovers`, 2026-12-13

Reviewers: correctness codex-sol (gpt-6.2-sol/high). 7 findings recorded, unvalidated.

correctness
- 1797156762143 — internal/tui/comment_persist.go:342 — provisional rematch under an open editor disables the stale-text check
- 1797156762531 — internal/tui/update.go:378 — older build error leaves snapshot mode while a newer build is pending
- 1797156762879 — internal/tui/snapshot_history.go:175 — tracked rename charged two slots in the --all cap
- 1797156763235 — internal/tui/comment_persist.go:417 — synthetic-blank match masks a valid legacy anchor
- 1797156763582 — internal/tui/comment_persist.go:355 — TUI-saved comment can reappear as a text-only copy on another revision
- 1797156763939 — internal/tui/model.go:187 — conversion to standalone issue leaves stale inline thread after TUI write
- 1797156764390 — internal/tui/model.go:202 — move across a displayed rename leaves comment on old line
- coverage — checked: s/S build ordering, R across branches, cursor restore, status visibility, cap selection, comment placement/conflict checks · not checked: live terminal, new git fixtures, no tests run

## Review rvw-20261213-1018 — branch matt/leftovers-1213/review-leftovers, 602ffd1..02c2806

tdb 4640 (1797158404640), branch `matt/leftovers-1213/review-leftovers`, 2026-12-13

Reviewers: correctness codex-astra (gpt-6.3-astra/high). 30 findings recorded, unvalidated.

correctness
- 1797157193126 — pkg/forge/resolve.go:224 — concurrent refreshes can cache a mismatched PR head and base
- 1797157193493 — pkg/forge/cache.go:181 — a second rename can leave an alias serving stale PR data
- 1797157254921 — pkg/git/git.go:1113 — GIT_LITERAL_PATHSPECS=1 breaks untracked listing
- 1797157255291 — cmd/dfd/main.go:1311 — diff.relative=true hides merge resolutions outside the cwd
- 1797157255616 — internal/tui/model.go:3317 — R loses expanded files with spaces in their names
- 1797157255940 — pkg/git/git.go:1148 — untracked files can displace tracked edits at the --all file cap
- 1797157293448 — cmd/rpt/main.go:227 — newline filenames break rpt check --oneline
- 1797157293843 — pkg/scanner/scanner_test.go:429 — FIFO regression can pass with a blocking open
- 1797157428288 — internal/tui/model.go:148 — same-line rematch lets a stale draft overwrite a concurrent edit
- 1797157428700 — internal/tui/comment_persist.go:413 — gap placeholders can claim blank-line anchors
- 1797157429025 — internal/tui/snapshot_history.go:234 — untracked children of a file-turned-directory displace tracked edits
- 1797157467430 — internal/tui/update.go:372 — older build error replaces a deferred timeline
- 1797157467796 — internal/tui/model.go:3419 — R loses merge resolution files at file-header level
- 1797157468128 — internal/tui/model.go:3425 — loading a merge during R hides the next commit's expanded file
- 1797157514352 — internal/tui/snapshot_race_test.go:351 — truncation notice renders blank
- 1797157514903 — internal/tui/update.go:367 — comment during first timeline build leaves an invisible editor
- 1797157515234 — internal/tui/search.go:126 — overlapping matches still quadratic
- 1797157636041 — internal/tui/update.go:266 — two S presses can drop the newer snapshot from the ref
- 1797157636428 — internal/tui/update.go:186 — binary commit totals depend on load order
- 1797157636757 — internal/tui/update.go:1098 — R restores a hunk separator in the wrong commit
- 1797157680326 — pkg/git/git.go:443 — NUL-containing patch can panic dfd show
- 1797157680655 — internal/tui/view_stats.go:39 — overlapping header match leaves no current highlight
- 1797157680987 — pkg/git/diffnewfile_unix_test.go:67 — symlink test fails under core.quotePath=false
- 1797157742180 — internal/tui/model.go:3525 — R loses expanded hunks in the inactive split
- 1797157742504 — cmd/rpt/main.go:1671 — checkout symlink drops a historical path under a config alias
- 1797157742831 — internal/tui/search_test.go:1682 — comment search test lands on a blank spacer
- 1797157743154 — internal/tui/model.go:1264 — added "++ " line parsed as a filename
- 1797157821997 — internal/tui/model.go:229 — same-file comment move stays on the old line
- 1797157822384 — internal/tui/comment_persist.go:327 — provisional rematch promotes a moved comment in its former file
- 1797157822710 — cmd/dfd/complete.go:387 — bash completion overwrites REPLY
- coverage — checked: all 60 changed files read in full, plus callers in PR resolution, git env/paths, snapshots, comment anchoring, search · not checked: nothing run (static review), no live terminal, git or forge reproductions

## Review rvw-20261223-0544 — range cfacbc0..987de73 on matt/large-diff-1223/performance

tdb 0490 (1798005040490), branch `matt/large-diff-1223/performance`, 2026-12-23

Reviewers: correctness codex-sol (gpt-6.2-sol/high). 8 findings recorded, unvalidated.

correctness
- 1798004866136 — internal/tui/update.go:1251 — Enter on a visible comment can start a new comment on its former line after an async rematch
- 1798004992736 — internal/tui/model.go:2087 — opening a vertical split cuts off wrapped comment text in the new pane
- 1798004866527 — internal/tui/commands.go:75 — a full-file load that matches a saved comment can move the other pane's cursor
- 1798004866861 — internal/tui/update.go:1584 — toggling full-file view on a loaded file leaves stale hunks in the other pane
- 1798004867191 — internal/tui/view.go:1103 — narrowing to one commit allocates rows for other expanded commits
- 1798004867524 — internal/tui/view.go:2252 — redrawing during a load can colour unrelated lines as moved code
- 1798004867860 — internal/tui/rows_flush_test.go:129 — the stalled-load test passes if no flush timer is scheduled
- 1798004868239 — internal/tui/rows_flush_test.go:231 — the dirty-row search test passes if Enter searches the stale cache
- coverage — checked: cache state after loads, folds, splits and reloads; cursor, selection and comment identity; allocations; test strength · not checked: runtime tests, benchmarks, race detection, live terminal (static review)

## Review rvw-20261223-0611 — 6214b1c..8d85038 (Shift-Tab loads in the background)

tdb 5825 (1798006665825), branch `matt/large-diff-1223/performance`, 2026-12-23

Reviewers: correctness codex-sol (gpt-6.2-sol/high). 4 findings recorded, unvalidated.

correctness
- 1798006386115 — internal/tui/background_loading.go:204 — Tab on a waiting log file leaves its unfolded siblings unloaded
- 1798006386469 — internal/tui/background_loading.go:426 — a background commit diff turns off full-file view
- 1798006458767 — internal/tui/background_loading.go:127 — load order uses the full terminal height in a horizontal split
- 1798006550089 — internal/tui/highlight.go:202 — context expanded before highlighting finishes joins the reset baseline
- coverage — checked: all 16 changed files, Shift-Tab/Tab interleavings, retries, stale results, index changes, split load order, the marker · not checked: nothing was run (tests, race detector, terminal)

## Review rvw-20261223-0641 — 859ca5a..f6bee0f (batched git reads and the parser pool)

tdb 628 (1798008392628), branch `matt/large-diff-1223/performance`, 2026-12-23

Reviewers: correctness codex-sol (gpt-6.2-sol/high). 9 findings recorded, unvalidated.

correctness
- 1798008281041 — pkg/git/blobs.go:64 — a stalled background read blocks Tab, F and quitting
- 1798008311181 — pkg/git/blobs.go:57 — stale content after a git replacement changes
- 1798008313090 — pkg/git/blobs.go:57 — changing RealGit.Dir reads from the previous repo
- 1798008311536 — pkg/highlight/highlighter.go:167 — a queued highlight can start after Close
- 1798008311849 — pkg/highlight/pool_test.go:218 — the capture-order test accepts duplicate spans
- 1798008312159 — internal/tui/fold_loading_test.go:277 — the Tab test passes if Tab queues behind background work
- 1798008312472 — pkg/git/blobs_test.go:189 — the idle test races the real timer
- 1798008313398 — pkg/git/blobs_test.go:86 — the parity test passes if the reader stops using the batch process
- 1798008312785 — pkg/git/content_bench_test.go:29 — the benchmark leaves git processes running
- coverage — checked: all 19 changed files in full; batch framing, index invalidation, process lifetime, slot admission, capture order, test paths · not checked: nothing was run; partial clones

## Review rvw-20261223-0710 — 847d7a9..a65ac41 (large diff performance, round 4)

tdb 626 (1798010089626), branch `matt/large-diff-1223/performance`, 2026-12-23

Reviewers: correctness codex-sol (gpt-6.2-sol/high). 2 findings recorded, unvalidated.

correctness
- 1798010036302 — pkg/highlight/spans.go:23 — SpansForLine can drop a covering span when caller-supplied spans overlap
- 1798010042287 — internal/tui/line_spans_test.go:50 — the leading-blank-lines case passes if the new side loses all highlighting
- coverage — checked: all 11 changed files in full; capture precedence, clipping, byte offsets, index remapping and stale loads, Python definitions under compound statements, decorators and errors · not checked: running tests, benchmarks, race detector, live terminal

## Review rvw-20261223-0731 — df7eea05562ef2b03a6e926f9b1ae4de49fec5fe..e4e3e5b2deb4bfb571f66a37cd5e2d0020752e62

tdb 274 (1798011898274), branch `matt/large-diff-1223/performance`, 2026-12-23

Reviewers: correctness codex-sol (gpt-6.2-sol/high). 13 findings recorded, unvalidated.

correctness
- 1798011247487 — cmd/dfd/main.go:1996 — with diff.relative, tracked edits can be dropped at the file cap
- 1798011247901 — pkg/git/git.go:919 — with diff.relative, notices name directories outside the subtree
- 1798011248443 — pkg/untracked/untracked.go:143 — a kept submodule under a skipped name reads as deleted
- 1798011249604 — cmd/dfd/main.go:1594 — status holds every untracked patch in memory
- 1798011507085 — pkg/git/git.go:987 — status says No changes for a nested repository
- 1798011248921 — cmd/dfd/main.go:959 — a bad skip pattern blocks dfd config
- 1798011341856 — cmd/dfd/main.go:1125 — a skip-only diff drops the snapshot warning
- 1798011342234 — internal/tui/update.go:1434 — reload moves the cursor when a count changes
- 1798011406292 — internal/tui/model.go:1606 — status bar shows line 0 on a notice-only view
- 1798011506727 — internal/tui/view.go:1471 — comment navigation from a notice starts at the first file
- 1798011249268 — pkg/git/untracked_test.go:213 — same-second test passes without the protection
- 1798011342568 — pkg/git/untracked_test.go:66 — split-index case has no split index
- 1798011406604 — pkg/git/review_r8_test.go:41 — sparse test filters out the path it covers
- coverage — checked: all 34 changed files in full, policy, pathspecs, temp index, cap, notices, reload · not checked: test execution, interactive terminal behaviour, peak memory

## Review rvw-20261223-0748 — b8770f7..17af14a (large diff performance branch)

tdb 5124 (1798012725124), branch `matt/large-diff-1223/performance`, 2026-12-23

Reviewers: correctness codex-sol (gpt-6.2-sol/high). 7 findings recorded, unvalidated.

correctness
- 1798012338687 — cmd/dfd/main.go:2024 — diff --all parses every file's hunks before the file cap
- 1798012483725 — cmd/dfd/main.go:2027 — mnemonic prefixes defeat the tracked-first cap
- 1798012443981 — cmd/dfd/main.go:1128 — skip-only diff exits before an explicit first snapshot
- 1798012338202 — internal/tui/background_loading.go:329 — Tab overtaking a merge load moves the other pane's cursor
- 1798012338430 — internal/tui/background_loading.go:359 — equal-count reorder moves the cursor to another file
- 1798012337936 — internal/tui/update.go:1178 — reload moves the cursor when a comment wraps in a split
- 1798012411777 — internal/tui/fold_loading_test.go:307 — Tab/F bypass test can fail with correct code
- coverage — checked: untracked policy, split-pane state through loads and reloads, blob reader and parser pool · not checked: the prototype patch; nothing was run
