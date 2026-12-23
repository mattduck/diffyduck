package tui

import (
	"time"

	"github.com/mattduck/diffyduck/pkg/sidebyside"
	"github.com/mattduck/diffyduck/pkg/ticketdb"
)

// ClearStatusMsg is sent to clear the status message after a delay.
type ClearStatusMsg struct {
	SetTime time.Time // time when the message was set, to avoid clearing newer messages
}

// prefixTimeoutMsg fires when a dual-use prefix key's chord timeout expires.
// If gen matches the model's prefixTimeoutGen and pendingKey is still set,
// the solo (single-key) binding fires.
type prefixTimeoutMsg struct {
	gen int
}

// FileContentLoadedMsg is sent when file content has been fetched for a single file.
type FileContentLoadedMsg struct {
	FileIndex        int
	OldContent       []string
	NewContent       []string
	ContentTruncated bool // true if content was truncated due to limits (legacy, use per-side)
	OldTruncated     bool // true if old content was truncated
	NewTruncated     bool // true if new content was truncated
	Err              error
	Gen              uint64 // reload generation; stale messages are discarded
	Moves            int    // len(Model.fileMoves) when requested; see fileIndexNow
}

// AllContentLoadedMsg is sent when content for all files has been fetched.
type AllContentLoadedMsg struct {
	Contents []FileContent
	Gen      uint64 // reload generation; stale messages are discarded
	Moves    int    // len(Model.fileMoves) when requested; see fileIndexNow
}

// FileContent holds the fetched content for a single file.
type FileContent struct {
	FileIndex        int
	OldContent       []string
	NewContent       []string
	ContentTruncated bool // true if content was truncated due to limits (legacy, use per-side)
	OldTruncated     bool // true if old content was truncated
	NewTruncated     bool // true if new content was truncated
	Err              error
}

// HighlightReadyMsg is sent when syntax highlighting spans are ready for a file.
type HighlightReadyMsg struct {
	FileIndex    int
	OldSpans     []HighlightSpan  // spans for old file content
	NewSpans     []HighlightSpan  // spans for new file content
	OldStructure []StructureEntry // structure for old file content (for structural diff)
	NewStructure []StructureEntry // structure for new file content (for breadcrumbs)
	Gen          uint64           // reload generation; stale messages are discarded
	Moves        int              // len(Model.fileMoves) when requested; see fileIndexNow
}

// HighlightSpan represents a highlighted range with a category.
// This is a copy of highlight.Span to avoid import cycles.
type HighlightSpan struct {
	Start    int // byte offset
	End      int // byte offset (exclusive)
	Category int // highlight.Category value
}

// StructureEntry represents a structural code element for breadcrumbs.
// This mirrors structure.Entry to avoid import in messages.
type StructureEntry struct {
	StartLine  int      // 1-based line number
	EndLine    int      // 1-based line number (inclusive)
	Name       string   // e.g., "MyStruct", "myMethod"
	Kind       string   // e.g., "type", "func", "def", "class"
	Receiver   string   // Go only: e.g., "(m *Model)"
	Params     []string // Function parameters
	ReturnType string   // Return type annotation
}

// StoreCommentsLoadedMsg carries every comment in the store, read after first
// paint for the top-bar resolved/unresolved count.
type StoreCommentsLoadedMsg struct {
	Comments []*ticketdb.Comment
	Err      error
	Gen      uint64 // storeCommentsLoad.gen when issued; a result from before a reload is dropped
}

// CommitDiffLoadedMsg is sent when a commit's diff has been read in the
// background (fetchCommitDiffCmd).
type CommitDiffLoadedMsg struct {
	CommitIndex int
	SHA         string // of the commit asked for
	Diff        commitDiff
	Gen         uint64 // reload generation; stale messages are discarded
}

// CommitStatsLoadedMsg is sent when stats for commits have been fetched asynchronously.
type CommitStatsLoadedMsg struct {
	// Stats maps commit SHA to per-file stats
	Stats map[string]CommitStats
}

// CommitStats holds the stats for a single commit.
type CommitStats struct {
	TotalAdded   int
	TotalRemoved int
	FileStats    []FileStats // per-file stats, indexed same as CommitSet.Files
}

// FileStats holds stats for a single file.
type FileStats struct {
	Added   int
	Removed int
}

// MoreCommitsLoadedMsg is sent when additional commits have been fetched for pagination.
type MoreCommitsLoadedMsg struct {
	Commits []sidebyside.CommitSet // newly loaded commits
	Err     error                  // error if loading failed
	Gen     uint64                 // reload generation; stale messages are discarded
}

// TotalCommitCountMsg is sent when the total commit count has been fetched.
type TotalCommitCountMsg struct {
	Count int    // total commits in repo, -1 if error
	Gen   uint64 // reload generation; stale messages are discarded
}

// BackgroundCheckMsg carries the result of the startup background check
// (WithBackgroundCheck).
type BackgroundCheckMsg struct {
	Text string // message for the status bar; empty when there is nothing to say
	Err  error  // the check failed; shown as an error, the view is unaffected
	Gen  uint64 // reload generation; a result from before a reload is dropped
}

// SnapshotCreatedMsg is sent when a snapshot has been created.
type SnapshotCreatedMsg struct {
	SHA     string // commit SHA of the snapshot
	PrevRef string // the snapshot ref's value when the snapshot was taken ("" = no ref yet)
	Subject string // commit message (for display)
	Date    string // formatted date (for display)
	Err     error  // error if snapshot creation failed
	// Branch and BaseSHA key the chain the snapshot was taken for. A result
	// for another key (R moved to a new branch or base) is dropped.
	Branch  string
	BaseSHA string
	// ChainGen is Model.snapshotChainGen when the snapshot was taken: a
	// result for a chain R has since replaced is dropped.
	ChainGen uint64
}

// SnapshotDiffReadyMsg is sent when a snapshot diff has been computed.
type SnapshotDiffReadyMsg struct {
	CommitSet   sidebyside.CommitSet // the diff as a commit set (with "Diff N" subject)
	SnapshotSHA string               // full SHA of the new snapshot (for storing in snapshots list)
	PrevRef     string               // the snapshot ref's value when the snapshot was taken
	Err         error                // error if diff failed
	Branch      string               // the chain's branch, as SnapshotCreatedMsg
	BaseSHA     string               // the chain's base, as SnapshotCreatedMsg
	Gen         uint64               // view generation when S was pressed
	ChainGen    uint64               // snapshot chain generation, as SnapshotCreatedMsg
}

// SnapshotCreatedSilentMsg is sent when a snapshot was taken silently (not in snapshot view).
type SnapshotCreatedSilentMsg struct {
	SHA     string // commit SHA of the snapshot
	PrevRef string // the snapshot ref's value when the snapshot was taken ("" = no ref yet)
	Subject string // commit message
	Date    string // formatted date
	Err     error
}

// SnapshotHistoryReadyMsg is sent when snapshot history has been computed for the toggle.
type SnapshotHistoryReadyMsg struct {
	Commits []sidebyside.CommitSet // full snapshot timeline
	Err     error
	Warning error  // the timeline is shown, but its working-tree entry couldn't be built
	Gen     uint64 // view generation when the build was asked for; a later R or swap drops it
	// ChainLen is len(Model.snapshots) when the build was asked for: a
	// snapshot taken since is missing from Commits.
	ChainLen int
}
