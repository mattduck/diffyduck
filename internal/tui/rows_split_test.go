package tui

import (
	"fmt"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
	"github.com/mattduck/diffyduck/pkg/content"
	"github.com/mattduck/diffyduck/pkg/git"
	"github.com/mattduck/diffyduck/pkg/sidebyside"
	"github.com/mattduck/diffyduck/pkg/ticketdb"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// splitLoaded returns a diff view in two side by side windows with every file
// loaded, and the window that isn't focused.
func splitLoaded(t *testing.T, opts ...Option) (Model, *Window) {
	t.Helper()
	m := loadingModel(t, opts...)
	for i := 0; i < flushTestFiles; i++ {
		m = loadFile(m, i)
	}
	require.False(t, m.filesLoading())
	m = pressKeys(t, m, "ctrl+w %", nil)
	require.Len(t, m.windows, 2)
	return m, m.windows[1-m.activeWindowIdx]
}

// cursorOnIn puts the cursor of a window that may not be focused.
func cursorOnIn(t *testing.T, m Model, w *Window, file, newNum int) {
	t.Helper()
	for i := range m.windows {
		if m.windows[i] == w {
			m.activeWindowIdx = i // m is a copy
			cursorOn(t, m, file, newNum)
			return
		}
	}
	t.Fatal("no such window")
}

// Each window of a vertical split has the rows for its own width: a comment
// wraps to more lines there than in the whole screen.
func TestSplitWrapsCommentsAtWindowWidth(t *testing.T) {
	m := loadingModel(t)
	words := "alpha bravo charlie delta echo foxtrot golf hotel india juliett kilo lima mike november oscar papa quebec romeo sierra tango uniform victor"
	m.commentBranchFilter = CommentBranchAll
	m.commentDisplayMode = CommentShowAll
	m.comments[commentKey{fileIndex: 0, newLineNum: 21}] = []*ticketdb.Comment{{ID: "1", Text: words}}
	m.rebuildAllRowCachesPreservingCursor()
	cursorOn(t, m, 0, 23) // below the comment, so its height moves this row
	full := len(m.w().cachedRows)

	drawn := func(m Model) int { return strings.Count(ansi.Strip(m.View()), "victor") }
	require.Equal(t, 1, drawn(m))

	m = pressKeys(t, m, "ctrl+w %", nil)
	require.Len(t, m.windows, 2)
	assert.Equal(t, 2, drawn(m), "the whole comment shows in both windows")
	for _, w := range m.windows {
		assert.Greater(t, len(w.cachedRows), full)
		assertRowIs(t, w, w.scroll, 0, 23)
	}

	// Moving the divider changes both widths.
	for i := 0; i < 4; i++ {
		nm, _ := m.windowResizeLeft()
		m = nm.(Model)
	}
	assertRowsCurrent(t, m)
	for _, w := range m.windows {
		assertRowIs(t, w, w.scroll, 0, 23)
	}

	nm, _ := m.windowClose()
	m = nm.(Model)
	assertRowsCurrent(t, m)
	assert.Len(t, m.w().cachedRows, full)
	assertRowIs(t, m.w(), m.w().scroll, 0, 23)
}

// The files are shared, so showing one in full, or adding context lines to
// it, shows in both windows, and the other keeps its cursor.
func TestFileViewChangesRebuildOtherWindow(t *testing.T) {
	m, other := splitLoaded(t)
	cursorOn(t, m, 0, 24)
	cursorOnIn(t, m, other, 2, 25)
	check := func(what string) {
		t.Helper()
		assertRowsCurrent(t, m)
		assertRowIs(t, other, other.scroll, 2, 25)
		assert.False(t, other.rowsDirty, what)
	}
	before := len(other.cachedRows)

	nm, _ := m.Update(keyMsg(t, "F"))
	m = nm.(Model)
	require.True(t, m.files[0].ShowFullFile)
	check("full file shown")
	assert.Greater(t, len(other.cachedRows), before)

	// Folding the file ends the full view.
	for i, row := range m.w().cachedRows {
		if row.kind == RowKindHeader && row.fileIndex == 0 {
			m.w().scroll = i
		}
	}
	m = pressKeys(t, m, "tab", nil)
	require.False(t, m.files[0].ShowFullFile)
	check("file folded")
	assert.Len(t, other.cachedRows, before)
}

func TestContextExpandRebuildsOtherWindow(t *testing.T) {
	m, other := splitLoaded(t)
	cursorOnIn(t, m, other, 2, 25)
	before := len(other.cachedRows)
	for i, row := range m.w().cachedRows {
		if row.kind == RowKindSeparatorTop && row.fileIndex == 0 {
			m.w().scroll = i
		}
	}
	pairs := len(m.files[0].Pairs)
	m = pressKeys(t, m, "tab", nil)
	require.Greater(t, len(m.files[0].Pairs), pairs)
	assertRowsCurrent(t, m)
	assert.NotEqual(t, before, len(other.cachedRows))
	assertRowIs(t, other, other.scroll, 2, 25)
}

// Showing a full file can match a saved comment past its last hunk. The other
// window gets the new rows, with its cursor and selection on the same lines.
func TestSyncLoadMatchingCommentKeepsOtherCursor(t *testing.T) {
	lines := make([]string, 40)
	for n := range lines {
		lines[n] = "line " + string(rune('A'+n%26)) + strings.Repeat("x", n)
	}
	body := strings.Join(lines, "\n") + "\n"
	store := ticketdb.NewStore(setupTestRepo(t))
	_, err := store.WriteComment(&ticketdb.Comment{
		Text: "late", File: "f0.go", Line: 38, Context: ticketdb.ExtractContextForLine(lines, 38),
	})
	require.NoError(t, err)

	mock := &git.MockGit{FileContents: map[string]string{"base:f0.go": body, "head:f0.go": body}}
	m := loadingModel(t, WithCommentStore(store),
		WithFetcher(content.NewFetcher(mock, content.ModeDiffRefs, "base", "head")))
	m.commentBranchFilter = CommentBranchAll
	m.commentDisplayMode = CommentShowAll
	m.loadCommentIndex()
	m = pressKeys(t, m, "ctrl+w %", nil)
	require.Len(t, m.windows, 2)
	other := m.windows[1-m.activeWindowIdx]
	cursorOn(t, m, 0, 24)
	cursorOnIn(t, m, other, 2, 25)
	other.visualSelection.Active = true
	other.visualSelection.AnchorRow = other.scroll - 2

	m = pressKeys(t, m, "F", nil)
	require.Len(t, m.comments[commentKey{fileIndex: 0, newLineNum: 38}], 1)
	assertRowIs(t, m.w(), m.w().scroll, 0, 24)

	m, _ = sendMsg(m, rowsFlushMsg{})
	assertRowsCurrent(t, m)
	assertRowIs(t, other, other.scroll, 2, 25)
	assertRowIs(t, other, other.visualSelection.AnchorRow, 2, 23)
}

// A comment matched by its text can move to its exact line when a file's
// content arrives. Enter on the box still on screen edits that comment.
func TestEnterFollowsCommentMovedByLoad(t *testing.T) {
	lines := make([]string, 40)
	for n := range lines {
		lines[n] = "other"
	}
	lines[34], lines[35], lines[36] = "above", "new 0.24", "below"
	store := ticketdb.NewStore(setupTestRepo(t))
	id, err := store.WriteComment(&ticketdb.Comment{
		Text: "on target", File: "f0.go", Line: 36, Context: ticketdb.ExtractContextForLine(lines, 36),
	})
	require.NoError(t, err)

	m := loadingModel(t, WithCommentStore(store))
	m.commentBranchFilter = CommentBranchAll
	m.commentDisplayMode = CommentShowAll
	m.loadCommentIndex()
	m.matchCommentsForFiles(0, len(m.files))
	require.Len(t, m.comments[commentKey{fileIndex: 0, newLineNum: 24}], 1, "shown by its text at first")
	m.files[0].ShowFullFile = true // so line 36 has a row once it loads
	m.rebuildAllRowCachesPreservingCursor()
	cursorToComment(t, &m, 24)

	m, _ = sendMsg(m, FileContentLoadedMsg{FileIndex: 0, OldContent: lines, NewContent: lines, Gen: m.reloadGen})
	require.Len(t, m.comments[commentKey{fileIndex: 0, newLineNum: 36}], 1)
	require.True(t, m.w().rowsDirty)

	m = pressKeys(t, m, "enter", nil)
	assert.True(t, m.w().commentMode)
	assert.Equal(t, commentKey{fileIndex: 0, newLineNum: 36}, m.w().commentKey)
	assert.Equal(t, id, m.w().commentEditID)
	assert.Equal(t, "on target", m.w().commentInput)
}

// The colours of moved lines stay with their lines while the rows are dirty,
// though a load has changed where the lines are in the file.
func TestMoveColoursStayOnTheirLinesWhileDirty(t *testing.T) {
	m := loadingModel(t)
	for n := 3; n < 7; n++ { // file 1 adds what file 0 removes
		m.files[1].Pairs[n].New.Content = m.files[0].Pairs[n].Old.Content
	}
	cursorOn(t, m, 0, 20)
	m = pressKeys(t, m, "space t m", nil)

	moved := func(m Model) map[int]bool { // by line number, in file 0
		lines := map[int]bool{}
		for _, row := range m.w().cachedRows {
			if row.fileIndex == 0 && row.moveGroupOld > 0 {
				lines[row.pair.Old.Num] = true
			}
		}
		return lines
	}
	want := map[int]bool{23: true, 24: true, 25: true, 26: true}
	require.Equal(t, want, moved(m))

	m = loadFile(m, 0)
	require.True(t, m.w().rowsDirty)
	assert.Equal(t, want, moved(m))

	m, _ = sendMsg(m, rowsFlushMsg{})
	assert.Equal(t, want, moved(m))
	assertRowsCurrent(t, m)
}

// R leaves the cursor on its line in a narrowed window of a vertical split,
// where a comment above it wraps to more lines than in the whole screen.
func TestReloadKeepsCursorBelowWrappedComment(t *testing.T) {
	lines := make([]string, 40)
	for n := range lines {
		lines[n] = fmt.Sprintf("new 0.%d", n+1)
	}
	store := ticketdb.NewStore(setupTestRepo(t))
	_, err := store.WriteComment(&ticketdb.Comment{
		Text: strings.Repeat("some words to wrap ", 20), File: "f0.go", Line: 21,
		Context: ticketdb.ExtractContextForLine(lines, 21),
	})
	require.NoError(t, err)

	var commits []sidebyside.CommitSet
	reload := func() ([]sidebyside.CommitSet, []Option, error) { return commits, nil, nil }
	m := loadingModel(t, WithCommentStore(store), WithReloadFunc(reload))
	commits = append(commits, m.commits...)
	commits[0].Files = append([]sidebyside.FilePair{}, m.files...)
	m.commentBranchFilter = CommentBranchAll
	m.commentDisplayMode = CommentShowAll
	m = pressKeys(t, m, "ctrl+w %", nil)
	m.activeWindowIdx = 0
	m.w().narrow = NarrowScope{Active: true, CommitIdx: 0, FileIdx: 0}
	m = pressKeys(t, m, "R", nil) // reads the comment
	m.commentBranchFilter = CommentBranchAll
	m.commentDisplayMode = CommentShowAll
	m.rebuildAllRowCachesPreservingCursor()
	require.Len(t, m.comments[commentKey{fileIndex: 0, newLineNum: 21}], 1)
	cursorOn(t, m, 0, 24)

	m = pressKeys(t, m, "R", nil)
	require.True(t, m.w().narrow.Active)
	require.Len(t, m.comments[commentKey{fileIndex: 0, newLineNum: 21}], 1)
	assertRowIs(t, m.w(), m.w().scroll, 0, 24)
}
