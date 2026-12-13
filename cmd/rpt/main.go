package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/charmbracelet/lipgloss"
	"github.com/mattduck/diffyduck/pkg/gitenv"
	"github.com/mattduck/diffyduck/pkg/gitls"
	"github.com/mattduck/diffyduck/pkg/rpconfig"
	"github.com/mattduck/diffyduck/pkg/scanner"
	"github.com/muesli/termenv"
)

var version = "dev"

const usageGeneral = `Usage: rpt <command> [flags]

Commands:
  check       Scan for RPT violations in code and git-state tickets
  rules       List rules defined in config
  ls          List rules and their in-scope files across the working tree
  diff        Show rules and their in-scope files touched by a diff
  show        Show rules and their in-scope files changed in a commit
  completion  Print shell completion script

Run 'rpt <command> -h' for command-specific help.
`

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usageGeneral)
		os.Exit(2)
	}

	switch os.Args[1] {
	case "check":
		os.Exit(cmdCheck(os.Args[2:]))
	case "rules":
		os.Exit(cmdRules(os.Args[2:]))
	case "ls":
		os.Exit(cmdLs(os.Args[2:]))
	case "diff":
		os.Exit(cmdDiff(os.Args[2:]))
	case "show":
		os.Exit(cmdShow(os.Args[2:]))
	case "version", "--version", "-v":
		fmt.Println("reviewparrot", version)
	case "completion":
		if err := runCompletion(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "error:", err)
			os.Exit(2)
		}
	case "__complete":
		runComplete(os.Args[2:])
	case "help", "-h", "--help":
		fmt.Fprint(os.Stderr, usageGeneral)
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n\n%s", os.Args[1], usageGeneral)
		os.Exit(2)
	}
}

// violationStyles holds lipgloss styles for violation output (compact and verbose).
type violationStyles struct {
	header    lipgloss.Style // bold white — file basename
	label     lipgloss.Style // dim — metadata labels, line numbers, separators
	dirPart   lipgloss.Style // dim gray — directory part of file paths
	rule      lipgloss.Style // red — rule code
	typeStyle lipgloss.Style // blue — annotation type
	target    lipgloss.Style // bold — verbose block > marker and target line number
}

type colorMode int

const (
	colorAuto colorMode = iota
	colorAlways
	colorNever
)

// colorFlag lets positive and negative spelling aliases update one shared
// mode. If conflicting flags are supplied, the last one wins.
type colorFlag struct {
	mode  *colorMode
	value colorMode
}

func (f colorFlag) String() string {
	return strconv.FormatBool(*f.mode == f.value)
}

func (f colorFlag) IsBoolFlag() bool {
	return true
}

func (f colorFlag) Set(value string) error {
	enabled, err := strconv.ParseBool(value)
	if err != nil {
		return err
	}
	if enabled {
		*f.mode = f.value
	} else if f.value == colorAlways {
		*f.mode = colorNever
	} else {
		*f.mode = colorAlways
	}
	return nil
}

func registerColorFlags(fs *flag.FlagSet, mode *colorMode) {
	fs.Var(colorFlag{mode: mode, value: colorAlways}, "color", "force color output")
	fs.Var(colorFlag{mode: mode, value: colorAlways}, "colour", "force colour output")
	fs.Var(colorFlag{mode: mode, value: colorNever}, "no-color", "disable color output")
	fs.Var(colorFlag{mode: mode, value: colorNever}, "no-colour", "disable colour output")
}

func defaultViolationStyles(mode colorMode) violationStyles {
	renderer := lipgloss.NewRenderer(os.Stdout)
	switch mode {
	case colorAlways:
		renderer.SetColorProfile(termenv.ANSI)
	case colorNever:
		renderer.SetColorProfile(termenv.Ascii)
	}
	return violationStyles{
		header:    renderer.NewStyle().Bold(true).Foreground(lipgloss.Color("15")),
		label:     renderer.NewStyle().Foreground(lipgloss.Color("8")),
		dirPart:   renderer.NewStyle().Foreground(lipgloss.Color("7")),
		rule:      renderer.NewStyle().Foreground(lipgloss.Color("9")),
		typeStyle: renderer.NewStyle().Foreground(lipgloss.Color("12")),
		target:    renderer.NewStyle().Bold(true),
	}
}

// ruleIDPlain returns the plain-text rule identifier: "type(code)" when the
// rule has a type, otherwise just "code". Use this for column-width math.
func ruleIDPlain(r rpconfig.Rule) string {
	if r.Type != "" {
		return r.Type + "(" + r.Code + ")"
	}
	return r.Code
}

// ruleIDStyled returns the styled rule identifier with the type part in blue
// and the code part in the rule color.
func ruleIDStyled(r rpconfig.Rule, vs violationStyles) string {
	if r.Type != "" {
		return vs.typeStyle.Render(r.Type) + vs.label.Render("(") + vs.rule.Render(r.Code) + vs.label.Render(")")
	}
	return vs.rule.Render(r.Code)
}

// styleViolationPath renders a file:line with the directory part dimmed and the
// basename bold, matching the ticketcli comment-list path style.
func styleViolationPath(path string, line int, vs violationStyles) string {
	dir := filepath.Dir(path)
	base := filepath.Base(path)
	lineStr := vs.label.Render(strconv.Itoa(line))
	if dir == "." {
		return vs.header.Render(base) + vs.label.Render(":") + lineStr
	}
	return vs.dirPart.Render(dir+"/") + vs.header.Render(base) + vs.label.Render(":") + lineStr
}

// readViolationContext reads 2 lines of context above and below targetLine from
// file. It tries file as an absolute path first, then as relative to cfgRoot.
// Returns empty slices and an empty string when the file cannot be read.
func readViolationContext(file, cfgRoot string, targetLine int) (above []string, line string, below []string) {
	candidates := []string{file}
	if cfgRoot != "" && !filepath.IsAbs(file) {
		candidates = append(candidates, filepath.Join(cfgRoot, file))
	}

	var fileLines []string
	for _, p := range candidates {
		f, err := os.Open(p)
		if err != nil {
			continue
		}
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			fileLines = append(fileLines, sc.Text())
		}
		f.Close()
		break
	}

	const ctx = 2
	if len(fileLines) == 0 || targetLine < 1 || targetLine > len(fileLines) {
		return nil, "", nil
	}
	line = fileLines[targetLine-1]
	start := targetLine - ctx
	if start < 1 {
		start = 1
	}
	for i := start; i < targetLine; i++ {
		above = append(above, fileLines[i-1])
	}
	end := targetLine + ctx
	if end > len(fileLines) {
		end = len(fileLines)
	}
	for i := targetLine + 1; i <= end; i++ {
		below = append(below, fileLines[i-1])
	}
	return above, line, below
}

// formatViolationOneline renders a violation as a single coloured line:
// [dim dir/][bold file][dim :linenum][dim :] [dim RPT ][cyan type][dim (][red code][dim )] message
// For built-in rule codes the RPT prefix is omitted and just the code is shown.
func formatViolationOneline(v scanner.Violation, displayRoot string, vs violationStyles) string {
	displayPath := terminalPath(relTo(displayRoot, v.File))
	path := styleViolationPath(displayPath, v.Line, vs)
	var keyword string
	if rpconfig.IsBuiltinCode(v.Code) {
		keyword = vs.rule.Render(v.Code)
	} else if v.Type != "" {
		inner := vs.typeStyle.Render(v.Type) + vs.label.Render("(") + vs.rule.Render(v.Code) + vs.label.Render(")")
		keyword = vs.label.Render("RPT ") + inner
	} else {
		keyword = vs.label.Render("RPT(") + vs.rule.Render(v.Code) + vs.label.Render(")")
	}
	return path + vs.label.Render(":") + " " + keyword + " " + v.Message
}

// formatViolationBlock renders a single violation as a ┃-bordered block showing
// the rule, file location, surrounding code context, and message.
func formatViolationBlock(v scanner.Violation, cfg *rpconfig.Config, displayRoot string, vs violationStyles) string {
	var b strings.Builder

	labelVal := func(label, value string) string {
		return vs.label.Render(label) + value
	}

	// Rule line: optional type(code) + short title when available.
	typeName := v.Type
	if r, ok := rpconfig.AllRuleByCode(cfg, v.Code); ok {
		if typeName == "" {
			typeName = r.Type
		}
	}
	var ruleVal string
	if typeName != "" {
		ruleVal = vs.typeStyle.Render(typeName) + vs.label.Render("(") + vs.rule.Render(v.Code) + vs.label.Render(")")
	} else {
		ruleVal = vs.rule.Render(v.Code)
	}
	if r, ok := rpconfig.AllRuleByCode(cfg, v.Code); ok {
		if t := r.ShortTitle(); t != "" {
			ruleVal += "  " + t
		}
	}
	fmt.Fprintf(&b, "%s\n", labelVal("Rule:", "   ")+ruleVal)

	// File line.
	displayPath := terminalPath(relTo(displayRoot, v.File))
	fmt.Fprintf(&b, "%s\n", labelVal("File:", "   ")+styleViolationPath(displayPath, v.Line, vs))

	// Code context.
	above, line, below := readViolationContext(v.File, displayRoot, v.Line)
	if line != "" {
		b.WriteString("\n")
		all := make([]string, 0, len(above)+1+len(below))
		all = append(all, above...)
		all = append(all, line)
		all = append(all, below...)
		targetIdx := len(above)
		startNo := v.Line - len(above)
		gutterW := len(strconv.Itoa(startNo + len(all) - 1))
		for i, l := range all {
			lineNo := startNo + i
			numStr := fmt.Sprintf("%*d", gutterW, lineNo)
			if i == targetIdx {
				fmt.Fprintf(&b, "%s %s  %s\n", vs.target.Render(">"), vs.target.Render(numStr), l)
			} else {
				fmt.Fprintf(&b, "  %s  %s\n", vs.label.Render(numStr), l)
			}
		}
	}

	// Message.
	if v.Message != "" {
		b.WriteString("\n")
		fmt.Fprintf(&b, "%s\n", v.Message)
	}

	// Prefix every line with ┃.
	bar := vs.label.Render("┃") + " "
	raw := strings.TrimRight(b.String(), "\n")
	var out strings.Builder
	for _, l := range strings.Split(raw, "\n") {
		out.WriteString(bar)
		out.WriteString(l)
		out.WriteByte('\n')
	}
	return out.String()
}

// printViolationStats prints a per-rule count table followed by a total row.
// Rules are listed in config order; codes absent from config are appended
// alphabetically. Each row shows the rule code, count, and (when available)
// the first line of the rule description.
func printViolationStats(violations []scanner.Violation, cfg *rpconfig.Config, vs violationStyles) {
	counts := make(map[string]int)
	for _, v := range violations {
		counts[v.Code]++
	}

	// Ordered codes: config order first, then extras alphabetically.
	var codes []string
	seen := make(map[string]bool)
	if cfg != nil {
		for _, r := range cfg.Rules {
			if counts[r.Code] > 0 {
				codes = append(codes, r.Code)
				seen[r.Code] = true
			}
		}
	}
	var extras []string
	for code := range counts {
		if !seen[code] {
			extras = append(extras, code)
		}
	}
	sort.Strings(extras)
	codes = append(codes, extras...)

	// Column widths from plain (unstyled) content.
	codeW := len("total")
	for _, code := range codes {
		if len(code) > codeW {
			codeW = len(code)
		}
	}
	countW := len(strconv.Itoa(len(violations)))

	for _, code := range codes {
		count := counts[code]
		title := ""
		if r, ok := rpconfig.AllRuleByCode(cfg, code); ok {
			title = r.ShortTitle()
		}
		countStr := fmt.Sprintf("%*d", countW, count)
		codePad := strings.Repeat(" ", codeW-len(code))
		if title != "" {
			fmt.Printf("%s  %s%s  %s\n", vs.label.Render(countStr), vs.rule.Render(code), codePad, title)
		} else {
			fmt.Printf("%s  %s\n", vs.label.Render(countStr), vs.rule.Render(code))
		}
	}

	n := len(violations)
	fmt.Printf("\nFound %d problem%s.\n", n, pluralS(n))
}

// cmdCheck scans paths for RPT violations and prints them.
// Exit code: 0 = clean, 1 = violations found, 2 = error.
func cmdCheck(args []string) int {
	fs := flag.NewFlagSet("check", flag.ContinueOnError)
	flagSelect := fs.String("select", "", "run only these checks (comma-separated; default is all)")
	flagExtendSelect := fs.String("extend-select", "", "add checks to the default set (comma-separated)")
	flagConfig := fs.String("config", "", "explicit config file path")
	flagOneline := fs.Bool("oneline", false, "compact one-line output instead of verbose blocks")
	flagStats := fs.Bool("stats", false, "show per-check counts instead of individual problems")
	flagN := fs.Int("n", 0, "show at most N problems (0 = no limit)")
	color := colorAuto
	registerColorFlags(fs, &color)
	fs.Usage = func() {
		fmt.Fprint(os.Stderr, `Usage: rpt check [flags] [path...]

Validate RPT annotations in source files. Reports annotations that are
malformed, reference an unknown scope, or use a mismatched type:

  rpt-syntax         does not match "RPT type(scope): message"
  rpt-unknown-scope  scope is not a rule defined in revparrot.toml
  rpt-type-mismatch  type does not match the rule's declared type

All three run by default; use -select to run a subset. Annotations
suppressed by NORPT or by an [ignore] entry are skipped.

This does NOT list valid annotations — use 'tdb list --prefix RPT'
(optionally --scope <code>) for the inventory of outstanding work items.

Flags:
  --oneline               compact one-line output (default is verbose blocks)
  --stats                 show per-check counts instead of individual problems
  --color                 force color output (alias: --colour)
  --no-color              disable color output (alias: --no-colour)
  -n <count>              show at most N problems (total count still reported)
  -select <checks>        run only these checks (rpt-syntax, rpt-unknown-scope, rpt-type-mismatch)
  -extend-select <checks> add checks to the default set
  -config <path>          explicit config file path

Exit codes:
  0  no problems found
  1  problems found
  2  error
`)
	}
	if err := fs.Parse(args); err != nil {
		return 2
	}

	if *flagN < 0 {
		fmt.Fprintf(os.Stderr, "error: -n must not be negative\n")
		return 2
	}

	selectList := splitComma(*flagSelect)
	extendList := splitComma(*flagExtendSelect)

	paths := fs.Args()
	if len(paths) == 0 {
		cwd, err := os.Getwd()
		if err != nil {
			fmt.Fprintln(os.Stderr, "error:", err)
			return 2
		}
		paths = []string{cwd}
	}

	// Load config so include/exclude/ignore scoping applies. A missing config is
	// not an error: we fall back to scanning everything unfiltered.
	var cfg *rpconfig.Config
	var cfgRoot string
	{
		var err error
		var cfgPath string
		if *flagConfig != "" {
			cfg, err = rpconfig.LoadFromPath(*flagConfig)
			cfgPath = *flagConfig
		} else {
			cfg, cfgPath, err = rpconfig.Load(paths[0])
		}
		if err != nil {
			if !errors.Is(err, rpconfig.ErrNotFound) {
				fmt.Fprintln(os.Stderr, "error loading config:", err)
				return 2
			}
			cfg = nil // not found: scan unfiltered
		} else {
			cfgRoot = configRoot(cfgPath)
		}
	}

	// Resolve which annotation-quality checks to run. All three run by default;
	// -select restricts to the named subset, -extend-select adds to the default.
	// Only the built-in check codes are valid selections.
	allChecks := []string{rpconfig.CodeRPTSyntax, rpconfig.CodeRPTUnknownScope, rpconfig.CodeRPTTypeMismatch}
	activeChecks := make(map[string]bool, len(allChecks))
	if len(selectList) > 0 {
		for _, c := range selectList {
			if !rpconfig.IsBuiltinCode(c) {
				fmt.Fprintf(os.Stderr, "error: check validates only %s; got %q\n", strings.Join(allChecks, ", "), c)
				return 2
			}
			activeChecks[c] = true
		}
	} else {
		for _, c := range allChecks {
			activeChecks[c] = true
		}
	}
	for _, c := range extendList {
		if !rpconfig.IsBuiltinCode(c) {
			fmt.Fprintf(os.Stderr, "error: check validates only %s; got %q\n", strings.Join(allChecks, ", "), c)
			return 2
		}
		activeChecks[c] = true
	}

	// Build the path matcher from config, if any.
	var matcher *rpconfig.Matcher
	if cfg != nil {
		m, err := cfg.NewMatcher()
		if err != nil {
			fmt.Fprintln(os.Stderr, "error in config patterns:", err)
			return 2
		}
		matcher = m
	}

	opts := walkOptions(matcher, cfgRoot)

	// Resolve the file set once so the strict and syntax scans share it without
	// re-walking the tree or re-invoking git. Directories in a git repo expand to
	// git's file list (ignored trees skipped); the cache ensures at most one
	// `git ls-files` per directory.
	targets, err := resolveScanTargets(paths, newScanTargetCache(), opts)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 2
	}

	// Strict scan — collect raw code violations before any filtering so that
	// the full set is available for built-in rule generation and syntax checking.
	// Explicitly named files are always included; per-rule scope and [ignore]
	// still apply to their violations below.
	// Both scans below go through the repo's marker cache when the first path is
	// in a git work tree; outside one, cache is nil and every file is read.
	cache := openMarkerCache(paths[0])
	defer func() { _ = cache.Save() }()
	rawCodeViolations, err := cache.ScanFilesRPT(targets)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error scanning:", err)
		return 2
	}

	// Validate annotations. The strict scan (rawCodeViolations) already reflects
	// the global include/exclude (the walk skips out-of-scope files); an [ignore]
	// entry for a check's code suppresses it. Valid annotations are not reported —
	// that inventory is `tdb list`'s job.
	notIgnored := func(code, file string) bool {
		return matcher == nil || !matcher.Ignored(code, relTo(cfgRoot, file))
	}

	var violations []scanner.Violation

	// rpt-unknown-scope: well-formed annotations whose scope isn't a config rule.
	if activeChecks[rpconfig.CodeRPTUnknownScope] && cfg != nil {
		for _, v := range rawCodeViolations {
			if rpconfig.IsBuiltinCode(v.Code) {
				continue
			}
			if _, ok := cfg.RuleByCode(v.Code); ok {
				continue
			}
			if !notIgnored(rpconfig.CodeRPTUnknownScope, v.File) {
				continue
			}
			violations = append(violations, scanner.Violation{
				File:    v.File,
				Line:    v.Line,
				Code:    rpconfig.CodeRPTUnknownScope,
				Message: fmt.Sprintf("unknown scope %q", v.Code),
			})
		}
	}

	// rpt-type-mismatch: annotation type differs from the rule's declared type.
	if activeChecks[rpconfig.CodeRPTTypeMismatch] && cfg != nil {
		for _, v := range rawCodeViolations {
			if rpconfig.IsBuiltinCode(v.Code) || v.Type == "" {
				continue
			}
			r, ok := cfg.RuleByCode(v.Code)
			if !ok || r.Type == "" || strings.EqualFold(v.Type, r.Type) {
				continue
			}
			if !notIgnored(rpconfig.CodeRPTTypeMismatch, v.File) {
				continue
			}
			violations = append(violations, scanner.Violation{
				File:    v.File,
				Line:    v.Line,
				Code:    rpconfig.CodeRPTTypeMismatch,
				Message: fmt.Sprintf("type %q does not match rule type %q", v.Type, r.Type),
			})
		}
	}

	// rpt-syntax: loose scan to find malformed RPT annotations not caught by the
	// strict scanner. Subtract the strict-scan locations to avoid double-reporting.
	if activeChecks[rpconfig.CodeRPTSyntax] {
		strictSet := make(map[fileLineKey]int, len(rawCodeViolations))
		for _, v := range rawCodeViolations {
			strictSet[fileLineKey{v.File, v.Line}]++
		}
		syntaxViols, syntaxErr := gatherSyntaxViolations(cache, targets, strictSet, matcher, cfgRoot)
		if syntaxErr != nil {
			fmt.Fprintln(os.Stderr, "error scanning for syntax violations:", syntaxErr)
			return 2
		}
		violations = append(violations, syntaxViols...)
	}

	n := len(violations)
	if n == 0 {
		fmt.Println("No problems found.")
		return 0
	}

	// Prefer cfgRoot for relative paths; fall back to cwd so absolute paths
	// are never shown when a reasonable anchor is available.
	displayRoot := cfgRoot
	if displayRoot == "" {
		displayRoot, _ = os.Getwd()
	}

	vs := defaultViolationStyles(color)
	if *flagStats {
		printViolationStats(violations, cfg, vs)
		return 1
	}

	renderN := n
	if *flagN > 0 && *flagN < n {
		renderN = *flagN
	}

	if *flagOneline {
		for _, v := range violations[:renderN] {
			fmt.Println(formatViolationOneline(v, displayRoot, vs))
		}
	} else {
		for i, v := range violations[:renderN] {
			if i > 0 {
				fmt.Println()
			}
			fmt.Print(formatViolationBlock(v, cfg, displayRoot, vs))
		}
	}

	fmt.Printf("\n%s\n", violationSummary(renderN, n))
	return 1
}

// violationSummary returns the summary line for check output. When fewer
// problems are rendered than total (due to -n), it says "Showing R of N"
// instead of "Found N".
func violationSummary(rendered, total int) string {
	if rendered < total {
		return fmt.Sprintf("Showing %d of %d problem%s.", rendered, total, pluralS(total))
	}
	return fmt.Sprintf("Found %d problem%s.", total, pluralS(total))
}

// cmdRules lists rules from rpconfig, including any selected built-in rules.
// Exit code: 0 = ok, 2 = error.
func cmdRules(args []string) int {
	fs := flag.NewFlagSet("rules", flag.ContinueOnError)
	flagSelect := fs.String("select", "", "show only these rule codes (comma-separated)")
	flagExtendSelect := fs.String("extend-select", "", "show these codes in addition to config rules (comma-separated)")
	flagConfig := fs.String("config", "", "explicit config file path")
	flagType := fs.String("type", "", "filter to a specific type")
	fs.Usage = func() {
		fmt.Fprint(os.Stderr, `Usage: rpt rules [flags]

List rules defined in revparrot.toml plus any selected built-in rules.

Flags:
  -select <codes>         show only these rule codes (comma-separated)
  -extend-select <codes>  show built-in rules in addition to config rules
  -type <name>            filter to a specific type
  -config <path>          explicit config file path
`)
	}
	if err := fs.Parse(args); err != nil {
		return 2
	}

	selectList := splitComma(*flagSelect)
	extendList := splitComma(*flagExtendSelect)

	// Load config. Without any selection flags, a missing config is an error.
	var cfg *rpconfig.Config
	{
		var err error
		if *flagConfig != "" {
			cfg, err = rpconfig.LoadFromPath(*flagConfig)
		} else {
			cwd, werr := os.Getwd()
			if werr != nil {
				fmt.Fprintln(os.Stderr, "error:", werr)
				return 2
			}
			cfg, _, err = rpconfig.Load(cwd)
		}
		if err != nil {
			if errors.Is(err, rpconfig.ErrNotFound) {
				if len(selectList) == 0 && len(extendList) == 0 {
					fmt.Fprintln(os.Stderr, "no revparrot.toml found")
					return 2
				}
				cfg = nil // no config but selection specified: only built-in rules
			} else {
				fmt.Fprintln(os.Stderr, "error:", err)
				return 2
			}
		}
	}

	// Build the list of rules to display.
	// With -select: show only those rules.
	// Without -select: show all config rules (enabled + disabled) plus -extend-select additions.
	var displayRules []rpconfig.Rule
	if len(selectList) > 0 {
		for _, code := range selectList {
			r, ok := rpconfig.AllRuleByCode(cfg, code)
			if !ok {
				fmt.Fprintf(os.Stderr, "error: unknown rule code: %q\n", code)
				return 2
			}
			displayRules = append(displayRules, r)
		}
	} else if cfg != nil {
		displayRules = append(displayRules, cfg.Rules...)
	}
	for _, code := range extendList {
		r, ok := rpconfig.AllRuleByCode(cfg, code)
		if !ok {
			fmt.Fprintf(os.Stderr, "error: unknown rule code: %q\n", code)
			return 2
		}
		dup := false
		for _, x := range displayRules {
			if x.Code == code {
				dup = true
				break
			}
		}
		if !dup {
			displayRules = append(displayRules, r)
		}
	}

	if len(displayRules) == 0 {
		fmt.Println("No rules defined.")
		return 0
	}

	vs := defaultViolationStyles(colorAuto)

	maxID := 0
	for _, r := range displayRules {
		if w := len(ruleIDPlain(r)); w > maxID {
			maxID = w
		}
	}

	for _, r := range displayRules {
		if *flagType != "" && !strings.EqualFold(r.Type, *flagType) {
			continue
		}
		var status string
		if rpconfig.IsBuiltinCode(r.Code) {
			status = "builtin"
		} else if r.IsEnabled() {
			status = "enabled"
		} else {
			status = "disabled"
		}
		includes := strings.Join(r.Include, ", ")
		if includes == "" {
			includes = "(all files)"
		}
		id := ruleIDPlain(r)
		pad := strings.Repeat(" ", maxID-len(id))
		line := fmt.Sprintf("%s%s  %-8s  %s", ruleIDStyled(r, vs), pad, status, filepath.ToSlash(includes))
		if hint := orchestrationHint(r); hint != "" {
			line += "  " + vs.label.Render(hint)
		}
		fmt.Println(line)
	}
	return 0
}

// orchestrationHint renders a rule's advisory model/effort metadata as a compact
// "model=… effort=…" suffix, or "" when neither is set.
func orchestrationHint(r rpconfig.Rule) string {
	var parts []string
	if r.Model != "" {
		parts = append(parts, "model="+r.Model)
	}
	if r.Effort != "" {
		parts = append(parts, "effort="+r.Effort)
	}
	return strings.Join(parts, " ")
}

// cmdDiff shows, for each active rule, which files touched by the specified
// diff fall within that rule's scope, together with the rule description.
// Rules with no matching files are omitted. Designed as a scoping tool for an
// LLM agent: the agent reads the output to learn what to check and where.
// Exit code: 0 = ok, 2 = error.
func cmdDiff(args []string) int {
	fs := flag.NewFlagSet("diff", flag.ContinueOnError)
	flagSelect := fs.String("select", "", "show only these rule codes (comma-separated; replaces config rules)")
	flagExtendSelect := fs.String("extend-select", "", "add rule codes to the active set (comma-separated)")
	flagType := fs.String("type", "", "filter to a specific type")
	flagConfig := fs.String("config", "", "explicit config file path")
	flagAll := fs.Bool("a", false, "include untracked files (working-tree mode only)")
	flagCached := fs.Bool("cached", false, "show staged changes only (alias: --staged)")
	fs.Bool("staged", false, "alias for --cached") // handled below via Lookup
	fs.Usage = func() {
		fmt.Fprint(os.Stderr, `Usage: rpt diff [flags] [ref...]

Show rules and their in-scope files touched by the given diff.

For each active rule, lists the matching files together with the rule
description so an agent knows what to check. Rules with no matching
files are omitted.

Diff sources (pick one):
  rpt diff                  working-tree changes vs HEAD (staged + unstaged)
  rpt diff -a               same, plus untracked files
  rpt diff --cached         staged changes only
  rpt diff <ref>            working tree vs ref  (git diff <ref>)
  rpt diff <ref1> <ref2>    between two refs     (git diff <ref1> <ref2>)

Flags:
  -a                      include untracked files (working-tree mode only)
  --cached                staged changes only
  -select <codes>         show only these rule codes (replaces config rules)
  -extend-select <codes>  add rule codes to the active set
  -type <name>            filter to a specific type
  -config <path>          explicit config file path

Exit codes:
  0  ok
  2  error
`)
	}
	if err := fs.Parse(args); err != nil {
		return 2
	}

	// --staged is an alias for --cached.
	if f := fs.Lookup("staged"); f != nil && f.Value.String() == "true" {
		*flagCached = true
	}

	refs := fs.Args()

	// Validate flag/ref combinations.
	if *flagAll && *flagCached {
		fmt.Fprintln(os.Stderr, "error: -a and --cached cannot be used together")
		return 2
	}
	if *flagAll && len(refs) > 0 {
		fmt.Fprintln(os.Stderr, "error: -a is only valid for working-tree mode (no refs)")
		return 2
	}
	if *flagCached && len(refs) > 0 {
		fmt.Fprintln(os.Stderr, "error: --cached cannot be used with ref arguments")
		return 2
	}
	if len(refs) > 2 {
		fmt.Fprintf(os.Stderr, "error: diff accepts at most 2 refs, got %d\n", len(refs))
		return 2
	}

	selectList := splitComma(*flagSelect)
	extendList := splitComma(*flagExtendSelect)

	// Load config. Without selection flags, a missing config is an error.
	var cfg *rpconfig.Config
	var cfgRoot string
	{
		var err error
		var cfgPath string
		if *flagConfig != "" {
			cfg, err = rpconfig.LoadFromPath(*flagConfig)
			cfgPath = *flagConfig
		} else {
			cwd, werr := os.Getwd()
			if werr != nil {
				fmt.Fprintln(os.Stderr, "error:", werr)
				return 2
			}
			cfg, cfgPath, err = rpconfig.Load(cwd)
		}
		if err != nil {
			if errors.Is(err, rpconfig.ErrNotFound) {
				if len(selectList) == 0 && len(extendList) == 0 {
					fmt.Fprintln(os.Stderr, "no revparrot.toml found")
					return 2
				}
				cfg = nil
			} else {
				fmt.Fprintln(os.Stderr, "error loading config:", err)
				return 2
			}
		} else {
			cfgRoot = configRoot(cfgPath)
		}
	}

	activeRules, err := rpconfig.ResolveRuleset(cfg, selectList, extendList)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 2
	}
	// When no selection is given and cfg is nil we error above; when cfg is
	// non-nil with no selection, activeRules = cfg.ActiveRules() (may be empty).
	if len(activeRules) == 0 {
		fmt.Println("No active rules.")
		return 0
	}

	var matcher *rpconfig.Matcher
	if cfg != nil {
		matcher, err = cfg.NewMatcher()
		if err != nil {
			fmt.Fprintln(os.Stderr, "error:", err)
			return 2
		}
	}

	gitRoot, err := gitTopLevel()
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 2
	}

	diffFiles, err := diffedFiles(gitRoot, refs, false, *flagCached, *flagAll)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error getting diff files:", err)
		return 2
	}

	vs := defaultViolationStyles(colorAuto)
	groups := ruleFileGroups(activeRules, diffFiles, matcher, cfgRoot, *flagType)
	printRuleFileGroups(os.Stdout, groups, vs)
	if len(groups) == 0 {
		fmt.Println("No rules have files in scope for the current diff.")
	}
	return 0
}

// ruleFileGroup pairs a rule with the in-scope files that fall under it.
type ruleFileGroup struct {
	rule  rpconfig.Rule
	files []string
}

// ruleFileGroups returns, for each rule (optionally filtered by type), the
// subset of files that fall within the rule's scope, preserving the input file
// order. Rules with no matching files are omitted. Shared by `rpt diff`,
// `rpt show`, and `rpt ls`.
func ruleFileGroups(rules []rpconfig.Rule, files []string, matcher *rpconfig.Matcher, cfgRoot, typeFilter string) []ruleFileGroup {
	// Precompute each file's config-root-relative path and global-scope result
	// once. Both are rule-independent, so recomputing them inside the per-rule
	// loop (which is O(rules × files)) is wasted work on large trees.
	rels := make([]string, len(files))
	inScope := make([]bool, len(files))
	for i, f := range files {
		rels[i] = relTo(cfgRoot, f)
		inScope[i] = matcher == nil || matcher.InScope(rels[i])
	}

	var groups []ruleFileGroup
	for _, r := range rules {
		if typeFilter != "" && !strings.EqualFold(r.Type, typeFilter) {
			continue
		}
		var matching []string
		for i, rel := range rels {
			if inScope[i] && ruleAppliesInScope(r, rel, matcher) {
				matching = append(matching, rel)
			}
		}
		if len(matching) == 0 {
			continue
		}
		groups = append(groups, ruleFileGroup{rule: r, files: matching})
	}
	return groups
}

// printRuleFileGroups renders rule/file groups in the human-readable form shared
// by `rpt diff`, `rpt show`, and `rpt ls`.
func printRuleFileGroups(w io.Writer, groups []ruleFileGroup, vs violationStyles) {
	for i, g := range groups {
		if i > 0 {
			fmt.Fprintln(w)
		}
		fmt.Fprintf(w, "Rule: %s\n", ruleIDStyled(g.rule, vs))
		fmt.Fprintln(w, "Files:")
		for _, f := range g.files {
			fmt.Fprintf(w, "  %s\n", terminalPath(f))
		}
		desc := strings.TrimSpace(g.rule.Description)
		if desc == "" {
			desc = "(no description)"
		}
		lines := strings.Split(desc, "\n")
		if len(lines) == 1 {
			fmt.Fprintf(w, "Check: %s\n", lines[0])
		} else {
			fmt.Fprintln(w, "Check:")
			for _, l := range lines {
				fmt.Fprintf(w, "  %s\n", l)
			}
		}
	}
}

// cmdShow lists rules and their in-scope files changed in a single commit.
// Exit code: 0 = ok, 2 = error.
func cmdShow(args []string) int {
	fs := flag.NewFlagSet("show", flag.ContinueOnError)
	flagSelect := fs.String("select", "", "show only these rule codes (comma-separated; replaces config rules)")
	flagExtendSelect := fs.String("extend-select", "", "add rule codes to the active set (comma-separated)")
	flagType := fs.String("type", "", "filter to a specific type")
	flagConfig := fs.String("config", "", "explicit config file path")
	fs.Usage = func() {
		fmt.Fprint(os.Stderr, `Usage: rpt show [flags] [ref]

Show rules and their in-scope files changed in a single commit.

Defaults to HEAD. Pass a ref to inspect a specific commit.

Flags:
  -select <codes>         show only these rule codes (replaces config rules)
  -extend-select <codes>  add rule codes to the active set
  -type <name>            filter to a specific type
  -config <path>          explicit config file path

Exit codes:
  0  ok
  2  error
`)
	}
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 1 {
		fmt.Fprintf(os.Stderr, "error: show accepts at most 1 ref, got %d\n", fs.NArg())
		return 2
	}

	selectList := splitComma(*flagSelect)
	extendList := splitComma(*flagExtendSelect)

	// Load config. Without selection flags, a missing config is an error.
	var cfg *rpconfig.Config
	var cfgRoot string
	{
		var err error
		var cfgPath string
		if *flagConfig != "" {
			cfg, err = rpconfig.LoadFromPath(*flagConfig)
			cfgPath = *flagConfig
		} else {
			cwd, werr := os.Getwd()
			if werr != nil {
				fmt.Fprintln(os.Stderr, "error:", werr)
				return 2
			}
			cfg, cfgPath, err = rpconfig.Load(cwd)
		}
		if err != nil {
			if errors.Is(err, rpconfig.ErrNotFound) {
				if len(selectList) == 0 && len(extendList) == 0 {
					fmt.Fprintln(os.Stderr, "no revparrot.toml found")
					return 2
				}
				cfg = nil
			} else {
				fmt.Fprintln(os.Stderr, "error loading config:", err)
				return 2
			}
		} else {
			cfgRoot = configRoot(cfgPath)
		}
	}

	activeRules, err := rpconfig.ResolveRuleset(cfg, selectList, extendList)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 2
	}
	if len(activeRules) == 0 {
		fmt.Println("No active rules.")
		return 0
	}

	var matcher *rpconfig.Matcher
	if cfg != nil {
		matcher, err = cfg.NewMatcher()
		if err != nil {
			fmt.Fprintln(os.Stderr, "error:", err)
			return 2
		}
	}

	gitRoot, err := gitTopLevel()
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 2
	}

	diffFiles, err := diffedFiles(gitRoot, fs.Args(), true, false, false)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error getting diff files:", err)
		return 2
	}

	vs := defaultViolationStyles(colorAuto)
	groups := ruleFileGroups(activeRules, diffFiles, matcher, cfgRoot, *flagType)
	printRuleFileGroups(os.Stdout, groups, vs)
	if len(groups) == 0 {
		fmt.Println("No rules have files in scope for the current commit.")
	}
	return 0
}

// cmdLs lists, for each active rule, the in-scope files currently present in
// the working tree (or under the given paths). It is the whole-tree analogue of
// `rpt diff`: a scoping tool that tells an agent what to review and where,
// independent of any diff. Exit code: 0 = ok, 2 = error.
func cmdLs(args []string) int {
	fs := flag.NewFlagSet("ls", flag.ContinueOnError)
	flagSelect := fs.String("select", "", "show only these rule codes (comma-separated; replaces config rules)")
	flagExtendSelect := fs.String("extend-select", "", "add rule codes to the active set (comma-separated)")
	flagType := fs.String("type", "", "filter to a specific type")
	flagConfig := fs.String("config", "", "explicit config file path")
	flagJSON := fs.Bool("json", false, "machine-readable JSON output")
	color := colorAuto
	registerColorFlags(fs, &color)
	fs.Usage = func() {
		fmt.Fprint(os.Stderr, `Usage: rpt ls [flags] [path...]

List, for each active rule, the in-scope files in the working tree.

Unlike 'rpt diff'/'rpt show', this is not tied to a diff: it walks the whole
working tree (honouring revparrot.toml include/exclude), or only the given
paths, and reports every file each rule applies to. Rules with no in-scope
files are omitted.

With no paths, the tree is walked from the revparrot.toml directory. Pass
paths (files or directories) to restrict the listing to a specific set.

Flags:
  --json                  machine-readable JSON output
  -select <codes>         show only these rule codes (replaces config rules)
  -extend-select <codes>  add rule codes to the active set
  -type <name>            filter to a specific type
  -config <path>          explicit config file path
  --color                 force color output (alias: --colour)
  --no-color              disable color output (alias: --no-colour)

Exit codes:
  0  ok
  2  error
`)
	}
	if err := fs.Parse(args); err != nil {
		return 2
	}

	paths := fs.Args()
	selectList := splitComma(*flagSelect)
	extendList := splitComma(*flagExtendSelect)

	// Load config. Without selection flags, a missing config is an error (same
	// policy as `rpt diff`).
	var cfg *rpconfig.Config
	var cfgRoot string
	{
		var err error
		var cfgPath string
		if *flagConfig != "" {
			cfg, err = rpconfig.LoadFromPath(*flagConfig)
			cfgPath = *flagConfig
		} else {
			cwd, werr := os.Getwd()
			if werr != nil {
				fmt.Fprintln(os.Stderr, "error:", werr)
				return 2
			}
			cfg, cfgPath, err = rpconfig.Load(cwd)
		}
		if err != nil {
			if errors.Is(err, rpconfig.ErrNotFound) {
				if len(selectList) == 0 && len(extendList) == 0 {
					fmt.Fprintln(os.Stderr, "no revparrot.toml found")
					return 2
				}
				cfg = nil
			} else {
				fmt.Fprintln(os.Stderr, "error loading config:", err)
				return 2
			}
		} else {
			cfgRoot = configRoot(cfgPath)
		}
	}

	activeRules, err := rpconfig.ResolveRuleset(cfg, selectList, extendList)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 2
	}

	var matcher *rpconfig.Matcher
	if cfg != nil {
		matcher, err = cfg.NewMatcher()
		if err != nil {
			fmt.Fprintln(os.Stderr, "error:", err)
			return 2
		}
	}

	var groups []ruleFileGroup
	if len(activeRules) > 0 {
		// Walk from the config directory when we have one, else the cwd.
		walkRoot := cfgRoot
		if walkRoot == "" {
			cwd, werr := os.Getwd()
			if werr != nil {
				fmt.Fprintln(os.Stderr, "error:", werr)
				return 2
			}
			walkRoot = cwd
		}
		files, ferr := lsCandidateFiles(walkRoot, paths, matcher)
		if ferr != nil {
			fmt.Fprintln(os.Stderr, "error:", ferr)
			return 2
		}
		groups = ruleFileGroups(activeRules, files, matcher, cfgRoot, *flagType)
	}

	if *flagJSON {
		return printLsJSON(os.Stdout, cfgRoot, groups)
	}
	if len(activeRules) == 0 {
		fmt.Println("No active rules.")
		return 0
	}
	printRuleFileGroups(os.Stdout, groups, defaultViolationStyles(color))
	if len(groups) == 0 {
		fmt.Println("No rules have files in scope.")
	}
	return 0
}

// lsCandidateFiles returns the absolute paths of files to consider for `rpt ls`.
// With no paths it lists root; with paths, each directory is listed and each
// named file included directly. Directories inside a git work tree expand to
// git's file list (git-ignored trees skipped) via resolveScanTargets, matching
// `rpt check`; directories outside a repo fall back to a filesystem walk. The
// matcher's global scope prunes discovered files (named files bypass it).
// Results are deduplicated and sorted.
func lsCandidateFiles(root string, paths []string, matcher *rpconfig.Matcher) ([]string, error) {
	opts := walkOptions(matcher, root)

	// Default to the walk root when no paths are given. Resolve every target to
	// an absolute path so git's per-directory listing and the later relTo
	// conversions stay consistent.
	targets := paths
	if len(targets) == 0 {
		targets = []string{root}
	} else {
		targets = make([]string, len(paths))
		for i, p := range paths {
			abs, err := filepath.Abs(p)
			if err != nil {
				return nil, err
			}
			targets[i] = abs
		}
	}

	files, err := resolveScanTargets(targets, newScanTargetCache(), opts)
	if err != nil {
		return nil, err
	}

	// A file may be reachable via more than one target; deduplicate and sort.
	seen := make(map[string]bool, len(files))
	out := make([]string, 0, len(files))
	for _, f := range files {
		if !seen[f] {
			seen[f] = true
			out = append(out, f)
		}
	}
	sort.Strings(out)
	return out, nil
}

// lsJSONRule is the JSON encoding of a rule and its in-scope files.
type lsJSONRule struct {
	Code        string   `json:"code"`
	Type        string   `json:"type,omitempty"`
	Title       string   `json:"title,omitempty"`
	Description string   `json:"description,omitempty"`
	Model       string   `json:"model,omitempty"`
	Effort      string   `json:"effort,omitempty"`
	Files       []string `json:"files"`
}

// lsJSONOutput is the top-level `rpt ls --json` document: rule-centric, each
// rule carrying its metadata and the files it applies to.
type lsJSONOutput struct {
	Root  string       `json:"root"`
	Rules []lsJSONRule `json:"rules"`
}

// lsOutput builds the rule-centric JSON document from rule/file groups.
func lsOutput(root string, groups []ruleFileGroup) lsJSONOutput {
	out := lsJSONOutput{Root: root, Rules: []lsJSONRule{}}
	for _, g := range groups {
		files := g.files
		if files == nil {
			files = []string{}
		}
		out.Rules = append(out.Rules, lsJSONRule{
			Code:        g.rule.Code,
			Type:        g.rule.Type,
			Title:       g.rule.Title,
			Description: strings.TrimSpace(g.rule.Description),
			Model:       g.rule.Model,
			Effort:      g.rule.Effort,
			Files:       files,
		})
	}
	return out
}

// printLsJSON writes the rule-centric JSON document to w.
func printLsJSON(w io.Writer, root string, groups []ruleFileGroup) int {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	if err := enc.Encode(lsOutput(root, groups)); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 2
	}
	return 0
}

// gitTopLevel returns the absolute path of the git repository root, found from
// the current working directory.
func gitTopLevel() (string, error) {
	out, err := gitCmd("", "rev-parse", "--show-toplevel").Output()
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			return "", fmt.Errorf("git rev-parse: %s", strings.TrimSpace(string(exitErr.Stderr)))
		}
		return "", fmt.Errorf("git rev-parse: %w", err)
	}
	return strings.TrimSpace(string(out)), nil
}

// diffedFiles returns the absolute paths of files touched by the requested
// diff. The source is determined by the combination of flags and refs:
//
//   - showMode=true: files changed in the given commit (git diff-tree); refs[0]
//     is the commit (default HEAD).
//   - cached=true: staged changes only (git diff --cached).
//   - len(refs)>0: diff between working tree and ref, or between two refs
//     (git diff refs...).
//   - default (no refs, not cached, not show): staged+unstaged vs HEAD
//     (git diff HEAD); includeUntracked appends ls-files --others output.
func diffedFiles(gitRoot string, refs []string, showMode, cached, includeUntracked bool) ([]string, error) {
	var files []string
	seen := make(map[string]bool)

	// gitRoot is the work tree the caller's environment resolves to
	// (gitTopLevel runs with it), so these commands keep that environment
	// rather than stripping it as gitCmd does for a pinned directory: a
	// GIT_DIR and GIT_WORK_TREE the user set may name two different places,
	// and a pre-commit hook for `git commit -a` or `git commit <paths>`
	// points GIT_INDEX_FILE at a temporary index holding the pending commit.
	// Relative values are made absolute against the current directory,
	// where git would have resolved them, since -C changes directory first.
	env := inheritedRepoEnv()
	git := func(args ...string) *exec.Cmd {
		cmd := gitCmd(gitRoot, args...)
		cmd.Env = env
		return cmd
	}

	// Every listing is read with -z, so a path git would quote under
	// core.quotePath (non-ASCII, quotes, control characters) keeps its name.
	addOutput := func(out []byte) {
		for _, rel := range gitls.Parse(out) {
			abs := filepath.Clean(filepath.Join(gitRoot, rel))
			if !seen[abs] {
				seen[abs] = true
				files = append(files, abs)
			}
		}
	}

	gitErr := func(cmd string, err error) error {
		if exitErr, ok := err.(*exec.ExitError); ok && len(exitErr.Stderr) > 0 {
			return fmt.Errorf("%s: %s", cmd, strings.TrimSpace(string(exitErr.Stderr)))
		}
		return fmt.Errorf("%s: %w", cmd, err)
	}

	switch {
	case showMode:
		// Single-commit mode: list files changed in the commit.
		// git diff-tree is more reliable than git show --name-only since it
		// never outputs the commit message. --root lists a root commit's
		// files against the empty tree; without it diff-tree prints nothing.
		ref := "HEAD"
		if len(refs) == 1 {
			ref = refs[0]
		}
		out, err := git("diff-tree", "--no-commit-id", "-r", "--root", "--name-only", "-z", ref).Output()
		if err != nil {
			return nil, gitErr("git diff-tree", err)
		}
		addOutput(out)

	case cached:
		out, err := git("diff", "--name-only", "-z", "--cached").Output()
		if err != nil {
			return nil, gitErr("git diff --cached", err)
		}
		addOutput(out)

	case len(refs) > 0:
		// Explicit ref(s): pass through to git diff.
		gitArgs := append([]string{"diff", "--name-only", "-z"}, refs...)
		out, err := git(gitArgs...).Output()
		if err != nil {
			return nil, gitErr("git diff", err)
		}
		addOutput(out)

	default:
		// Working-tree mode: staged + unstaged vs HEAD. With no commit yet
		// (an unborn HEAD) there is nothing to diff against, so list what is
		// staged: git diff --cached compares the index with the empty tree.
		// rev-parse -q --verify exits 1 for a missing HEAD; any other
		// failure is an error, not an unborn repo.
		args := []string{"diff", "--name-only", "-z", "HEAD"}
		if err := git("rev-parse", "-q", "--verify", "HEAD^{commit}").Run(); err != nil {
			var exitErr *exec.ExitError
			if !errors.As(err, &exitErr) || exitErr.ExitCode() != 1 {
				return nil, gitErr("git rev-parse HEAD", err)
			}
			args = []string{"diff", "--name-only", "-z", "--cached"}
		}
		out, err := git(args...).Output()
		if err != nil {
			return nil, gitErr("git diff", err)
		}
		addOutput(out)

		if includeUntracked {
			out, err = git("ls-files", "-z", "--others", "--exclude-standard").Output()
			if err != nil {
				return nil, gitErr("git ls-files", err)
			}
			addOutput(out)
		}
	}

	return files, nil
}

// repoPathVars are the repo-location variables that hold a single path git
// resolves against its working directory.
var repoPathVars = []string{
	"GIT_DIR", "GIT_WORK_TREE", "GIT_COMMON_DIR", "GIT_INDEX_FILE",
	"GIT_OBJECT_DIRECTORY", "GIT_GRAFT_FILE", "GIT_SHALLOW_FILE",
}

// inheritedRepoEnv returns the inherited environment for a git command that
// runs with -C against the repository that environment selects. Each of
// repoPathVars holding a relative path is made absolute against the current
// directory, so the -C doesn't change what it names.
func inheritedRepoEnv() []string {
	env := os.Environ()
	for i, e := range env {
		name, val, ok := strings.Cut(e, "=")
		if !ok || val == "" || filepath.IsAbs(val) || !slices.Contains(repoPathVars, name) {
			continue
		}
		if abs, err := filepath.Abs(val); err == nil {
			env[i] = name + "=" + abs
		}
	}
	// A GIT_WORK_TREE without GIT_DIR uses the repository discovered from the
	// current directory; after -C <work tree> git would discover the work
	// tree's own instead, so pin the one found here.
	if os.Getenv("GIT_WORK_TREE") != "" && os.Getenv("GIT_DIR") == "" {
		cmd := exec.Command("git", "rev-parse", "--absolute-git-dir")
		if out, err := cmd.Output(); err == nil {
			env = append(env, "GIT_DIR="+strings.TrimSuffix(string(out), "\n"))
		}
	}
	return env
}

// gitCmd returns a git command, run as git -C dir when dir is set. Its
// environment comes from gitenv.For: a command pinned to a directory drops the
// inherited repo-location variables (GIT_DIR, GIT_COMMON_DIR, ...), so a hook's
// or a linked worktree's values cannot send it to another repository; one run
// in the current directory honours a GIT_DIR the user set, as git would.
func gitCmd(dir string, args ...string) *exec.Cmd {
	if dir != "" {
		args = append([]string{"-C", dir}, args...)
	}
	cmd := exec.Command("git", args...)
	cmd.Env = gitenv.For(dir)
	return cmd
}

// configRoot returns the absolute directory of the config file at cfgPath.
// Include and exclude globs are matched against paths relative to it, and the
// scanned paths are absolute, so a relative root (from a relative -config)
// would make every relative path fail and drop every file from scope.
func configRoot(cfgPath string) string {
	dir := filepath.Dir(cfgPath)
	if abs, err := filepath.Abs(dir); err == nil {
		return abs
	}
	return dir
}

// walkOptions builds scanner walk predicates from the matcher. Version-control
// directories are always pruned. When a matcher is present, files outside the
// global include/exclude scope are skipped during directory walks.
func walkOptions(matcher *rpconfig.Matcher, root string) scanner.WalkOptions {
	keepDir := func(p string) bool {
		switch filepath.Base(p) {
		case ".git", ".hg", ".svn":
			return false
		}
		return true
	}
	if matcher == nil {
		return scanner.WalkOptions{KeepDir: keepDir}
	}
	return scanner.WalkOptions{
		KeepDir: keepDir,
		KeepFile: func(p string) bool {
			return matcher.InScope(relTo(root, p))
		},
	}
}

// scanTargetCache memoizes the git-known file list per directory so a single rpt
// invocation shells out to `git ls-files` at most once per directory, even when
// several scan passes (strict, syntax) consume the same targets.
type scanTargetCache struct {
	dirs map[string][]string // dir -> absolute paths (nil = dir is not in a git repo)
}

func newScanTargetCache() *scanTargetCache {
	return &scanTargetCache{dirs: map[string][]string{}}
}

// gitFilesUnder returns the absolute paths of files git tracks or would track
// under dir (tracked + untracked, ignored excluded) and whether dir is inside a
// git work tree. Results are cached per dir; ok=false signals the caller to fall
// back to a filesystem walk.
func (c *scanTargetCache) gitFilesUnder(dir string) (files []string, ok bool) {
	if cached, seen := c.dirs[dir]; seen {
		return cached, cached != nil
	}
	out, err := gitCmd(dir, "ls-files", "-z", "--cached", "--others", "--exclude-standard").Output()
	if err != nil {
		c.dirs[dir] = nil // not a git repo (or git failed): remember to fall back
		return nil, false
	}
	// -z keeps a quoted path's real name and Parse lists a conflicted path
	// once, not once per index stage. A tracked path missing from the working
	// tree (deleted without staging, outside a sparse checkout), and one that
	// is not a regular file, is left out: there is nothing to scan or review.
	abs := []string{} // non-nil so an empty git repo is cached as "git, no files"
	for _, rel := range gitls.Parse(out) {
		if p := filepath.Join(dir, rel); gitls.Present(p) {
			abs = append(abs, p)
		}
	}
	c.dirs[dir] = abs
	return abs, true
}

// resolveScanTargets returns the absolute paths of files to scan for the given
// check paths, resolved once so multiple scan passes reuse the result. A
// directory inside a git repo expands to git's file list (ignored trees skipped);
// a directory outside a repo falls back to a filesystem walk. Explicitly named
// files are always included, matching prior behaviour where a named file is
// scanned regardless of scope. Scope filtering (opts.KeepFile) applies only to
// files discovered under a directory.
func resolveScanTargets(paths []string, cache *scanTargetCache, opts scanner.WalkOptions) ([]string, error) {
	var out []string
	for _, path := range paths {
		info, err := os.Stat(path)
		if err != nil {
			return nil, err
		}
		if !info.IsDir() {
			out = append(out, path)
			continue
		}
		if files, ok := cache.gitFilesUnder(path); ok {
			for _, f := range files {
				if opts.KeepFile == nil || opts.KeepFile(f) {
					out = append(out, f)
				}
			}
			continue
		}
		walked, err := walkScanTargets(path, opts)
		if err != nil {
			return nil, err
		}
		out = append(out, walked...)
	}
	return out, nil
}

// walkScanTargets walks dir and returns the files that pass opts, pruning
// directories rejected by opts.KeepDir. It is the fallback for directories that
// are not inside a git work tree.
func walkScanTargets(dir string, opts scanner.WalkOptions) ([]string, error) {
	var out []string
	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if opts.KeepDir != nil && !opts.KeepDir(path) {
				return filepath.SkipDir
			}
			return nil
		}
		if opts.KeepFile != nil && !opts.KeepFile(path) {
			return nil
		}
		out = append(out, path)
		return nil
	})
	return out, err
}

// relTo returns path relative to root, using forward slashes. It falls back to
// the original path if a relative path cannot be computed.
func relTo(root, path string) string {
	if root == "" {
		return filepath.ToSlash(path)
	}
	if r, err := filepath.Abs(root); err == nil {
		root = r
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return filepath.ToSlash(path)
	}
	rel, err := filepath.Rel(root, abs)
	if err != nil {
		return filepath.ToSlash(path)
	}
	// A path that seems to lie outside root may reach it through a symlink:
	// a -config path through a directory link, or a root under /tmp on macOS
	// (a link to /private/tmp) against paths git printed resolved. Compare
	// the resolved root with the resolved directory of path (not path
	// itself, so a symlinked file keeps its own name). The directory may be
	// gone (a path from history that the checkout no longer has), so it is
	// resolved through its deepest existing ancestor.
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		if rr, err := filepath.EvalSymlinks(root); err == nil {
			if rd, err := evalExistingSymlinks(filepath.Dir(abs)); err == nil {
				if r2, err := filepath.Rel(rr, filepath.Join(rd, filepath.Base(abs))); err == nil {
					rel = r2
				}
			}
		}
	}
	return filepath.ToSlash(rel)
}

// evalExistingSymlinks is filepath.EvalSymlinks for an absolute path that may
// not exist: it resolves the deepest ancestor that does and appends the rest
// unchanged.
func evalExistingSymlinks(path string) (string, error) {
	var missing []string
	for {
		resolved, err := filepath.EvalSymlinks(path)
		if err == nil {
			for i := len(missing) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, missing[i])
			}
			return resolved, nil
		}
		parent := filepath.Dir(path)
		if parent == path {
			return "", err
		}
		missing = append(missing, filepath.Base(path))
		path = parent
	}
}

// terminalPath returns path as it can be printed to a terminal: unchanged,
// or Go-quoted when it holds a control character, so a newline in a name
// can't make one path read as two and an escape sequence can't reach the
// terminal. JSON output keeps the raw name.
func terminalPath(path string) string {
	for _, r := range path {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) {
			return strconv.Quote(path)
		}
	}
	return path
}

func pluralS(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

// splitComma splits a comma-separated flag value into trimmed, non-empty tokens.
func splitComma(s string) []string {
	if s == "" {
		return nil
	}
	var out []string
	for _, part := range strings.Split(s, ",") {
		if t := strings.TrimSpace(part); t != "" {
			out = append(out, t)
		}
	}
	return out
}

// openMarkerCache opens the marker cache for the git repository containing path
// (a file or directory). It returns nil, which scans without a cache, when path
// is not in a git work tree.
func openMarkerCache(path string) *scanner.RepoCache {
	dir := path
	if info, err := os.Stat(path); err == nil && !info.IsDir() {
		dir = filepath.Dir(path)
	}
	c, err := scanner.OpenRepoCache(dir)
	if err != nil {
		return nil
	}
	return c
}

// fileLineKey uniquely identifies a file:line position for set membership tests.
type fileLineKey struct {
	file string
	line int
}

// gatherSyntaxViolations runs a loose RPT scan (with NORPT suppression) over the
// resolved scan targets and returns rpt-syntax violations for the loose matches
// the strict scan did not account for. strictSet counts the well-formed
// annotations a prior strict scan found on each line. Every well-formed
// annotation also matches the loose form, so the first strictSet[line] loose
// matches on a line are the well-formed ones and any beyond them are malformed:
// a valid annotation does not hide a malformed one beside it.
func gatherSyntaxViolations(cache *scanner.RepoCache, targets []string, strictSet map[fileLineKey]int, matcher *rpconfig.Matcher, cfgRoot string) ([]scanner.Violation, error) {
	looseRPT := scanner.Marker{Keyword: "RPT", Strict: false, Suppress: "NORPT"}
	ms, err := cache.ScanFiles(targets, []scanner.Marker{looseRPT})
	if err != nil {
		return nil, err
	}
	var out []scanner.Violation
	for _, m := range ms {
		if k := (fileLineKey{m.File, m.Line}); strictSet[k] > 0 {
			strictSet[k]-- // well-formed annotation already reported
			continue
		}
		if matcher != nil && !matcher.Keep(rpconfig.CodeRPTSyntax, relTo(cfgRoot, m.File)) {
			continue
		}
		out = append(out, scanner.Violation{
			File:    m.File,
			Line:    m.Line,
			Code:    rpconfig.CodeRPTSyntax,
			Message: "RPT annotation does not match expected format",
		})
	}
	return out, nil
}

// ruleAppliesInScope reports whether a rule applies to rel, assuming rel already
// satisfies the global include/exclude scope (see Matcher.InScope). For built-in
// rules (no per-rule globs) only the [ignore] section applies; for config rules
// the per-rule include/exclude applies too. ruleFileGroups checks the shared
// global scope once per file and calls this per rule, keeping the O(rules ×
// files) loop free of the redundant InScope pass.
func ruleAppliesInScope(r rpconfig.Rule, rel string, matcher *rpconfig.Matcher) bool {
	if matcher == nil {
		return true
	}
	if rpconfig.IsBuiltinCode(r.Code) {
		return !matcher.Ignored(r.Code, rel)
	}
	return matcher.RuleApplies(r.Code, rel) && !matcher.Ignored(r.Code, rel)
}
