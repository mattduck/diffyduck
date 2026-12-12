package ticketcli

import (
	"fmt"
	"math"
	"os"
	"strconv"
	"time"

	"github.com/mattduck/diffyduck/pkg/ticketdb"
)

// Options holds the parsed inputs for a single write-side CLI invocation
// (add/edit/resolve/unresolve), plus the rendering dependencies (styles and
// optional highlighter) supplied by the host binary.
type Options struct {
	Sub     string // add, edit, resolve, unresolve
	ID      string // entry ID/suffix for edit/resolve/unresolve
	Status  string // (list-domain; rejected by validate on the write path)
	N       int    // -n count (list-domain; rejected on the write path)
	NSet    bool   // true if -n was explicitly passed
	Verbose bool   // -v: block output (list-domain)
	Raw     bool   // --raw: serialized blob output (list-domain)

	AllBranches bool   // --all-branches
	Branch      string // --branch / -b filter ("." resolves to current branch)

	Resolved *bool // --resolved=true/false (edit only)

	Since     string // --since duration (list only)
	Author    string // --author value (add: set, list: filter)
	AuthorSet bool   // true if --author was explicitly passed
	File      string // --file filter (list only)
	Grep      string // --grep filter (list only)
	Prefix    string // --prefix (add: set; list: filter) — prefix keyword tag
	Type      string // --type (add: set; list: filter) — classification
	Scope     string // --scope (add: set; list: filter) — scope/code identifier
	Ticket    string // --ticket (add: set; list: filter) — external tracker ref

	AddTarget  string // file:line positional arg (add)
	AddMessage string // -m message (add)
	AddCommit  string // --commit commit/branch/tag to attach to (add)

	// Styles drives colored output. The zero value renders without color.
	Styles CommentListStyles
	// Highlighter optionally syntax-highlights a comment's code context in block
	// output. When nil, context is rendered as plain text (the cgo-free path).
	Highlighter ContextHighlighter
}

// ContextHighlighter optionally syntax-highlights a comment's code context.
// dfd supplies a tree-sitter-backed implementation; tdb passes nil. Keeping the
// dependency behind this interface is what allows tdb to build CGO_ENABLED=0.
type ContextHighlighter interface {
	// HighlightContext returns the comment's context lines (above + target +
	// below) in order, optionally with syntax highlighting applied.
	HighlightContext(c *ticketdb.Comment) []string
}

// FormatRelativeAge returns a compact relative age string:
// "0m", "34m", "2h", "3d", "2w", "3M", "1y".
func FormatRelativeAge(now, t time.Time) string {
	d := now.Sub(t)
	if d < 0 {
		d = 0
	}
	switch {
	case d < time.Hour:
		m := int(d.Minutes())
		if m < 1 {
			return "0m"
		}
		return fmt.Sprintf("%dm", m)
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	case d < 7*24*time.Hour:
		return fmt.Sprintf("%dd", int(d.Hours()/24))
	case d < 30*24*time.Hour:
		return fmt.Sprintf("%dw", int(d.Hours()/(7*24)))
	case d < 365*24*time.Hour:
		return fmt.Sprintf("%dM", int(d.Hours()/(30*24)))
	default:
		return fmt.Sprintf("%dy", int(d.Hours()/(365*24)))
	}
}

// parseSinceDuration parses a compact duration like "30m", "6h", "30d", "2w",
// "3M", "1y", or "all"/"" (no limit).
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

// editorCmd returns the user's preferred editor command ($VISUAL, then $EDITOR).
func editorCmd() string {
	if e := os.Getenv("VISUAL"); e != "" {
		return e
	}
	return os.Getenv("EDITOR")
}
