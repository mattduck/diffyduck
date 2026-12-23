package tui

import (
	"fmt"
	"log"
	"os"
	"slices"
	"sort"
	"time"

	"github.com/charmbracelet/bubbles/spinner"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/mattduck/diffyduck/pkg/config"
	"github.com/mattduck/diffyduck/pkg/content"
	"github.com/mattduck/diffyduck/pkg/git"
	"github.com/mattduck/diffyduck/pkg/highlight"
	"github.com/mattduck/diffyduck/pkg/inlinediff"
	"github.com/mattduck/diffyduck/pkg/movedetect"
	"github.com/mattduck/diffyduck/pkg/sidebyside"
	"github.com/mattduck/diffyduck/pkg/structure"
	"github.com/mattduck/diffyduck/pkg/ticketdb"
)

// inlineDiffKey identifies a specific line pair for caching inline diffs.
type inlineDiffKey struct {
	fileIndex int
	oldNum    int
	newNum    int
}

// CommentDisplayMode controls which comments are shown in the view.
type CommentDisplayMode int

const (
	CommentShowUnresolved CommentDisplayMode = iota // default: show unresolved only
	CommentShowAll                                  // show all comments
	CommentShowNone                                 // hide all comments
)

// CommentBranchFilter controls branch-based comment filtering.
type CommentBranchFilter int

const (
	CommentBranchCurrent CommentBranchFilter = iota // default: only current branch
	CommentBranchAll                                // show from all branches
)

// isCommentIncluded returns true if the comment passes the branch filter.
// This is the hard gate: excluded comments are invisible to gutter markers,
// navigation, and row caching — as if they don't exist.
func (m Model) isCommentIncluded(c *ticketdb.Comment) bool {
	if c == nil || c.Text == "" {
		return false
	}
	if m.commentBranchFilter == CommentBranchCurrent && m.currentBranch != "" {
		if c.Branch != m.currentBranch {
			return false
		}
	}
	return true
}

// isCommentVisible returns true if the given comment should be displayed
// based on the branch filter and display mode (does not check per-comment
// collapse).
func (m Model) isCommentVisible(c *ticketdb.Comment) bool {
	if !m.isCommentIncluded(c) {
		return false
	}
	switch m.commentDisplayMode {
	case CommentShowAll:
		return true
	case CommentShowNone:
		return false
	default: // CommentShowUnresolved
		return !c.Resolved
	}
}

// isCommentExpanded returns true if the comment box should be rendered fully.
// Per-comment toggle (Tab) acts as an override of the global display mode:
// if collapsedComments[id] is true, the visibility is flipped from global default.
func (m Model) isCommentExpanded(commentID string, c *ticketdb.Comment) bool {
	if c == nil || c.Text == "" {
		return false
	}
	globalVisible := m.isCommentVisible(c)
	// XOR: per-comment toggle flips the global state
	return globalVisible != m.collapsedComments[commentID]
}

// threadIncludedComments returns the comments in a thread that pass the branch filter,
// sorted by Created ascending (oldest first).
func (m Model) threadIncludedComments(key commentKey) []*ticketdb.Comment {
	thread := m.comments[key]
	if len(thread) == 0 {
		return nil
	}
	var included []*ticketdb.Comment
	for _, c := range thread {
		if m.isCommentIncluded(c) {
			included = append(included, c)
		}
	}
	return included
}

// threadHasIncludedComment returns true if any comment in the thread passes the branch filter.
func (m Model) threadHasIncludedComment(key commentKey) bool {
	for _, c := range m.comments[key] {
		if m.isCommentIncluded(c) {
			return true
		}
	}
	return false
}

// threadAggregateResolved returns true only if ALL included comments in the thread are resolved.
// Returns false if the thread is empty or has no included ticketdb.
func (m Model) threadAggregateResolved(key commentKey) bool {
	hasIncluded := false
	for _, c := range m.comments[key] {
		if m.isCommentIncluded(c) {
			if !c.Resolved {
				return false
			}
			hasIncluded = true
		}
	}
	return hasIncluded
}

// findCommentInThread finds a specific comment by ID in the thread.
func (m Model) findCommentInThread(key commentKey, id string) *ticketdb.Comment {
	for _, c := range m.comments[key] {
		if c.ID == id {
			return c
		}
	}
	return nil
}

// editShownText is the text the TUI showed for comment id being edited at
// key: its copy in key's thread, or, when a rematch has moved it from there
// since the edit began, the text captured then. The stale-text checks of a
// save or delete compare the stored text with it.
//
// The text captured when the edit began comes first: a rematch can replace
// the thread's copy with the store's newer text at the same key, which would
// let a stale draft pass the check.
func (m Model) editShownText(key commentKey, id string) string {
	if m.w().commentEditID == id && m.w().commentEditShown != "" {
		return m.w().commentEditShown
	}
	if c := m.findCommentInThread(key, id); c != nil {
		return c.Text
	}
	return ""
}

// commentShown reports whether any thread shows comment id.
func (m Model) commentShown(id string) bool {
	for _, thread := range m.comments {
		if threadHasComment(thread, id) {
			return true
		}
	}
	return false
}

// removeCommentFromThread removes a comment by ID from the thread.
// If the thread becomes empty, the map entry is deleted.
func (m *Model) removeCommentFromThread(key commentKey, id string) {
	// Remove every occurrence: a comment can be matched into the same thread
	// twice (say, a new comment matched again after a snapshot swap).
	kept := m.comments[key][:0]
	for _, c := range m.comments[key] {
		if c.ID != id {
			kept = append(kept, c)
		}
	}
	m.comments[key] = kept
	if len(m.comments[key]) == 0 {
		delete(m.comments, key)
	}
}

// replaceCommentEverywhere swaps every in-memory copy of c (by ID) for c,
// keeping each copy's place in its thread. A comment can show in several
// threads, one per revision of the file it matched.
func (m *Model) replaceCommentEverywhere(c *ticketdb.Comment) {
	for _, thread := range m.comments {
		for i, tc := range thread {
			if tc.ID == c.ID {
				thread[i] = c
			}
		}
	}
}

// applyStoredComment puts c, as a write to the store returned it, in place
// of its in-memory copies. A comment the store now holds under another file
// (tdb edit moved it) leaves the threads of files it no longer names, moves
// in the index to its stored path, and is matched again against the files
// loaded, so it shows under its stored file.
func (m *Model) applyStoredComment(c *ticketdb.Comment) {
	if c.File == "" {
		// tdb edit made it a standalone issue: no file's thread holds it.
		m.removeCommentEverywhere(c.ID)
		if m.commentIndex != nil {
			m.commentIndex.RemoveID(c.ID)
		}
		delete(m.loadedCommentIDs, c.ID)
		delete(m.provisionalComments, c.ID)
		return
	}
	heldLine, held := 0, false
	for _, thread := range m.comments {
		for _, tc := range thread {
			if tc.ID == c.ID {
				heldLine, held = tc.Line, true
			}
		}
	}
	m.replaceCommentEverywhere(c)
	moved := false
	if held && heldLine != c.Line {
		// tdb edit moved it within its file: the copies sit on the old line.
		m.removeCommentEverywhere(c.ID)
		moved = true
	}
	for key, thread := range m.comments {
		if !m.fileHoldsCommentPath(key.fileIndex, c.File) && threadHasComment(thread, c.ID) {
			m.removeCommentFromThread(key, c.ID)
			moved = true
		}
	}
	if m.commentIndex != nil && !slices.Contains(m.commentIndex.Get(c.File), c.ID) {
		m.commentIndex.RemoveID(c.ID)
		m.commentIndex.Add(c.File, c.ID)
		// Its file changed, so a copy left on a file that holds both paths
		// (a rename) may sit on the old line: match it again everywhere.
		m.removeCommentEverywhere(c.ID)
		moved = true
	}
	if !moved {
		return
	}
	if !m.commentShown(c.ID) {
		delete(m.loadedCommentIDs, c.ID)
		delete(m.provisionalComments, c.ID)
		m.matchCommentsForFiles(0, len(m.files))
	}
}

// fileHoldsCommentPath reports whether file fileIdx is the file a comment
// stored under path belongs to (by its new or old path). A thread whose
// file index isn't a file (a key from elsewhere) is left alone.
func (m Model) fileHoldsCommentPath(fileIdx int, path string) bool {
	if fileIdx < 0 || fileIdx >= len(m.files) || path == "" {
		return true
	}
	f := m.files[fileIdx]
	return cleanFilePath(f.NewPath) == path || (f.OldPath != "" && cleanFilePath(f.OldPath) == path)
}

func threadHasComment(thread []*ticketdb.Comment, id string) bool {
	for _, tc := range thread {
		if tc.ID == id {
			return true
		}
	}
	return false
}

// removeCommentEverywhere removes every in-memory copy of a comment by ID.
func (m *Model) removeCommentEverywhere(id string) {
	for key := range m.comments {
		m.removeCommentFromThread(key, id)
	}
}

// setStatusError shows msg in the status bar as an error.
func (m *Model) setStatusError(msg string) {
	m.statusMessage = msg
	m.statusError = msg
	m.statusMessageTime = time.Now()
}

// statusErrorSetSince reports whether an error was put in the status bar
// at or after t and is still showing, so a later success message ("Refreshed")
// doesn't hide it.
func (m *Model) statusErrorSetSince(t time.Time) bool {
	return m.statusMessage != "" && m.statusMessage == m.statusError && !m.statusMessageTime.Before(t)
}

// appendCommentToThread appends a comment to the thread and keeps it sorted by Created ascending.
func (m *Model) appendCommentToThread(key commentKey, c *ticketdb.Comment) {
	thread := m.comments[key]
	for _, existing := range thread {
		if existing.ID != "" && existing.ID == c.ID {
			return // already shown here (saved locally, then rematched)
		}
	}
	thread = append(thread, c)
	// Insertion sort to maintain Created order
	sort.Slice(thread, func(i, j int) bool {
		return thread[i].Created.Before(thread[j].Created)
	})
	m.comments[key] = thread
}

// commentKey identifies a line that can have a comment.
// Comments attach to the new/left side line number.
type commentKey struct {
	fileIndex  int
	newLineNum int // line number on new/left side
}

// NarrowScope identifies the node to which the view is narrowed.
// When Active, buildRows only emits rows for this node, and all navigation,
// search, and fold operations are scoped accordingly.
type NarrowScope struct {
	Active         bool
	CommitIdx      int  // which commit (-1 if not applicable, e.g. single-diff mode)
	FileIdx        int  // which file (-1 if scoping to a whole commit)
	HunkIdx        int  // which hunk (-1 if scoping to a whole file or commit)
	CommitInfoOnly bool // if true, narrow to commit info section only (not files)
}

// IncludesCommit returns true if the given commit index is within the narrow scope.
// When inactive or scoped to a commit, this determines visibility.
func (ns NarrowScope) IncludesCommit(commitIdx int) bool {
	if !ns.Active {
		return true
	}
	// If we're scoped to a specific commit (or file within a commit), only that commit is visible
	if ns.CommitIdx >= 0 {
		return commitIdx == ns.CommitIdx
	}
	return true
}

// IncludesFile returns true if the given file index is within the narrow scope.
func (ns NarrowScope) IncludesFile(fileIdx int) bool {
	if !ns.Active {
		return true
	}
	// When narrowed to commit info only, no files are shown
	if ns.CommitInfoOnly {
		return false
	}
	// If we're scoped to a specific file, only that file is visible
	if ns.FileIdx >= 0 {
		return fileIdx == ns.FileIdx
	}
	return true
}

// IsFileLevelOrBelow returns true if narrowed to a specific file (or hunk within a file).
// Used to skip commit-level rows when scoped to file level.
func (ns NarrowScope) IsFileLevelOrBelow() bool {
	return ns.Active && ns.FileIdx >= 0
}

// IsCommitInfoOnly returns true if narrowed to just the commit info section.
// When true, files are not shown, only commit info rows.
func (ns NarrowScope) IsCommitInfoOnly() bool {
	return ns.Active && ns.CommitInfoOnly
}

// inlineDiffResult stores cached inline diff spans for a line pair.
type inlineDiffResult struct {
	oldSpans []inlinediff.Span
	newSpans []inlinediff.Span
}

// VisualSelection tracks visual line selection mode state.
type VisualSelection struct {
	Active    bool // true when in visual mode
	AnchorRow int  // row index where selection started
}

// Window represents a single view into the diff content.
// Multiple windows can exist showing different parts of the same data.
type Window struct {
	// Viewport state
	scroll  int // vertical scroll offset (line index at top of viewport)
	hscroll int // horizontal scroll offset (display columns)

	// Narrow mode - scopes this window to a single node
	narrow NarrowScope

	// Fold state - per-window so each window can have different fold levels
	fileFoldLevels     map[int]sidebyside.FoldLevel       // file index -> fold level
	commitFoldLevels   map[int]sidebyside.CommitFoldLevel // commit index -> fold level
	commitInfoExpanded map[int]bool                       // commit index -> info expanded override

	// Row cache - per-window since it depends on fold/narrow state
	cachedRows     []displayRow // cached result of buildRows()
	rowsCacheValid bool         // false if cachedRows can't be used and must be built again
	rowsDirty      bool         // true if cachedRows is older than the files (see markRowsDirty)
	totalLines     int          // total number of displayable lines
	// loadsNotShown is the files that finished loading since cachedRows was
	// built. Their headers keep the loading marker until the rows catch up.
	loadsNotShown map[int]bool

	// Search navigation state (per-window, though query is shared)
	searchMatchIdx  int // index of current match within cursor row on current side (0 = first)
	searchMatchSide int // which side the current match is on (0 = new/left, 1 = old/right)

	// Comment editing state (per-window so you can edit in one window while browsing in another)
	commentMode   bool       // true when editing a comment
	commentInput  string     // text being edited
	commentCursor int        // cursor position in commentInput (byte offset)
	commentScroll int        // vertical scroll offset in comment editor
	commentKey    commentKey // identifies which line the comment is attached to
	commentEditID string     // ID of comment being edited ("" = new comment)
	// commentEditShown is the edited comment's text when the edit began, for
	// the stale-text check if the comment has since left commentKey's thread.
	commentEditShown string

	// Visual selection mode (per-window so each split can have independent selection)
	visualSelection VisualSelection
}

// Model represents the application state.
type Model struct {
	// Data - hierarchical: commits contain files
	commits []sidebyside.CommitSet

	// Flattened files from all commits for unified indexing
	// commitFileStarts[i] is the index in files where commit i's files start
	files            []sidebyside.FilePair
	commitFileStarts []int // start index in files for each commit

	fetcher            *content.Fetcher // for fetching full file contents (lazy)
	git                git.Git          // for creating on-demand fetchers in log mode
	truncatedFileCount int              // number of files omitted due to limit

	// Debug mode
	debugMode bool        // true when --debug flag is passed, shows memory/goroutine stats
	debugLog  *log.Logger // file-based debug logger (nil when not in debug mode)

	// Syntax highlighting
	highlighter    *highlight.Highlighter
	highlightSpans map[int]*FileHighlight // file index -> full content highlight spans

	// Code structure for breadcrumbs
	structureMaps map[int]*FileStructure // file index -> full content structure

	// Windows - multiple views into the same data
	windows           []*Window // up to 2 windows
	activeWindowIdx   int       // index of focused window
	windowSplitRatio  float64   // vertical split: left window's share of width (0.2 to 0.8, default 0.5)
	windowSplitRatioH float64   // horizontal split: top window's share of height (0.2 to 0.8, default 0.5)
	windowSplitV      bool      // true = vertical (side-by-side), false = horizontal (stacked)

	// Terminal dimensions (shared across windows)
	width  int // terminal width
	height int // terminal height (viewport height)

	// Configuration
	keys        KeyMap
	hscrollStep int              // columns to scroll horizontally per keypress
	nowFunc     func() time.Time // clock seam for relative-time rendering; nil = time.Now (tests pin it)

	// Search state (query is shared across windows, navigation is per-window)
	searchMode    bool   // true when in search input mode
	searchForward bool   // true for forward search (/), false for backward (?)
	searchInput   string // current input being typed
	searchQuery   string // executed search query

	// Multi-key sequence state
	pendingKey       string        // accumulated prefix of a multi-key sequence (e.g., "g", "space c")
	pendingKeyMsg    tea.KeyMsg    // the original KeyMsg that started the pending state (for solo dispatch)
	prefixTimeoutGen int           // generation counter: stale prefix timeouts are discarded
	chordTimeout     time.Duration // dual-use prefix timeout (0 disables solo fallback)

	// Initial state tracking
	initialFoldSet bool // true once initial fold levels have been determined

	// Derived/cached (shared across windows)
	maxLineNumSeen     int // largest line number seen (for dynamic gutter width, only grows)
	maxLessWidth       int // max width of less indicator (never shrinks to prevent jittering)
	maxNewContentWidth int // display width of new-side content (left side); defaults to 90, updated on 'r' refresh

	// Cached column widths for commit headers - updated on 'r' refresh
	cachedCommitFileCount    int // max commit file count width (e.g., "99" = 2)
	cachedCommitAddWidth     int // max commit "+N" width
	cachedCommitRemWidth     int // max commit "-N" width
	cachedCommitTimeWidth    int // max relative time width (e.g., "12 months")
	cachedCommitAbsTimeWidth int // max absolute time width for snapshots (e.g., "Feb 13 05:51")
	cachedCommitSubjWidth    int // max subject width (capped at 120)
	cachedStructDiffWidth    int // max structural diff content width

	// Inline diff cache - avoids recomputing Myers diff on every render
	inlineDiffCache map[inlineDiffKey]inlineDiffResult

	// Loading indicator - shows spinner while files are being fetched/parsed
	spinner        spinner.Model     // animated spinner for loading state
	loadingFiles   map[int]time.Time // file index -> time loading started
	spinnerTicking bool              // true if a spinner tick chain is already running

	// Startup loading - prefetch content for all supported files on startup
	startupQueue []int // file indices waiting to be loaded on startup
	// startupInFlight holds the files the startup queue is loading: a
	// slot is freed when that file's highlight arrives, not any file's.
	startupInFlight map[int]bool
	// commitQueue and commitInFlight are the same for commits whose diff is
	// read in the background. See queueForFold.
	commitQueue    []int
	commitInFlight map[int]bool

	// pendingHighlights counts the highlights asked for by AllContentLoadedMsg
	// that haven't arrived. rowsFlushPending is true while a rowsFlushMsg is
	// due, and rowsFlushTook is how long the last one's rebuild took. See
	// settleDirtyRows.
	pendingHighlights int
	rowsFlushPending  bool
	rowsFlushTook     time.Duration

	// frame holds the last view drawn, and reuseFrame is true if View can
	// return it again. See holdFrame.
	frame      *drawnFrame
	reuseFrame bool

	startupQueuedInit bool // true once startup queue has been initialized

	// Focus state - true when terminal has focus
	focused bool

	// Focus colour mode - dims content outside current hunk to reduce visual clutter
	focusColour bool

	// Move detection mode - highlights blocks of code that were moved between locations
	// Toggle and results are per-commit so each commit can be independently inspected.
	moveDetectMin     int                        // min consecutive lines for a move block (default 2)
	moveDetectCommits map[int]bool               // commit index -> enabled
	moveDetectResults map[int]*movedetect.Result // commit index -> cached result

	// Clipboard
	clipboard Clipboard // clipboard interface for copy/paste

	// Comment data - shared across windows (the actual stored comments)
	commentDisplayMode CommentDisplayMode                 // which comments to display (unresolved/all/none)
	collapsedComments  map[string]bool                    // individually collapsed comments, keyed by comment ID
	comments           map[commentKey][]*ticketdb.Comment // comment threads per line (sorted by Created asc)
	commentStore       *ticketdb.Store                    // git-backed persistent storage
	commentIndex       *ticketdb.Index                    // full index loaded once at startup
	loadedCommentIDs   map[string]bool                    // tracks fetched comment IDs to avoid re-reads
	// provisionalComments holds the IDs shown by a text-only match (the
	// line's text, not its anchor). They aren't marked loaded, so a later
	// exact match on another file moves the comment there.
	provisionalComments map[string]bool
	commentBranchFilter CommentBranchFilter // branch-based comment filter mode
	currentBranch       string              // current branch name for comment filtering
	pr                  *PRInfo             // the pull request being viewed, if any (tags new comments)
	allStoreComments    []*ticketdb.Comment // all comments from store (nil until loaded; loaded after first paint)
	storeCommentsLoad   storeCommentsLoad   // the after-first-paint load of allStoreComments
	cachedUnresolved    int                 // cached count of included unresolved comments
	cachedResolved      int                 // cached count of included resolved comments

	// Conflict state
	hasConflicts bool // true when repo is in a merge/rebase/cherry-pick conflict state

	// Status message (echo area)
	statusMessage     string    // message to display in status bar
	statusMessageTime time.Time // when the message was set (for auto-clear)
	// statusError is the last message set as an error. The status bar shows
	// statusMessage in the error style while the two are equal, so code that
	// replaces statusMessage need not reset it.
	statusError string

	// backgroundCheck, when set, runs once at startup as a tea.Cmd (see
	// WithBackgroundCheck).
	backgroundCheck func() (string, error)

	// Pagination state (log mode only)
	loadedCommitCount  int      // number of commits currently loaded
	totalCommitCount   int      // total commits in repo (0=unknown, -1=error)
	commitBatchSize    int      // commits per batch (default 100)
	commitMaxCount     int      // hard cap from -n flag (0=unlimited)
	expandAllBudget    int      // max files for full shift-tab expansion (default 500)
	autoUnfoldLimit    int      // max rows to auto-unfold on startup (default 800)
	loadingMoreCommits bool     // true when fetching next batch
	logArgs            []string // extra args for git log (ref ranges, pathspecs)
	logPathspec        []string // pathspec portion only (for filtering git show)

	// Reload state
	reloadFn func() ([]sidebyside.CommitSet, []Option, error) // closure to re-fetch data
	// reloadGen is the view generation: bumped by R and by a view swap
	// (resetViewState), which renumber every file. Each async result indexed
	// by file, or meant for one view, carries the generation it was asked
	// for in and is dropped when it no longer matches.
	reloadGen uint64
	// fileMoves lists the changes to file indices since the last generation
	// bump: files put ahead of the rest by a new snapshot
	// (insertSnapshotCommit), and a commit's skeleton files replaced by its
	// diff (applyCommitDiff). A file-indexed result carries the length of the
	// list when it was asked for, and fileIndexNow applies the later ones.
	fileMoves []fileMove

	// Snapshot state (diff mode only)
	autoSnapshots bool // true when snapshot-taking is enabled
	// snapshotChainSupplied is set by WithPersistedSnapshots, so a reload
	// can tell a chain read for it from one kept from before.
	snapshotChainSupplied bool
	// snapshotChainGen is bumped each time R replaces the snapshot chain
	// (a new branch or base, or a re-read). A snapshot taken for an older
	// chain is dropped even when its branch and base match again (A → B →
	// A), so it can't be saved over the newer chain's tip.
	snapshotChainGen uint64
	showSnapshots    bool     // true when snapshot view is currently displayed
	snapshots        []string // list of snapshot commit SHAs (index 0 is initial snapshot)
	snapshotCount    int      // counter for "Diff N" naming
	allMode          bool     // true if --all flag was used (include untracked files in snapshots)
	baseSHA          string   // SHA of the base ref we're diffing against (for keying snapshot refs)
	branch           string   // current branch name (for scoping snapshot refs)
	// snapshotPathspec limits the snapshot timeline and S's diffs to the
	// CLI's paths ("--" first), as the normal diff is.
	snapshotPathspec []string

	// Cached view state for S-key toggle between normal and snapshot views
	normalViewCommits   []sidebyside.CommitSet // base→WT commit(s)
	snapshotViewCommits []sidebyside.CommitSet // snapshot view with R-key additions (nil = not yet built)
	// deferredHistory is a timeline that arrived while a comment editor was
	// open: swapping it in would drop the draft, so it waits until no
	// editor is open (releaseDeferredHistory).
	deferredHistory *SnapshotHistoryReadyMsg
	// snapshotBuild is the newest timeline build asked for
	// (buildSnapshotHistoryCmd) and whether its result is still to come.
	snapshotBuild snapshotBuildState

	// Help screen
	helpMode   bool     // true when help screen is displayed
	helpScroll int      // scroll offset in help content
	helpLines  []string // pre-rendered help content lines
}

// DefaultHScrollStep is the default number of columns to scroll horizontally.
const DefaultHScrollStep = 4

// DefaultCommitBatchSize is the number of commits to load per batch in log mode.
const DefaultCommitBatchSize = 100

// PaginationScrollThreshold is the number of rows from the end to trigger loading more commits.
const PaginationScrollThreshold = 20

// MaxWindows is the maximum number of windows allowed.
const MaxWindows = 2

// w returns the active window. This is the primary way to access per-window state.
// Use this for modifications (pointer receiver methods).
// Lazily initializes the windows slice if empty (for backwards compatibility with tests).
func (m *Model) w() *Window {
	if len(m.windows) == 0 {
		m.windows = []*Window{newWindow()}
	}
	return m.windows[m.activeWindowIdx]
}

// wv returns the active window for value receiver methods (read-only access).
func (m Model) wv() *Window {
	if len(m.windows) == 0 {
		// Can't modify the slice in a value receiver, so return a temporary window
		// This case should rarely happen in practice
		return newWindow()
	}
	return m.windows[m.activeWindowIdx]
}

// newWindow creates a new Window with default state.
func newWindow() *Window {
	return &Window{
		scroll:             0,
		hscroll:            0,
		narrow:             NarrowScope{},
		fileFoldLevels:     make(map[int]sidebyside.FoldLevel),
		commitFoldLevels:   make(map[int]sidebyside.CommitFoldLevel),
		commitInfoExpanded: make(map[int]bool),
		cachedRows:         nil,
		rowsCacheValid:     false,
		totalLines:         0,
	}
}

// fileFoldLevel returns the fold level for a file in the active window.
// Falls back to the data's default FoldLevel if no window override exists.
func (m *Model) fileFoldLevel(fileIdx int) sidebyside.FoldLevel {
	w := m.w()
	if w.fileFoldLevels == nil {
		w.fileFoldLevels = make(map[int]sidebyside.FoldLevel)
	}
	if level, ok := w.fileFoldLevels[fileIdx]; ok {
		return level
	}
	// Fall back to default from data
	if fileIdx >= 0 && fileIdx < len(m.files) {
		return m.files[fileIdx].FoldLevel
	}
	return sidebyside.FoldHeader
}

// setFileFoldLevel sets the fold level for a file in the active window.
func (m *Model) setFileFoldLevel(fileIdx int, level sidebyside.FoldLevel) {
	w := m.w()
	if w.fileFoldLevels == nil {
		w.fileFoldLevels = make(map[int]sidebyside.FoldLevel)
	}
	w.fileFoldLevels[fileIdx] = level
}

// commitFoldLevel returns the fold level for a commit in the active window.
// Falls back to the data's default FoldLevel if no window override exists.
func (m *Model) commitFoldLevel(commitIdx int) sidebyside.CommitFoldLevel {
	w := m.w()
	if w.commitFoldLevels == nil {
		w.commitFoldLevels = make(map[int]sidebyside.CommitFoldLevel)
	}
	if level, ok := w.commitFoldLevels[commitIdx]; ok {
		return level
	}
	// Fall back to default from data
	if commitIdx >= 0 && commitIdx < len(m.commits) {
		return m.commits[commitIdx].FoldLevel
	}
	return sidebyside.CommitFolded
}

// isCommitInfoExpanded returns whether commit info is expanded for a commit.
// Falls back to the default for the commit's fold level if no override exists.
func (m *Model) isCommitInfoExpanded(commitIdx int) bool {
	w := m.w()
	if w.commitInfoExpanded != nil {
		if expanded, ok := w.commitInfoExpanded[commitIdx]; ok {
			return expanded
		}
	}
	return sidebyside.CommitInfoExpandedAt[m.commitFoldLevel(commitIdx)]
}

// setCommitInfoExpanded sets the commit info expanded state for a commit.
func (m *Model) setCommitInfoExpanded(commitIdx int, expanded bool) {
	w := m.w()
	if w.commitInfoExpanded == nil {
		w.commitInfoExpanded = make(map[int]bool)
	}
	w.commitInfoExpanded[commitIdx] = expanded
}

// setCommitFoldLevel sets the fold level for a commit in the active window.
func (m *Model) setCommitFoldLevel(commitIdx int, level sidebyside.CommitFoldLevel) {
	w := m.w()
	if w.commitFoldLevels == nil {
		w.commitFoldLevels = make(map[int]sidebyside.CommitFoldLevel)
	}
	w.commitFoldLevels[commitIdx] = level
}

// FileHighlight stores syntax highlighting spans for a file's old and new content.
type FileHighlight struct {
	OldSpans []highlight.Span // spans for old content
	NewSpans []highlight.Span // spans for new content

	// Where each line starts in that content (see lineOffsets).
	oldLines, newLines []int32
}

// FileStructure stores code structure maps for breadcrumbs and structural diff.
// NewStructure is used for breadcrumbs (current version of the file).
// OldStructure is used for structural diff (comparing old vs new).
type FileStructure struct {
	OldStructure   *structure.Map            // structure for old content (for structural diff)
	NewStructure   *structure.Map            // structure for new content (for breadcrumbs)
	StructuralDiff *structure.StructuralDiff // diff between old and new structure
}

// Option is a function that configures a Model.
type Option func(*Model)

// WithFetcher sets the content fetcher for lazy file content loading.
func WithFetcher(f *content.Fetcher) Option {
	return func(m *Model) {
		m.fetcher = f
	}
}

// WithGit sets the git interface for on-demand content fetching in log mode.
// This allows creating per-commit fetchers when expanding files.
func WithGit(g git.Git) Option {
	return func(m *Model) {
		m.git = g
	}
}

// WithConflicts marks the model as being in a merge/rebase conflict state,
// enabling conflict marker highlighting in the view.
func WithConflicts() Option {
	return func(m *Model) {
		m.hasConflicts = true
	}
}

// WithDebugMode enables debug mode, which displays memory and goroutine
// stats in the status bar and writes a debug log to /tmp/dfd-debug.log.
func WithDebugMode() Option {
	return func(m *Model) {
		m.debugMode = true
		f, err := os.OpenFile("/tmp/dfd-debug.log", os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
		if err == nil {
			m.debugLog = log.New(f, "dfd: ", log.Ltime|log.Lmicroseconds)
			m.debugLog.Println("debug logging started")
		}
	}
}

// logf writes to the debug log file if debug mode is enabled. No-op otherwise.
func (m *Model) logf(format string, args ...interface{}) {
	if m.debugLog != nil {
		m.debugLog.Printf(format, args...)
	}
}

// WithPagination configures pagination state for log mode.
// loaded is the number of commits currently loaded, batchSize is commits per batch.
func WithPagination(loaded, batchSize int) Option {
	return func(m *Model) {
		m.loadedCommitCount = loaded
		m.commitBatchSize = batchSize
	}
}

// WithCommitLimit sets a hard cap on the number of commits to load (from -n flag).
// When set, pagination stops once this many commits have been loaded.
// 0 means unlimited.
func WithCommitLimit(n int) Option {
	return func(m *Model) {
		m.commitMaxCount = n
	}
}

// WithLogArgs sets extra arguments for git log commands (ref ranges, pathspecs).
// These are passed through to LogPathsOnlyRange and LogMetaOnlyRange for pagination.
func WithLogArgs(args []string) Option {
	return func(m *Model) {
		m.logArgs = args
	}
}

// WithLogPathspec sets the pathspec portion of the log filter (e.g. ["--", "Makefile"]).
// This is passed to git show when loading individual commit diffs, so only the
// requested paths are shown rather than the full commit.
func WithLogPathspec(pathspec []string) Option {
	return func(m *Model) {
		m.logPathspec = pathspec
	}
}

// WithClipboard sets the clipboard implementation.
func WithClipboard(c Clipboard) Option {
	return func(m *Model) {
		m.clipboard = c
	}
}

// WithTruncatedFileCount sets the number of files that were truncated.
func WithTruncatedFileCount(count int) Option {
	return func(m *Model) {
		m.truncatedFileCount = count
		// Also update the commit set if present
		if len(m.commits) > 0 {
			m.commits[0].TruncatedFileCount = count
		}
	}
}

// WithAllMode sets whether --all flag was used.
// This affects snapshot creation (include untracked files).
func WithAllMode(allMode bool) Option {
	return func(m *Model) {
		m.allMode = allMode
	}
}

// WithAutoSnapshots enables or disables automatic snapshot-taking.
// Snapshots are only available when the diff involves the working tree.
func WithAutoSnapshots(enabled bool) Option {
	return func(m *Model) {
		m.autoSnapshots = enabled
	}
}

// WithShowSnapshots sets the initial snapshot view state.
// When true, the TUI starts in snapshot view showing the snapshot timeline.
func WithShowSnapshots(enabled bool) Option {
	return func(m *Model) {
		m.showSnapshots = enabled
	}
}

// WithSnapshotViewCommits provides pre-built snapshot timeline commits.
// Used at startup when --snapshots flag or show_snapshots config is set.
func WithSnapshotViewCommits(commits []sidebyside.CommitSet) Option {
	return func(m *Model) {
		m.snapshotViewCommits = commits
	}
}

// WithBaseSHA sets the SHA of the base ref we're diffing against.
// This is used as part of the key for persisting snapshot refs.
func WithBaseSHA(sha string) Option {
	return func(m *Model) {
		m.baseSHA = sha
	}
}

// WithSnapshotPathspec limits the snapshot diffs (the in-app timeline and S)
// to the CLI's pathspec, given with its leading "--".
func WithSnapshotPathspec(pathspec []string) Option {
	return func(m *Model) {
		m.snapshotPathspec = pathspec
	}
}

// WithBranch sets the current branch name for scoping snapshot refs. Reload
// (R) passes it again: a changed branch or base starts that key's chain.
func WithBranch(branch string) Option {
	return func(m *Model) {
		m.branch = branch
	}
}

// WithCommentBranch overrides the branch used for comment filtering.
// This is set by the -b/--branch CLI flag to view comments from another branch,
// and for a PR's branch. R clears the branch before applying the reload's
// options, so a reload that should keep it passes it again.
func WithCommentBranch(branch string) Option {
	return func(m *Model) {
		m.currentBranch = branch
	}
}

// PRInfo describes the pull request being viewed (dfd log/diff/show pr:N).
// Comments created while it is set are tagged with it.
type PRInfo struct {
	Repo    string // host/owner/repo, stored as the comment's PR_REMOTE
	Number  int    // stored as PR
	Branch  string // stored as BRANCH: the local branch if the PR is checked out, else the PR's head branch
	HeadOID string // stored as BRANCH_HEAD: the PR head commit as fetched
}

// WithPR sets the pull request being viewed. Also used on reload (R), after
// the PR has been refetched.
func WithPR(pr PRInfo) Option {
	return func(m *Model) {
		m.pr = &pr
	}
}

// WithBackgroundCheck sets a check run once at startup, off the UI thread,
// such as asking the forge whether a pull request loaded from the local cache
// has changed. A non-empty message goes to the status bar; an error goes
// there as an error. Neither blocks or fails the load, and a result that
// arrives after a reload (R) is dropped.
func WithBackgroundCheck(fn func() (string, error)) Option {
	return func(m *Model) {
		m.backgroundCheck = fn
	}
}

// WithStatusError opens the TUI with msg shown in the status bar as an error,
// for a problem found before the TUI started.
func WithStatusError(msg string) Option {
	return func(m *Model) {
		m.statusMessage = msg
		m.statusError = msg
		m.statusMessageTime = time.Now()
	}
}

// WithStatusMessage opens the TUI with msg shown in the status bar.
func WithStatusMessage(msg string) Option {
	return func(m *Model) {
		m.statusMessage = msg
		m.statusMessageTime = time.Now()
	}
}

// WithPersistedSnapshots sets the initial snapshots loaded from persistence.
// This is used with continue mode to resume from a previous session.
func WithPersistedSnapshots(snapshots []string) Option {
	return func(m *Model) {
		m.snapshots = snapshots
		m.snapshotCount = len(snapshots)
		m.snapshotChainSupplied = true
	}
}

// WithReloadFunc sets the closure used to re-fetch diff/log data for hard reset (R key).
// The closure should re-run the same git commands and return fresh commits and options.
func WithReloadFunc(fn func() ([]sidebyside.CommitSet, []Option, error)) Option {
	return func(m *Model) {
		m.reloadFn = fn
	}
}

// WithCommentStore sets the git-backed comment store for persistence.
func WithCommentStore(store *ticketdb.Store) Option {
	return func(m *Model) {
		m.commentStore = store
	}
}

// WithConfig applies user configuration. It should be placed before other
// Options so that CLI flags (applied via later Options) take precedence.
func WithConfig(cfg config.Config) Option {
	return func(m *Model) {
		m.keys = ApplyKeysConfig(cfg.Keys)
		if err := ValidateBindings(m.keys); err != nil {
			m.statusMessage = "config: " + err.Error()
			m.statusMessageTime = time.Now()
		}
		ApplyTheme(cfg.Theme)
		if cfg.Theme.Syntax != nil {
			m.highlighter = highlight.NewWithTheme(buildHighlightTheme(cfg.Theme.Syntax))
		}
		if cfg.Features.HScrollStep != nil {
			m.hscrollStep = *cfg.Features.HScrollStep
		}
		if cfg.Features.CommitBatchSize != nil {
			m.commitBatchSize = *cfg.Features.CommitBatchSize
		}
		if cfg.Features.ExpandAllBudget != nil {
			m.expandAllBudget = *cfg.Features.ExpandAllBudget
		}
		if cfg.Features.AutoUnfoldLimit != nil {
			m.autoUnfoldLimit = *cfg.Features.AutoUnfoldLimit
		}
		if cfg.Features.ChordTimeoutMs != nil {
			m.chordTimeout = time.Duration(*cfg.Features.ChordTimeoutMs) * time.Millisecond
		}
		if cfg.Features.MoveDetectMin != nil {
			m.moveDetectMin = *cfg.Features.MoveDetectMin
		}
	}
}

// New creates a new Model with the given file pairs.
// This wraps files in a single CommitSet for backward compatibility.
func New(files []sidebyside.FilePair, opts ...Option) Model {
	// Wrap files in a CommitSet
	commit := sidebyside.CommitSet{
		Files:       files,
		FoldLevel:   sidebyside.CommitFileHeaders, // Start with files visible
		FilesLoaded: true,                         // Files are already provided
	}
	return NewWithCommits([]sidebyside.CommitSet{commit}, opts...)
}

// NewWithCommits creates a new Model with the given commit sets.
// Use this for log view or when commit metadata is available.
// now returns the current time via the model's clock seam, defaulting to
// time.Now when unset. Tests pin nowFunc so relative-time rendering (e.g.
// "2 years ago") is deterministic.
func (m Model) now() time.Time {
	if m.nowFunc != nil {
		return m.nowFunc()
	}
	return time.Now()
}

func NewWithCommits(commits []sidebyside.CommitSet, opts ...Option) Model {
	// Initialize spinner with compact style and slower speed
	s := spinner.New()
	s.Spinner = spinner.MiniDot
	s.Spinner.FPS = time.Second / 6 // 6 fps

	m := Model{
		commits:             commits,
		windows:             []*Window{newWindow()}, // start with one window
		activeWindowIdx:     0,
		windowSplitRatio:    0.5,  // default 50/50 vertical split
		windowSplitRatioH:   0.5,  // default 50/50 horizontal split
		windowSplitV:        true, // default to vertical split when created
		keys:                DefaultKeyMap(),
		hscrollStep:         DefaultHScrollStep,
		chordTimeout:        time.Duration(config.DefaultChordTimeoutMs) * time.Millisecond,
		expandAllBudget:     config.DefaultExpandAllBudget,
		autoUnfoldLimit:     config.DefaultAutoUnfoldLimit,
		moveDetectMin:       config.DefaultMoveDetectMin,
		highlighter:         highlight.New(),
		highlightSpans:      make(map[int]*FileHighlight),
		structureMaps:       make(map[int]*FileStructure),
		inlineDiffCache:     make(map[inlineDiffKey]inlineDiffResult),
		spinner:             s,
		loadingFiles:        make(map[int]time.Time),
		focused:             true,
		focusColour:         false,
		clipboard:           &SystemClipboard{},
		comments:            make(map[commentKey][]*ticketdb.Comment),
		collapsedComments:   make(map[string]bool),
		loadedCommentIDs:    make(map[string]bool),
		provisionalComments: make(map[string]bool),
		maxNewContentWidth:  90,   // sensible default; recalculated on 'r' refresh
		maxLineNumSeen:      9999, // default gives 4-digit gutter; recalculated on 'r' refresh
		// Column width defaults - recalculated on 'r' refresh
		cachedCommitFileCount:    2,   // "99" files
		cachedCommitAddWidth:     5,   // "+9999"
		cachedCommitRemWidth:     5,   // "-9999"
		cachedCommitTimeWidth:    3,   // "16h"
		cachedCommitAbsTimeWidth: 12,  // "Feb 13 05:51"
		cachedCommitSubjWidth:    100, // reasonable subject length
		cachedStructDiffWidth:    0,   // structural diff width; 0 until 'r' refresh
	}

	// Flatten files from all commits and track boundaries
	m.commitFileStarts = make([]int, len(commits))
	for i, c := range commits {
		m.commitFileStarts[i] = len(m.files)
		m.files = append(m.files, c.Files...)
		m.truncatedFileCount += c.TruncatedFileCount
	}

	for _, opt := range opts {
		opt(&m)
	}

	// If starting in snapshot view, cache the normal commits and swap to snapshot view.
	// This must happen here (not Init) because Init has a value receiver.
	if m.showSnapshots && m.snapshotViewCommits != nil {
		m.normalViewCommits = make([]sidebyside.CommitSet, len(m.commits))
		copy(m.normalViewCommits, m.commits)
		m.commits = m.snapshotViewCommits
		m.rebuildFilesFromCommits()
	}

	// Load comment index early (before Init, which has a value receiver).
	// The index is a pointer field, so it must be set here on the real model.
	m.loadCommentIndex()
	// Reading every comment for the top-bar count is slow in a large store,
	// so it runs after first paint: mark it here and Init issues the read.
	m.startStoreCommentsLoad()

	m.calculateTotalLines()

	return m
}

// estimateNormalRows calculates how many rows would be displayed if all files
// were at FoldStructure level. Used to determine initial fold state.
func (m Model) estimateNormalRows() int {
	total := 0
	for i, fp := range m.files {
		// Header structure: top border (first file only) + header + spacer + trailing border
		if i == 0 {
			total++ // top border for first file
		}
		total += 3 // header + spacer + trailing border

		// Pairs plus hunk separators
		total += len(fp.Pairs)
		total += m.countHunkSeparators(fp)

		// 4 blank lines after content
		total += 4
	}
	// Summary row
	if len(m.files) > 0 {
		total++
	}
	return total
}

// countHunkSeparators counts the number of hunk boundaries in a file's pairs.
func (m Model) countHunkSeparators(fp sidebyside.FilePair) int {
	count := 0
	var prevOld, prevNew int
	for i, pair := range fp.Pairs {
		if i > 0 {
			// Check for gap in line numbers (hunk boundary)
			oldGap := prevOld > 0 && pair.Old.Num > 0 && pair.Old.Num > prevOld+1
			newGap := prevNew > 0 && pair.New.Num > 0 && pair.New.Num > prevNew+1
			if oldGap || newGap {
				count++
			}
		}
		if pair.Old.Num > 0 {
			prevOld = pair.Old.Num
		}
		if pair.New.Num > 0 {
			prevNew = pair.New.Num
		}
	}
	return count
}

// calculateTotalLines counts total lines including file headers and hunk separators.
// Also updates maxLineNumSeen based on visible line numbers and maxLessWidth for status bar.
func (m *Model) calculateTotalLines() {
	// Rebuild the rows cache, which also updates totalLines, maxLineNumSeen, and maxLessWidth
	m.rebuildRowsCache()
}

// updateMaxLessWidth updates maxLessWidth if the current totalLines would require more width.
// This is called from calculateTotalLines to ensure the less indicator never shrinks.
func (m *Model) updateMaxLessWidth() {
	if m.w().totalLines == 0 {
		return
	}
	// Calculate width for worst case: "line TOTAL/TOTAL (END)"
	maxIndicator := formatLessIndicator(m.w().totalLines, m.w().totalLines, 100, true)
	width := displayWidth(maxIndicator)
	if width > m.maxLessWidth {
		m.maxLessWidth = width
	}
}

// Init implements tea.Model.
// Triggers async highlighting for all files except the first (which is highlighted sync in New).
// Also triggers async stats loading if any commits don't have stats loaded.
func (m Model) Init() tea.Cmd {
	var cmds []tea.Cmd

	// Match comments for any files that already have content (single-commit mode).
	// In log mode, files are skeletons here — comments match later in loadCommitDiff.
	// Note: commentIndex is loaded in NewWithCommits (Init has a value receiver,
	// so pointer field assignments here would be lost).
	m.matchCommentsForFiles(0, len(m.files))

	// Fetch total commit count for pagination (if pagination is enabled)
	if m.git != nil && m.loadedCommitCount > 0 {
		cmds = append(cmds, m.fetchTotalCommitCount())
	}

	// Read every stored comment for the top-bar count (see startStoreCommentsLoad).
	if cmd := m.loadStoreCommentsCmd(); cmd != nil {
		cmds = append(cmds, cmd)
	}

	// Check if we need to load stats asynchronously
	if m.needsStatsLoad() {
		cmds = append(cmds, m.fetchInitialCommitStats()...)
	}

	// Cache the normal view commits (base→WT diff) for toggle
	// Take initial snapshot for diff mode if enabled
	if m.autoSnapshots && m.git != nil {
		cmds = append(cmds, m.createSnapshot())
	}

	if cmd := m.runBackgroundCheck(); cmd != nil {
		cmds = append(cmds, cmd)
	}

	return tea.Batch(cmds...)
}

// runBackgroundCheck returns a command running the startup background check,
// or nil when there is none.
func (m Model) runBackgroundCheck() tea.Cmd {
	if m.backgroundCheck == nil {
		return nil
	}
	check := m.backgroundCheck
	gen := m.reloadGen
	return func() tea.Msg {
		text, err := check()
		return BackgroundCheckMsg{Text: text, Err: err, Gen: gen}
	}
}

// createSnapshot returns a command that creates a snapshot of the working tree.
// Parent is the last snapshot if any exist, otherwise baseSHA.
func (m Model) createSnapshot() tea.Cmd {
	if m.git == nil {
		return nil
	}

	gitClient := m.git
	baseSHA := m.baseSHA

	// Parent is last snapshot if any exist, otherwise baseSHA. The snapshot
	// ref is expected to hold that last snapshot, or not to exist yet.
	parentSHA := baseSHA
	prevRef := ""
	if len(m.snapshots) > 0 {
		parentSHA = m.snapshots[len(m.snapshots)-1]
		prevRef = parentSHA
	}

	// Format commit message: "dfd: <sha> @ <datetime>"
	baseShort := baseSHA
	if len(baseShort) > 7 {
		baseShort = baseShort[:7]
	}
	dateStr := time.Now().Format("Jan 2 15:04")
	message := fmt.Sprintf("dfd: %s @ %s", baseShort, dateStr)

	branch := m.branch
	chainGen := m.snapshotChainGen
	return func() tea.Msg {
		sha, err := gitClient.CreateSnapshot(parentSHA, message)
		return SnapshotCreatedMsg{SHA: sha, PrevRef: prevRef, Subject: message, Date: dateStr, Err: err,
			Branch: branch, BaseSHA: baseSHA, ChainGen: chainGen}
	}
}

// commitNeedsStats reports whether a commit's line counts are still to be
// read with git log --numstat. A commit whose files are loaded from its
// parsed diff (dfd show, or a log commit already expanded) takes its counts
// from those files: they are limited to the same pathspec as the diff, which
// a numstat read of the commit need not be.
func commitNeedsStats(c sidebyside.CommitSet) bool {
	return c.Info.HasMetadata() && c.Info.SHA != "" && !c.StatsLoaded && !c.FilesLoaded
}

// needsStatsLoad returns true if any commit needs stats to be loaded.
func (m Model) needsStatsLoad() bool {
	for _, commit := range m.commits {
		if commitNeedsStats(commit) {
			return true
		}
	}
	return false
}

// statsFirstPageSize is how many commits the first startup stats read covers,
// so the screenful of commit rows gets its line counts without waiting for
// the read of the whole loaded batch. A terminal taller than this sees the
// rows below fill in with the second read.
const statsFirstPageSize = 60

// firstCommitNeedingStats returns the index of the first commit whose stats
// aren't loaded, or len(m.commits) when all are.
func (m Model) firstCommitNeedingStats() int {
	for i, commit := range m.commits {
		if commitNeedsStats(commit) {
			return i
		}
	}
	return len(m.commits)
}

// fetchInitialCommitStats returns the startup stats reads. Log mode starts
// with no stats loaded (main.go builds skeletons without them so the first
// frame isn't held up by git log --numstat), so the first screenful is read
// on its own, alongside a read of the rest.
func (m Model) fetchInitialCommitStats() []tea.Cmd {
	if m.git == nil {
		return nil
	}
	start := m.firstCommitNeedingStats()
	remaining := len(m.commits) - start
	if remaining <= 0 {
		return nil
	}
	var cmds []tea.Cmd
	if remaining <= statsFirstPageSize {
		cmds = []tea.Cmd{m.fetchCommitStatsRange(start, remaining)}
	} else {
		cmds = []tea.Cmd{
			m.fetchCommitStatsRange(start, statsFirstPageSize),
			m.fetchCommitStatsRange(start+statsFirstPageSize, remaining-statsFirstPageSize),
		}
	}
	var out []tea.Cmd
	for _, cmd := range cmds {
		if cmd != nil {
			out = append(out, cmd)
		}
	}
	return out
}

// fetchCommitStats returns a command that fetches stats for every commit from
// the first one without them to the end, asynchronously.
func (m Model) fetchCommitStats() tea.Cmd {
	if m.git == nil {
		return nil
	}
	start := m.firstCommitNeedingStats()
	if start >= len(m.commits) {
		return nil // All stats already loaded
	}
	return m.fetchCommitStatsRange(start, len(m.commits)-start)
}

// fetchCommitStatsRange returns a command that fetches stats for the
// commits that need them among count commits starting at startOffset,
// asynchronously, or nil when none do. The read names those commits by SHA
// (with the log's pathspec) rather than walking the log again, so a commit
// made since the list was read can't take their place.
func (m Model) fetchCommitStatsRange(startOffset, count int) tea.Cmd {
	gitClient := m.git
	if gitClient == nil {
		return nil
	}
	end := startOffset + count
	if end > len(m.commits) {
		end = len(m.commits)
	}
	var shas []string
	for i := startOffset; i < end; i++ {
		if commitNeedsStats(m.commits[i]) {
			shas = append(shas, m.commits[i].Info.SHA)
		}
	}
	if len(shas) == 0 {
		return nil
	}
	pathspec := m.logPathspec

	return func() tea.Msg {
		commits, err := gitClient.LogStatsForCommits(shas, pathspec...)
		if err != nil {
			return CommitStatsLoadedMsg{Stats: nil}
		}

		// Build stats map keyed by SHA
		stats := make(map[string]CommitStats)
		for _, c := range commits {
			totalAdded := 0
			totalRemoved := 0
			var fileStats []FileStats
			for _, f := range c.Files {
				added := f.Added
				removed := f.Removed
				if added < 0 {
					added = 0
				}
				if removed < 0 {
					removed = 0
				}
				totalAdded += added
				totalRemoved += removed
				fileStats = append(fileStats, FileStats{
					Added:   f.Added,
					Removed: f.Removed,
				})
			}
			stats[c.Meta.SHA] = CommitStats{
				TotalAdded:   totalAdded,
				TotalRemoved: totalRemoved,
				FileStats:    fileStats,
			}
		}

		return CommitStatsLoadedMsg{Stats: stats}
	}
}

// commentMaxVisibleLines returns the maximum number of input lines to show.
// This is max(10, 20% of viewport height).
func (m Model) commentMaxVisibleLines() int {
	twentyPercent := m.height * 20 / 100
	if twentyPercent < 10 {
		return 10
	}
	return twentyPercent
}

// commentPromptHeight returns the number of lines needed for the comment prompt.
// Returns 1 when not in comment mode (for normal status bar).
func (m Model) commentPromptHeight() int {
	if !m.w().commentMode {
		return 1
	}
	// Count visual (wrapped) lines
	totalLines := m.commentVisualLineCount()
	maxVisible := m.commentMaxVisibleLines()

	// Calculate visible content lines
	visibleLines := totalLines
	if visibleLines > maxVisible {
		visibleLines = maxVisible
	}

	// Add scroll indicators if content exceeds visible area
	extraLines := 0
	if totalLines > maxVisible {
		// Check if there's content above (scroll > 0)
		if m.w().commentScroll > 0 {
			extraLines++
		}
		// Check if there's content below
		if m.w().commentScroll+maxVisible < totalLines {
			extraLines++
		}
	}

	// Add 1 for the help line at the bottom
	return visibleLines + extraLines + 1
}

// baseContentHeight returns the height available for content without the comment prompt.
// This is used for cursor calculations to keep them stable when comment mode is active.
func (m Model) baseContentHeight() int {
	reserved := 5 // top bar (3 content lines + divider) + bottom bar
	h := m.height - reserved
	if h < 1 {
		return 1
	}
	return h
}

// contentHeight returns the height available for rendering content.
// This accounts for the comment prompt when in comment mode.
func (m Model) contentHeight() int {
	h := m.baseContentHeight()
	// Subtract space for comment prompt when in comment mode
	// (bottom bar is already counted in baseContentHeight)
	if m.w().commentMode {
		h -= m.commentPromptHeight() - 1 // -1 since bottom bar already counted
	}
	if h < 1 {
		return 1
	}
	return h
}

// cursorOffset returns the preferred offset from the top of the viewport where the cursor sits.
// This is 20% of the base content height (ignores comment prompt to keep cursor stable).
// Note: The actual cursor position may be higher when near the top of content - see cursorViewportRow().
func (m Model) cursorOffset() int {
	return m.baseContentHeight() * 20 / 100
}

// cursorViewportRow returns the actual row in the viewport where the cursor appears.
// Near the top of content, the cursor moves up to keep content at the top of screen.
// Once scroll reaches cursorOffset, the cursor stays at the fixed 20% position.
func (m Model) cursorViewportRow() int {
	offset := m.cursorOffset()
	if m.w().scroll < offset {
		return m.w().scroll
	}
	return offset
}

// contentStartLine returns which line of content appears at the top of the viewport.
// Near the top, content starts at line 0. Once scroll exceeds cursorOffset,
// content scrolls up and this returns a positive value.
func (m Model) contentStartLine() int {
	offset := m.cursorOffset()
	if m.w().scroll <= offset {
		return 0
	}
	return m.w().scroll - offset
}

// cursorLine returns the display row index that the cursor points to.
// In the new cursor model, scroll directly represents the cursor line.
func (m Model) cursorLine() int {
	return m.w().scroll
}

// minScroll returns the minimum valid scroll offset.
// The cursor can reach the first content row (row 0, the header).
func (m Model) minScroll() int {
	return 0
}

// maxScroll returns the maximum valid scroll offset.
// This allows the cursor to reach the last line of content.
func (m Model) maxScroll() int {
	if m.w().totalLines == 0 {
		return 0
	}
	return m.w().totalLines - 1
}

// clampScroll ensures scroll is within valid bounds.
func (m *Model) clampScroll() {
	if min := m.minScroll(); m.w().scroll < min {
		m.w().scroll = min
	}
	if max := m.maxScroll(); m.w().scroll > max {
		m.w().scroll = max
	}
}

// StatusInfo contains information for the status bar.
type StatusInfo struct {
	CurrentFile       int                  // 1-based index of current file
	TotalFiles        int                  // total number of files
	FileName          string               // name of current file
	CurrentLine       int                  // 1-based line position in viewport
	TotalLines        int                  // total lines in diff
	Percentage        int                  // 0-100 percentage through diff
	AtEnd             bool                 // true if scrolled to the end
	FoldLevel         sidebyside.FoldLevel // fold level of current file
	FileStatus        string               // file status (added, deleted, renamed, modified)
	Added             int                  // number of added lines in current file
	Removed           int                  // number of removed lines in current file
	Breadcrumbs       string               // code structure breadcrumb (e.g., "type MyStruct > func myMethod")
	BreadcrumbEntries []structure.Entry    // structure entries for styled breadcrumb rendering
}

// StatusInfo computes information for the status bar based on cursor position.
func (m Model) StatusInfo() StatusInfo {
	info := StatusInfo{
		TotalFiles: len(m.files),
		TotalLines: m.w().totalLines,
	}

	if m.w().totalLines == 0 {
		return info
	}

	// Use cursor position (not scroll) to determine current file
	cursorPos := m.cursorLine()

	// Calculate current line (1-based, cursor position)
	info.CurrentLine = cursorPos + 1

	// Calculate percentage based on cursor position through the content
	if m.w().totalLines <= 1 {
		info.Percentage = 100
		info.AtEnd = true
	} else {
		maxCursor := m.w().totalLines - 1
		if cursorPos >= maxCursor {
			info.Percentage = 100
			info.AtEnd = true
		} else if cursorPos <= 0 {
			info.Percentage = 0
		} else {
			info.Percentage = (cursorPos * 100) / maxCursor
		}
	}

	// Find which file contains the cursor position
	fileIdx := m.currentFileIndex()
	if fileIdx >= 0 && fileIdx < len(m.files) {
		fp := m.files[fileIdx]

		// Calculate per-commit file number and total
		if len(m.commits) > 0 && len(m.commitFileStarts) > 0 {
			commitIdx := m.commitForFile(fileIdx)
			startIdx := m.commitFileStarts[commitIdx]
			endIdx := len(m.files)
			if commitIdx+1 < len(m.commits) {
				endIdx = m.commitFileStarts[commitIdx+1]
			}
			info.CurrentFile = fileIdx - startIdx + 1
			info.TotalFiles = endIdx - startIdx
		} else {
			// Legacy mode: use global file index
			info.CurrentFile = fileIdx + 1
		}

		info.FileName = formatFilePath(fp.OldPath, fp.NewPath)
		info.FoldLevel = m.fileFoldLevel(fileIdx)
		info.FileStatus = string(fileStatusFromPair(fp))
		info.Added, info.Removed = countFileStats(fp)

		// Get breadcrumbs for current source line
		info.BreadcrumbEntries = m.getEntriesForCursor(fileIdx, cursorPos)
		info.Breadcrumbs = formatBreadcrumbs(info.BreadcrumbEntries, 0)
	}
	// Summary row: leave file-specific fields at zero values (no file info shown)

	return info
}

// getEntriesForCursor returns structure entries for the cursor position.
// fileIdx is 0-based, cursorPos is the display row index.
func (m Model) getEntriesForCursor(fileIdx int, cursorPos int) []structure.Entry {
	// Get the display row at cursor position (use cache if valid)
	rows := m.w().cachedRows
	if !m.w().rowsCacheValid {
		rows = m.buildRows()
	}
	if cursorPos < 0 || cursorPos >= len(rows) {
		return nil
	}

	row := rows[cursorPos]

	// Only show breadcrumbs for content rows and certain separator rows
	// (not headers, separator tops, structural diff rows, etc.)
	if row.isHeader || row.isSeparatorTop ||
		row.isBlank || row.isHeaderSpacer || row.isHeaderTopBorder ||
		row.isStructuralDiff {
		return nil
	}

	// For separator and separator bottom rows, use the chunk's start line for breadcrumbs
	// This shows the breadcrumb when cursor is on or below the breadcrumb line in the separator
	if row.isSeparator || row.isSeparatorBottom {
		if row.chunkStartLine <= 0 {
			return nil
		}
		return m.getStructureAtLine(row.fileIndex, row.chunkStartLine)
	}

	// For comment rows, use the line number the comment belongs to
	if row.kind == RowKindComment {
		if row.commentLineNum <= 0 {
			return nil
		}
		return m.getStructureAtLine(row.fileIndex, row.commentLineNum)
	}

	// Get source line number from the new side only
	// Don't show breadcrumbs for deleted lines to avoid confusion
	if row.pair.New.Num <= 0 {
		return nil
	}
	sourceLine := row.pair.New.Num

	// Look up structure for this file (new side only)
	return m.getStructureAtLine(fileIdx, sourceLine)
}

// getBreadcrumbsForCursor returns formatted breadcrumbs for the cursor position.
// fileIdx is 0-based, cursorPos is the display row index.
func (m Model) getBreadcrumbsForCursor(fileIdx int, cursorPos int) string {
	entries := m.getEntriesForCursor(fileIdx, cursorPos)
	if len(entries) == 0 {
		return ""
	}
	// Use 0 for compact default (status bar will truncate as needed)
	return formatBreadcrumbs(entries, 0)
}

// getStructureAtLine returns structure entries containing the given line.
// Only works when full file content has been loaded (expanded view).
// Returns nil for files that only have pairs-based content.
func (m Model) getStructureAtLine(fileIdx int, lineNum int) []structure.Entry {
	// Only full-content structure is available - pairs-based structure can't be used
	// because line numbers would be relative to concatenated hunk content, not source.
	fs, ok := m.structureMaps[fileIdx]
	if !ok || fs == nil || fs.NewStructure == nil {
		return nil
	}

	return fs.NewStructure.AtLine(lineNum)
}

// formatBreadcrumbs formats structure entries as a breadcrumb string.
// Entries are expected to be ordered from outermost to innermost.
// maxWidth controls signature truncation (0 = use compact default).
// Output format: "type MyStruct > func (m Model) myMethod(ctx) -> error"
func formatBreadcrumbs(entries []structure.Entry, maxWidth int) string {
	if len(entries) == 0 {
		return ""
	}

	// Calculate width budget for each entry's signature
	// Reserve space for kind prefix and separators
	separatorWidth := 3 // " > "
	totalSeparators := len(entries) - 1
	reservedWidth := totalSeparators * separatorWidth

	// Rough estimate: divide remaining width among entries
	// (In practice, outer entries like "class Foo" are short, inner ones need more space)
	sigWidth := 0
	if maxWidth > 0 && len(entries) > 0 {
		// Give most of the budget to the innermost entry (last one)
		sigWidth = maxWidth - reservedWidth
		for _, e := range entries[:len(entries)-1] {
			// Estimate width for outer entries (kind + name + some buffer)
			outerWidth := len(e.Kind) + 1 + len(e.Name) + 5
			sigWidth -= outerWidth
		}
		if sigWidth < 20 {
			sigWidth = 20 // minimum reasonable width
		}
	}

	var parts []string
	for i, e := range entries {
		var part string
		// Use full width budget for innermost entry, compact for others
		entryWidth := 0
		if i == len(entries)-1 {
			// Subtract the "kind " prefix from available width
			kindPrefixLen := len(e.Kind) + 1
			entryWidth = sigWidth - kindPrefixLen
			if entryWidth < 0 {
				entryWidth = 0
			}
		}
		sig := e.FormatSignature(entryWidth)
		if sig != "" {
			part = e.Kind + " " + sig
		} else {
			part = e.Kind + " " + e.Name
		}
		parts = append(parts, part)
	}

	// Join with separator
	result := ""
	for i, part := range parts {
		if i > 0 {
			result += " > "
		}
		result += part
	}
	return result
}

// fileAtLine returns the file index (1-based) and filename at the given display line.
// Blank separator lines between files belong to the file above them.
func (m Model) fileAtLine(line int) (int, string) {
	if len(m.files) == 0 {
		return 0, ""
	}

	// Clamp line to valid range
	if line < 0 {
		line = 0
	}
	if line >= m.w().totalLines {
		// Past all content - return last file
		lastFile := m.files[len(m.files)-1]
		return len(m.files), formatFilePath(lastFile.OldPath, lastFile.NewPath)
	}

	// Use cached rows if valid, otherwise rebuild
	rows := m.w().cachedRows
	if !m.w().rowsCacheValid {
		rows = m.buildRows()
	}
	if line >= len(rows) {
		// Shouldn't happen, but handle gracefully
		lastFile := m.files[len(m.files)-1]
		return len(m.files), formatFilePath(lastFile.OldPath, lastFile.NewPath)
	}

	row := rows[line]
	// Commit header or summary row has fileIndex = -1
	// Return 0 to indicate no specific file is selected
	if row.fileIndex < 0 {
		return 0, ""
	}
	// Top border rows have fileIndex set to the next file, but for status
	// bar purposes we don't want to switch to showing that file until the
	// cursor is actually on the header itself. Show the previous file instead.
	if row.isHeaderTopBorder {
		prevIdx := row.fileIndex - 1
		if prevIdx >= 0 && prevIdx < len(m.files) {
			return prevIdx + 1, formatFilePath(
				m.files[prevIdx].OldPath,
				m.files[prevIdx].NewPath,
			)
		}
		return 0, ""
	}
	return row.fileIndex + 1, formatFilePath(
		m.files[row.fileIndex].OldPath,
		m.files[row.fileIndex].NewPath,
	)
}

// formatFilePath returns a display-friendly file path.
func formatFilePath(oldPath, newPath string) string {
	// Prefer new path unless it's /dev/null (deleted file)
	var path string
	if newPath == "/dev/null" {
		path = oldPath
	} else {
		path = newPath
	}
	// Strip common prefixes
	if len(path) > 2 && (path[:2] == "a/" || path[:2] == "b/") {
		path = path[2:]
	}
	return path
}

// updateMaxLineNum updates maxLineNumSeen if n is larger (never shrinks).
func (m *Model) updateMaxLineNum(n int) {
	if n > m.maxLineNumSeen {
		m.maxLineNumSeen = n
	}
}

// updateMaxLineNumSeen scans all file pairs to find the largest line number.
// Called on 'r' refresh to adjust gutter width for large files.
func (m *Model) updateMaxLineNumSeen() {
	for _, fp := range m.files {
		for _, pair := range fp.Pairs {
			m.updateMaxLineNum(pair.Old.Num)
			m.updateMaxLineNum(pair.New.Num)
		}
	}
}

// commentContentWidth returns the text width available inside a comment box.
// This mirrors the layout math in renderCommentRow and getVisibleRows.
func (m *Model) commentContentWidth() int {
	lineNumW := m.lineNumWidth()
	gutterWidth := 2 + lineNumW // arrow(1) + space(1) + lineNum

	// Compute leftHalfWidth the same way getVisibleRows does.
	gutterOverhead := 1 + 1 + lineNumW + 1 + 4
	targetLeftContent := 90
	if m.maxNewContentWidth < targetLeftContent {
		targetLeftContent = m.maxNewContentWidth
	}
	defaultHalf := (m.width - 3) / 2
	leftContentAt50 := defaultHalf - gutterOverhead
	minRightWidth := 1 + 1 + lineNumW + 1 + 2

	var leftHalfWidth int
	if leftContentAt50 >= targetLeftContent {
		leftHalfWidth = defaultHalf
	} else {
		targetLeftWidth := gutterOverhead + targetLeftContent
		maxLeftWidth := m.width - 3 - minRightWidth
		leftHalfWidth = targetLeftWidth
		if leftHalfWidth > maxLeftWidth {
			leftHalfWidth = maxLeftWidth
		}
	}

	boxWidth := leftHalfWidth - gutterWidth
	if boxWidth < 6 {
		boxWidth = 6
	}
	contentWidth := boxWidth - 4 // │ + space + space + │
	if contentWidth < 1 {
		contentWidth = 1
	}
	return contentWidth
}

// lineNumWidth returns the width needed for line numbers based on the largest seen.
// Minimum width is 4 to handle typical files up to 9999 lines.
func (m *Model) lineNumWidth() int {
	// Fall back to scanning if not initialized (e.g., in tests)
	if m.maxLineNumSeen == 0 {
		m.updateMaxLineNumSeen()
	}
	width := 4 // minimum
	n := m.maxLineNumSeen
	for n >= 10000 {
		width++
		n /= 10
	}
	return width
}

// updateMaxNewContentWidth scans visible content to update maxNewContentWidth.
// Only grows, never shrinks (prevents jitter when divider position changes).
// Measures new-side content (displayed on the left).
func (m *Model) updateMaxNewContentWidth() {
	for fileIdx, fp := range m.files {
		if m.fileFoldLevel(fileIdx) != sidebyside.FoldHunks {
			continue // only measure content width for hunk view (FoldHunks)
		}

		// In full-file view, measure full content lines instead of pairs
		if fp.ShowFullFile && fp.HasContent() {
			for _, line := range fp.NewContent {
				if line != "" {
					w := displayWidth(expandTabs(line))
					if w > m.maxNewContentWidth {
						m.maxNewContentWidth = w
					}
				}
			}
			continue
		}

		for _, pair := range fp.Pairs {
			if pair.New.Content != "" {
				w := displayWidth(expandTabs(pair.New.Content))
				if w > m.maxNewContentWidth {
					m.maxNewContentWidth = w
				}
			}
		}
	}
}

// updateColumnWidths recalculates cached column widths for file and commit headers.
// Called on 'r' refresh to align columns based on actual content.
func (m *Model) updateColumnWidths() {
	// Reset to allow shrinking on manual refresh
	m.cachedCommitFileCount = 0
	m.cachedCommitAddWidth = 0
	m.cachedCommitRemWidth = 0
	m.cachedCommitTimeWidth = 0
	m.cachedCommitAbsTimeWidth = 0
	m.cachedCommitSubjWidth = 0

	// Calculate commit header widths
	for commitIdx := range m.commits {
		commit := m.commits[commitIdx]
		startIdx := m.commitFileStarts[commitIdx]
		endIdx := len(m.files)
		if commitIdx+1 < len(m.commits) {
			endIdx = m.commitFileStarts[commitIdx+1]
		}
		commitFileCount := endIdx - startIdx

		// Calculate stats column widths (matching renderCommitHeaderRow logic)
		var commitAdded, commitRemoved int
		var statsKnown bool
		if commit.StatsLoaded {
			commitAdded = commit.TotalAdded
			commitRemoved = commit.TotalRemoved
			statsKnown = true
		} else {
			// Compute from files (same as render code)
			for i := startIdx; i < endIdx; i++ {
				added, removed := countFileStats(m.files[i])
				commitAdded += added
				commitRemoved += removed
			}
			statsKnown = commitAdded > 0 || commitRemoved > 0 || commitFileCount == 0 || commit.FilesLoaded
		}

		var aw, rw int
		if statsKnown {
			aw = len(fmt.Sprintf("+%d", commitAdded))
			rw = len(fmt.Sprintf("-%d", commitRemoved))
		} else {
			// Stats not loaded yet, use placeholder width ("+?" = 2 chars)
			aw = 2
			rw = 2
		}

		fw := len(fmt.Sprintf("%d", commitFileCount))
		if fw > m.cachedCommitFileCount {
			m.cachedCommitFileCount = fw
		}
		if aw > m.cachedCommitAddWidth {
			m.cachedCommitAddWidth = aw
		}
		if rw > m.cachedCommitRemWidth {
			m.cachedCommitRemWidth = rw
		}
		if commit.IsSnapshot {
			tw := len(formatAbsoluteTime(commit.Info.Date))
			if tw > m.cachedCommitAbsTimeWidth {
				m.cachedCommitAbsTimeWidth = tw
			}
		} else {
			tw := len(formatShortRelativeDate(m.now(), commit.Info.Date))
			if tw > m.cachedCommitTimeWidth {
				m.cachedCommitTimeWidth = tw
			}
		}
		sw := displayWidth(commit.Info.Subject) + commit.Info.RefsDisplayWidth()
		if sw > 120 {
			sw = 120
		}
		if sw > m.cachedCommitSubjWidth {
			m.cachedCommitSubjWidth = sw
		}
	}
}

// updateStructuralDiffWidth scans all files to find the max structural diff content width.
// Called on 'r' refresh to expand header box if structural diffs are wider than filenames.
func (m *Model) updateStructuralDiffWidth() {
	m.cachedStructDiffWidth = 0
	for fileIdx := range m.files {
		w := m.structuralDiffMaxContentWidth(fileIdx)
		if w > m.cachedStructDiffWidth {
			m.cachedStructDiffWidth = w
		}
	}
}

// RefreshLayout recalculates all dynamic layout metrics based on actual content
// and reloads comment state from the git store (picking up external changes).
// Called by 'r' key and useful in tests to get properly aligned output.
func (m *Model) RefreshLayout() {
	m.reloadComments()
	m.updateMaxLineNumSeen()
	m.updateMaxNewContentWidth()
	m.updateColumnWidths()
	m.updateStructuralDiffWidth()
	// The widths and the comments are shared by every window.
	m.invalidateAllRowCaches()
}

// rebuildRowsCache unconditionally rebuilds the cached rows.
// This also updates totalLines. Width metrics are updated on 'r' refresh.
func (m *Model) rebuildRowsCache() {
	// NOTE: maxLineNumSeen, maxNewContentWidth, and column widths are NOT updated
	// automatically here for performance. Press 'r' to refresh layout.

	m.w().cachedRows = m.buildWindowRows()
	m.w().rowsCacheValid = true
	m.w().rowsDirty = false
	m.w().loadsNotShown = nil
	m.w().totalLines = len(m.w().cachedRows)
	m.updateMaxLessWidth()
}

// buildWindowRows builds the active window's rows at the width it is drawn at:
// comment wrapping and header boxes depend on it, and a vertical split gives
// each window part of the screen.
func (m Model) buildWindowRows() []displayRow {
	m.width = m.windowWidth(m.activeWindowIdx)
	return m.buildRows()
}

// windowWidth returns the width window i is drawn at, given the screen's width
// in m.width.
func (m Model) windowWidth(i int) int {
	if len(m.windows) < 2 || !m.windowSplitV || m.width <= 0 {
		return m.width
	}
	left, right := m.splitWidths()
	if i == 0 {
		return left
	}
	return right
}

// refillRowCaches builds the rows of every window whose cache is invalid, and
// keeps the scroll within the new rows. Update calls it after each message.
func (m *Model) refillRowCaches() {
	active := m.activeWindowIdx
	for i, w := range m.windows {
		if w.rowsCacheValid {
			continue
		}
		m.activeWindowIdx = i
		m.rebuildRowsCache()
		m.clampScroll()
	}
	m.activeWindowIdx = active
}

// invalidateAllRowCaches marks all windows' row caches as invalid.
// Use this when display data changes but row structure stays the same
// (e.g., stats loaded, highlighting applied).
func (m *Model) invalidateAllRowCaches() {
	for _, w := range m.windows {
		w.rowsCacheValid = false
	}
}

// rebuildAllRowCachesPreservingCursor rebuilds row caches for ALL windows,
// preserving each window's cursor position on the same logical row.
// Use this when shared state changes (e.g., comments added).
func (m *Model) rebuildAllRowCachesPreservingCursor() {
	savedActiveIdx := m.activeWindowIdx
	for i := range m.windows {
		m.activeWindowIdx = i
		m.rebuildRowsPreservingCursor()
	}
	m.activeWindowIdx = savedActiveIdx
}

// rebuildRowsPreservingCursor rebuilds the active window's rows. The cursor,
// and the start of a visual selection, stay on the same logical rows, which
// may have a different index in the new rows.
func (m *Model) rebuildRowsPreservingCursor() {
	w := m.w()
	cursor := m.getCursorRowIdentity()
	var anchor cursorRowIdentity
	if w.visualSelection.Active {
		anchor = m.rowIdentityAt(w.visualSelection.AnchorRow)
	}

	m.rebuildRowsCache()

	m.adjustScrollToRow(m.findRowOrNearestAbove(cursor))
	if w.visualSelection.Active {
		w.visualSelection.AnchorRow = m.findRowOrNearestAbove(anchor)
	}
}

// getRows returns the cached rows, rebuilding if necessary.
func (m *Model) getRows() []displayRow {
	if !m.w().rowsCacheValid {
		m.rebuildRowsCache()
	}
	return m.w().cachedRows
}

// currentCommitIndex returns the index of the commit the cursor is currently in.
// Returns -1 if the cursor is not on any commit (e.g. on a blank separator
// between commits, or on a top border that hasn't reached the header yet).
func (m *Model) currentCommitIndex() int {
	if len(m.commits) == 0 {
		return -1
	}

	// Get the row at the cursor position
	rows := m.getRows()
	cursorPos := m.cursorLine()

	// Past all content — return last commit
	if cursorPos >= len(rows) {
		return len(m.commits) - 1
	}

	if cursorPos >= 0 {
		row := rows[cursorPos]
		// For file rows, use fileIndex to determine the commit.
		// For top border rows, fileIndex points to the next file — but that's
		// the correct commit (the top border sits between files, and the file
		// line in the status bar shows the previous file while the commit line
		// should show whichever commit the next file belongs to).
		if row.fileIndex >= 0 {
			return m.commitForFile(row.fileIndex)
		}
		// For commit header/body rows, use commitIndex directly
		if row.commitIndex >= 0 && row.commitIndex < len(m.commits) {
			// Commit top border points to the next commit; don't switch yet.
			if row.isCommitHeaderTopBorder {
				if row.commitIndex > 0 {
					return row.commitIndex - 1
				}
				return -1
			}
			// Blank separator between commits is not "on" any commit.
			if row.commitBodyIsBlank {
				return -1
			}
			return row.commitIndex
		}
	}

	return -1
}

// currentCommit returns the commit set the cursor is currently in.
// Uses the cursor position to determine which commit is displayed.
func (m *Model) currentCommit() *sidebyside.CommitSet {
	idx := m.currentCommitIndex()
	if idx < 0 || idx >= len(m.commits) {
		return nil
	}
	return &m.commits[idx]
}

// toggleNarrow toggles narrow mode on/off.
// When entering narrow mode, determines the scope from the current cursor position.
// When exiting, tries to keep the cursor at its current content position in the widened view.
func (m *Model) toggleNarrow() {
	if m.w().narrow.Active {
		// Capture current position BEFORE clearing narrow mode
		currentIdentity := m.getCursorRowIdentity()
		narrowedFileIdx := m.w().narrow.FileIdx
		narrowedCommitIdx := m.w().narrow.CommitIdx

		// Clear narrow scope and rebuild rows
		m.w().narrow = NarrowScope{}
		m.rebuildRowsCache()

		// Strategy: try to find the current row in the widened view.
		// This keeps the user at the same content they were viewing.
		newRow := m.findRowOrNearestAbove(currentIdentity)
		if newRow >= 0 {
			m.w().scroll = newRow
			m.clampScroll()
			return
		}

		// Fallback: position at the header of the narrowed node.
		// This ensures the user sees what they were narrowed to.
		if narrowedFileIdx >= 0 {
			headerRow := m.findFileHeaderRow(narrowedFileIdx)
			if headerRow >= 0 {
				m.w().scroll = headerRow
				m.clampScroll()
				return
			}
		} else if narrowedCommitIdx >= 0 {
			headerRow := m.findCommitHeaderRow(narrowedCommitIdx)
			if headerRow >= 0 {
				m.w().scroll = headerRow
				m.clampScroll()
				return
			}
		}

		// Last resort: go to top
		m.w().scroll = m.minScroll()
		m.clampScroll()
		return
	}

	// Enter narrow mode: determine scope from cursor position
	rows := m.getRows()
	cursorPos := m.cursorLine()
	if cursorPos < 0 || cursorPos >= len(rows) {
		return // nothing to narrow to
	}

	row := rows[cursorPos]

	// Capture current position for preserving cursor after layout change
	currentIdentity := m.getCursorRowIdentity()

	// Determine scope based on what the cursor is on
	switch {
	case row.fileIndex >= 0:
		// On a file row: narrow to this file
		m.w().narrow.Active = true
		m.w().narrow.CommitIdx = m.commitForFile(row.fileIndex)
		m.w().narrow.FileIdx = row.fileIndex
		m.w().narrow.HunkIdx = -1
		m.w().narrow.CommitInfoOnly = false

	case row.kind == RowKindCommitInfoHeader || row.kind == RowKindCommitInfoBody ||
		row.kind == RowKindCommitInfoBottomBorder:
		// On a commit info row: narrow to just the commit info section
		m.w().narrow.Active = true
		m.w().narrow.CommitIdx = row.commitIndex
		m.w().narrow.FileIdx = -1
		m.w().narrow.HunkIdx = -1
		m.w().narrow.CommitInfoOnly = true

	case row.commitIndex >= 0 && !row.commitBodyIsBlank:
		// On a commit row (header, body): narrow to this commit (including files)
		m.w().narrow.Active = true
		m.w().narrow.CommitIdx = row.commitIndex
		m.w().narrow.FileIdx = -1
		m.w().narrow.HunkIdx = -1
		m.w().narrow.CommitInfoOnly = false

	default:
		// On a separator or other non-scoped row: don't enter narrow mode
		return
	}

	// Rebuild rows with the new scope
	m.rebuildRowsCache()

	// Preserve cursor position: find the same row in the narrowed view
	newRow := m.findRowOrNearestAbove(currentIdentity)
	if newRow >= 0 {
		m.w().scroll = newRow
	} else {
		m.w().scroll = 0
	}
	m.clampScroll()
}

// narrowNext navigates to the next node in the narrow traversal order.
// If not narrowed, enters narrow mode at the cursor (like toggleNarrow).
// Returns true if a navigation occurred.
func (m *Model) narrowNext() bool {
	if !m.w().narrow.Active {
		m.toggleNarrow()
		if m.w().narrow.Active {
			m.unfoldNarrowTarget()
			m.rebuildRowsCache()
			m.w().scroll = 0
			m.clampScroll()
		}
		return m.w().narrow.Active
	}

	next, ok := m.nextNarrowNode()
	if !ok {
		return false
	}

	m.w().narrow = next
	m.unfoldNarrowTarget()
	m.rebuildRowsCache()
	m.w().scroll = 0
	m.clampScroll()
	return true
}

// narrowPrev navigates to the previous node in the narrow traversal order.
// If not narrowed, enters narrow mode at the cursor (like toggleNarrow).
// Returns true if a navigation occurred.
func (m *Model) narrowPrev() bool {
	if !m.w().narrow.Active {
		m.toggleNarrow()
		if m.w().narrow.Active {
			m.unfoldNarrowTarget()
			m.rebuildRowsCache()
			m.w().scroll = 0
			m.clampScroll()
		}
		return m.w().narrow.Active
	}

	prev, ok := m.prevNarrowNode()
	if !ok {
		return false
	}

	m.w().narrow = prev
	m.unfoldNarrowTarget()
	m.rebuildRowsCache()
	m.w().scroll = 0
	m.clampScroll()
	return true
}

// nextNarrowNode computes the next node in the narrow traversal order.
// Traversal: commit → message → file₀ → file₁ → … → next commit → …
// In diff mode (no metadata): file₀ → file₁ → …
func (m Model) nextNarrowNode() (NarrowScope, bool) {
	ns := m.w().narrow

	// Diff mode: no commit metadata, just walk files
	if !m.hasCommitMetadata(ns.CommitIdx) {
		if ns.FileIdx < 0 {
			// Shouldn't happen in diff mode, but handle it
			if len(m.files) > 0 {
				return NarrowScope{Active: true, CommitIdx: ns.CommitIdx, FileIdx: m.commitFileStarts[ns.CommitIdx]}, true
			}
			return ns, false
		}
		nextFile := ns.FileIdx + 1
		if nextFile < len(m.files) {
			return NarrowScope{Active: true, CommitIdx: m.commitForFile(nextFile), FileIdx: nextFile}, true
		}
		return ns, false
	}

	// Log mode: commit → message → files → next commit
	if ns.FileIdx >= 0 {
		// On a file → next file in same commit, or next commit
		nextFile := ns.FileIdx + 1
		endIdx := m.commitFileEnd(ns.CommitIdx)
		if nextFile < endIdx {
			return NarrowScope{Active: true, CommitIdx: ns.CommitIdx, FileIdx: nextFile}, true
		}
		// Last file in commit → next commit
		nextCommit := ns.CommitIdx + 1
		if nextCommit < len(m.commits) {
			return NarrowScope{Active: true, CommitIdx: nextCommit, FileIdx: -1}, true
		}
		return ns, false
	}

	if ns.CommitInfoOnly {
		// On message → first file of this commit
		startIdx := m.commitFileStarts[ns.CommitIdx]
		endIdx := m.commitFileEnd(ns.CommitIdx)
		if startIdx < endIdx {
			return NarrowScope{Active: true, CommitIdx: ns.CommitIdx, FileIdx: startIdx}, true
		}
		// No files → next commit
		nextCommit := ns.CommitIdx + 1
		if nextCommit < len(m.commits) {
			return NarrowScope{Active: true, CommitIdx: nextCommit, FileIdx: -1}, true
		}
		return ns, false
	}

	// On commit node → message node (skip if snapshot — no message to show)
	if m.hasMessageNode(ns.CommitIdx) {
		return NarrowScope{Active: true, CommitIdx: ns.CommitIdx, FileIdx: -1, CommitInfoOnly: true}, true
	}
	// No message node → first file
	startIdx := m.commitFileStarts[ns.CommitIdx]
	endIdx := m.commitFileEnd(ns.CommitIdx)
	if startIdx < endIdx {
		return NarrowScope{Active: true, CommitIdx: ns.CommitIdx, FileIdx: startIdx}, true
	}
	// No files either → next commit
	nextCommit := ns.CommitIdx + 1
	if nextCommit < len(m.commits) {
		return NarrowScope{Active: true, CommitIdx: nextCommit, FileIdx: -1}, true
	}
	return ns, false
}

// prevNarrowNode computes the previous node in the narrow traversal order.
func (m Model) prevNarrowNode() (NarrowScope, bool) {
	ns := m.w().narrow

	// Diff mode: no commit metadata, just walk files backward
	if !m.hasCommitMetadata(ns.CommitIdx) {
		if ns.FileIdx < 0 {
			return ns, false
		}
		prevFile := ns.FileIdx - 1
		if prevFile >= 0 {
			return NarrowScope{Active: true, CommitIdx: m.commitForFile(prevFile), FileIdx: prevFile}, true
		}
		return ns, false
	}

	// Log mode: reverse of next
	if ns.FileIdx >= 0 {
		// On a file → previous file, or message/commit node if first file
		startIdx := m.commitFileStarts[ns.CommitIdx]
		if ns.FileIdx > startIdx {
			return NarrowScope{Active: true, CommitIdx: ns.CommitIdx, FileIdx: ns.FileIdx - 1}, true
		}
		// First file → message node (skip if snapshot)
		if m.hasMessageNode(ns.CommitIdx) {
			return NarrowScope{Active: true, CommitIdx: ns.CommitIdx, FileIdx: -1, CommitInfoOnly: true}, true
		}
		// No message node → commit node
		return NarrowScope{Active: true, CommitIdx: ns.CommitIdx, FileIdx: -1}, true
	}

	if ns.CommitInfoOnly {
		// On message → commit node of same commit
		return NarrowScope{Active: true, CommitIdx: ns.CommitIdx, FileIdx: -1}, true
	}

	// On commit node → last file of previous commit, or message, or commit
	prevCommit := ns.CommitIdx - 1
	if prevCommit < 0 {
		return ns, false
	}
	// Go to last file of previous commit
	startIdx := m.commitFileStarts[prevCommit]
	endIdx := m.commitFileEnd(prevCommit)
	if startIdx < endIdx {
		return NarrowScope{Active: true, CommitIdx: prevCommit, FileIdx: endIdx - 1}, true
	}
	// Previous commit has no files → its message node (skip if snapshot)
	if m.hasMessageNode(prevCommit) {
		return NarrowScope{Active: true, CommitIdx: prevCommit, FileIdx: -1, CommitInfoOnly: true}, true
	}
	// Fallback to commit node
	return NarrowScope{Active: true, CommitIdx: prevCommit, FileIdx: -1}, true
}

// unfoldNarrowTarget ensures the current narrow target is unfolded and its
// content is loaded. Commits unfold to CommitFileStructure (showing structural
// changes); files unfold to FoldHunks.
func (m *Model) unfoldNarrowTarget() {
	ns := m.w().narrow
	if !ns.Active {
		return
	}

	if ns.FileIdx >= 0 {
		// File scope: ensure parent commit's diff is loaded first
		fileIdx := m.loadDiffOfFile(ns.FileIdx)
		if fileIdx < 0 {
			return // the diff doesn't have the file
		}
		// Unfold to FoldHunks and load content
		m.setFileFoldLevel(fileIdx, sidebyside.FoldHunks)
		m.loadAndHighlightFileSync(fileIdx)
		return
	}

	if ns.CommitInfoOnly {
		// Message scope: ensure commit info is expanded
		if ns.CommitIdx >= 0 && ns.CommitIdx < len(m.commits) {
			m.setCommitInfoExpanded(ns.CommitIdx, true)
		}
		return
	}

	// Commit scope: load diff content, unfold to CommitFileStructure
	if ns.CommitIdx >= 0 && ns.CommitIdx < len(m.commits) {
		commit := &m.commits[ns.CommitIdx]
		if !commit.FilesLoaded && m.git != nil {
			m.loadCommitDiff(ns.CommitIdx)
		}
		m.setCommitsToLevel(ns.CommitIdx, ns.CommitIdx+1, sidebyside.CommitFileStructure)
		// Load content + highlighting for structure preview
		startIdx := m.commitFileStarts[ns.CommitIdx]
		endIdx := m.commitFileEnd(ns.CommitIdx)
		for i := startIdx; i < endIdx; i++ {
			m.loadAndHighlightFileSync(i)
		}
	}
}

// commitFileEnd returns the exclusive end index of files for a commit.
func (m Model) commitFileEnd(commitIdx int) int {
	if commitIdx+1 < len(m.commits) {
		return m.commitFileStarts[commitIdx+1]
	}
	return len(m.files)
}

// hasCommitMetadata returns true if the given commit has metadata (SHA, author, etc).
func (m Model) hasCommitMetadata(commitIdx int) bool {
	if commitIdx < 0 || commitIdx >= len(m.commits) {
		return false
	}
	return m.commits[commitIdx].Info.HasMetadata()
}

// hasMessageNode returns true if the given commit has a renderable message node.
// Snapshots have metadata but no commit info rows, so they don't have a message node.
func (m Model) hasMessageNode(commitIdx int) bool {
	if commitIdx < 0 || commitIdx >= len(m.commits) {
		return false
	}
	return m.commits[commitIdx].Info.HasMetadata() && !m.commits[commitIdx].IsSnapshot
}

// findFileHeaderRow returns the row index of the header for the given file.
// Returns -1 if not found.
func (m Model) findFileHeaderRow(fileIdx int) int {
	rows := m.getRows()
	for i, row := range rows {
		if row.fileIndex == fileIdx && row.kind == RowKindHeader {
			return i
		}
	}
	return -1
}

// findCommitHeaderRow returns the row index of the header for the given commit.
// Returns -1 if not found.
func (m Model) findCommitHeaderRow(commitIdx int) int {
	rows := m.getRows()
	for i, row := range rows {
		if row.commitIndex == commitIdx && row.kind == RowKindCommitHeader {
			return i
		}
	}
	return -1
}

// commitForFile returns the commit index that contains the given file index.
func (m Model) commitForFile(fileIdx int) int {
	for i := len(m.commitFileStarts) - 1; i >= 0; i-- {
		if fileIdx >= m.commitFileStarts[i] {
			return i
		}
	}
	return 0
}

// moveDetectResultForFile returns the move detection result for the commit
// that contains fileIdx, or nil if move detection is not enabled for that commit.
func (m Model) moveDetectResultForFile(fileIdx int) *movedetect.Result {
	ci := m.commitForFile(fileIdx)
	if !m.moveDetectCommits[ci] {
		return nil
	}
	if m.moveDetectResults == nil {
		return nil
	}
	return m.moveDetectResults[ci]
}

// isFirstFileInCommit returns true if fileIdx is the first file in its commit.
func (m Model) isFirstFileInCommit(fileIdx int) bool {
	commitIdx := m.commitForFile(fileIdx)
	return fileIdx == m.commitFileStarts[commitIdx]
}

// hasCommitInfo returns true if any commit in the view has metadata.
// This is used to determine whether to reserve space for the commit line in the top bar.
func (m Model) hasCommitInfo() bool {
	for i := range m.commits {
		if m.commits[i].Info.HasMetadata() {
			return true
		}
	}
	return false
}

// getFocusPredicate returns a predicate function that determines if a row should be in focus.
// Returns nil if focus mode shouldn't apply (focusColour disabled or cursor not on focusable row).
// When non-nil, rows where the predicate returns false will be dimmed.
func (m Model) getFocusPredicate() func(rowIdx int, row displayRow) bool {
	if !m.focusColour {
		return nil
	}

	rows := m.w().cachedRows
	if !m.w().rowsCacheValid || len(rows) == 0 {
		return nil
	}

	cursorPos := m.cursorLine()
	if cursorPos < 0 || cursorPos >= len(rows) {
		return nil
	}

	cursorRow := rows[cursorPos]

	switch cursorRow.kind {
	case RowKindContent, RowKindSeparatorTop, RowKindSeparator, RowKindSeparatorBottom:
		// Focus on current hunk + file header + all hunk separators for navigation
		start, end, fileIdx := m.getHunkBounds(cursorPos, cursorRow.fileIndex)
		return func(rowIdx int, row displayRow) bool {
			// Only consider rows in the current file
			if row.fileIndex != fileIdx {
				return false
			}

			switch row.kind {
			// File header rows stay in focus
			case RowKindHeader, RowKindHeaderSpacer, RowKindHeaderTopBorder:
				return true
			// Structural diff rows (under file header) stay in focus
			case RowKindStructuralDiff:
				return true
			// All hunk separators in the file stay in focus for navigation
			case RowKindSeparatorTop, RowKindSeparator, RowKindSeparatorBottom:
				return true
			}

			// Current hunk content
			return rowIdx >= start && rowIdx < end
		}

	default:
		// No focus mode for other row types (yet)
		return nil
	}
}

// focusProximityThreshold is the number of lines within which nearby hunks
// are also included in the focus area.
const focusProximityThreshold = 15

// getHunkBounds returns the range of row indices for the current hunk.
// Returns (start, end, fileIdx) where start is inclusive and end is exclusive.
// The range includes the hunk's content and its preceding separator rows.
// Special case: SeparatorTop is treated as the bottom border of the hunk ABOVE.
// Also expands to include nearby hunks within focusProximityThreshold lines.
func (m Model) getHunkBounds(cursorPos, fileIdx int) (int, int, int) {
	rows := m.w().cachedRows
	cursorKind := rows[cursorPos].kind

	var start, end int

	// Special case: SeparatorTop belongs to the hunk above, not below.
	// It acts as the bottom border of the previous hunk.
	if cursorKind == RowKindSeparatorTop {
		// Scan backward through content to find the start of the hunk above
		start = cursorPos
		for start > 0 {
			prevRow := rows[start-1]
			if prevRow.fileIndex != fileIdx {
				break
			}
			if prevRow.kind == RowKindHeader || prevRow.kind == RowKindHeaderSpacer || prevRow.kind == RowKindHeaderTopBorder {
				break
			}
			if prevRow.kind == RowKindContent {
				start--
				continue
			}
			// Stop at the previous separator block
			if prevRow.kind == RowKindSeparatorTop {
				start-- // include the previous SeparatorTop
				break
			}
			if prevRow.kind == RowKindSeparator || prevRow.kind == RowKindSeparatorBottom {
				// Skip past the separator block to find its SeparatorTop
				start--
				continue
			}
			break
		}
		// End is just after the SeparatorTop we're on
		end = cursorPos + 1
	} else {
		// Normal case: scan backward to find the start of the current hunk.
		// The hunk includes Separator and SeparatorBottom above it, but NOT SeparatorTop
		// (since SeparatorTop belongs to the hunk above).
		start = cursorPos
		for start > 0 {
			prevRow := rows[start-1]
			// Stop if we hit a different file
			if prevRow.fileIndex != fileIdx {
				break
			}
			// Stop if we hit a header row (we're at the first hunk)
			if prevRow.kind == RowKindHeader || prevRow.kind == RowKindHeaderSpacer || prevRow.kind == RowKindHeaderTopBorder {
				break
			}
			// Include content rows
			if prevRow.kind == RowKindContent {
				start--
				continue
			}
			// Include Separator and SeparatorBottom (they belong to this hunk)
			if prevRow.kind == RowKindSeparatorBottom || prevRow.kind == RowKindSeparator {
				start--
				continue
			}
			// Stop at SeparatorTop (it belongs to the hunk above)
			if prevRow.kind == RowKindSeparatorTop {
				break
			}
			break
		}

		// Scan forward to find the end of the current hunk.
		// If cursor is on Separator or SeparatorBottom, skip past them to reach content.
		// The hunk ends when we hit SeparatorTop (which belongs to the next hunk's above).
		end = cursorPos + 1
		inSeparatorBlock := cursorKind == RowKindSeparator || cursorKind == RowKindSeparatorBottom

		for end < len(rows) {
			nextRow := rows[end]
			// Stop if we hit a different file
			if nextRow.fileIndex != fileIdx {
				break
			}
			// Stop if we hit blank rows (inter-file spacing)
			if nextRow.kind == RowKindBlank {
				break
			}
			// SeparatorTop belongs to the hunk above, so stop here
			if nextRow.kind == RowKindSeparatorTop {
				break
			}
			// Handle Separator and SeparatorBottom
			if nextRow.kind == RowKindSeparator || nextRow.kind == RowKindSeparatorBottom {
				if inSeparatorBlock {
					// Still in the initial separator block, keep going
					end++
					continue
				}
				// Hit a new separator block, include Separator and SeparatorBottom
				// (they're the bottom border of current hunk)
				end++
				continue
			}
			// Content row - we've exited any initial separator block
			if nextRow.kind == RowKindContent {
				inSeparatorBlock = false
				end++
			} else {
				break
			}
		}
	}

	// Expand to include nearby hunks within the proximity threshold
	start, end = m.expandToNearbyHunks(start, end, fileIdx)

	return start, end, fileIdx
}

// expandToNearbyHunks expands the focus bounds to include hunks within
// focusProximityThreshold SOURCE lines of the current bounds.
// Uses actual line numbers from the code, not display row indices.
func (m Model) expandToNearbyHunks(start, end, fileIdx int) (int, int) {
	rows := m.w().cachedRows

	// Get the source line range of current focus area
	minLine, maxLine := m.getSourceLineRange(start, end)
	if minLine == 0 && maxLine == 0 {
		return start, end
	}

	// Keep expanding until no more nearby hunks are found
	for {
		expanded := false

		// Check for hunk above within threshold (by source line numbers)
		if start > 0 {
			// Find the last content row of the hunk above
			scanPos := start - 1
			// Skip past separator rows
			for scanPos >= 0 && rows[scanPos].fileIndex == fileIdx {
				row := rows[scanPos]
				if row.kind == RowKindSeparatorTop || row.kind == RowKindSeparator || row.kind == RowKindSeparatorBottom {
					scanPos--
				} else {
					break
				}
			}
			// Check if there's content above
			if scanPos >= 0 && rows[scanPos].fileIndex == fileIdx && rows[scanPos].kind == RowKindContent {
				// Get the max line number of the hunk above
				hunkAboveEnd := m.findHunkEnd(scanPos, fileIdx)
				_, hunkAboveMaxLine := m.getSourceLineRange(scanPos, hunkAboveEnd)
				// Check if it's within threshold of our min line
				if hunkAboveMaxLine > 0 && minLine-hunkAboveMaxLine <= focusProximityThreshold {
					newStart := m.findHunkStart(scanPos, fileIdx)
					if newStart < start {
						start = newStart
						// Update minLine for next iteration
						newMinLine, _ := m.getSourceLineRange(start, end)
						if newMinLine > 0 {
							minLine = newMinLine
						}
						expanded = true
					}
				}
			}
		}

		// Check for hunk below within threshold (by source line numbers)
		if end < len(rows) {
			// Find the first content row of the hunk below
			scanPos := end
			// Skip past separator rows
			for scanPos < len(rows) && rows[scanPos].fileIndex == fileIdx {
				row := rows[scanPos]
				if row.kind == RowKindSeparatorTop || row.kind == RowKindSeparator || row.kind == RowKindSeparatorBottom {
					scanPos++
				} else {
					break
				}
			}
			// Check if there's content below
			if scanPos < len(rows) && rows[scanPos].fileIndex == fileIdx && rows[scanPos].kind == RowKindContent {
				// Get the min line number of the hunk below
				hunkBelowStart := m.findHunkStart(scanPos, fileIdx)
				hunkBelowMinLine, _ := m.getSourceLineRange(hunkBelowStart, scanPos+1)
				// Check if it's within threshold of our max line
				if hunkBelowMinLine > 0 && hunkBelowMinLine-maxLine <= focusProximityThreshold {
					newEnd := m.findHunkEnd(scanPos, fileIdx)
					if newEnd > end {
						end = newEnd
						// Update maxLine for next iteration
						_, newMaxLine := m.getSourceLineRange(start, end)
						if newMaxLine > 0 {
							maxLine = newMaxLine
						}
						expanded = true
					}
				}
			}
		}

		if !expanded {
			break
		}
	}

	return start, end
}

// getSourceLineRange returns the min and max source line numbers in the given row range.
// Uses the New side line numbers (left side in the UI).
func (m Model) getSourceLineRange(start, end int) (minLine, maxLine int) {
	rows := m.w().cachedRows
	for i := start; i < end && i < len(rows); i++ {
		row := rows[i]
		if row.kind == RowKindContent {
			if row.pair.New.Num > 0 {
				if minLine == 0 || row.pair.New.Num < minLine {
					minLine = row.pair.New.Num
				}
				if row.pair.New.Num > maxLine {
					maxLine = row.pair.New.Num
				}
			}
			// Also check Old side for deleted-only lines
			if row.pair.Old.Num > 0 {
				if minLine == 0 || row.pair.Old.Num < minLine {
					minLine = row.pair.Old.Num
				}
				if row.pair.Old.Num > maxLine {
					maxLine = row.pair.Old.Num
				}
			}
		}
	}
	return minLine, maxLine
}

// findHunkStart finds the start of the hunk containing the given position.
func (m Model) findHunkStart(pos, fileIdx int) int {
	rows := m.w().cachedRows
	start := pos
	for start > 0 {
		prevRow := rows[start-1]
		if prevRow.fileIndex != fileIdx {
			break
		}
		if prevRow.kind == RowKindHeader || prevRow.kind == RowKindHeaderSpacer || prevRow.kind == RowKindHeaderTopBorder {
			break
		}
		if prevRow.kind == RowKindContent {
			start--
			continue
		}
		if prevRow.kind == RowKindSeparatorBottom || prevRow.kind == RowKindSeparator {
			start--
			continue
		}
		if prevRow.kind == RowKindSeparatorTop {
			break
		}
		break
	}
	return start
}

// findHunkEnd finds the end of the hunk containing the given position.
func (m Model) findHunkEnd(pos, fileIdx int) int {
	rows := m.w().cachedRows
	end := pos + 1
	for end < len(rows) {
		nextRow := rows[end]
		if nextRow.fileIndex != fileIdx {
			break
		}
		if nextRow.kind == RowKindBlank {
			break
		}
		if nextRow.kind == RowKindSeparatorTop {
			break
		}
		if nextRow.kind == RowKindContent {
			end++
		} else {
			break
		}
	}
	return end
}

// insertSnapshotCommit inserts a snapshot diff at the beginning of the commits list.
// This updates commits, files, commitFileStarts, and scrolls to the top.
func (m *Model) insertSnapshotCommit(commit sidebyside.CommitSet) {
	// Insert at position 0
	m.commits = append([]sidebyside.CommitSet{commit}, m.commits...)

	// Update files: prepend the new commit's files
	newFileCount := len(commit.Files)
	m.files = append(commit.Files, m.files...)

	// Update commitFileStarts: shift all indices by newFileCount
	newStarts := make([]int, len(m.commits))
	newStarts[0] = 0 // new commit starts at index 0
	for i := 1; i < len(m.commits); i++ {
		newStarts[i] = m.commitFileStarts[i-1] + newFileCount
	}
	m.commitFileStarts = newStarts

	// The active window's comment editor stays on its line; otherwise the
	// window scrolls to the top to show the new snapshot. The cursor's
	// identity is taken before the indices move.
	editing := m.w().commentMode
	var cursor cursorRowIdentity
	if editing {
		cursor = m.getCursorRowIdentity()
	}

	// Move everything that names an existing file or commit by index past
	// the new ones. A result still in flight is moved by fileIndexNow
	// as it arrives.
	m.shiftForPrepend(newFileCount, 1)
	m.truncatedFileCount += commit.TruncatedFileCount
	m.fileMoves = append(m.fileMoves, fileMove{delta: newFileCount})

	// Match persisted comments for the new snapshot files
	if m.commentIndex != nil {
		m.matchCommentsForFiles(0, newFileCount)
	}

	// Invalidate caches for all windows
	m.invalidateAllRowCaches()
	m.calculateTotalLines()

	if editing {
		if cursor.fileIndex >= 0 {
			cursor.fileIndex += newFileCount
		}
		if cursor.commitIndex >= 0 {
			cursor.commitIndex++
		}
		m.adjustScrollToRow(m.findRowOrNearestAbove(cursor))
		return
	}
	m.w().scroll = 0
}

// rebuildFilesFromCommits rebuilds m.files and m.commitFileStarts from m.commits.
func (m *Model) rebuildFilesFromCommits() {
	m.files = nil
	m.commitFileStarts = make([]int, len(m.commits))
	m.truncatedFileCount = 0
	for i, c := range m.commits {
		m.commitFileStarts[i] = len(m.files)
		m.files = append(m.files, c.Files...)
		m.truncatedFileCount += c.TruncatedFileCount
	}
}

// fileIndexNow maps a file index from an async result, asked for when fileMoves
// had the given length, to the file's index now. It is -1 if the file has been
// replaced since.
func (m *Model) fileIndexNow(index, moves int) int {
	for _, mv := range m.fileMoves[min(moves, len(m.fileMoves)):] {
		if index >= mv.end {
			index += mv.delta
		} else if index >= mv.start {
			return -1
		}
	}
	return index
}

// resetViewState clears everything derived from the current file list, for
// a change that renumbers every file (R, a view swap). It bumps the view
// generation so async results asked for under the old numbering are dropped,
// clears the file-indexed caches, the loading state (a dropped load would
// never clear its spinner) and the matched comment threads (keyed by file
// index; the caller rematches them), and resets each window's per-file state,
// including an open comment or visual selection, whose key is a file index.
func (m *Model) resetViewState() {
	m.reloadGen++
	m.fileMoves = nil

	m.highlightSpans = make(map[int]*FileHighlight)
	m.structureMaps = make(map[int]*FileStructure)
	m.inlineDiffCache = make(map[inlineDiffKey]inlineDiffResult)
	m.moveDetectResults = make(map[int]*movedetect.Result)

	m.loadingFiles = make(map[int]time.Time)
	m.startupQueue = nil
	m.startupInFlight = nil
	m.commitQueue = nil
	m.commitInFlight = nil
	m.pendingHighlights = 0
	m.deferredHistory = nil

	m.comments = make(map[commentKey][]*ticketdb.Comment)
	m.loadedCommentIDs = make(map[string]bool)
	m.provisionalComments = make(map[string]bool)

	for _, w := range m.windows {
		w.narrow = NarrowScope{}
		w.hscroll = 0
		w.fileFoldLevels = make(map[int]sidebyside.FoldLevel)
		w.commitFoldLevels = make(map[int]sidebyside.CommitFoldLevel)
		w.commitInfoExpanded = make(map[int]bool)
		w.rowsCacheValid = false
		w.rowsDirty = false
		w.cachedRows = nil
		w.searchMatchIdx = 0
		w.searchMatchSide = 0
		w.commentMode = false
		w.commentInput = ""
		w.commentCursor = 0
		w.commentScroll = 0
		w.commentKey = commentKey{}
		w.commentEditID = ""
		w.commentEditShown = ""
		w.visualSelection = VisualSelection{}
	}
}

// swapToView replaces the current view with the given commits (the toggle
// between the normal and snapshot views). Everything keyed by file index is
// reset (resetViewState), comments are matched again for the new files, and
// content loads start for the new view.
func (m *Model) swapToView(commits []sidebyside.CommitSet) tea.Cmd {
	m.resetViewState()
	// Move detection is enabled per commit index, which names another
	// commit in the new view.
	m.moveDetectCommits = make(map[int]bool)
	m.commits = commits
	m.rebuildFilesFromCommits()

	// Match persisted comments for the new file set before anything below
	// builds a row cache, so the cached rows include them.
	if m.commentIndex != nil {
		m.matchCommentsForFiles(0, len(m.files))
	}

	for _, w := range m.windows {
		w.scroll = 0
	}

	// Re-apply auto-fold logic (same as initial WindowSizeMsg handler)
	if len(m.files) > 0 && m.width > 0 {
		if len(m.files) == 1 || m.estimateNormalRows() <= m.autoUnfoldLimit {
			m.setCommitsToLevel(0, len(m.commits), sidebyside.CommitFileHunks)
		} else if len(m.commits) > 0 && m.commits[0].Info.HasMetadata() {
			m.setCommitsToLevel(0, len(m.commits), sidebyside.CommitFileStructure)
			m.setCommitInfoExpanded(0, true)
		} else {
			m.setCommitsToLevel(0, len(m.commits), sidebyside.CommitFileHeaders)
		}
	}

	m.calculateTotalLines()

	return m.queueFilesForAllCommits()
}

// reloadCursorIdentity wraps cursorRowIdentity with path/SHA keys that are stable
// across reloads (file indices and commit indices change when files are added/removed).
type reloadCursorIdentity struct {
	identity  cursorRowIdentity // the full row identity from getCursorRowIdentity
	filePath  string            // cleanFilePath(NewPath) — replaces identity.fileIndex
	commitSHA string            // commit SHA — replaces identity.commitIndex
}

// reloadNarrowIdentity captures narrow scope using path/SHA (stable across reloads).
type reloadNarrowIdentity struct {
	active         bool
	commitSHA      string
	filePath       string
	hunkIdx        int
	commitInfoOnly bool
}

// getReloadCursorIdentity captures the current cursor position using the existing
// cursorRowIdentity system, plus path/SHA keys for cross-reload stability.
func (m *Model) getReloadCursorIdentity() reloadCursorIdentity {
	id := reloadCursorIdentity{
		identity: m.getCursorRowIdentity(),
	}

	fi := id.identity.fileIndex
	ci := id.identity.commitIndex

	// Translate fileIndex → filePath
	if fi >= 0 && fi < len(m.files) {
		id.filePath = cleanFilePath(m.files[fi].NewPath)
	}

	// Translate commitIndex → commitSHA. A file-level row takes its file's
	// commit: some (hunk separators) leave commitIndex at zero.
	if fi >= 0 {
		derived := m.commitForFile(fi)
		if derived >= 0 && derived < len(m.commits) {
			id.commitSHA = m.commits[derived].Info.SHA
		}
	} else if ci >= 0 && ci < len(m.commits) {
		id.commitSHA = m.commits[ci].Info.SHA
	}

	return id
}

// findReloadCursorRow resolves a reloadCursorIdentity back to a row index after reload.
// It translates path/SHA back to indices, then delegates to findRowOrNearestAbove.
func (m *Model) findReloadCursorRow(id reloadCursorIdentity) int {
	resolved := id.identity

	// Resolve commitSHA → new commitIndex
	resolved.commitIndex = -1
	if id.commitSHA != "" {
		for i, c := range m.commits {
			if c.Info.SHA == id.commitSHA {
				resolved.commitIndex = i
				break
			}
		}
	} else if len(m.commits) == 1 {
		// Single-commit mode (diff/show): no SHA, use index 0
		resolved.commitIndex = 0
	}

	// Resolve filePath → new fileIndex
	resolved.fileIndex = -1
	if id.filePath != "" {
		for i := range m.files {
			if cleanFilePath(m.files[i].NewPath) != id.filePath {
				continue
			}
			// In log mode, ensure the file belongs to the right commit
			if id.commitSHA != "" {
				ci := m.commitForFile(i)
				if ci != resolved.commitIndex {
					continue
				}
			}
			resolved.fileIndex = i
			break
		}
	}

	return m.findRowOrNearestAbove(resolved)
}

// getNarrowIdentity converts the current window's index-based narrow scope to path/SHA identity.
func (m *Model) getNarrowIdentity() reloadNarrowIdentity {
	ns := m.w().narrow
	if !ns.Active {
		return reloadNarrowIdentity{}
	}
	id := reloadNarrowIdentity{
		active:         true,
		hunkIdx:        ns.HunkIdx,
		commitInfoOnly: ns.CommitInfoOnly,
	}
	if ns.CommitIdx >= 0 && ns.CommitIdx < len(m.commits) {
		id.commitSHA = m.commits[ns.CommitIdx].Info.SHA
	}
	if ns.FileIdx >= 0 && ns.FileIdx < len(m.files) {
		id.filePath = cleanFilePath(m.files[ns.FileIdx].NewPath)
	}
	return id
}

// restoreNarrow resolves a path/SHA narrow identity back to index-based narrow scope.
// If the file or commit no longer exists, narrow is deactivated.
func (m *Model) restoreNarrow(id reloadNarrowIdentity) {
	if !id.active {
		return
	}
	ns := NarrowScope{
		Active:         true,
		CommitIdx:      -1,
		FileIdx:        -1,
		HunkIdx:        id.hunkIdx,
		CommitInfoOnly: id.commitInfoOnly,
	}

	// Resolve commit SHA → index
	if id.commitSHA != "" {
		for i, c := range m.commits {
			if c.Info.SHA == id.commitSHA {
				ns.CommitIdx = i
				break
			}
		}
		if ns.CommitIdx < 0 {
			return // commit gone, don't renarrow
		}
	} else if len(m.commits) == 1 {
		// Single-commit mode (diff/show): no SHA, use index 0
		ns.CommitIdx = 0
	}

	// Resolve file path → index
	if id.filePath != "" {
		for i := range m.files {
			if cleanFilePath(m.files[i].NewPath) == id.filePath {
				// In log mode, ensure the file belongs to the right commit
				if id.commitSHA != "" {
					ci := m.commitForFile(i)
					if ci != ns.CommitIdx {
						continue
					}
				}
				ns.FileIdx = i
				break
			}
		}
		if ns.FileIdx < 0 {
			return // file gone, don't renarrow
		}
	}

	m.w().narrow = ns
	m.w().rowsCacheValid = false
}

// foldSnapshot captures fold state using path/SHA keys (stable across reloads).
type foldSnapshot struct {
	// If all commits are at the same level, store it here.
	uniformCommitLevel *sidebyside.CommitFoldLevel
	// Per-file levels keyed by foldFilePath. Two commits can touch one
	// path, so commitFileOverrides (keyed by commitFileKey) is read first.
	fileOverrides       map[string]sidebyside.FoldLevel
	commitFileOverrides map[string]sidebyside.FoldLevel
	// Per-commit overrides keyed by SHA.
	commitOverrides map[string]sidebyside.CommitFoldLevel
	// Per-commit info expansion keyed by SHA.
	infoExpanded map[string]bool
}

// captureFoldState captures the current fold state using path/SHA keys.
func (m *Model) captureFoldState() foldSnapshot {
	snap := foldSnapshot{
		fileOverrides:       make(map[string]sidebyside.FoldLevel),
		commitFileOverrides: make(map[string]sidebyside.FoldLevel),
		commitOverrides:     make(map[string]sidebyside.CommitFoldLevel),
		infoExpanded:        make(map[string]bool),
	}

	// Check if all commits are at the same level
	if len(m.commits) > 0 {
		firstLevel := m.commitFoldLevel(0)
		uniform := true
		for i := 1; i < len(m.commits); i++ {
			if m.commitFoldLevel(i) != firstLevel {
				uniform = false
				break
			}
		}
		if uniform {
			snap.uniformCommitLevel = &firstLevel
		} else {
			for i, c := range m.commits {
				if c.Info.SHA != "" {
					snap.commitOverrides[c.Info.SHA] = m.commitFoldLevel(i)
				}
			}
		}
	}

	// Capture per-file fold levels, by path and by commit and path
	for i := range m.files {
		path := foldFilePath(m.files[i])
		if path != "" {
			snap.fileOverrides[path] = m.fileFoldLevel(i)
			if sha := m.fileCommitSHA(i); sha != "" {
				snap.commitFileOverrides[commitFileKey(sha, path)] = m.fileFoldLevel(i)
			}
		}
	}

	// Capture commit info expansion state
	for i, c := range m.commits {
		if c.Info.SHA != "" {
			snap.infoExpanded[c.Info.SHA] = m.isCommitInfoExpanded(i)
		}
	}

	return snap
}

// foldFilePath is the path a file's fold level is saved under: its new
// path, or its old path for a deletion (whose NewPath is /dev/null), which is
// the path the reloaded skeleton has.
func foldFilePath(fp sidebyside.FilePair) string {
	if fp.NewPath == "/dev/null" {
		return cleanFilePath(fp.OldPath)
	}
	return cleanFilePath(fp.NewPath)
}

// commitFileKey keys a file's fold level by its commit and path.
func commitFileKey(sha, path string) string { return sha + "\x00" + path }

// fileCommitSHA returns the SHA of the commit holding file i, or "".
func (m *Model) fileCommitSHA(i int) string {
	if len(m.commits) == 0 || len(m.commitFileStarts) == 0 {
		return ""
	}
	ci := m.commitForFile(i)
	if ci >= len(m.commits) {
		return ""
	}
	return m.commits[ci].Info.SHA
}

// savedFileFoldLevel returns the fold level snap holds for file i: the one
// saved for the same commit and path, else the one saved for the path.
func (m *Model) savedFileFoldLevel(snap foldSnapshot, i int) (sidebyside.FoldLevel, bool) {
	path := foldFilePath(m.files[i])
	if path == "" {
		return 0, false
	}
	if sha := m.fileCommitSHA(i); sha != "" {
		if level, ok := snap.commitFileOverrides[commitFileKey(sha, path)]; ok {
			return level, true
		}
	}
	level, ok := snap.fileOverrides[path]
	return level, ok
}

// restoreFoldState restores fold state after a reload.
// If a uniform commit level was captured, apply it to all commits.
// Otherwise, apply default auto-fold logic and then override individually expanded files.
func (m *Model) restoreFoldState(snap foldSnapshot) {
	if snap.uniformCommitLevel != nil {
		// All commits were at the same level — keep it
		m.setCommitsToLevel(0, len(m.commits), *snap.uniformCommitLevel)
		// Restore per-commit info expansion
		for i, c := range m.commits {
			if expanded, ok := snap.infoExpanded[c.Info.SHA]; ok && c.Info.SHA != "" {
				m.setCommitInfoExpanded(i, expanded)
			}
		}
		// Re-apply per-file overrides (individual expansions within uniform commit level)
		for i := range m.files {
			if level, ok := m.savedFileFoldLevel(snap, i); ok {
				m.setFileFoldLevel(i, level)
			}
		}
		return
	}

	// Mixed levels: apply default auto-fold logic first
	if len(m.files) > 0 && m.width > 0 {
		if len(m.files) == 1 || m.estimateNormalRows() <= m.autoUnfoldLimit {
			m.setCommitsToLevel(0, len(m.commits), sidebyside.CommitFileHunks)
		} else if len(m.commits) > 0 && m.commits[0].Info.HasMetadata() {
			m.setCommitsToLevel(0, len(m.commits), sidebyside.CommitFileStructure)
			m.setCommitInfoExpanded(0, true)
		} else {
			m.setCommitsToLevel(0, len(m.commits), sidebyside.CommitFileHeaders)
		}
	}

	// Re-apply per-commit overrides
	for i, c := range m.commits {
		if level, ok := snap.commitOverrides[c.Info.SHA]; ok && c.Info.SHA != "" {
			m.setCommitFoldLevel(i, level)
		}
		if expanded, ok := snap.infoExpanded[c.Info.SHA]; ok && c.Info.SHA != "" {
			m.setCommitInfoExpanded(i, expanded)
		}
	}

	// Re-apply per-file overrides
	for i := range m.files {
		if level, ok := m.savedFileFoldLevel(snap, i); ok {
			m.setFileFoldLevel(i, level)
		}
	}
}

// loadExpandedCommitDiffs loads the diff of each skeleton commit (log mode)
// whose restored fold state shows content: the commit at structure or hunks,
// or one of its files unfolded to them. Without it a commit expanded before R
// would come back with its fold level but no hunks. Loading replaces the
// commit's files, so their fold levels are applied again afterwards.
func (m *Model) loadExpandedCommitDiffs(snap foldSnapshot) {
	if m.git == nil {
		return
	}
	for i := range m.commits {
		if m.commits[i].FilesLoaded {
			continue
		}
		level := m.commitFoldLevel(i)
		need := level >= sidebyside.CommitFileStructure
		start, end := m.commitFileStarts[i], m.commitFileEnd(i)
		for j := start; j < end && !need; j++ {
			fl := m.fileFoldLevel(j)
			need = fl == sidebyside.FoldHunks || fl == sidebyside.FoldStructure
		}
		if !need {
			continue
		}
		infoExpanded := m.isCommitInfoExpanded(i)
		// Not loadCommitDiff: the windows' cursors are for the rows from before
		// the reload, and are restored after this.
		m.applyCommitDiff(i, fetchCommitDiff(m.git, m.commits[i].Info, m.logPathspec))
		m.invalidateAllRowCaches()
		if !m.commits[i].FilesLoaded {
			continue // the failure is in the status bar; skeleton kept
		}
		m.setCommitsToLevel(i, i+1, level)
		m.setCommitInfoExpanded(i, infoExpanded)
		for j := m.commitFileStarts[i]; j < m.commitFileEnd(i); j++ {
			if fl, ok := m.savedFileFoldLevel(snap, j); ok {
				m.setFileFoldLevel(j, fl)
			}
		}
	}
}

// handleHardReset reloads the diff/log data from git using the same invocation args.
// Preserves cursor position and fold state across the reload.
func (m *Model) handleHardReset() tea.Cmd {
	reloadStart := time.Now()
	if m.reloadFn == nil {
		now := time.Now()
		m.statusMessage = "Reload not available"
		m.statusMessageTime = now
		return m.clearStatusAfter(now)
	}

	// 1. Capture state before reload
	savedActiveIdx := m.activeWindowIdx
	cursorIDs := make([]reloadCursorIdentity, len(m.windows))
	narrowIDs := make([]reloadNarrowIdentity, len(m.windows))
	for i := range m.windows {
		m.activeWindowIdx = i
		cursorIDs[i] = m.getReloadCursorIdentity()
		narrowIDs[i] = m.getNarrowIdentity()
	}
	m.activeWindowIdx = savedActiveIdx
	foldState := m.captureFoldState()

	// 2. Fetch new data
	commits, opts, err := m.reloadFn()
	if err != nil {
		now := time.Now()
		m.statusMessage = fmt.Sprintf("Reload failed: %v", err)
		m.statusMessageTime = now
		return m.clearStatusAfter(now)
	}

	// 3. Reset everything derived from the old file list, and bump the
	// generation so stale async results are dropped.
	m.resetViewState()

	// 4. Both cached views came from the old data: the next toggle builds
	// the snapshot timeline again rather than restoring a stale comparison.
	m.showSnapshots = false
	m.snapshotViewCommits = nil
	m.normalViewCommits = nil

	// 5. Replace data
	m.commits = commits
	m.rebuildFilesFromCommits()

	// 6. Apply reload options (new fetcher, pagination, the checkout's
	// branch and base, etc.). State that came from the checkout is cleared
	// first so the reload derives it again: the comment branch filter (an
	// option re-pins it for -b or a PR), and the snapshot chain, which
	// belongs to the branch and base it was taken on.
	// The conflict state too: an option sets it again while the repo is
	// still in conflict.
	oldBranch, oldBase := m.branch, m.baseSHA
	oldSnapshots, oldSnapshotCount := m.snapshots, m.snapshotCount
	m.snapshots, m.snapshotCount = nil, 0
	m.snapshotChainSupplied = false
	m.currentBranch = ""
	m.hasConflicts = false
	for _, opt := range opts {
		opt(m)
	}
	var snapshotCmd tea.Cmd
	if m.branch == oldBranch && m.baseSHA == oldBase && !m.snapshotChainSupplied {
		m.snapshots, m.snapshotCount = oldSnapshots, oldSnapshotCount
	} else {
		// A new chain: a snapshot still being taken for the old one is
		// dropped when it lands, even if it names this branch and base.
		m.snapshotChainGen++
		if m.autoSnapshots && m.git != nil {
			// A chain supplied for the same key is a re-read after a failed
			// one (snapshots were off), so it starts again as at startup too.
			// A new branch or base: its chain (WithPersistedSnapshots) carries
			// on from a snapshot of the working tree, as at startup.
			snapshotCmd = m.createSnapshot()
		}
	}

	m.loadingMoreCommits = false
	m.totalCommitCount = 0

	// 9. Restore fold state, then load the diffs of the commits it shows
	// expanded: the reloaded log commits are skeletons with no hunks.
	m.restoreFoldState(foldState)
	m.loadExpandedCommitDiffs(foldState)

	// 10. Recalculate layout
	m.calculateTotalLines()

	// 11. Reload comments (re-reads the index and the comment branch)
	m.reloadComments()
	if m.commentIndex != nil {
		m.matchCommentsForFiles(0, len(m.files))
	}

	// 12. Restore narrow scope for each window (before cursor, since narrow affects row layout)
	for i := range m.windows {
		m.activeWindowIdx = i
		m.restoreNarrow(narrowIDs[i])
	}

	// 13. Load visible files synchronously so the first render shows final state
	// (no flash of unhighlighted text or incrementally changing line counts).
	for i := range m.files {
		commitIdx := m.commitForFile(i)
		if commitIdx >= 0 && m.commitFoldLevel(commitIdx) == sidebyside.CommitFolded {
			continue
		}
		if m.shouldQueueFile(m.files[i]) {
			m.loadAndHighlightFileSync(i)
		}
	}
	m.calculateTotalLines()

	// 14. Restore cursor position for each window (after sync loading, since
	// expandSemanticContext in highlighting changes row layout)
	for i := range m.windows {
		m.activeWindowIdx = i
		targetRow := m.findReloadCursorRow(cursorIDs[i])
		m.w().scroll = targetRow
		m.w().rowsCacheValid = false
	}
	m.activeWindowIdx = savedActiveIdx

	// 15. Queue remaining files for async preloading
	cmd := m.queueFilesForAllCommits()

	// The reloaded log skeletons carry no stats (main.go reads them after
	// first paint), so read them as at startup.
	var statsCmds []tea.Cmd
	if m.needsStatsLoad() {
		statsCmds = m.fetchInitialCommitStats()
	}

	// 16. Status message, unless the reload reported an error (an unreadable
	// comment index, say), which stays showing.
	now := time.Now()
	if !m.statusErrorSetSince(reloadStart) {
		m.statusMessage = "Reloaded"
		m.statusMessageTime = now
	}

	return tea.Batch(append([]tea.Cmd{cmd, m.clearStatusAfter(now), snapshotCmd}, statsCmds...)...)
}

// handleSnapshotToggle handles the s key to toggle between normal and snapshot view.
// When toggling ON: restores the cached timeline, or builds it via an async
// command (SnapshotHistoryReadyMsg swaps it in). When toggling OFF: caches the
// snapshot view, if it was showing, and restores the normal base→WT view.
// Toggling off works even when snapshots have been turned off since (a
// failed snapshot), so the view can't get stuck.
func (m *Model) handleSnapshotToggle() tea.Cmd {
	if m.showSnapshots {
		m.showSnapshots = false
		m.logf("handleSnapshotToggle: off (snapshot view shown=%v)", m.snapshotViewCommits != nil)
		// Cache the snapshot view with any S additions. If it was still
		// being built, the normal view is showing and nothing is cached;
		// the swap below drops the pending build's result. A timeline
		// being built again (S on its working-tree entry) is stale: it
		// lacks the snapshot the rebuild was for, so it isn't cached and
		// the next s builds it.
		if m.snapshotViewCommits != nil {
			if m.snapshotBuildPending() {
				m.snapshotViewCommits = nil
			} else {
				m.snapshotViewCommits = make([]sidebyside.CommitSet, len(m.commits))
				copy(m.snapshotViewCommits, m.commits)
			}
		}
		m.snapshotBuild.pending = false
		if m.normalViewCommits != nil {
			return m.swapToView(m.normalViewCommits)
		}
		return nil
	}

	if !m.autoSnapshots {
		now := time.Now()
		m.statusMessage = "Snapshots not enabled"
		m.statusMessageTime = now
		return m.clearStatusAfter(now)
	}

	m.showSnapshots = true
	m.logf("handleSnapshotToggle: on git=%v baseSHA=%q branch=%q snapshots=%d snapshotViewCommits=%v",
		m.git != nil, m.baseSHA, m.branch, len(m.snapshots), m.snapshotViewCommits != nil)

	// Cache the normal view to restore on the way back.
	m.normalViewCommits = make([]sidebyside.CommitSet, len(m.commits))
	copy(m.normalViewCommits, m.commits)

	if m.snapshotViewCommits != nil {
		return m.swapToView(m.snapshotViewCommits)
	}

	// No snapshots taken yet — view will stay blank until SnapshotCreatedMsg
	// arrives and triggers buildSnapshotHistoryCmd.
	if len(m.snapshots) == 0 {
		m.logf("handleSnapshotToggle: no snapshots yet, waiting for initial snapshot")
		return nil
	}

	// No cached snapshot view — build the timeline asynchronously.
	return m.buildSnapshotHistoryCmd()
}

// leaveSnapshotView returns to the normal view when the snapshot view can't
// be shown (its build failed or came back empty, or the first snapshot
// failed), so --snapshots never leaves a blank screen.
func (m *Model) leaveSnapshotView() tea.Cmd {
	shown := m.showSnapshots && m.snapshotViewCommits != nil
	m.showSnapshots = false
	m.snapshotViewCommits = nil
	if shown && m.normalViewCommits != nil {
		return m.swapToView(m.normalViewCommits)
	}
	return nil
}

// buildSnapshotHistoryCmd returns an async command that builds the snapshot
// timeline (BuildSnapshotHistory) for the current branch and base, limited to
// the CLI's pathspec. The result carries the generation it was asked for in,
// so a result that lands after R or a view swap is dropped.
func (m *Model) buildSnapshotHistoryCmd() tea.Cmd {
	gitClient := m.git
	if gitClient == nil {
		m.logf("buildSnapshotHistoryCmd: git client is nil")
		return nil
	}

	baseSHA := m.baseSHA
	branch := m.branch
	allMode := m.allMode
	pathspec := append([]string(nil), m.snapshotPathspec...)
	snapshots := append([]string(nil), m.snapshots...)
	gen := m.reloadGen
	debugLog := m.debugLog // capture for closure
	m.snapshotBuild = snapshotBuildState{pending: true, gen: gen, chainLen: len(snapshots)}

	logf := func(format string, args ...interface{}) {
		if debugLog != nil {
			debugLog.Printf(format, args...)
		}
	}

	return func() tea.Msg {
		logf("buildSnapshotHistoryCmd: starting (baseSHA=%q branch=%q snapshots=%d allMode=%v)", baseSHA, branch, len(snapshots), allMode)
		infos, err := gitClient.ListSnapshotRefs(branch, baseSHA)
		if err != nil {
			logf("buildSnapshotHistoryCmd: ListSnapshotRefs error: %v", err)
			return SnapshotHistoryReadyMsg{Err: err, Gen: gen, ChainLen: len(snapshots)}
		}
		// Fall back to in-memory snapshots if git refs not found
		// (handles race with initial snapshot or ref persistence failure)
		if len(infos) == 0 {
			if len(snapshots) == 0 {
				return SnapshotHistoryReadyMsg{Gen: gen, ChainLen: len(snapshots)}
			}
			infos = make([]git.SnapshotInfo, len(snapshots))
			for i, sha := range snapshots {
				infos[i] = git.SnapshotInfo{SHA: sha}
			}
		} else {
			infos = appendUnsavedSnapshots(infos, snapshots)
		}
		commits, warn := BuildSnapshotHistory(gitClient, infos, baseSHA, pathspec, allMode)
		logf("buildSnapshotHistoryCmd: returning %d commits (warning: %v)", len(commits), warn)
		return SnapshotHistoryReadyMsg{Commits: commits, Warning: warn, Gen: gen, ChainLen: len(snapshots)}
	}
}

// snapshotBuildState records the newest timeline build asked for: the view
// generation and chain length it was asked in, and whether its result is
// still to come.
type snapshotBuildState struct {
	pending  bool
	gen      uint64
	chainLen int
}

// snapshotBuildPending reports whether a timeline build asked for in the
// current view generation hasn't returned yet.
func (m *Model) snapshotBuildPending() bool {
	return m.snapshotBuild.pending && m.snapshotBuild.gen == m.reloadGen
}

// appendUnsavedSnapshots adds to the saved chain (infos) the snapshots this
// session took after its tip whose ref write failed: they are in memory
// (snapshots) but not in the refs. A tip this session doesn't hold (another
// session moved the ref) adds nothing.
func appendUnsavedSnapshots(infos []git.SnapshotInfo, snapshots []string) []git.SnapshotInfo {
	tip := infos[len(infos)-1].SHA
	for i := len(snapshots) - 1; i >= 0; i-- {
		if snapshots[i] == tip {
			for _, sha := range snapshots[i+1:] {
				infos = append(infos, git.SnapshotInfo{SHA: sha})
			}
			break
		}
	}
	return infos
}

// shiftFileIndexMapsFrom shifts file-indexed map keys >= fromIdx by delta.
// Keys in [fromIdx-delta, fromIdx) after a negative delta are removed (their
// files no longer exist). Used by loadCommitDiff when file counts change.
func (m *Model) shiftFileIndexMapsFrom(fromIdx, delta int) {
	// Shift highlightSpans
	if len(m.highlightSpans) > 0 {
		newMap := make(map[int]*FileHighlight, len(m.highlightSpans))
		for k, v := range m.highlightSpans {
			if k >= fromIdx {
				newMap[k+delta] = v
			} else {
				newMap[k] = v
			}
		}
		m.highlightSpans = newMap
	}

	// Shift structureMaps
	if len(m.structureMaps) > 0 {
		newMap := make(map[int]*FileStructure, len(m.structureMaps))
		for k, v := range m.structureMaps {
			if k >= fromIdx {
				newMap[k+delta] = v
			} else {
				newMap[k] = v
			}
		}
		m.structureMaps = newMap
	}

	// Shift loadingFiles
	if len(m.loadingFiles) > 0 {
		newMap := make(map[int]time.Time, len(m.loadingFiles))
		for k, v := range m.loadingFiles {
			if k >= fromIdx {
				newMap[k+delta] = v
			} else {
				newMap[k] = v
			}
		}
		m.loadingFiles = newMap
	}

	// Shift the background loads
	if len(m.startupInFlight) > 0 {
		newMap := make(map[int]bool, len(m.startupInFlight))
		for k, v := range m.startupInFlight {
			if k >= fromIdx {
				k += delta
			}
			newMap[k] = v
		}
		m.startupInFlight = newMap
	}
	for i, k := range m.startupQueue {
		if k >= fromIdx {
			m.startupQueue[i] = k + delta
		}
	}
	m.shiftMoveResultsFrom(fromIdx, delta)

	// Shift comments (commentKey includes fileIndex)
	if len(m.comments) > 0 {
		newMap := make(map[commentKey][]*ticketdb.Comment, len(m.comments))
		for k, v := range m.comments {
			if k.fileIndex >= fromIdx {
				newMap[commentKey{fileIndex: k.fileIndex + delta, newLineNum: k.newLineNum}] = v
			} else {
				newMap[k] = v
			}
		}
		m.comments = newMap
	}

	// Clear inlineDiffCache — it uses fileIndex in keys; clearing is safe since it's
	// just a performance cache that will be repopulated on next render.
	if len(m.inlineDiffCache) > 0 {
		m.inlineDiffCache = make(map[inlineDiffKey]inlineDiffResult)
	}
}

// shiftForPrepend moves all state that names a file or commit by index
// past files and commits newly put ahead of the existing ones
// (insertSnapshotCommit): the file-indexed caches and comment threads, the
// startup loads queued and in flight, move detection (its cached results name
// files by index too), and in each window the narrow scope, the fold overrides
// and an open comment editor's line. A visual selection is ended: its anchor
// is a row, and the rows ahead of it change. Results still in flight are
// moved as they arrive (fileIndexNow), not here.
func (m *Model) shiftForPrepend(files, commits int) {
	m.shiftFileIndexMaps(files)
	for i := range m.startupQueue {
		m.startupQueue[i] += files
	}
	m.startupInFlight = shiftIntKeys(m.startupInFlight, files)
	m.moveDetectCommits = shiftIntKeys(m.moveDetectCommits, commits)
	m.moveDetectResults = shiftIntKeys(m.moveDetectResults, commits)
	for ci, r := range m.moveDetectResults {
		m.moveDetectResults[ci] = shiftMoveResult(r, files)
	}
	for _, w := range m.windows {
		if w.narrow.Active {
			if w.narrow.CommitIdx >= 0 {
				w.narrow.CommitIdx += commits
			}
			if w.narrow.FileIdx >= 0 {
				w.narrow.FileIdx += files
			}
		}
		w.fileFoldLevels = shiftIntKeys(w.fileFoldLevels, files)
		w.commitFoldLevels = shiftIntKeys(w.commitFoldLevels, commits)
		w.commitInfoExpanded = shiftIntKeys(w.commitInfoExpanded, commits)
		if w.commentMode {
			w.commentKey.fileIndex += files
		}
		w.visualSelection = VisualSelection{}
		w.rowsCacheValid = false
	}
}

// shiftIntKeys returns m with every index key moved by delta. A negative
// key names no file or commit (move detection toggled on a separator is
// keyed -1) and stays as it is.
func shiftIntKeys[V any](m map[int]V, delta int) map[int]V {
	if len(m) == 0 || delta == 0 {
		return m
	}
	out := make(map[int]V, len(m))
	for k, v := range m {
		if k >= 0 {
			k += delta
		}
		out[k] = v
	}
	return out
}

// shiftMoveResult returns r with the file index of every moved line moved
// by files.
func shiftMoveResult(r *movedetect.Result, files int) *movedetect.Result {
	if r == nil || files == 0 {
		return r
	}
	groups := make(map[movedetect.Key]int, len(r.Groups))
	for k, g := range r.Groups {
		k.FileIndex += files
		groups[k] = g
	}
	return &movedetect.Result{Groups: groups, MaxGroup: r.MaxGroup}
}

// shiftFileIndexMaps shifts all file-indexed map keys by the given offset.
// This is needed when files are prepended, changing all existing file indices.
func (m *Model) shiftFileIndexMaps(offset int) {
	// Shift highlightSpans
	if len(m.highlightSpans) > 0 {
		newMap := make(map[int]*FileHighlight, len(m.highlightSpans))
		for k, v := range m.highlightSpans {
			newMap[k+offset] = v
		}
		m.highlightSpans = newMap
	}

	// Shift structureMaps
	if len(m.structureMaps) > 0 {
		newMap := make(map[int]*FileStructure, len(m.structureMaps))
		for k, v := range m.structureMaps {
			newMap[k+offset] = v
		}
		m.structureMaps = newMap
	}

	// Shift loadingFiles
	if len(m.loadingFiles) > 0 {
		newMap := make(map[int]time.Time, len(m.loadingFiles))
		for k, v := range m.loadingFiles {
			newMap[k+offset] = v
		}
		m.loadingFiles = newMap
	}

	// Shift comments (commentKey includes fileIndex)
	if len(m.comments) > 0 {
		newMap := make(map[commentKey][]*ticketdb.Comment, len(m.comments))
		for k, v := range m.comments {
			newMap[commentKey{fileIndex: k.fileIndex + offset, newLineNum: k.newLineNum}] = v
		}
		m.comments = newMap
	}

	// Clear inlineDiffCache - it uses fileIndex in its keys and shifting
	// would be complex; clearing is safe since it's just a performance cache
	if len(m.inlineDiffCache) > 0 {
		m.inlineDiffCache = make(map[inlineDiffKey]inlineDiffResult)
	}
}
