package tui

import (
	"time"

	"github.com/charmbracelet/bubbles/spinner"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/mattduck/diffyduck/pkg/sidebyside"
)

// While files load, each one that arrives can change the rows of every
// window. Rebuilding them for each arrival makes keys wait on a large diff,
// so the load messages only mark the rows dirty, and one rebuild covers all
// that arrived in an interval (rowsFlushInterval).
//
// Dirty is not invalid. Invalid rows (rowsCacheValid false) must not be used.
// Dirty rows are older than the files but consistent with each other, so they
// can be drawn, scrolled and moved around. Anything that goes from a
// row to the files, comments or fold state it stands for calls flushDirtyRows
// first.

// Limits on how long dirty rows are shown before a rebuild while files load.
const (
	minRowsFlushInterval = 100 * time.Millisecond
	maxRowsFlushInterval = 500 * time.Millisecond
)

// rowsFlushInterval returns how long to wait before the next rebuild while
// files load: minRowsFlushInterval, or longer if rebuilds are slow, so that
// they take at most a twentieth of the time and few keys wait for one.
func (m *Model) rowsFlushInterval() time.Duration {
	return min(max(minRowsFlushInterval, 20*m.rowsFlushTook), maxRowsFlushInterval)
}

// rowsFlushMsg asks for the dirty rows to be rebuilt. At most one is due at a
// time (Model.rowsFlushPending).
type rowsFlushMsg struct{}

// markRowsDirty records that the files changed under every window's rows.
func (m *Model) markRowsDirty() {
	for _, w := range m.windows {
		w.rowsDirty = true
	}
}

// flushDirtyRows rebuilds the rows of every window whose rows are dirty,
// keeping its cursor and visual selection on the same logical rows. A window
// whose rows are also invalid is left to refillRowCaches.
func (m *Model) flushDirtyRows() {
	active := m.activeWindowIdx
	for i, w := range m.windows {
		if w.rowsDirty && w.rowsCacheValid {
			m.activeWindowIdx = i
			m.rebuildRowsPreservingCursor()
		}
	}
	m.activeWindowIdx = active
}

// settleDirtyRows runs at the end of Update. If rows are dirty it rebuilds
// them when nothing more is loading, and otherwise returns a command that asks
// for the rebuild after rowsFlushInterval, unless one is already due. A load
// message that leaves the rows clean asks too, as it can still change how they
// are drawn (holdFrame).
//
// Loading state that never clears only means the last rebuild comes from the
// timer, up to an interval later.
func (m *Model) settleDirtyRows(loadMsg bool) tea.Cmd {
	dirty := false
	for _, w := range m.windows {
		dirty = dirty || w.rowsDirty
	}
	if !dirty && !loadMsg {
		return nil
	}
	if !m.filesLoading() {
		m.flushDirtyRows()
		return nil
	}
	if m.rowsFlushPending {
		return nil
	}
	m.rowsFlushPending = true
	return tea.Tick(m.rowsFlushInterval(), func(time.Time) tea.Msg { return rowsFlushMsg{} })
}

// drawnFrame is a view that has been drawn, or "" if there is none to reuse.
type drawnFrame struct{ view string }

// holdFrame runs at the end of Update, and decides whether View draws again.
// After a load message it returns the last frame if a rowsFlushMsg is due,
// which draws the new content and highlights. Bubble Tea calls View after
// every message, and drawing a screen of code takes longer than handling a
// load, so otherwise a key waits for a frame per file that arrived before it.
func (m *Model) holdFrame(loadMsg bool) {
	if m.frame == nil {
		m.frame = &drawnFrame{}
	}
	m.reuseFrame = loadMsg && m.rowsFlushPending && m.filesLoading()
	if !m.reuseFrame {
		m.frame.view = "" // out of date until View draws it
	}
}

// isLoadMsg reports whether msg brings the diff, content or highlights of files.
func isLoadMsg(msg tea.Msg) bool {
	switch msg.(type) {
	case FileContentLoadedMsg, HighlightReadyMsg, AllContentLoadedMsg, CommitDiffLoadedMsg:
		return true
	}
	return false
}

// filesLoading reports whether more file content or highlights are due.
func (m *Model) filesLoading() bool {
	return len(m.commitQueue) > 0 || len(m.commitInFlight) > 0 ||
		len(m.startupQueue) > 0 || len(m.startupInFlight) > 0 ||
		len(m.loadingFiles) > 0 || m.pendingHighlights > 0
}

// handlesDirtyRows reports whether msg can be handled while rows are dirty:
// the load messages, those that don't use rows, and those that check for
// themselves (keys, by action). Any other message gets current rows, so a new
// one is safe by default.
func handlesDirtyRows(msg tea.Msg) bool {
	switch msg.(type) {
	case FileContentLoadedMsg, HighlightReadyMsg, AllContentLoadedMsg, CommitDiffLoadedMsg, // isLoadMsg
		rowsFlushMsg,
		tea.KeyMsg, prefixTimeoutMsg,
		tea.MouseMsg, tea.FocusMsg, tea.BlurMsg,
		spinner.TickMsg, BackgroundCheckMsg, ClearStatusMsg:
		return true
	}
	return false
}

// handlesDirtyRowsAction reports whether an action only moves around the rows,
// and so can use dirty ones. Any other action gets current rows.
func handlesDirtyRowsAction(action Action) bool {
	switch action {
	case ActionScrollUp, ActionScrollDown, ActionPageUp, ActionPageDown,
		ActionHalfUp, ActionHalfDown, ActionTop, ActionGoToTop, ActionGoToBottom,
		ActionScrollLeft, ActionScrollRight,
		ActionNextHeading, ActionPrevHeading, ActionNextChange, ActionPrevChange:
		return true
	}
	return false
}

// commitUnfoldedInAnyWindow reports whether some window shows the commit's files.
func (m *Model) commitUnfoldedInAnyWindow(commitIdx int) bool {
	active := m.activeWindowIdx
	defer func() { m.activeWindowIdx = active }()
	for i := range m.windows {
		m.activeWindowIdx = i
		if m.commitFoldLevel(commitIdx) != sidebyside.CommitFolded {
			return true
		}
	}
	return false
}
