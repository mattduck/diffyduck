package sidebyside

import (
	"fmt"
	"math"
	"strings"
	"time"
)

// FoldLevel represents the fold state of a file in the diff view.
type FoldLevel int

const (
	FoldHeader    FoldLevel = 0 // header line only
	FoldStructure FoldLevel = 1 // structural diff preview
	FoldHunks     FoldLevel = 2 // hunk-based diff view
)

// FileCycle defines the order of file fold level cycling.
// Individual file Tab cycles: Header -> Structure -> Hunks -> Header.
var FileCycle = []FoldLevel{FoldHeader, FoldStructure, FoldHunks}

// NextLevel returns the next fold level in the file cycle.
func (f FoldLevel) NextLevel() FoldLevel {
	for i, level := range FileCycle {
		if level == f {
			return FileCycle[(i+1)%len(FileCycle)]
		}
	}
	return FileCycle[0]
}

// String returns the human-readable name of the fold level.
func (f FoldLevel) String() string {
	switch f {
	case FoldHeader:
		return "Header"
	case FoldStructure:
		return "Structure"
	case FoldHunks:
		return "Hunks"
	default:
		return "Unknown"
	}
}

// LineType indicates the type of line for display purposes.
type LineType int

const (
	Empty   LineType = iota // blank line (other side has content)
	Context                 // unchanged line
	Added                   // new content
	Removed                 // deleted content
)

// Line represents one side of a side-by-side line.
type Line struct {
	Num     int      // line number (0 if empty)
	Content string   // text content
	Type    LineType // how to display this line
}

// LinePair represents a row in the side-by-side view.
// Old contains the original content, New contains the modified content.
type LinePair struct {
	Old Line
	New Line
}

// FilePair represents all the line pairs for a single file's diff.
type FilePair struct {
	OldPath       string
	NewPath       string
	Pairs         []LinePair
	OriginalPairs []LinePair // snapshot of Pairs after semantic expansion, before user context expansion

	// Fold state
	FoldLevel    FoldLevel // current fold level (zero value = FoldHeader)
	ShowFullFile bool      // when true at FoldHunks, show full-file content instead of hunks

	// Cached full file content (populated lazily when expanded)
	OldContent []string // full old file lines (nil until fetched)
	NewContent []string // full new file lines (nil until fetched)

	// Truncation from diff parsing
	Truncated    bool // true if diff lines were truncated due to limit
	OldTruncated bool // true if old (left) side was truncated
	NewTruncated bool // true if new (right) side was truncated

	// Truncation from content fetching (expanded view)
	ContentTruncated    bool // true if fetched content was truncated due to limit (legacy, use per-side)
	OldContentTruncated bool // true if old content was truncated when fetched
	NewContentTruncated bool // true if new content was truncated when fetched

	// Stats (accurate even if truncated)
	TotalAdded   int // total added lines from diff
	TotalRemoved int // total removed lines from diff

	// Rename/copy metadata from git
	IsRename   bool // true if "rename from/to" was present
	IsCopy     bool // true if "copy from/to" was present
	Similarity int  // similarity index percentage (0-100), -1 if not present

	// Binary file indicator
	IsBinary bool // true if "Binary files ... differ" was present
}

// HasContent returns true if full file content has been loaded.
func (fp FilePair) HasContent() bool {
	return fp.OldContent != nil || fp.NewContent != nil
}

// SaveOriginalPairs snapshots the current Pairs so they can be restored later.
func (fp *FilePair) SaveOriginalPairs() {
	fp.OriginalPairs = make([]LinePair, len(fp.Pairs))
	copy(fp.OriginalPairs, fp.Pairs)
}

// ResetPairs restores Pairs to the snapshot taken by SaveOriginalPairs.
// Returns true if a reset actually occurred.
func (fp *FilePair) ResetPairs() bool {
	if fp.OriginalPairs == nil {
		return false
	}
	fp.Pairs = make([]LinePair, len(fp.OriginalPairs))
	copy(fp.Pairs, fp.OriginalPairs)
	return true
}

// CommitFoldLevel represents the fold state of a commit in the view.
// Each level encodes both the file visibility state and the commit info state.
type CommitFoldLevel int

const (
	CommitFolded        CommitFoldLevel = 0 // summary line only
	CommitFileHeaders   CommitFoldLevel = 1 // file headers visible, info hidden
	CommitFileStructure CommitFoldLevel = 2 // structural diff preview, info hidden
	CommitFileHunks     CommitFoldLevel = 3 // full diffs visible, info expanded
)

// CommitCycle defines the order of commit fold level cycling.
// Shift-Tab / commit Tab cycles through these states.
var CommitCycle = []CommitFoldLevel{
	CommitFolded, CommitFileHeaders, CommitFileStructure, CommitFileHunks,
}

// CommitFileFold maps each CommitFoldLevel to the FoldLevel for its files.
var CommitFileFold = map[CommitFoldLevel]FoldLevel{
	CommitFolded:        FoldHeader,
	CommitFileHeaders:   FoldHeader,
	CommitFileStructure: FoldStructure,
	CommitFileHunks:     FoldHunks,
}

// CommitInfoExpandedAt returns whether commit info should be expanded
// by default at each commit fold level.
var CommitInfoExpandedAt = map[CommitFoldLevel]bool{
	CommitFolded:        false,
	CommitFileHeaders:   false,
	CommitFileStructure: false,
	CommitFileHunks:     true,
}

// CommitFoldIcon maps each CommitFoldLevel to a Unicode circle character
// whose fill visually represents the expansion state.
var CommitFoldIcon = map[CommitFoldLevel]string{
	CommitFolded:        "◯", // empty
	CommitFileHeaders:   "◑", // half-filled
	CommitFileStructure: "◕", // three-quarters filled
	CommitFileHunks:     "●", // fully filled
}

// NextLevel returns the next commit fold level in the cycle.
func (c CommitFoldLevel) NextLevel() CommitFoldLevel {
	for i, level := range CommitCycle {
		if level == c {
			return CommitCycle[(i+1)%len(CommitCycle)]
		}
	}
	return CommitCycle[0]
}

// String returns the human-readable name of the commit fold level.
func (c CommitFoldLevel) String() string {
	switch c {
	case CommitFolded:
		return "Folded"
	case CommitFileHeaders:
		return "FileHeaders"
	case CommitFileStructure:
		return "FileStructure"
	case CommitFileHunks:
		return "FileHunks"
	default:
		return "Unknown"
	}
}

// RefKind indicates whether a ref is a local or remote branch.
type RefKind int

const (
	RefLocal  RefKind = iota // local branch
	RefRemote                // remote-tracking branch
)

// Ref represents a single branch ref decoration on a commit.
type Ref struct {
	Name   string  // display name (e.g., "main" or "origin/main")
	Kind   RefKind // local or remote
	IsHead bool    // true if HEAD points to this branch
}

// ParseRefs classifies a raw git %D decoration string into typed refs.
// Input format: "HEAD -> main, origin/main, origin/HEAD, feature-branch"
func ParseRefs(raw string) []Ref {
	if raw == "" {
		return nil
	}

	var refs []Ref
	for _, part := range strings.Split(raw, ", ") {
		part = strings.TrimSpace(part)
		if part == "" || part == "HEAD" {
			continue
		}

		// "HEAD -> branch" → local ref (current branch)
		if strings.HasPrefix(part, "HEAD -> ") {
			refs = append(refs, Ref{Name: strings.TrimPrefix(part, "HEAD -> "), Kind: RefLocal, IsHead: true})
			continue
		}

		// Skip tags
		if strings.HasPrefix(part, "tag: ") {
			continue
		}

		// "remote/branch" → remote ref
		if strings.Contains(part, "/") {
			refs = append(refs, Ref{Name: part, Kind: RefRemote})
			continue
		}

		// Plain branch name → local ref
		refs = append(refs, Ref{Name: part, Kind: RefLocal})
	}

	return refs
}

// CommitInfo contains metadata about a commit.
// All fields are optional - for plain diffs without commit context,
// this will be empty.
type CommitInfo struct {
	SHA         string // full commit hash (empty for plain diffs)
	Author      string // author name
	Email       string // author email
	Date        string // commit date as string (format varies)
	Subject     string // first line of commit message
	Body        string // rest of commit message (may be empty)
	Refs        []Ref  // branch refs pointing to this commit
	ParentCount int    // number of parents (0=root, 1=normal, 2+=merge)
}

// ShortSHA returns the first 7 characters of the SHA, or empty if no SHA.
func (c CommitInfo) ShortSHA() string {
	if len(c.SHA) >= 7 {
		return c.SHA[:7]
	}
	return c.SHA
}

// HasMetadata returns true if any commit metadata is present.
func (c CommitInfo) HasMetadata() bool {
	return c.SHA != "" || c.Author != "" || c.Subject != ""
}

// RefsDisplayWidth returns the total display width of all ref decorations.
// Each ref: space + bracket/brace + name + bracket/brace.
func (c CommitInfo) RefsDisplayWidth() int {
	w := 0
	for _, ref := range c.Refs {
		w += 1 + 1 + len(ref.Name) + 1 // " [name]" or " {name}"
	}
	return w
}

// DateParts holds the segments of a formatted commit date for styled rendering.
type DateParts struct {
	Day    string // e.g. "Wednesday, " — dim
	Date   string // e.g. "Jan 6th 15:03" — bright
	Offset string // e.g. " +00:00" — dim
	Ago    string // e.g. " (3 days ago)" — dim
}

// Plain returns all parts concatenated without styling.
func (d DateParts) Plain() string {
	return d.Day + d.Date + d.Offset + d.Ago
}

// FormattedDate returns the commit date as a plain string (for header width
// calculations and fallback). Prefer FormattedDateParts for styled rendering.
func (c CommitInfo) FormattedDate(now time.Time) string {
	return c.FormattedDateParts(now).Plain()
}

// dateFormats lists formats to try when parsing commit dates.
var dateFormats = []string{
	time.RFC3339,
	"2006-01-02T15:04:05Z07:00",
	"Mon Jan 2 15:04:05 2006 -0700",
	"2006-01-02",
}

// FormattedDateParts returns the commit date split into segments for styled
// rendering: day (dim), date (bright), offset (dim), relative time (dim).
func (c CommitInfo) FormattedDateParts(now time.Time) DateParts {
	if c.Date == "" {
		return DateParts{Date: "details"}
	}
	var t time.Time
	var err error
	for _, layout := range dateFormats {
		t, err = time.Parse(layout, c.Date)
		if err == nil {
			break
		}
	}
	if err != nil {
		return DateParts{Date: c.Date}
	}

	_, offset := t.Zone()
	sign := "+"
	if offset < 0 {
		sign = "-"
		offset = -offset
	}
	tzHours := offset / 3600
	tzMins := (offset % 3600) / 60

	return DateParts{
		Day:    fmt.Sprintf("%s, ", t.Weekday()),
		Date:   fmt.Sprintf("%s %d%s %02d:%02d", t.Month().String()[:3], t.Day(), daySuffix(t.Day()), t.Hour(), t.Minute()),
		Offset: fmt.Sprintf(" %s%02d:%02d", sign, tzHours, tzMins),
		Ago:    fmt.Sprintf(" (%s)", relativeTime(now.Sub(t))),
	}
}

// daySuffix returns the ordinal suffix for a day number.
func daySuffix(day int) string {
	switch {
	case day == 11 || day == 12 || day == 13:
		return "th"
	case day%10 == 1:
		return "st"
	case day%10 == 2:
		return "nd"
	case day%10 == 3:
		return "rd"
	default:
		return "th"
	}
}

// relativeTime returns a human-readable relative time string.
func relativeTime(d time.Duration) string {
	if d < 0 {
		d = -d
	}
	seconds := d.Seconds()
	switch {
	case seconds < 60:
		n := int(math.Round(seconds))
		if n == 1 {
			return "1 second ago"
		}
		return fmt.Sprintf("%d seconds ago", n)
	case seconds < 3600:
		n := int(math.Round(seconds / 60))
		if n == 1 {
			return "1 minute ago"
		}
		return fmt.Sprintf("%d minutes ago", n)
	case seconds < 86400:
		n := int(math.Round(seconds / 3600))
		if n == 1 {
			return "1 hour ago"
		}
		return fmt.Sprintf("%d hours ago", n)
	case seconds < 86400*30:
		n := int(math.Round(seconds / 86400))
		if n == 1 {
			return "1 day ago"
		}
		return fmt.Sprintf("%d days ago", n)
	case seconds < 86400*365:
		n := int(math.Round(seconds / (86400 * 30)))
		if n == 1 {
			return "1 month ago"
		}
		return fmt.Sprintf("%d months ago", n)
	default:
		n := int(math.Round(seconds / (86400 * 365)))
		if n == 1 {
			return "1 year ago"
		}
		return fmt.Sprintf("%d years ago", n)
	}
}

// CommitSet represents a single commit or diff-set containing files.
// For log view, there are multiple CommitSets.
// For diff view, there is one CommitSet (possibly with empty CommitInfo).
type CommitSet struct {
	// Commit metadata (may be empty for plain diffs)
	Info CommitInfo

	// Files in this commit/diff
	Files []FilePair

	// Fold state for this commit
	FoldLevel CommitFoldLevel

	// Loading state
	FilesLoaded bool // true once files have been parsed (for async loading)
	StatsLoaded bool // true once per-file stats have been loaded (for progressive loading)

	// Truncation
	TruncatedFileCount int // number of files omitted due to limit

	// SkippedNotices has a line for each directory of untracked files left
	// out of the diff.
	SkippedNotices []string

	// Cached stats (sum of all files, avoids recomputing in render loop)
	TotalAdded   int
	TotalRemoved int

	// IsSnapshot indicates this is a working tree snapshot (not a real commit).
	// Snapshots show absolute time, no SHA, and no details node.
	IsSnapshot bool

	// Snapshot refs for content fetching (only set for IsSnapshot commits).
	// These are the refs to compare when fetching full file content.
	SnapshotOldRef string // "from" snapshot SHA (for old/left side content)
	SnapshotNewRef string // "to" snapshot SHA (for new/right side content)
}
