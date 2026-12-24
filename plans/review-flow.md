# Plan: automated rule-violation review flow (rpt + tdb + Claude)

Goal: an agent-driven loop that catches and fixes code-quality issues in a repo
(starting with `~/f/atlas/atlas.workbench`, studio app) against rules declared in
`revparrot.toml`.

Three conceptual stages:

1. **Scope** — given the rules, work out which files each rule needs checking against.
2. **Find** — fan out agents to inspect those files and record violations (as `RPT
   type(scope):` code annotations, decided; not tdb tickets, for now).
3. **Fix** — an agent reads the recorded violation state, makes the changes, and
   updates the state. No fan-out to start.

---

## Current tool surface (what exists today)

| Command | Purpose | Scope |
|---|---|---|
| `rpt rules` | list rules + their glob patterns | globs only — **not** matched files |
| `rpt diff [ref...]` | per rule, list in-scope files + description | files touched by a **diff** |
| `rpt show [ref]` | per rule, list in-scope files + description | files in **one commit** |
| `rpt check [path...]` | list outstanding violations | scans code `RPT` annotations **and** reads tdb rule-tagged tickets |
| `tdb list` | merged view of git-state tickets + in-code markers (incl. RPT) | filters: `--source`, `--marker`, `--rule`, `--type`, `--status`, `--file`, `--grep`, `-n`, `-b` |

---

## Investigation findings

### 1. No whole-repo "files + rules" listing — CONFIRMED (this is step 1)

There is **no** command that enumerates, per rule, every file currently in scope across
the whole repo. `diff` is diff-scoped, `show` is commit-scoped, `rules` only prints globs.
So a **new-work** flow can use `rpt diff`/`rpt show`, but a **whole-repo baseline sweep**
(what we want first) has no native command.

- **Underlying logic already exists.** `cmdDiff` just loops `fileInScopeForRule(rule, file,
  matcher)` over a file list. Feeding it *all* files is all that's missing.
- **Proof / stopgap:** `rpt diff $(git hash-object -t tree /dev/null)` diffs against the
  git empty tree, so every tracked file appears as "added" → prints every in-scope file
  per rule for the whole repo. Verified working against studio. Usable immediately, but a
  hack (relies on git internals, tracked-files-only, confusing intent).
- **Recommended fix:** add a first-class subcommand — e.g. `rpt ls` (or `rpt files`, or
  `rpt diff --all`) that walks the working tree (honouring `.gitignore` + config
  include/exclude) and reuses the exact `cmdDiff` rendering. Small, self-contained.

### 2. tdb can already *list* rpt-violation state — mostly done

`tdb list` merges state tickets and in-code markers and supports `--rule CODE`,
`--source {all,state,code}`, `--marker RPT`, `--status`. So:
- code-annotation violations → `tdb list --source code --marker RPT`
- rule-tagged tickets → `tdb list --rule CODE`
This already covers the "state-listing goes through tdb" goal for the code-annotation
approach we chose.

### 3. Gap: tdb cannot *create* a tagged ticket — RESOLVED (generalised to scope/type/marker)

Originally: `--rule` was list-only and `tdb comment add` rejected it, so violations could
only be recorded as code annotations, not tickets. Rather than add an rpt-specific `--rule`
(which would deepen rpt vocabulary leaking into the generic ticket tool), we **generalised
the ticket model to the scanner's own vocabulary**:
- `Comment.Rule` → `Comment.Scope` (`# RULE:` → `# SCOPE:`), matching `scanner.Match.Scope`.
- Added `Comment.Type` (`# TYPE:`) and `Comment.Marker` (`# MARKER:`) so a ticket carries the
  **same three fields a code marker does** (keyword/type/scope) — enabling a clean
  code-annotation → ticket migration path.
- `tdb comment add` / `note add` now accept `--marker`/`--type`/`--scope` (write the tags);
  `tdb list` and `comment list` filter by all three, now **cross-source** (tickets + markers).
- `tdb list --rule` → `--scope`; **clean break, no alias** (agents/skills updated instead).
  Serialization writes the three tags only when set (dropped the old always-on `# RULE:`).

Naming rationale (confirmed from source): the generic scanner already uses **scope**; "rule"
was rpt-specific and, post-Phase-2, had **no rpt consumer** — `cmd/rpt` doesn't import
`ticketdb`. "marker" is tdb's own generic word (`--marker`, "in-code markers"), not rpt's.
So rpt keeps "rule"/`Code` as *its* interpretation of the generic `scope`; tdb carries zero
rpt vocabulary. This unblocks recording violations as tickets **or** annotations (the
rpt-find comments-vs-tickets choice).

### 4. rpt/tdb responsibility overlap — the redundancy you spotted

`rpt check` currently does **both**: scans code annotations **and** reads tdb tickets
(`gatherStateViolations`). Proposed clean division:
- **rpt = rule side:** `rules`, `diff`, `show`, new `ls`, and annotation-quality checks
  (`rpt-syntax`/`rpt-unknown-scope`/`rpt-type-mismatch`). "What should be reviewed, and are
  the annotations well-formed."
- **tdb = state side:** the single inventory/listing of recorded violations (annotations +
  tickets).
- **Decision needed:** demote `rpt check`'s violation-listing role (keep only
  annotation-quality), OR keep `check` as a convenience and just standardise the flow on
  `tdb list`. Leaning: keep `check` for annotation-quality + CI exit codes, route the
  agent flow's "what's outstanding" through `tdb list`.

---

## Fan-out / orchestration (find stage)

Requirement: fan out the find work across agents, with **per-rule control of model and
thinking level** (cheap/fast models for simple rules, stronger models + higher effort for
subtle ones).

Options:
- **A. Skill instructs Claude to spawn subagents.** A skill (markdown) tells the
  orchestrating model to launch `Agent`s, one per (rule × file-batch), passing a `model`
  override. Simple, no new infra. Limitation: the `Agent` tool exposes `model` but
  reasoning-effort/thinking is coarse (it comes from the agent *definition*, not per call);
  fan-out shape is left to the model's judgement (less deterministic).
- **B. Workflow script (recommended for real control).** The `Workflow` tool's `agent()`
  accepts **both** `model` and `effort` per call, plus deterministic `pipeline()`/
  `parallel()` fan-out and schema-validated findings. A script reads the rule→model/effort
  mapping and dispatches a batch per rule. This is the "launch programmatically with
  specific parameters" path, and it already exists (GA, needs Claude Code v2.1.154+). Needs
  explicit opt-in (user asks for a workflow / "ultracode").
  - **Packaging constraint (confirmed):** workflows are **not** a plugin component type.
    A workflow script lives in `.claude/workflows/` (project) or `~/.claude/workflows/`
    (user), or is run by scriptPath. So the flow is: commit the workflow script in the repo
    and have a plugin **skill** launch it. The `dfd` plugin remains skills-only.

Per-rule model/effort mapping lives in `revparrot.toml` (decision #4): optional `model` /
`effort` fields on `[[rules]]`, with matching struct fields so BurntSushi doesn't drop them,
surfaced by `rpt rules`. The orchestrator (skill or workflow) reads them to tier the fan-out.

**Suggested approach:** prototype A (skill) on the two live rules to validate the
find→annotate loop, then graduate to B (workflow) once we want reliable per-rule cost/effort
tiering.

---

## Work plan

### Phase 0 — config (done)
- [x] `revparrot.toml` at repo root, studio-scoped, 2 active rules + 1 disabled a11y template.

### Phase 1 — whole-repo scope listing (`rpt ls`) ✓ done
- [x] `rpt ls [flags] [path...]`: walks the working tree from the revparrot.toml dir
      (config include/exclude; VCS dirs pruned), or the given paths (dirs walked, files
      taken directly). Shares `ruleFileGroups`/`printRuleFileGroups` with `diff`/`show`.
- [x] Flags: `--json` (rule-centric), `--type`, `-select`/`-extend-select`, `-config`,
      colour flags. Exit 0/2 (surface, not violations).
- [x] `model`/`effort` fields added to `[[rules]]` (rpconfig.Rule), surfaced in `rpt rules`
      and `rpt ls --json` (decision #4).
- [x] Completions wired (`ls` subcommand + flags); tests in `cmd/rpt/ls_test.go` and
      `pkg/rpconfig/config_test.go`; README + CLAUDE.md updated. `make check` green.
- Note: whole-tree walk over atlas.workbench ~3.6s (traverses then excludes node_modules);
  path-scoped calls are instant. Dir-level prune of excluded trees is a possible later
  optimisation, not done (would touch the shared `walkOptions` used by `check`).
- Note: Go `flag` stops at the first positional, so flags must precede paths
  (`rpt ls --json src/pages`), same as `rpt check`.

### Phase 2 — settle rpt/tdb division ✓ done
- [x] Removed `rpt check`'s tdb-state reading (`gatherStateViolations`/`stateMessage` gone,
      `ticketdb` import dropped from `cmd/rpt`). `check` is now code-annotation +
      annotation-quality only, keeps exit-1-on-violations. Usage text updated to point at
      `tdb list` for the ticket inventory.
- [x] `tdb list --rule <code>` now filters across sources: ticket rule tags **and** code-marker
      RPT scope (`m.Scope`). Dropped the validation that rejected `--rule` with `--source code`.
      So `tdb list --rule R` (all), `--source code --rule R`, `--source state --rule R` all work
      and `tdb list` is the single violation inventory.
- Tests: `list_test.go` (`--rule` valid for every source), removed the stale rejection case and
  `TestStateMessage`. E2E-verified `--source code --rule` filters RPT annotations by scope.
  README + CLAUDE.md updated. `make check` green.
- [x] Closed finding #3 by generalising the ticket model to `marker`/`type`/`scope` and
      adding `tdb comment add --marker/--type/--scope`. See finding #3 (RESOLVED) above.

### Phase 2.1 — rpt check = validator, tdb = inventory + gate ✓ done
Final split of the two remaining overlapping roles. (Folded into the Phase 2 branch.)
- [x] **rpt check → pure validator.** Runs the annotation-quality checks (`rpt-syntax`,
  `rpt-unknown-scope`, `rpt-type-mismatch`) by default; `-select`/`-extend-select` pick a
  subset (only built-in check codes are valid). Reports only broken annotations — no longer
  lists valid violations. Validates across global include scope; honours `[ignore]` and
  `NORPT`. Still exits 1 on problems. Dropped the `-type` flag and the active-rules filter.
  Output totals now say "problem" not "violation".
- [x] **tdb = sole inventory of work items** (RPT annotations + tickets), unscoped. Accepted
  tradeoff: tdb does not read `revparrot.toml`, so it lists annotations regardless of a rule's
  include/exclude — they are tasks either way.
- [x] **tdb CI gate: `--exit-code`** (git precedent) — prints the list and exits 1 if any rows
  match, 0 if none. Real errors now exit 2 (grep/git convention), via an `ErrExitCode` sentinel
  that `cmd/tdb` maps to a silent exit 1.
- Tests: `list_test.go` (`--exit-code` parse + `exitCodeResult`), `main_test.go`
  (`check -select` rejects non-builtin codes; summary wording). E2E-verified validator output
  and all three gate exit codes (1 match / 0 none / 2 error). README + CLAUDE.md updated.
- Later (nice-to-have): tdb `--statistics` (per-rule/marker counts) and more display modes.

### Phase 3 — find stage (orchestration)
Decision #3 resolved: **prototype A (skill) first**, graduate to B (workflow) once the
find→annotate loop is validated. Packaging confirmed against the docs: plugins cannot
bundle workflows (no `workflows/` component type); a plugin ships the *skill*, the repo
commits the *workflow*. So the end state is skill-launches-workflow either way.
- [x] Prototype skill `skills/rpt-find/SKILL.md` (`/dfd:rpt-find`): reads `rpt ls --json`
      → batches each rule's in-scope files (~10/agent) → fans out `general-purpose` Agents
      that insert `RPT type(scope): msg` annotations on offending lines. Passes the rule's
      `model` override per Agent; notes that per-call `effort` isn't Agent-controllable
      (that's the B graduation). Validates with `rpt check` + `tdb list`.
- [x] Test-drive (one rule, small path): `studio-tailwind-not-inline-styles` on
      `features/auth` (3 files), run inline. Agent added 22 annotations; counts reconciled
      across agent-report / git diff / `tdb list` (all 22); `rpt check` clean. Reverted after.
      Two skill fixes from the run: (a) **flag, don't fix** — the message must describe the
      violation only, not prescribe a solution (fix choice is a later stage's job); (b)
      **placement** — annotation on a single new line directly above the offending line,
      never inside a `style={{}}` object and no reformatting, to keep the diff minimal.
      (Also confirmed no false positives on a genuinely-clean dir, `agent-schedules`.)
- [x] **Scanner: block-comment support (JSX fix).** Test-drive surfaced a real bug: the
      scanner only recognised `//` line comments in `.tsx`, but a `//` between JSX tags
      renders as literal text — while the JSX-correct `{/* ... */}` form was invisible to
      the scanner. Added block-comment delimiters (`blockStart`/`blockEnd`) to the
      `language` model (C-family + SQL get `/* */`) and taught `commentSegments` to scan
      single-line block comments, preserving trailing-`// NORPT` suppression semantics.
      Now `{/* RPT type(scope): msg */}` is valid JSX, minimal-diff (one line above the
      offending element), and detected by `rpt check` + `tdb list`. Skill updated to use
      the JSX block form for `.tsx`/`.jsx`; README notes the comment-syntax rule. New
      scanner tests (JSX block, trailing block, hash-lang has no block, regressions);
      `make check` green. Note: `rpt check` is line-based, so it still cannot catch a
      `//`-renders-as-text mistake — the skill prompt is the guard.
- [x] **Skill records annotations *or* tickets (user's choice).** Now that tdb tickets carry
      `marker`/`type`/`scope` (see finding #3 RESOLVED), `rpt-find` has a Phase 0 that picks the
      recording mode — honours the user's instruction ("as tickets"/"annotate the code") or asks.
      **annotations** mode = the original in-code path (validated by `rpt check`); **tickets**
      mode = one `tdb comment add <file>:<line> --marker RPT --type <type> --scope <code>` per
      violation (no code edits; confirmed via `tdb list --source state --marker RPT`). Agent
      dedup differs per mode (existing RPT/NORPT on the line vs existing ticket for the scope).
      Fan-out shape, model override, and flag-don't-fix rule are shared.
- [ ] After validating loop: graduate to Option B workflow for per-rule model **and**
      effort tiering (read from the `model`/`effort` `revparrot.toml` fields).
- [ ] Confirm: `rpt check` clean; `tdb list --marker RPT` surfaces the inserted
      annotations; `rpt-syntax`/`rpt-unknown-scope`/`rpt-type-mismatch` stay clean.

### Phase 3.5 — align comment skills with tdb ✓ done
The five pre-existing comment skills (`note`, `review`, `review-fix`, `feedback`,
`sweep`) all speak `dfd comment …`; only `rpt-find` speaks the new `tdb`/`rpt` surface.
`dfd comment X` and `tdb comment X` are the **same** ticketcli code path — the only real
divergence is the *listing* surfaces: `tdb list` is the merged tickets+markers inventory
(tdb-only; `dfd` has no equivalent), while `dfd/tdb comment list` is ticket-only.
Decisions (locked): **fix the tool output format first, then standardise the skills on
`tdb`.**

- [x] **Tool format: `tdb list --json`** (the gap that blocked alignment). The merged view
      had no machine-readable/actionable output — `--raw`/`-v` are ticket-only and carry no
      merged schema. Added `--json` (valid for any `--source`), a stable JSON array: tickets
      carry `id`/`short_id`/`kind`/`author`/`status`/`resolved`/`rule`/`branch`/`commit`/
      `created`; markers carry `marker`/`type`/`scope`; both carry `source`/`file`/`line`/
      `text` (one-line summary). Tickets also carry `body` (the full multi-line comment
      text) so JSON is a complete substitute for `--raw` — `text` alone truncated at the
      first paragraph. `source` is `"ticket"|"marker"`. Empty → `[]`. Mutually exclusive with
      `-v`/`--raw` and ID lookup. Routes `--source state --json` through the merged path for
      one uniform schema. `list.go` (`rowsToJSON`/`renderRowsJSON`, enriched `listRow`);
      usage in `parse.go`; completion in `cmd/tdb/complete.go`; tests
      (`TestParseListArgs_JSON`, `TestRowsToJSON`); README updated. `make check` green.
      - So the single JSON inventory surface is `tdb list --json`, parameterised by
        `--source`: `--source state` (tickets, for the comment skills), `--source code
        --marker RPT` (RPT work items, for the fix stage). No separate `comment list --json`
        needed.
- [x] **Rewrote the five comment skills to use `tdb`.** Re-pointed `dfd comment …` →
      `tdb comment …` (identical ticketcli code path) for add/edit/resolve. Switched the
      reads (`review` follow-up, `feedback`, `sweep`) from `dfd comment list --raw` to
      `tdb list --json --source state --kind comment` (+ `-n`/`--status`/`--since` as each
      skill needs). **`--kind comment` is required** — the merged `list` path defaults to
      `--kind all` (includes standalone notes), whereas the old `comment list` defaulted to
      comments only; without it the review skills would pull in notes. Branch scoping
      (current branch by default), `--status` default (`unresolved`), and `--since` all carry
      over unchanged. `note`/`review`/`review-fix` only create/act by id, so they were pure
      renames.
      - **Scope stays git-state tickets** (decision): the five skills are the review-comment
        workflow. Code markers (RPT/TODO) are a separate flow with a different action model
        (edit the line, no id) — rpt-find creates them, the Phase 4 fix skill consumes them.
        The earlier "feedback/sweep could widen to RPT" hedge is dropped.
      - Differences that don't matter to the rewrite (verified): `dfd`-vs-`tdb` rendering
        diverges only in tree-sitter highlighting of `-v`/block **context lines** (ANSI,
        human-only, and moot under `--json`); `--raw` is byte-identical across binaries.
- [ ] **Idea (open): drop the `list` sub-subcommand from the `comment`/`note` trees.**
      Now that `tdb list` is the single inventory and the skills read through it,
      `tdb comment list` / `tdb note list` are redundant listing surfaces — everything they
      show is reachable via `tdb list --source state` (which already routes `-v`/`--raw`/ID
      lookup to the same rich ticket renderer, `runStateList`). Consolidating would leave
      `comment`/`note` as pure write/act verbs (`add`/`edit`/`resolve`/`unresolve`) and make
      `tdb list` the one place to read. Tradeoffs to weigh before doing it:
      - *Ergonomics / breaking change:* `tdb comment list` is a short, obvious human command;
        `tdb list --source state --kind comment` is more to type. Removing it breaks muscle
        memory (and the same for `dfd comment list`, still used by humans even though the
        skills no longer do).
      - *Default `--kind`:* `comment list` defaults to comments-only and `note list` to
        notes-only; the merged `list` defaults to `--kind all`. Dropping the aliases means
        remembering `--kind comment`/`--kind note`. Possibly revisit whether `tdb list`'s
        default kind should change once the aliases are gone.
      - Alternative: keep them but document them as thin aliases for
        `tdb list --source state --kind {comment,note}` so there's one conceptual surface.
      - Surfaces if we proceed: dispatch in `pkg/ticketcli/parse.go`, usage text, and
        `cmd/{tdb,dfd}/complete.go` (`commentSubcmds`/`noteSubcmds`, `flagsForCmd`).

### Phase 4 — fix stage (`work` skill, no fan-out) ✓ done (design + build)
Built as a **generic consume-state engine**, not an rpt-specific fixer (finding: a
find-tasks-and-fix-them loop is useful well beyond RPT). One base skill,
filter-driven over the whole `tdb list` inventory; RPT is just the default filter.
- [x] `skills/work/SKILL.md` (`/dfd:work`): reads `tdb list --json`, surveys what's
      available (by source/marker/scope/kind) when given no target, then works **one
      item at a time**. Two sources, two resolutions:
      - **ticket** (has id) → fix, then `tdb comment resolve <id>` (author-aware:
        Claude+clear-cut auto-resolves; suggestive/human → ask).
      - **marker** (no id) → fix, then delete the annotation line; `rpt check` stays clean.
- [x] **Branch rule:** tickets scoped to the **current branch** (main or feature —
      whatever's checked out); if the survey finds nothing on the current branch, **ask**
      before widening (`--all-branches`/`--branch`). Markers always follow the working tree.
      Note: annotations are inherently branch-aligned (state rides with the code), tickets
      are a global ref decoupled from the merge — so a branch→PR flow should prefer
      annotations until the merge-aware ticket lifecycle exists (see `tdb-feature-ideas.md`).
- [x] **Obvious → do it; non-obvious → normal dev flow** (ask the user to confirm
      requirements before editing). Commits are **not** baked in; if a commit is made and
      the item was a ticket, the message references the ticket id (one item → one commit).
- [x] `--batch` mode (non-interactive) for fork callers.
- [x] **Refactored `feedback` and `review-fix` to delegate to `work`** (skills build on
      each other): `feedback` = `work` preset to `--source state --kind comment`, current
      branch, interactive; `review-fix` keeps its Phase-1 review, then Phase 2 hands the
      created ids to `work --batch`. Author-aware resolve logic centralised in `work`.
- Pure skill markdown — no Go changes. Parked for later (in `tdb-feature-ideas.md`):
  `--random` selection, native `tdb --statistics` for the survey, merge-aware ticket
  lifecycle, comments/log against a ticket.
- [ ] Fan-out graduation: workflow with `isolation: worktree` per agent (fixes mutate
      code and would conflict); reads per-rule `model`/`effort` from `revparrot.toml`.

### Phase 5 — expand
- [ ] Enable `studio-a11y`; broaden globs beyond studio; add more rules.

---

## Locked decisions
1. **Phase 1 command:** `rpt ls`, with a `--json` machine-readable mode for agents (add if not
   already present).
2. **Phase 2:** remove `rpt check`'s tdb-state reading. `tdb list` becomes the single
   violation inventory; adjust tdb filtering as needed to make it the clean interface.
4. **Model/effort mapping:** optional `model` / `effort` fields on `[[rules]]` in
   `revparrot.toml` (add matching struct fields so they aren't silently dropped; surface in
   `rpt rules`).

## Resolved decisions (were open)
3. **Find-stage orchestration: skill (A) vs workflow (B).** RESOLVED — prototype A (skill)
   first, graduate to B (workflow) for real per-rule model+effort tiering. Workflow (B) is
   the only path that gives per-call `model` **and** `effort`/thinking control (decision
   #4's whole point), deterministic fan-out, and schema-validated findings. Packaging
   confirmed against the official docs (plugins-reference.md / workflows.md): **plugins
   cannot bundle workflows** — no `workflows/` component type. A workflow must live in
   `.claude/workflows/` (project) or `~/.claude/workflows/` (user), or be run by scriptPath.
   So B's packaging is: workflow script committed in the repo, launched by a plugin
   **skill**. The `dfd` plugin stays skills-only either way.
