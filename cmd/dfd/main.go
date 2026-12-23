package main

import (
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"runtime/pprof"
	"strconv"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/mattduck/diffyduck/internal/tui"
	"github.com/mattduck/diffyduck/pkg/branches"
	"github.com/mattduck/diffyduck/pkg/config"
	"github.com/mattduck/diffyduck/pkg/content"
	"github.com/mattduck/diffyduck/pkg/diff"
	"github.com/mattduck/diffyduck/pkg/forge"
	"github.com/mattduck/diffyduck/pkg/git"
	"github.com/mattduck/diffyduck/pkg/highlight"
	"github.com/mattduck/diffyduck/pkg/sidebyside"
	"github.com/mattduck/diffyduck/pkg/status"
	"github.com/mattduck/diffyduck/pkg/ticketcli"
	"github.com/mattduck/diffyduck/pkg/ticketdb"
	"github.com/mattduck/diffyduck/pkg/untracked"
)

// version is set at build time via -ldflags "-X main.version=...".
// When not set, versionString() enriches it with VCS info from debug.BuildInfo.
var version = "dev"

// versionString returns the version string for display.
// If version was set via ldflags, returns it as-is.
// Otherwise, appends VCS revision and date from Go's embedded build info.
func versionString() string {
	if version != "dev" {
		return version
	}
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return version
	}

	// If installed via "go install module@version", use the module version.
	// Skip pseudo-versions (v0.0.0-...) and (devel).
	if v := info.Main.Version; v != "" && v != "(devel)" && !strings.HasPrefix(v, "v0.0.0-") {
		return v
	}

	// Fall back to VCS info embedded by go build
	var rev, date string
	var dirty bool
	for _, s := range info.Settings {
		switch s.Key {
		case "vcs.revision":
			rev = s.Value
		case "vcs.time":
			date = s.Value
		case "vcs.modified":
			dirty = s.Value == "true"
		}
	}
	if rev == "" {
		return version
	}
	if len(rev) > 7 {
		rev = rev[:7]
	}
	// Trim time to just the date
	if i := strings.Index(date, "T"); i > 0 {
		date = date[:i]
	}
	if dirty {
		return fmt.Sprintf("dev (%s, %s, dirty)", rev, date)
	}
	return fmt.Sprintf("dev (%s, %s)", rev, date)
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
}

// parsedArgs contains parsed command line arguments.
type parsedArgs struct {
	cmd      string   // "diff", "show", "log", "clean", "branch", "config", "comment"
	cmdAlias string   // original command name before normalization (e.g. "note" → "comment")
	refs     []string // 0-2 refs for diff, 0-1 for show/log (before --)
	paths    []string // file paths (after --)
	excludes []string // --exclude/-e glob patterns

	// diff-specific
	cached    bool  // --cached/--staged
	allMode   bool  // --all/-a
	unstaged  bool  // --unstaged
	snapshots *bool // nil=default, true=--snapshots, false=--no-snapshots

	// diff --all and status
	includeSkipped bool             // --include-skipped: show untracked files the policy skips
	untracked      untracked.Policy // from the config and includeSkipped, set in run

	// log-specific
	count int // -n <count>, 0 = unlimited

	// status-specific
	symbols        int    // -S/--symbols [N], -1 = not set, 0 = unlimited, >0 = max per file
	untrackedFiles string // --untracked-files/-u: "all" (default), "normal", "no"
	showBranches   bool   // --branches/-b: show branch tree

	// comment filter branch for TUI (diff/show/log)
	filterBranch string // -b/--branch: override comment branch filter

	// branch-specific
	verbose bool   // -v/--verbose
	since   string // --since duration (e.g. "30d", "2w", "3M", "all")

	// config-specific
	configInit  bool // --init
	configForce bool // --force
	configPrint bool // --print
	configPath  bool // --path
	configEdit  bool // --edit

	// global
	debug      bool
	cpuProfile string

	// help/version
	showHelp    bool
	showVersion bool
	helpCmd     string // subcommand for targeted help (e.g. "diff")

	// Derived (set by deriveMode after parsing)
	mode content.Mode
	ref1 string
	ref2 string
}

// expandAlias maps single-letter subcommand aliases to their canonical names.
func expandAlias(s string) string {
	switch s {
	case "d":
		return "diff"
	case "l":
		return "log"
	case "b":
		return "branch"
	case "s":
		return "status"
	default:
		return s
	}
}

// parseArgs parses command line arguments into structured fields.
// Unknown flags produce an error. No arguments are passed through to git verbatim.
func parseArgs(args []string) (parsedArgs, error) {
	result := parsedArgs{cmd: "status", symbols: -1, untrackedFiles: "all"}

	// Consume subcommand if present
	remaining := args
	if len(remaining) > 0 {
		switch remaining[0] {
		case "diff", "d", "show", "log", "l", "clean", "branch", "b", "config", "status", "s":
			result.cmd = expandAlias(remaining[0])
			result.cmdAlias = result.cmd
			result.helpCmd = result.cmdAlias // target for --help flag
			remaining = remaining[1:]
		case "help":
			result.showHelp = true
			remaining = remaining[1:]
			// Optional target command: "help diff", "help d", etc.
			if len(remaining) > 0 {
				result.helpCmd = expandAlias(remaining[0])
			}
			return result, nil
		}
	}

	// Single-pass parse of remaining args
	afterSeparator := false
	for i := 0; i < len(remaining); i++ {
		arg := remaining[i]

		// Everything after -- is a path
		if arg == "--" {
			afterSeparator = true
			continue
		}
		if afterSeparator {
			result.paths = append(result.paths, arg)
			continue
		}

		// Flags
		if len(arg) > 0 && arg[0] == '-' {
			consumed, err := result.parseFlag(arg, remaining, i)
			if err != nil {
				return parsedArgs{}, err
			}
			i += consumed // skip consumed value args
			continue
		}

		// Non-flag, non-path: it's a ref
		result.refs = append(result.refs, arg)
	}

	// Short-circuit: skip validation for help/version
	if result.showHelp || result.showVersion {
		return result, nil
	}

	// Validate and derive mode
	if err := result.validate(); err != nil {
		return parsedArgs{}, err
	}
	result.deriveMode()

	return result, nil
}

// parseFlag handles a single flag argument. Returns the number of extra args consumed
// (0 for standalone flags, 1 for flags that take a value).
func (p *parsedArgs) parseFlag(arg string, args []string, i int) (int, error) {
	switch {
	// Help and version
	case arg == "--help" || arg == "-h":
		p.showHelp = true
		return 0, nil
	case arg == "--version":
		p.showVersion = true
		return 0, nil

	// Global flags
	case arg == "--debug":
		p.debug = true
	case strings.HasPrefix(arg, "--cpuprofile="):
		p.cpuProfile = strings.TrimPrefix(arg, "--cpuprofile=")
	case arg == "--cpuprofile":
		if i+1 >= len(args) {
			return 0, fmt.Errorf("--cpuprofile requires a path argument")
		}
		p.cpuProfile = args[i+1]
		return 1, nil

	// branch flags
	case arg == "-v" || arg == "--verbose":
		p.verbose = true
	case strings.HasPrefix(arg, "--since="):
		p.since = strings.TrimPrefix(arg, "--since=")
	case arg == "--since":
		if i+1 >= len(args) {
			return 0, fmt.Errorf("--since requires a duration (e.g. 30m, 6h, 30d, 2w, 3M, 1y, all)")
		}
		p.since = args[i+1]
		return 1, nil

	// diff flags
	case arg == "--cached" || arg == "--staged":
		p.cached = true
	case arg == "--all" || arg == "-a":
		p.allMode = true
	case arg == "--include-skipped":
		p.includeSkipped = true
	case arg == "--unstaged":
		p.unstaged = true
	case arg == "--snapshots":
		t := true
		p.snapshots = &t
	case arg == "--no-snapshots":
		f := false
		p.snapshots = &f

	// Exclude: --exclude=<glob>, --exclude <glob>, -e<glob>, -e <glob>
	case strings.HasPrefix(arg, "--exclude="):
		p.excludes = append(p.excludes, strings.TrimPrefix(arg, "--exclude="))
	case arg == "--exclude":
		if i+1 >= len(args) {
			return 0, fmt.Errorf("--exclude requires a glob pattern argument")
		}
		p.excludes = append(p.excludes, args[i+1])
		return 1, nil
	case arg == "-e":
		if i+1 >= len(args) {
			return 0, fmt.Errorf("-e requires a glob pattern argument")
		}
		p.excludes = append(p.excludes, args[i+1])
		return 1, nil
	case strings.HasPrefix(arg, "-e"):
		p.excludes = append(p.excludes, strings.TrimPrefix(arg, "-e"))

	// Count: -n <count>, -n<count>
	case arg == "-n":
		if i+1 >= len(args) {
			return 0, fmt.Errorf("-n requires a count argument")
		}
		n, err := strconv.Atoi(args[i+1])
		if err != nil || n <= 0 {
			return 0, fmt.Errorf("-n requires a positive integer, got %q", args[i+1])
		}
		p.count = n
		return 1, nil
	case strings.HasPrefix(arg, "-n"):
		nStr := strings.TrimPrefix(arg, "-n")
		n, err := strconv.Atoi(nStr)
		if err != nil || n <= 0 {
			return 0, fmt.Errorf("-n requires a positive integer, got %q", nStr)
		}
		p.count = n

	// Symbols: -S [N], --symbols [N], --symbols=N
	case arg == "-S" || arg == "--symbols":
		// Default to 5 per file; consume optional integer argument
		p.symbols = 5
		if i+1 < len(args) {
			if n, err := strconv.Atoi(args[i+1]); err == nil {
				if n <= 0 {
					p.symbols = 2000
				} else if n > 2000 {
					p.symbols = 2000
				} else {
					p.symbols = n
				}
				return 1, nil
			}
		}
	case strings.HasPrefix(arg, "--symbols="):
		nStr := strings.TrimPrefix(arg, "--symbols=")
		n, err := strconv.Atoi(nStr)
		if err != nil {
			return 0, fmt.Errorf("--symbols requires an integer, got %q", nStr)
		}
		if n <= 0 {
			p.symbols = 2000
		} else if n > 2000 {
			p.symbols = 2000
		} else {
			p.symbols = n
		}

	// Untracked files: -u<mode>, --untracked-files=<mode>
	// Modes: no, normal, all (default: all)
	case arg == "--untracked-files":
		// Bare flag without value means "all".
		p.untrackedFiles = "all"
	case strings.HasPrefix(arg, "--untracked-files="):
		mode := strings.TrimPrefix(arg, "--untracked-files=")
		switch mode {
		case "no", "normal", "all":
			p.untrackedFiles = mode
		default:
			return 0, fmt.Errorf("--untracked-files must be no, normal, or all; got %q", mode)
		}
	case arg == "-u":
		p.untrackedFiles = "all"
	case strings.HasPrefix(arg, "-u"):
		mode := strings.TrimPrefix(arg, "-u")
		switch mode {
		case "no", "normal", "all":
			p.untrackedFiles = mode
		default:
			return 0, fmt.Errorf("-u mode must be no, normal, or all; got %q", mode)
		}

	// status: show branches / diff/show/log: filter TUI comment branch
	case arg == "--branches":
		p.showBranches = true
	case arg == "-b":
		if p.cmd == "diff" || p.cmd == "show" || p.cmd == "log" || p.cmd == "" {
			// -b <branch> sets comment branch filter for the TUI.
			if i+1 >= len(args) || strings.HasPrefix(args[i+1], "-") {
				return 0, fmt.Errorf("-b requires a branch name")
			}
			p.filterBranch = args[i+1]
			return 1, nil
		} else {
			p.showBranches = true
		}

	case arg == "--branch":
		if i+1 >= len(args) || strings.HasPrefix(args[i+1], "-") {
			return 0, fmt.Errorf("--branch requires a branch name")
		}
		p.filterBranch = args[i+1]
		return 1, nil
	case strings.HasPrefix(arg, "--branch="):
		val := strings.TrimPrefix(arg, "--branch=")
		if val == "" {
			return 0, fmt.Errorf("--branch requires a branch name")
		}
		p.filterBranch = val

	// config flags
	case arg == "--init":
		p.configInit = true
	case arg == "--force":
		p.configForce = true
	case arg == "--print":
		p.configPrint = true
	case arg == "--path":
		p.configPath = true
	case arg == "--edit":
		p.configEdit = true

	default:
		return 0, fmt.Errorf("unknown flag: %s", arg)
	}
	return 0, nil
}

// validate checks for invalid flag combinations and ref count limits.
func (p *parsedArgs) validate() error {
	if p.includeSkipped && p.cmd != "status" && !(p.cmd == "diff" && p.allMode) {
		return fmt.Errorf("--include-skipped is only valid for status and diff --all")
	}
	switch p.cmd {
	case "diff":
		if len(p.refs) > 2 {
			return fmt.Errorf("diff accepts at most 2 refs, got %d", len(p.refs))
		}
		if p.cached && p.unstaged {
			return fmt.Errorf("--cached and --unstaged cannot be used together")
		}
		if p.cached && len(p.refs) > 0 {
			return fmt.Errorf("--cached cannot be used with ref arguments")
		}
		if p.allMode && len(p.refs) > 1 {
			return fmt.Errorf("--all compares one ref with the working tree, got %d refs", len(p.refs))
		}
		// A ref name cannot contain "..", so one is a range, which --all
		// cannot compare with the working tree.
		if p.allMode && len(p.refs) == 1 && strings.Contains(p.refs[0], "..") {
			return fmt.Errorf("--all compares one ref with the working tree, not a range (%s)", p.refs[0])
		}
		if p.count > 0 {
			return fmt.Errorf("-n is only valid for log command")
		}
		if p.verbose {
			return fmt.Errorf("-v is only valid for branch command")
		}
		if p.symbols >= 0 || p.untrackedFiles != "all" {
			return fmt.Errorf("-S/--symbols and -u/--untracked-files are only valid for status command")
		}
		if p.showBranches {
			return fmt.Errorf("-b/--branches is only valid for status command")
		}
	case "show":
		if len(p.refs) > 1 {
			return fmt.Errorf("show accepts at most 1 ref, got %d", len(p.refs))
		}
		if p.cached || p.unstaged || p.allMode {
			return fmt.Errorf("--cached, --unstaged, and --all are only valid for diff command")
		}
		if p.snapshots != nil {
			return fmt.Errorf("--snapshots/--no-snapshots are only valid for diff command")
		}
		if p.count > 0 {
			return fmt.Errorf("-n is only valid for log command")
		}
		if p.verbose {
			return fmt.Errorf("-v is only valid for branch command")
		}
		if p.symbols >= 0 || p.untrackedFiles != "all" {
			return fmt.Errorf("-S/--symbols and -u/--untracked-files are only valid for status command")
		}
		if p.showBranches {
			return fmt.Errorf("-b/--branches is only valid for status command")
		}
	case "log":
		if len(p.refs) > 1 {
			return fmt.Errorf("log accepts at most 1 ref range, got %d", len(p.refs))
		}
		if p.cached || p.unstaged || p.allMode {
			return fmt.Errorf("--cached, --unstaged, and --all are only valid for diff command")
		}
		if p.snapshots != nil {
			return fmt.Errorf("--snapshots/--no-snapshots are only valid for diff command")
		}
		if p.verbose {
			return fmt.Errorf("-v is only valid for branch command")
		}
		if p.symbols >= 0 || p.untrackedFiles != "all" {
			return fmt.Errorf("-S/--symbols and -u/--untracked-files are only valid for status command")
		}
		if p.showBranches {
			return fmt.Errorf("-b/--branches is only valid for status command")
		}
	case "clean":
		if len(p.refs) > 0 || len(p.paths) > 0 || len(p.excludes) > 0 {
			return fmt.Errorf("%s does not accept arguments", p.cmd)
		}
		if p.cached || p.unstaged || p.allMode || p.count > 0 || p.verbose || p.symbols >= 0 || p.untrackedFiles != "all" || p.showBranches || p.filterBranch != "" {
			return fmt.Errorf("%s does not accept flags", p.cmd)
		}
	case "branch":
		if len(p.refs) > 0 || len(p.paths) > 0 || len(p.excludes) > 0 {
			return fmt.Errorf("branch does not accept arguments")
		}
		if p.cached || p.unstaged || p.allMode || p.count > 0 || p.symbols >= 0 || p.untrackedFiles != "all" || p.showBranches {
			return fmt.Errorf("branch only accepts -v/--verbose and --since")
		}
	case "status":
		if len(p.refs) > 0 || len(p.paths) > 0 || len(p.excludes) > 0 {
			return fmt.Errorf("status does not accept arguments")
		}
		if p.cached || p.unstaged || p.count > 0 || p.verbose || p.allMode {
			return fmt.Errorf("status only accepts -S/--symbols, -u/--untracked-files, --include-skipped, and -b/--branches")
		}
	case "config":
		if len(p.refs) > 0 || len(p.paths) > 0 || len(p.excludes) > 0 {
			return fmt.Errorf("config does not accept arguments")
		}
		if p.cached || p.unstaged || p.allMode || p.count > 0 || p.symbols >= 0 || p.untrackedFiles != "all" || p.showBranches {
			return fmt.Errorf("config does not accept diff/log flags")
		}
		if p.configForce && !p.configInit {
			return fmt.Errorf("--force can only be used with --init")
		}
		if p.configInit && p.configPath {
			return fmt.Errorf("--init and --path cannot be used together")
		}
		if p.configPrint && p.configPath {
			return fmt.Errorf("--print and --path cannot be used together")
		}
		if p.configEdit && (p.configInit || p.configPrint || p.configPath) {
			return fmt.Errorf("--edit cannot be combined with --init, --print, or --path")
		}
	}

	// Config-specific flags are only valid for the config command
	if p.cmd != "config" && (p.configInit || p.configForce || p.configPrint || p.configPath || p.configEdit) {
		return fmt.Errorf("--init, --force, --print, --path, --edit are only valid for config command")
	}

	// --since is only valid for branch and log
	if p.cmd != "branch" && p.cmd != "log" && p.since != "" {
		return fmt.Errorf("--since is only valid for branch and log commands")
	}

	// filterBranch is only valid for diff/show/log (TUI commands)
	if p.filterBranch != "" && p.cmd != "diff" && p.cmd != "show" && p.cmd != "log" {
		return fmt.Errorf("-b/--branch is only valid for diff, show, and log commands")
	}

	return nil
}

// deriveMode sets the mode, ref1, and ref2 fields based on parsed args.
func (p *parsedArgs) deriveMode() {
	switch p.cmd {
	case "show", "log":
		p.mode = content.ModeShow
		if len(p.refs) > 0 {
			p.ref1 = p.refs[0]
		} else {
			p.ref1 = "HEAD"
		}
	case "diff":
		if p.cached {
			p.mode = content.ModeDiffCached
		} else if len(p.refs) >= 2 {
			p.mode = content.ModeDiffRefs
			p.ref1 = p.refs[0]
			p.ref2 = p.refs[1]
		} else if len(p.refs) == 1 {
			p.mode = content.ModeDiffRefs
			p.ref1 = p.refs[0]
			p.ref2 = "" // compare to working tree
		} else {
			p.mode = content.ModeDiffUnstaged
		}
	}
}

// rangeGit is the git operations splitDiffRange needs.
type rangeGit interface {
	MergeBase(a, b string) (string, error)
	RevParse(ref string) (string, error)
}

// splitDiffRange turns a single range argument to diff into two refs, so the
// content fetcher reads both sides from git rather than reading the new side
// from the working tree: "A..B" becomes A and B, and "A...B" becomes
// merge-base(A, B) and B, which is what git diff means by it. An empty side
// is HEAD. It does nothing for other commands or argument shapes, or for a
// ref git resolves as a single revision (such as HEAD^{/fix..bug}), which git
// diff would not split either.
func splitDiffRange(g rangeGit, p *parsedArgs) error {
	if p.cmd != "diff" || len(p.refs) != 1 || p.cached || p.unstaged || p.allMode {
		return nil
	}
	left, op, right := splitRange(p.refs[0])
	if op == "" {
		return nil
	}
	if _, err := g.RevParse(p.refs[0]); err == nil {
		return nil
	}
	// Each side is passed to git as its own argument, where a leading "-"
	// would be read as an option.
	if strings.HasPrefix(left, "-") || strings.HasPrefix(right, "-") {
		return fmt.Errorf("%s: a side of the range starts with \"-\"", p.refs[0])
	}
	if left == "" {
		left = "HEAD"
	}
	if right == "" {
		right = "HEAD"
	}
	if op == "..." {
		mb, err := g.MergeBase(left, right)
		if err != nil {
			return fmt.Errorf("%s: %w", p.refs[0], err)
		}
		if mb == "" {
			return fmt.Errorf("%s: %s and %s have no merge base", p.refs[0], left, right)
		}
		left = mb
	}
	p.refs = []string{left, right}
	p.deriveMode()
	return nil
}

// workingTreeInvolved returns true if the diff involves the current working tree.
func workingTreeInvolved(args parsedArgs) bool {
	switch args.mode {
	case content.ModeDiffUnstaged:
		return true
	case content.ModeDiffCached:
		return true
	case content.ModeDiffRefs:
		return args.ref2 == ""
	default:
		return false
	}
}

// buildPathspec constructs git pathspec arguments from paths and excludes.
// Returns nil if there are no paths or excludes.
func buildPathspec(paths, excludes []string) []string {
	if len(paths) == 0 && len(excludes) == 0 {
		return nil
	}
	result := []string{"--"}
	result = append(result, paths...)
	for _, e := range excludes {
		result = append(result, ":!"+e)
	}
	return result
}

// printUsage prints usage information. If cmd is non-empty, prints
// subcommand-specific help; otherwise prints general usage.
func printUsage(cmd string) {
	switch cmd {
	case "diff":
		fmt.Print(usageDiff)
	case "show":
		fmt.Print(usageShow)
	case "log":
		fmt.Print(usageLog)
	case "clean":
		fmt.Print(usageClean)
	case "branch":
		fmt.Print(usageBranch)
	case "status":
		fmt.Print(usageStatus)
	case "config":
		fmt.Print(usageConfig)
	case "list", "add", "edit", "resolve", "unresolve":
		ticketcli.PrintUsage(os.Stdout)
	case "completion":
		fmt.Print(usageCompletion)
	default:
		fmt.Print(usageGeneral)
	}
}

const usageGeneral = `dfd - terminal side-by-side diff viewer

Usage:
  dfd [flags] [refs] [-- paths]
  dfd <command> [flags] [args]

Commands:
  diff, d    Compare changes
  show       Show a commit
  log, l     Browse commit history
  clean      Delete persisted snapshots
  branch, b  Show branch dependency tree
  status, s  Show rich working tree status (default)
  list       List db entries and file comments (see 'dfd help list')
  add        Add a db comment (file:line) or db issue (standalone)
  edit       Edit a db entry; resolve/unresolve toggle its state
  config     Manage configuration
  completion Print shell completion script

Global flags:
  -h, --help       Show help
      --version    Show version

Diff flags:
      --cached     Diff staged changes (alias: --staged)
      --unstaged   Diff unstaged changes only
  -a, --all        Include untracked files
      --include-skipped
                   With --all, include untracked files skipped by default
      --snapshots  Take snapshots and show the snapshot history view
      --no-snapshots
                   Disable taking snapshots (the default)
  -e, --exclude <glob>
                   Exclude files matching glob (repeatable)

Log flags:
  -n <count>       Limit number of commits

Use "dfd help <command>" for more about a command.
Press C-h inside dfd for keybinding help.
`

const usageDiff = `dfd diff - compare changes

Usage:
  dfd [diff] [flags] [<ref>] [-- <path>...]
  dfd [diff] [flags] <ref1> <ref2> [-- <path>...]

With no refs, diffs HEAD against the working tree.
With one ref, diffs that ref against the working tree.
With two refs, diffs ref1 against ref2. A single range A..B is the same as
A B, and A...B diffs B against merge-base(A, B).
A GitHub pull request (pr:N, bare pr or a PR URL) as the only ref diffs
it as GitHub's "Files changed" does; see 'dfd help log'.

Flags:
      --cached     Diff staged changes (alias: --staged)
      --unstaged   Diff unstaged changes only
  -a, --all        Include untracked files
      --include-skipped
                   With --all, include untracked files skipped by default
      --snapshots  Take snapshots and show the snapshot history view
      --no-snapshots
                   Disable taking snapshots (the default)
  -b, --branch <branch>
                   Filter comments to a specific branch
  -e, --exclude <glob>
                   Exclude files matching glob (repeatable)

With --all, untracked dependency and cache directories (node_modules, .venv,
...) and large new directories are skipped, and a line at the end names each
one. See 'dfd help status'.

Examples:
  dfd                        Diff HEAD vs working tree
  dfd --cached               Diff staged changes
  dfd HEAD~3                 Diff HEAD~3 vs working tree
  dfd main feature           Diff main vs feature
  dfd diff pr:123            Diff GitHub PR #123
  dfd -e vendor/** -- src/   Only src/, excluding vendor/
`

const usageShow = `dfd show - show a commit

Usage:
  dfd show [flags] [<ref>] [-- <path>...]

Displays the diff for a single commit. Defaults to HEAD.
With pr:N, bare pr or a PR URL, shows the pull request's head commit.

Flags:
  -b, --branch <branch>
                   Filter comments to a specific branch

Examples:
  dfd show                   Show HEAD
  dfd show abc1234           Show specific commit
  dfd show HEAD~2 -- src/    Show commit, filtered to src/
`

const usageLog = `dfd log - browse commit history

Usage:
  dfd log [flags] [<ref-range>] [-- <path>...]

Browse commits interactively. Supports ref ranges (e.g. main..feature).

GitHub pull requests:
  A ref of pr:N, or a PR URL, names pull request N in this repo (the
  current branch's upstream remote, else origin); bare pr (or pr:) names
  the current branch's PR, and is refused if pr is also a git ref. The
  first time, dfd looks the PR up with the gh CLI, fetches its head into
  refs/dfd/remotes/<remote>/pull/N/head (merged PRs with deleted branches
  included) and records it in refs/dfd/prs; later it loads from there with
  no network, and checks gh in the background for newer commits. It shows
  <merge-base>..<head>; inside a range (main..pr:N) it stands for the PR
  head. R refetches the PR. Comments made while viewing a PR are recorded
  against its branch and number.

Flags:
  -n <count>       Limit number of commits
  -b, --branch <branch>
                   Filter comments to a specific branch
  -e, --exclude <glob>
                   Exclude files matching glob (repeatable)
      --since <duration>
                   Only show commits within duration (e.g. 30m, 6h, 7d, 2w, 3M, 1y, all)

Examples:
  dfd log                    Browse recent commits
  dfd log -n 20              Browse last 20 commits
  dfd log main..feature      Commits in feature not in main
  dfd log pr:123             Commits in GitHub PR #123
  dfd log pr                 Commits in the current branch's PR
  dfd log -- src/            Commits touching src/
  dfd log --since=2w         Commits from the last 2 weeks
`

const usageClean = `dfd clean - delete persisted snapshots

Usage:
  dfd clean

Removes all persisted snapshot refs (refs/dfd/snapshots/*) from the
current repository.
`

const usageBranch = `dfd branch - show branch dependency tree

Usage:
  dfd branch [flags]

Displays local branches as a tree based on their upstream relationships.
By default, only branches active in the last 30 days are shown. The current
branch, default branch, and worktree branches are always included.

Flags:
  -v, --verbose          Show commit subject for each branch
      --since <duration> Only show branches active within duration (default: 30d)
                         Accepts: 30m (minutes), 6h (hours), 7d (days), 2w (weeks), 3M (months), 1y (years), all

Examples:
  dfd branch                Show branch tree (last 30 days)
  dfd branch --since=1y     Show branches from the last year
  dfd branch --since=all    Show all branches
  dfd branch -v             Show branch tree with commit subjects
`

const usageStatus = `dfd status - show rich working tree status

Usage:
  dfd status [-S [N]] [-u<mode>] [--include-skipped] [-b]

Flags:
  -S, --symbols [N]              Show structural diffs (functions, types) per file
                                 N = max symbols per file (default 5, 0 = unlimited)
  -u, --untracked-files[=<mode>] Show untracked files (default: all)
                                 no     = hide untracked files
                                 normal = list paths only
                                 all    = expand with diffs (default)
      --include-skipped          Show untracked files skipped by default
  -b, --branches                 Include branch tree

Displays staged/unstaged changes and untracked files.
Untracked files are expanded with diffs by default; use -uno or
-unormal to just list paths or hide them entirely.
Untracked files in dependency and cache directories (node_modules, .venv,
venv, __pycache__, .tox, .mypy_cache, .pytest_cache, .ruff_cache) are skipped,
and so is any directory with no tracked files that is over 500 files or 20 MB.
A line names each directory skipped. --include-skipped shows them; config can
add directories and change the limits (see 'dfd config').
With -S, each changed file shows affected functions, methods, and types
with per-element line counts.
With -b, the branch tree is shown above the changes.

Examples:
  dfd status               Show working tree status (untracked expanded)
  dfd status -b            Include branch tree
  dfd status -S            Include structural diffs (5 per file)
  dfd status -S 10         Include structural diffs (10 per file)
  dfd status -uno          Hide untracked files
  dfd status -unormal      List untracked paths only
  dfd status --include-skipped
                           Show node_modules and the like too
  dfd s                    Same (short alias)
`

const usageConfig = `dfd config - manage configuration

Usage:
  dfd config [flags]

With no flags, prints the default configuration to stdout.
Config file location: ~/.config/dfd/config.toml (or $XDG_CONFIG_HOME/dfd/).

Flags:
      --init       Write default config file
      --force      Overwrite existing file (use with --init)
      --print      Print default config to stdout (default behavior)
      --path       Print config file path
      --edit       Open config file in $VISUAL or $EDITOR

Examples:
  dfd config                   Print default config
  dfd config --init            Create config file with defaults
  dfd config --init --force    Overwrite existing config file
  dfd config --path            Show config file location
  dfd config --edit            Edit config in your editor
`

func run() error {
	// Intercept completion subcommands before normal parsing.
	// __complete receives partial/invalid input that would fail parseArgs.
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "completion":
			return runCompletion(os.Args[2:])
		case "__complete":
			return runComplete(os.Args[2:])
		case "list", "add", "edit", "resolve", "unresolve":
			// Delegate the shared ticket surface to ticketcli before dfd argument
			// parsing. dfd supplies a tree-sitter highlighter for code context;
			// tdb passes nil.
			cfg, _ := config.Load()
			ad := newContextHighlighter()
			defer ad.Close()
			return ticketcli.Run(os.Args[1:], ticketcli.Options{
				Styles:      ticketcli.StylesFromConfig(cfg.Theme),
				Highlighter: ad,
			})
		}
	}

	args, err := parseArgs(os.Args[1:])
	if err != nil {
		return fmt.Errorf("%w\nRun 'dfd --help' for usage.", err)
	}

	if args.showVersion {
		fmt.Printf("dfd %s\n", versionString())
		return nil
	}
	if args.showHelp {
		printUsage(args.helpCmd)
		return nil
	}

	// Load user config (missing file is fine — returns zero config)
	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}

	// Only for the commands that use it: dfd config must run to fix it.
	if args.cmd == "status" || args.allMode {
		args.untracked, err = untrackedPolicy(cfg.Features, args.includeSkipped)
		if err != nil {
			return fmt.Errorf("load config: %w", err)
		}
	}

	// Start CPU profiling if requested
	if args.cpuProfile != "" {
		f, err := os.Create(args.cpuProfile)
		if err != nil {
			return fmt.Errorf("create cpu profile: %w", err)
		}
		defer f.Close()
		if err := pprof.StartCPUProfile(f); err != nil {
			return fmt.Errorf("start cpu profile: %w", err)
		}
		defer pprof.StopCPUProfile()
	}

	// Handle clean command - deletes all persisted snapshot refs
	if args.cmd == "clean" {
		return runClean()
	}

	// Handle branch command - show branch dependency tree
	if args.cmd == "branch" {
		return runBranches(args.verbose, args.since)
	}

	// Handle status command - rich working tree status
	if args.cmd == "status" {
		maxSymbols := 0 // default: no symbols
		if args.symbols >= 0 {
			maxSymbols = args.symbols
		}
		return runStatus(args.untrackedFiles, maxSymbols, args.showBranches, args.untracked)
	}

	// Handle config command
	if args.cmd == "config" {
		return runConfig(args)
	}

	// Expand pr:N / PR URL refs into commit SHAs (from the local PR cache, or
	// looked up with gh and fetched on a miss).
	prs, err := startPRSession(&args, git.New(), forge.NewGitHub(), os.Stderr)
	if err != nil {
		return err
	}

	// Handle log command separately
	if args.cmd == "log" {
		return runLogMode(cfg, args, prs)
	}

	g := git.New()
	defer g.Close()

	// A single "A..B" / "A...B" diff argument becomes two refs. The refs as
	// written are kept for reload, which splits them again ("..." takes a
	// merge base, which moves with its branches).
	argsAsWritten := args
	if err := splitDiffRange(g, &args); err != nil {
		return err
	}

	// Run async expiry of old snapshot refs (doesn't block startup)
	go func() {
		_, _ = g.ExpireOldSnapshotRefs(14)
	}()

	// Build pathspec for git commands
	pathspec := buildPathspec(args.paths, args.excludes)

	// Determine base ref and branch for the diff (used for snapshot keying)
	baseSHA, branch := snapshotKey(g, args)

	// Determine if snapshots should be taken (off unless asked for).
	autoSnapshots := args.cmd == "diff" &&
		snapshotsRequested(args.snapshots, cfg.Features) &&
		!args.unstaged &&
		workingTreeInvolved(args)

	// Determine if snapshot view should be shown.
	// --snapshots flag forces show; show_snapshots config can also enable.
	showSnapshots := false
	if args.snapshots != nil && *args.snapshots {
		showSnapshots = true
	} else if args.snapshots == nil && cfg.Features.ShowSnapshots != nil && *cfg.Features.ShowSnapshots {
		showSnapshots = true
	}
	showSnapshots = showSnapshots && autoSnapshots
	// Whether this invocation takes snapshots at all; reading the chain can
	// still turn them off, at startup or for a new branch on reload.
	snapshotsEligible := autoSnapshots

	// Load persisted snapshot SHAs (needed for the SHA chain regardless of view)
	var snapshotInfos []git.SnapshotInfo
	var persistedSnapshots []string
	var snapshotWarning string
	if autoSnapshots && baseSHA != "" {
		infos, err := g.ListSnapshotRefs(branch, baseSHA)
		if err != nil {
			// The chain couldn't be read, so it may exist: snapshots taken
			// now would start a new chain in its place. Run without them.
			autoSnapshots = false
			showSnapshots = false
			snapshotWarning = "Snapshots off: reading snapshot history failed: " + err.Error()
		} else {
			snapshotInfos = infos
			persistedSnapshots = make([]string, len(infos))
			for i, info := range infos {
				persistedSnapshots[i] = info.SHA
			}
		}
	}

	// Detect merge/rebase conflict state (used to adjust diff commands and enable
	// conflict marker highlighting in the TUI).
	hasConflicts := g.HasConflicts()

	// Get diff from git, parse, and build commits
	commits, fetchMode, fetchRef1, fetchRef2, err := fetchDiffCommits(g, args, pathspec, hasConflicts)
	if err != nil {
		return err
	}

	// Build snapshot view commits (only when showing snapshot view at startup)
	var snapshotViewCommits []sidebyside.CommitSet
	if showSnapshots && len(snapshotInfos) > 0 {
		var historyErr error
		snapshotViewCommits, historyErr = tui.BuildSnapshotHistory(g, snapshotInfos, baseSHA, pathspec, args.allMode)
		if historyErr != nil && snapshotWarning == "" {
			snapshotWarning = historyErr.Error()
		}
	}

	if len(commits) == 0 && len(snapshotViewCommits) == 0 {
		// A PR loaded from the cache may have moved since: with no TUI to
		// run the background check or take R, refetch it once and retry.
		rArgs, refetched, err := prs.refetchIfCached(argsAsWritten)
		if err != nil {
			return err
		}
		if refetched {
			if err := splitDiffRange(g, &rArgs); err != nil {
				return err
			}
			args = rArgs
			commits, fetchMode, fetchRef1, fetchRef2, err = fetchDiffCommits(g, args, pathspec, hasConflicts)
			if err != nil {
				return err
			}
			if args.ref1 != "" {
				if sha, err := g.Show("--format=%H", "-s", args.ref1); err == nil {
					baseSHA = strings.TrimSpace(sha)
				}
			}
		}
	}
	if len(commits) == 0 && len(snapshotViewCommits) == 0 {
		if snapshotWarning != "" {
			fmt.Fprintln(os.Stderr, snapshotWarning)
		}
		fmt.Println("No changes")
		return nil
	}
	if onlySkippedToShow(commits, snapshotViewCommits, autoSnapshots) {
		// Nothing to open the TUI on but the notices.
		if snapshotWarning != "" {
			fmt.Fprintln(os.Stderr, snapshotWarning)
		}
		for _, notice := range commits[0].SkippedNotices {
			fmt.Fprintln(os.Stderr, notice)
		}
		fmt.Fprintln(os.Stderr, "--include-skipped shows skipped files")
		fmt.Println("No other changes")
		return nil
	}

	// Create content fetcher for lazy file loading
	fetcher := content.NewFetcher(g, fetchMode, fetchRef1, fetchRef2)
	if topLevel, err := g.TopLevel(); err == nil {
		fetcher.WorkDir = topLevel
	}

	// Create comment store for persistence
	commentStore := ticketdb.NewStore("")

	// Create and run the TUI (WithConfig first so CLI flags in later Options win)
	opts := []tui.Option{tui.WithConfig(cfg), tui.WithFetcher(fetcher), tui.WithGit(g), tui.WithCommentStore(commentStore)}
	if args.debug {
		opts = append(opts, tui.WithDebugMode())
	}
	if hasConflicts {
		opts = append(opts, tui.WithConflicts())
	}
	if args.allMode {
		opts = append(opts, tui.WithAllMode(true))
	}
	if autoSnapshots {
		opts = append(opts, tui.WithAutoSnapshots(true))
		if len(persistedSnapshots) > 0 {
			opts = append(opts, tui.WithPersistedSnapshots(persistedSnapshots))
		}
	}
	if showSnapshots {
		opts = append(opts, tui.WithShowSnapshots(true))
	}
	// The notices are the last lines of the view, so say so at the start too.
	if msg := skippedSummary(commits); msg != "" {
		opts = append(opts, tui.WithStatusMessage(msg))
	}
	if snapshotWarning != "" {
		opts = append(opts, tui.WithStatusError(snapshotWarning))
	}
	if len(snapshotViewCommits) > 0 {
		opts = append(opts, tui.WithSnapshotViewCommits(snapshotViewCommits))
	}
	if baseSHA != "" {
		opts = append(opts, tui.WithBaseSHA(baseSHA))
	}
	if branch != "" {
		opts = append(opts, tui.WithBranch(branch))
	}
	if len(pathspec) > 0 {
		opts = append(opts, tui.WithSnapshotPathspec(pathspec))
	}
	if args.filterBranch != "" {
		opts = append(opts, tui.WithCommentBranch(args.filterBranch))
	}
	opts = append(opts, prs.options(args.filterBranch)...)
	opts = append(opts, prs.checkOptions()...)

	// Build reload closure for hard reset (R key). It derives again what
	// came from the checkout: the branch and base that key the snapshot
	// chain (a new key reads that key's chain), and the comment branch.
	reloadFn := func() ([]sidebyside.CommitSet, []tui.Option, error) {
		// Read content through a new git process: one keeps the replacement
		// refs (git replace) it started with.
		g.Close()
		// Refetch any PR first: an open PR may have moved.
		rArgs, prErr := prs.reload(argsAsWritten)
		if prErr != nil {
			return nil, nil, prErr
		}
		if err := splitDiffRange(g, &rArgs); err != nil {
			return nil, nil, err
		}
		reloadConflicts := g.HasConflicts()
		newCommits, rMode, rRef1, rRef2, fetchErr := fetchDiffCommits(g, rArgs, pathspec, reloadConflicts)
		if fetchErr != nil {
			return nil, nil, fetchErr
		}
		newFetcher := content.NewFetcher(g, rMode, rRef1, rRef2)
		if topLevel, tlErr := g.TopLevel(); tlErr == nil {
			newFetcher.WorkDir = topLevel
		}
		reloadOpts := []tui.Option{tui.WithFetcher(newFetcher)}
		if reloadConflicts {
			reloadOpts = append(reloadOpts, tui.WithConflicts())
		}
		rBase, rBranch := snapshotKey(g, rArgs)
		reloadOpts = append(reloadOpts, tui.WithBaseSHA(rBase), tui.WithBranch(rBranch))
		if rBase != baseSHA || rBranch != branch {
			chainOpts, chainRead := snapshotChainOptions(g, snapshotsEligible, rBranch, rBase)
			reloadOpts = append(reloadOpts, chainOpts...)
			baseSHA, branch = rBase, rBranch
			if !chainRead {
				// Read the chain again on the next R, rather than keep
				// snapshots off for this key after a passing failure.
				baseSHA, branch = "", ""
			}
		}
		if args.filterBranch != "" {
			reloadOpts = append(reloadOpts, tui.WithCommentBranch(args.filterBranch))
		}
		reloadOpts = append(reloadOpts, prs.options(args.filterBranch)...)
		return newCommits, reloadOpts, nil
	}
	opts = append(opts, tui.WithReloadFunc(reloadFn))

	model := tui.NewWithCommits(commits, opts...)
	p := tea.NewProgram(model, tea.WithAltScreen(), tea.WithReportFocus(), tea.WithMouseCellMotion())

	_, err = p.Run()
	if err != nil {
		return fmt.Errorf("TUI error: %w", err)
	}
	return nil
}

// fetchDiffCommits runs the git diff/show command and returns parsed CommitSets.
// Also returns the effective content mode and refs for the content fetcher, since
// some diff paths (--all, --unstaged with conflicts, bare diff) diff against HEAD
// but the original args.mode/ref1/ref2 from deriveMode() may say ModeDiffUnstaged.
// This is used both for initial load and for the reload closure.
func fetchDiffCommits(g *git.RealGit, args parsedArgs, pathspec []string, hasConflicts bool) ([]sidebyside.CommitSet, content.Mode, string, string, error) {
	var output string
	var allDiff *diff.Diff // the parsed diff, for --all
	var skipped []string
	var commitInfo sidebyside.CommitInfo
	var err error

	// Start with the mode/refs from deriveMode(); adjust below when the actual
	// git command differs from what deriveMode() assumed.
	effectiveMode := args.mode
	effectiveRef1 := args.ref1
	effectiveRef2 := args.ref2

	switch args.cmd {
	case "diff":
		if args.allMode {
			// --all compares the working tree (untracked files included)
			// with the ref given, else HEAD.
			baseRef := "HEAD"
			switch len(args.refs) {
			case 0:
			case 1:
				baseRef = args.refs[0]
			default: // an A..B range, split into two refs
				return nil, 0, "", "", fmt.Errorf("--all compares one ref with the working tree, not a range")
			}
			allDiff, skipped, err = getDiffAll(g, baseRef, args.paths, args.excludes, args.untracked)
			if err != nil {
				return nil, 0, "", "", err
			}
			effectiveMode = content.ModeDiffRefs
			effectiveRef1 = baseRef
			effectiveRef2 = ""
		} else if args.unstaged {
			if hasConflicts {
				diffArgs := []string{"HEAD"}
				diffArgs = append(diffArgs, pathspec...)
				output, err = g.Diff(diffArgs...)
				if err != nil {
					return nil, 0, "", "", fmt.Errorf("git diff: %w", err)
				}
				effectiveMode = content.ModeDiffRefs
				effectiveRef1 = "HEAD"
				effectiveRef2 = ""
			} else {
				diffArgs := append([]string{}, pathspec...)
				output, err = g.Diff(diffArgs...)
				if err != nil {
					return nil, 0, "", "", fmt.Errorf("git diff: %w", err)
				}
			}
		} else {
			if args.cached {
				diffArgs := []string{"--cached"}
				diffArgs = append(diffArgs, pathspec...)
				output, err = g.Diff(diffArgs...)
			} else if args.ref1 == "" && args.mode == content.ModeDiffUnstaged {
				diffArgs := []string{"HEAD"}
				diffArgs = append(diffArgs, pathspec...)
				output, err = g.Diff(diffArgs...)
				effectiveMode = content.ModeDiffRefs
				effectiveRef1 = "HEAD"
				effectiveRef2 = ""
			} else {
				diffArgs := append([]string{}, args.refs...)
				diffArgs = append(diffArgs, pathspec...)
				output, err = g.Diff(diffArgs...)
			}
			if err != nil {
				return nil, 0, "", "", fmt.Errorf("git diff: %w", err)
			}
		}
	case "show":
		showArgs := []string{args.ref1}
		showArgs = append(showArgs, pathspec...)
		var meta *git.CommitMeta
		meta, output, err = g.ShowWithMeta(showArgs...)
		if err != nil {
			return nil, 0, "", "", fmt.Errorf("git show: %w", err)
		}
		if meta != nil {
			commitInfo = sidebyside.CommitInfo{
				SHA:         meta.SHA,
				Author:      meta.Author,
				Email:       meta.Email,
				Date:        meta.Date,
				Subject:     meta.Subject,
				Body:        meta.Body,
				Refs:        sidebyside.ParseRefs(meta.Refs),
				ParentCount: meta.ParentCount(),
			}

			if meta.ParentCount() == 2 {
				// The pathspec limits the conflict files (it is not
				// added to them), and a failed query is an error, not
				// a clean merge.
				conflictFiles, cfErr := g.MergeConflictFiles(meta.SHA, pathspec...)
				if cfErr != nil {
					return nil, 0, "", "", fmt.Errorf("git show (merge files): %w", cfErr)
				}
				if len(conflictFiles) > 0 {
					parents := meta.ParentSHAs()
					// --no-relative: the conflict files are repo-relative, and
					// diff.relative=true would drop the ones outside the cwd.
					diffArgs := []string{"--no-relative", parents[0], meta.SHA, "--"}
					diffArgs = append(diffArgs, git.LiteralPathspecs(conflictFiles)...)
					output, err = g.Diff(diffArgs...)
					if err != nil {
						return nil, 0, "", "", fmt.Errorf("git diff (merge): %w", err)
					}
				} else {
					output = ""
				}
			} else if meta.ParentCount() >= 3 {
				output = ""
			}
		}
	}

	d := allDiff
	if d == nil {
		d, err = diff.Parse(output)
		if err != nil {
			return nil, 0, "", "", fmt.Errorf("parse diff: %w", err)
		}
	}

	var commits []sidebyside.CommitSet
	if len(d.Files) > 0 || len(skipped) > 0 {
		files, truncatedFileCount := sidebyside.TransformDiff(d)
		commit := sidebyside.CommitSet{
			Info:               commitInfo,
			Files:              files,
			FoldLevel:          sidebyside.CommitFolded,
			FilesLoaded:        true,
			TruncatedFileCount: truncatedFileCount,
			SkippedNotices:     skipped,
		}
		commits = append(commits, commit)
	}

	return commits, effectiveMode, effectiveRef1, effectiveRef2, nil
}

// parseSinceDuration parses a human-friendly duration string.
// Accepts: "30m" (minutes), "6h" (hours), "7d" (days), "2w" (weeks), "3M" (months), "1y" (years), "all" (no filter).
// Returns 0 for "all" or empty string (caller should skip filtering).
func parseSinceDuration(s string) (time.Duration, error) {
	if s == "" || s == "all" {
		return 0, nil
	}
	if len(s) < 2 {
		return 0, fmt.Errorf("invalid duration %q: expected number + unit (m/h/d/w/M/y)", s)
	}
	numStr := s[:len(s)-1]
	unit := s[len(s)-1]
	n, err := strconv.Atoi(numStr)
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("invalid duration %q: expected positive number + unit (m/h/d/w/M/y)", s)
	}
	var unitDur time.Duration
	switch unit {
	case 'm':
		unitDur = time.Minute
	case 'h':
		unitDur = time.Hour
	case 'd':
		unitDur = 24 * time.Hour
	case 'w':
		unitDur = 7 * 24 * time.Hour
	case 'M':
		unitDur = 30 * 24 * time.Hour
	case 'y':
		unitDur = 365 * 24 * time.Hour
	default:
		return 0, fmt.Errorf("invalid duration unit %q: expected m, h, d, w, M, or y", string(unit))
	}
	// A product past time.Duration's range (about 292 years) would wrap
	// round to a much shorter cutoff, so it is refused.
	if int64(n) > math.MaxInt64/int64(unitDur) {
		return 0, fmt.Errorf("invalid duration %q: too large (use \"all\" for no limit)", s)
	}
	return time.Duration(n) * unitDur, nil
}

// filterBranchList applies the recency filter to a branch list.
// dur is the lookback duration; 0 means no filtering.
func filterBranchList(g git.Git, branchList []git.BranchInfo, dur time.Duration) []git.BranchInfo {
	if dur <= 0 {
		return branchList
	}
	since := time.Now().Add(-dur)
	defaultBranch, _ := g.DefaultBranch()
	worktrees, _ := g.WorktreeBranches()
	return branches.FilterBranches(branchList, since, defaultBranch, worktrees)
}

// gatherDirtyWorktrees returns branch names whose worktrees have uncommitted changes.
func gatherDirtyWorktrees(g git.Git) map[string]bool {
	details, err := g.WorktreeDetails()
	if err != nil {
		return nil
	}
	result := make(map[string]bool)
	for _, wt := range details {
		if wt.Branch == "" {
			continue
		}
		dirty, err := g.IsWorktreeDirty(wt.Path)
		if err != nil {
			continue
		}
		if dirty {
			result[wt.Branch] = true
		}
	}
	if len(result) == 0 {
		return nil
	}
	return result
}

// runBranches prints a tree view of local branch dependencies.
func runBranches(verbose bool, sinceStr string) error {
	// --since is checked first, so a bad value is refused whatever the repo
	// holds.
	dur := 30 * 24 * time.Hour // default: 1 month
	if sinceStr != "" {
		parsed, err := parseSinceDuration(sinceStr)
		if err != nil {
			return fmt.Errorf("invalid --since value: %w", err)
		}
		dur = parsed
	}

	g := git.New()
	branchList, err := g.LocalBranches()
	if err != nil {
		return fmt.Errorf("list branches: %w", err)
	}
	if len(branchList) == 0 {
		fmt.Println("No local branches")
		return nil
	}
	branchList = filterBranchList(g, branchList, dur)
	if len(branchList) == 0 {
		fmt.Println("No local branches")
		return nil
	}

	dirtyBranches := gatherDirtyWorktrees(g)

	roots, err := branches.BuildTree(branchList, g)
	if err != nil {
		return fmt.Errorf("build branch tree: %w", err)
	}
	fmt.Print(branches.Render(roots, verbose, dirtyBranches))
	return nil
}

// untrackedBatchBytes is how much untracked content dfd status diffs at once.
// Only the counts and symbols are kept from each batch.
const untrackedBatchBytes = 8 << 20

// runStatus prints a rich working tree status: branch tree, staged/unstaged
// changes with structural diffs, and untracked files.
// untrackedMode is "all" (expand with diffs), "normal" (list paths), or "no" (hide).
// policy says which untracked files are left out, with a notice.
func runStatus(untrackedMode string, maxSymbols int, showBranches bool, policy untracked.Policy) error {
	g := git.New()
	defer g.Close()
	hl := highlight.New()

	// 1. Branch tree (only with --branches, filtered to last 30 days)
	var branchTree string
	if showBranches {
		branchList, err := g.LocalBranches()
		if err == nil && len(branchList) > 0 {
			branchList = filterBranchList(g, branchList, 30*24*time.Hour)
			if len(branchList) > 0 {
				dirtyBranches := gatherDirtyWorktrees(g)
				roots, err := branches.BuildTree(branchList, g)
				if err == nil {
					branchTree = branches.Render(roots, false, dirtyBranches)
				}
			}
		}
	}

	// Content fetcher using git
	fetchContent := func(ref, path string) (string, error) {
		return g.GetFileContent(ref, path)
	}

	// Diff paths are repo-relative (--no-relative overrides a user's
	// diff.relative), so working-tree files are read from the repo root, not
	// the directory dfd was run from.
	root, err := g.TopLevel()
	if err != nil {
		return fmt.Errorf("find repository root: %w", err)
	}
	readFile := status.ReadWorkingFile(root)

	// 2. Staged changes. A git failure (an unreadable index, say) is an
	// error, not "No changes".
	stagedDiffStr, err := g.Diff("--no-relative", "--cached")
	if err != nil {
		return fmt.Errorf("git diff --cached: %w", err)
	}
	var stagedChanges []status.FileChange
	if stagedDiffStr != "" {
		parsed, err := diff.Parse(stagedDiffStr)
		if err != nil {
			return fmt.Errorf("parse staged diff: %w", err)
		}
		stagedChanges = status.BuildFileChanges(parsed, hl, fetchContent, readFile, true, maxSymbols)
	}

	// 3. Unstaged changes
	unstagedDiffStr, err := g.Diff("--no-relative")
	if err != nil {
		return fmt.Errorf("git diff: %w", err)
	}
	var unstagedChanges []status.FileChange
	if unstagedDiffStr != "" {
		parsed, err := diff.Parse(unstagedDiffStr)
		if err != nil {
			return fmt.Errorf("parse unstaged diff: %w", err)
		}
		unstagedChanges = status.BuildFileChanges(parsed, hl, fetchContent, readFile, false, maxSymbols)
	}

	// 4. Untracked files
	var untrackedPaths, skipped []string
	var untrackedChanges []status.FileChange
	if untrackedMode != "no" {
		listing, err := g.UntrackedFiles(policy, "")
		if err != nil {
			return fmt.Errorf("list untracked files: %w", err)
		}
		skipped = skippedNotices(listing)
		if untrackedMode == "all" {
			batches, err := g.UntrackedBatches(listing.Files, untrackedBatchBytes)
			if err != nil {
				return fmt.Errorf("diff untracked files: %w", err)
			}
			for _, batch := range batches {
				out, err := g.DiffUntracked(batch)
				if err != nil {
					return fmt.Errorf("diff untracked files: %w", err)
				}
				parsed, err := diff.ParseLimit(out, 0) // every file is listed
				if err != nil {
					return fmt.Errorf("parse untracked diff: %w", err)
				}
				for _, fc := range status.BuildFileChanges(parsed, hl, fetchContent, readFile, false, maxSymbols) {
					// Copied, since they are slices of the batch's whole diff.
					fc.Path, fc.OldPath = strings.Clone(fc.Path), strings.Clone(fc.OldPath)
					untrackedChanges = append(untrackedChanges, fc)
				}
			}
			// A nested repository has no diff, so it is listed by name.
			for _, f := range listing.Files {
				if strings.HasSuffix(f, "/") {
					untrackedPaths = append(untrackedPaths, f)
				}
			}
		} else {
			untrackedPaths = listing.Files
		}
	}

	// 5. Repo state (rebase, merge, etc.)
	repoOp, repoDetail := g.RepoState()

	// Render and print
	fmt.Print(status.Render(branchTree, repoOp, repoDetail, stagedChanges, unstagedChanges, untrackedPaths, untrackedChanges, skipped))
	return nil
}

// runConfig handles the config subcommand: --init, --print, --path, --edit.
func runConfig(args parsedArgs) error {
	if args.configPath {
		fmt.Println(config.Path())
		return nil
	}

	if args.configEdit {
		return runConfigEdit()
	}

	example := config.GenerateExample(tui.DefaultKeysConfig())

	if args.configInit {
		path := config.Path()

		// Check if file exists (unless --force)
		if !args.configForce {
			if _, err := os.Stat(path); err == nil {
				return fmt.Errorf("config file already exists at %s (use --force to overwrite)", path)
			}
		}

		// Create parent directory
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return fmt.Errorf("create config directory: %w", err)
		}

		if err := os.WriteFile(path, []byte(example), 0o644); err != nil {
			return fmt.Errorf("write config file: %w", err)
		}

		fmt.Printf("Wrote default config to %s\n", path)
		return nil
	}

	// Default (no flags or --print): print to stdout
	fmt.Print(example)
	return nil
}

// editorCmd returns the user's preferred editor from $VISUAL or $EDITOR,
// or an empty string if neither is set.
func editorCmd() string {
	if e := os.Getenv("VISUAL"); e != "" {
		return e
	}
	return os.Getenv("EDITOR")
}

// runConfigEdit opens the config file in the user's editor.
// Creates the file with defaults if it doesn't exist yet.
func runConfigEdit() error {
	editor := editorCmd()
	if editor == "" {
		return fmt.Errorf("$VISUAL or $EDITOR must be set")
	}

	path := config.Path()

	// Create with defaults if file doesn't exist
	if _, err := os.Stat(path); err != nil {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return fmt.Errorf("create config directory: %w", err)
		}
		example := config.GenerateExample(tui.DefaultKeysConfig())
		if err := os.WriteFile(path, []byte(example), 0o644); err != nil {
			return fmt.Errorf("write config file: %w", err)
		}
	}

	cmd := exec.Command("sh", "-c", editor+` "$@"`, "--", path)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

// runClean deletes all persisted snapshot refs.
func runClean() error {
	g := git.New()

	// Delete all refs (empty strings means delete all)
	if err := g.DeleteSnapshotRefs("", ""); err != nil {
		return fmt.Errorf("delete snapshot refs: %w", err)
	}

	fmt.Println("Deleted persisted snapshots")
	return nil
}

// runLogMode handles log mode showing multiple commits. prs is non-nil when
// the ref named a pull request; reload then refetches it.
func runLogMode(cfg config.Config, args parsedArgs, prs *prSession) error {
	g := git.New()
	defer g.Close()

	// Build extra args for git log (ref range + --since + pathspec)
	pathspec := buildPathspec(args.paths, args.excludes)
	var logArgs []string
	if len(args.refs) > 0 {
		logArgs = append(logArgs, args.refs[0])
	}
	if args.since != "" {
		dur, err := parseSinceDuration(args.since)
		if err != nil {
			return fmt.Errorf("invalid --since value: %w", err)
		}
		if dur > 0 {
			logArgs = append(logArgs, "--since="+time.Now().Add(-dur).UTC().Format(time.RFC3339))
		}
	}
	logArgs = append(logArgs, pathspec...)

	// Use -n count if specified, otherwise default batching
	initialBatch := tui.DefaultCommitBatchSize
	if args.count > 0 {
		initialBatch = args.count
	}

	commitSets, err := fetchLogSkeletons(g, logArgs, initialBatch)
	if err != nil {
		return err
	}
	if len(commitSets) == 0 {
		// A PR loaded from the cache may have moved since: with no TUI to
		// run the background check or take R, refetch it once and retry.
		rArgs, refetched, err := prs.refetchIfCached(args)
		if err != nil {
			return err
		}
		if refetched {
			return runLogMode(cfg, rArgs, prs)
		}
		fmt.Println("No commits")
		return nil
	}

	commentStore := ticketdb.NewStore("")

	opts := []tui.Option{
		tui.WithConfig(cfg),
		tui.WithGit(g),
		tui.WithPagination(len(commitSets), initialBatch),
		tui.WithCommentStore(commentStore),
	}
	if args.count > 0 {
		opts = append(opts, tui.WithCommitLimit(args.count))
	}
	if args.debug {
		opts = append(opts, tui.WithDebugMode())
	}
	if len(logArgs) > 0 {
		opts = append(opts, tui.WithLogArgs(logArgs))
	}
	if len(pathspec) > 0 {
		opts = append(opts, tui.WithLogPathspec(pathspec))
	}
	if args.filterBranch != "" {
		opts = append(opts, tui.WithCommentBranch(args.filterBranch))
	}
	opts = append(opts, prs.options(args.filterBranch)...)
	opts = append(opts, prs.checkOptions()...)

	// Build reload closure for hard reset (R key)
	reloadFn := func() ([]sidebyside.CommitSet, []tui.Option, error) {
		// Read content through a new git process: one keeps the replacement
		// refs (git replace) it started with.
		g.Close()
		var prOpts []tui.Option
		if prs != nil {
			// Refetch the PR: an open PR may have moved, and its merge
			// base with it. The range is always logArgs[0].
			rArgs, prErr := prs.reload(args)
			if prErr != nil {
				return nil, nil, prErr
			}
			logArgs = append([]string{rArgs.refs[0]}, logArgs[1:]...)
			prOpts = append([]tui.Option{tui.WithLogArgs(logArgs)}, prs.options(args.filterBranch)...)
		}
		newCommitSets, fetchErr := fetchLogSkeletons(g, logArgs, initialBatch)
		if fetchErr != nil {
			return nil, nil, fetchErr
		}
		reloadOpts := []tui.Option{
			tui.WithPagination(len(newCommitSets), initialBatch),
		}
		if args.filterBranch != "" {
			reloadOpts = append(reloadOpts, tui.WithCommentBranch(args.filterBranch))
		}
		reloadOpts = append(reloadOpts, prOpts...)
		return newCommitSets, reloadOpts, nil
	}
	opts = append(opts, tui.WithReloadFunc(reloadFn))

	model := tui.NewWithCommits(commitSets, opts...)
	p := tea.NewProgram(model, tea.WithAltScreen(), tea.WithReportFocus(), tea.WithMouseCellMotion())

	_, err = p.Run()
	if err != nil {
		return fmt.Errorf("TUI error: %w", err)
	}

	return nil
}

// fetchLogSkeletons fetches skeleton commits for log mode.
// This is used both for initial load and for the reload closure.
//
// The skeletons carry file paths but no line counts: git log --numstat is
// slow enough in a large repo to delay first paint, so the TUI reads the
// stats asynchronously from Init (and after a reload).
func fetchLogSkeletons(g *git.RealGit, logArgs []string, initialBatch int) ([]sidebyside.CommitSet, error) {
	commits, err := g.LogPathsOnly(initialBatch, logArgs...)
	if err != nil {
		return nil, fmt.Errorf("git log: %w", err)
	}
	if len(commits) == 0 {
		return nil, nil
	}

	var commitSets []sidebyside.CommitSet
	for _, c := range commits {
		var files []sidebyside.FilePair
		parentCount := c.Meta.ParentCount()
		isMerge := parentCount >= 2

		if !isMerge {
			for _, f := range c.Files {
				files = append(files, sidebyside.SkeletonFilePairNoStats(f.Path))
			}
		}

		commitSet := sidebyside.CommitSet{
			Info: sidebyside.CommitInfo{
				SHA:         c.Meta.SHA,
				Author:      c.Meta.Author,
				Email:       c.Meta.Email,
				Date:        c.Meta.Date,
				Subject:     c.Meta.Subject,
				Body:        c.Meta.Body,
				Refs:        sidebyside.ParseRefs(c.Meta.Refs),
				ParentCount: parentCount,
			},
			Files:       files,
			FoldLevel:   sidebyside.CommitFolded,
			FilesLoaded: isMerge && parentCount >= 3,
		}
		commitSets = append(commitSets, commitSet)
	}

	return commitSets, nil
}

// snapshotKey returns the base SHA and branch that key the snapshot chain
// for a diff: the base ref (HEAD when none) as checked out now. Both are ""
// for a diff that doesn't take snapshots against a base.
func snapshotKey(g git.Git, args parsedArgs) (baseSHA, branch string) {
	if args.cmd != "diff" || args.unstaged {
		return "", ""
	}
	baseRef := args.ref1
	if baseRef == "" {
		baseRef = "HEAD"
	}
	if sha, err := g.Show("--format=%H", "-s", baseRef); err == nil {
		baseSHA = strings.TrimSpace(sha)
	}
	if b, err := g.CurrentBranch(); err == nil {
		branch = b
	}
	return baseSHA, branch
}

// snapshotsRequested reports whether the flag or config asks for snapshots.
// --snapshots/--no-snapshots (flag, nil when neither is given) wins, then
// auto_snapshots. With neither set, show_snapshots = true turns them on, since
// that view has nothing to show without them.
func snapshotsRequested(flag *bool, features config.FeaturesConfig) bool {
	switch {
	case flag != nil:
		return *flag
	case features.AutoSnapshots != nil:
		return *features.AutoSnapshots
	case features.ShowSnapshots != nil && *features.ShowSnapshots:
		return true
	}
	return config.DefaultAutoSnapshots
}

// snapshotChainOptions returns the reload options for a new snapshot key
// (the checkout moved to another branch or base): that key's chain, read as
// at startup. A chain that can't be read turns snapshots off, since one
// taken now would replace it, and reports false so the caller reads it
// again on the next reload.
func snapshotChainOptions(g git.Git, eligible bool, branch, baseSHA string) ([]tui.Option, bool) {
	if !eligible || baseSHA == "" {
		return []tui.Option{tui.WithAutoSnapshots(false), tui.WithPersistedSnapshots(nil)}, true
	}
	infos, err := g.ListSnapshotRefs(branch, baseSHA)
	if err != nil {
		return []tui.Option{
			tui.WithAutoSnapshots(false),
			tui.WithPersistedSnapshots(nil),
			tui.WithStatusError("Snapshots off: reading snapshot history failed: " + err.Error()),
		}, false
	}
	chain := make([]string, len(infos))
	for i, info := range infos {
		chain[i] = info.SHA
	}
	return []tui.Option{tui.WithAutoSnapshots(true), tui.WithPersistedSnapshots(chain)}, true
}

// untrackedPolicy returns the policy for untracked files that the config asks
// for, or one that keeps everything.
func untrackedPolicy(features config.FeaturesConfig, includeSkipped bool) (untracked.Policy, error) {
	if includeSkipped {
		return untracked.Policy{}, nil
	}
	maxFiles, maxMB := untracked.DefaultMaxFiles, untracked.DefaultMaxMB
	if features.UntrackedMaxFiles != nil {
		maxFiles = *features.UntrackedMaxFiles
	}
	if features.UntrackedMaxMB != nil {
		maxMB = *features.UntrackedMaxMB
	}
	policy, err := untracked.New(features.UntrackedSkipDirs, maxFiles, maxMB)
	if err != nil {
		return untracked.Policy{}, fmt.Errorf("untracked_skip_dirs: %w", err)
	}
	return policy, nil
}

func skippedNotices(l untracked.Listing) []string {
	notices := make([]string, len(l.Skipped))
	for i, s := range l.Skipped {
		notices[i] = s.Notice()
	}
	return notices
}

// onlySkippedToShow reports whether the diff holds nothing but notices of
// skipped files, so they can be printed without opening the TUI. With
// autoSnapshots the TUI opens anyway, since it is what takes the snapshot.
func onlySkippedToShow(commits, snapshotView []sidebyside.CommitSet, autoSnapshots bool) bool {
	return len(commits) == 1 && len(commits[0].Files) == 0 && len(snapshotView) == 0 && !autoSnapshots
}

// skippedSummary returns one line about the untracked directories left out of
// commits, or "" if there are none.
func skippedSummary(commits []sidebyside.CommitSet) string {
	var notices []string
	for _, c := range commits {
		notices = append(notices, c.SkippedNotices...)
	}
	switch len(notices) {
	case 0:
		return ""
	case 1:
		return notices[0]
	}
	return fmt.Sprintf("%d untracked directories skipped, listed at the end", len(notices))
}

// getDiffAll returns a diff of all changes against baseRef: staged, unstaged,
// and untracked files, with a notice for each directory of untracked files
// that policy left out. git diffs the untracked files itself
// (DiffWithUntracked), so the paths and excludes filter them exactly as they
// filter tracked files, and a file baseRef tracks that is untracked here is
// one change, not a deletion plus an addition. Over diff.MaxFiles, new
// untracked files are dropped before any other change.
func getDiffAll(g *git.RealGit, baseRef string, paths, excludes []string, policy untracked.Policy) (*diff.Diff, []string, error) {
	pathspec := buildPathspec(paths, excludes)
	listing, err := g.UntrackedFiles(policy, baseRef, pathspec...)
	if err != nil {
		return nil, nil, fmt.Errorf("list untracked files: %w", err)
	}
	output, err := g.DiffWithUntracked(baseRef, listing.Files, pathspec...)
	if err != nil {
		return nil, nil, fmt.Errorf("git diff %s: %w", baseRef, err)
	}
	d, err := diff.Parse(output)
	if err == nil && d.TruncatedFileCount > 0 && len(listing.Files) > 0 {
		var prefix string // not in the diff's paths
		prefix, err = g.RelativePrefix()
		if err != nil {
			return nil, nil, err
		}
		isUntracked := make(map[string]bool, len(listing.Files))
		for _, f := range listing.Files {
			isUntracked[strings.TrimPrefix(strings.TrimSuffix(f, "/"), prefix)] = true
		}
		d, err = diff.ParsePreferring(output, diff.MaxFiles, func(f diff.File) bool {
			return (f.OldPath == "/dev/null" || f.IsCopy) && isUntracked[diff.HeaderName(f.NewPath, "b/")]
		})
	}
	if err != nil {
		return nil, nil, fmt.Errorf("parse diff: %w", err)
	}
	return d, skippedNotices(listing), nil
}

// printExitComments prints all comments as a unified diff patch to stdout
// when the TUI exits, if any comments were added during the session.
// Currently unused — comments are persisted in git refs now, so printing
// on exit is no longer needed. We may re-enable some way to print comments
// later (e.g. via a CLI flag or subcommand).
//
//nolint:unused
func printExitComments(finalModel tea.Model) {
	if m, ok := finalModel.(tui.Model); ok {
		if snippet := m.AllCommentsSnippet(); snippet != "" {
			fmt.Print(snippet)
		}
	}
}
