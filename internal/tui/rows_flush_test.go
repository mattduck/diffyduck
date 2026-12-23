package tui

import (
	"fmt"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/mattduck/diffyduck/pkg/content"
	"github.com/mattduck/diffyduck/pkg/git"
	"github.com/mattduck/diffyduck/pkg/sidebyside"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const flushTestFiles = 4

// loadingModel returns a diff view with every hunk shown and a startup load of
// each file in flight. Each file has a function above its hunk, so its
// highlights add context rows.
func loadingModel(t *testing.T, opts ...Option) Model {
	t.Helper()
	var files []sidebyside.FilePair
	for i := 0; i < flushTestFiles; i++ {
		fp := sidebyside.FilePair{
			OldPath: fmt.Sprintf("a/f%d.go", i), NewPath: fmt.Sprintf("b/f%d.go", i),
			FoldLevel: sidebyside.FoldHunks,
		}
		for n := 20; n < 30; n++ {
			fp.Pairs = append(fp.Pairs, sidebyside.LinePair{
				Old: sidebyside.Line{Num: n, Content: fmt.Sprintf("old %d.%d", i, n), Type: sidebyside.Removed},
				New: sidebyside.Line{Num: n, Content: fmt.Sprintf("new %d.%d", i, n), Type: sidebyside.Added},
			})
		}
		files = append(files, fp)
	}
	mock := &git.MockGit{}
	m := New(files, append([]Option{
		WithGit(mock), WithFetcher(content.NewFetcher(mock, content.ModeDiffRefs, "base", "head")),
	}, opts...)...)
	t.Cleanup(m.highlighter.Close)
	m.initialFoldSet = true
	m.setCommitsToLevel(0, len(m.commits), sidebyside.CommitFileHunks)
	m.rebuildAllRowCachesPreservingCursor()
	nm, _ := m.Update(tea.WindowSizeMsg{Width: 160, Height: 24})
	m = nm.(Model)
	require.Len(t, m.startupInFlight, flushTestFiles)
	return m
}

func sendMsg(m Model, msg tea.Msg) (Model, tea.Cmd) {
	nm, cmd := m.Update(msg)
	return nm.(Model), cmd
}

// loadFile delivers a file's content and highlights, as its load does. The
// highlights add the function's lines above the hunk.
func loadFile(m Model, i int) Model {
	lines := make([]string, 40)
	for n := range lines {
		lines[n] = fmt.Sprintf("line %d", n+1)
	}
	m, _ = sendMsg(m, FileContentLoadedMsg{FileIndex: i, OldContent: lines, NewContent: lines, Gen: m.reloadGen})
	m, _ = sendMsg(m, HighlightReadyMsg{
		FileIndex: i, Gen: m.reloadGen,
		NewStructure: []StructureEntry{{StartLine: 12, EndLine: 38, Name: "f", Kind: "func"}},
	})
	return m
}

// cursorOn puts the active window's cursor on the row of a new-side line.
func cursorOn(t *testing.T, m Model, file, newNum int) {
	t.Helper()
	for i, row := range m.w().cachedRows {
		if row.kind == RowKindContent && row.fileIndex == file && row.pair.New.Num == newNum {
			m.w().scroll = i
			return
		}
	}
	t.Fatalf("no row for file %d line %d", file, newNum)
}

func assertRowIs(t *testing.T, w *Window, rowIdx, file, newNum int) {
	t.Helper()
	require.Less(t, rowIdx, len(w.cachedRows))
	row := w.cachedRows[rowIdx]
	assert.Equal(t, RowKindContent, row.kind)
	assert.Equal(t, file, row.fileIndex)
	assert.Equal(t, newNum, row.pair.New.Num)
}

func TestLoadsShareOneRebuild(t *testing.T) {
	m := loadingModel(t)
	before := m.w().cachedRows

	m = loadFile(m, 0)
	m = loadFile(m, 1)
	assert.True(t, m.w().rowsDirty)
	assert.True(t, m.w().rowsCacheValid, "dirty rows can still be drawn")
	assert.Same(t, &before[0], &m.w().cachedRows[0], "loads don't rebuild")
	assert.True(t, m.rowsFlushPending)
	assert.Nil(t, m.settleDirtyRows(true), "one flush is due at a time")

	m, _ = sendMsg(m, rowsFlushMsg{})
	assert.False(t, m.rowsFlushPending)
	assert.Greater(t, len(m.w().cachedRows), len(before))
	assertRowsCurrent(t, m)

	// The next load asks for another.
	m = loadFile(m, 2)
	assert.True(t, m.w().rowsDirty)
	assert.True(t, m.rowsFlushPending)
}

func TestLastLoadRebuildsAtOnce(t *testing.T) {
	m := loadingModel(t)
	for i := 0; i < flushTestFiles; i++ {
		m = loadFile(m, i)
	}
	assert.False(t, m.filesLoading())
	assertRowsCurrent(t, m)
}

// A load that never finishes leaves the rebuild to the timer.
func TestUnfinishedLoadStillRebuilds(t *testing.T) {
	m := loadingModel(t)
	require.False(t, m.rowsFlushPending)
	lines := make([]string, 40)
	m, cmd := sendMsg(m, FileContentLoadedMsg{FileIndex: 0, OldContent: lines, NewContent: lines, Gen: m.reloadGen})
	require.True(t, m.filesLoading())
	require.True(t, m.w().rowsDirty)
	require.True(t, commandSendsFlush(cmd), "the load's command includes the timer")
	m, _ = sendMsg(m, rowsFlushMsg{})
	assertRowsCurrent(t, m)
}

// commandSendsFlush runs cmd, and each command of a batch, and reports whether
// one sends a rowsFlushMsg.
func commandSendsFlush(cmd tea.Cmd) bool {
	if cmd == nil {
		return false
	}
	switch msg := cmd().(type) {
	case rowsFlushMsg:
		return true
	case tea.BatchMsg:
		for _, c := range msg {
			if commandSendsFlush(c) {
				return true
			}
		}
	}
	return false
}

func TestAllContentHighlightsShareRebuilds(t *testing.T) {
	m := loadingModel(t)
	m.startupInFlight, m.loadingFiles = nil, nil
	lines := make([]string, 40)
	msg := AllContentLoadedMsg{Gen: m.reloadGen}
	for i := range m.files {
		msg.Contents = append(msg.Contents, FileContent{FileIndex: i, OldContent: lines, NewContent: lines})
	}
	m, _ = sendMsg(m, msg)
	assert.Equal(t, flushTestFiles, m.pendingHighlights)
	for i := range m.files {
		assert.True(t, m.w().rowsDirty)
		m, _ = sendMsg(m, HighlightReadyMsg{FileIndex: i, Gen: m.reloadGen})
	}
	assert.Zero(t, m.pendingHighlights)
	assertRowsCurrent(t, m)
}

func TestRowsFlushInterval(t *testing.T) {
	for took, want := range map[time.Duration]time.Duration{
		0:                     100 * time.Millisecond,
		time.Millisecond:      100 * time.Millisecond,
		10 * time.Millisecond: 200 * time.Millisecond,
		time.Second:           500 * time.Millisecond,
	} {
		m := Model{rowsFlushTook: took}
		assert.Equal(t, want, m.rowsFlushInterval(), "rebuild took %v", took)
	}
}

// The cursor of each window, and the start of a selection, stay on the same
// lines when rows arrive above them.
func TestFlushKeepsCursorsAndSelection(t *testing.T) {
	m := loadingModel(t)
	m = pressKeys(t, m, "ctrl+w %", nil)
	require.Len(t, m.windows, 2)
	other := 1 - m.activeWindowIdx
	cursorOn(t, m, 2, 22)
	m = pressKeys(t, m, "V", nil)
	require.True(t, m.w().visualSelection.Active)
	m = pressKeys(t, m, "j", nil)
	m.activeWindowIdx = other
	cursorOn(t, m, 3, 25)
	m.activeWindowIdx = 1 - other
	scroll := m.w().scroll

	m = loadFile(m, 0)
	m = loadFile(m, 1)
	m = pressKeys(t, m, "j", nil) // moves over the dirty rows
	assert.True(t, m.w().rowsDirty)
	m, _ = sendMsg(m, rowsFlushMsg{})

	assert.Greater(t, m.w().scroll, scroll+1, "rows were added above")
	assertRowIs(t, m.w(), m.w().scroll, 2, 24)
	assertRowIs(t, m.w(), m.w().visualSelection.AnchorRow, 2, 22)
	assertRowIs(t, m.windows[other], m.windows[other].scroll, 3, 25)
}

// Each of these acts on the row under the cursor, so it gets current rows and
// still finds the cursor's line.
func TestActionsOnDirtyRowsHitTheirRow(t *testing.T) {
	dirty := func(t *testing.T, opts ...Option) Model {
		m := loadingModel(t, opts...)
		cursorOn(t, m, 2, 24)
		m = loadFile(m, 0)
		m = loadFile(m, 1)
		require.True(t, m.w().rowsDirty)
		return m
	}
	clip := &MemoryClipboard{}

	t.Run("comment", func(t *testing.T) {
		m := pressKeys(t, dirty(t), "enter", nil)
		assert.True(t, m.w().commentMode)
		assert.Equal(t, commentKey{fileIndex: 2, newLineNum: 24}, m.w().commentKey)
		assertRowIs(t, m.w(), m.w().scroll, 2, 24)
	})
	t.Run("visual yank", func(t *testing.T) {
		m := loadingModel(t)
		m.clipboard = clip
		cursorOn(t, m, 2, 24)
		m = pressKeys(t, m, "V", nil)
		m = loadFile(m, 0)
		require.True(t, m.w().rowsDirty)
		m = pressKeys(t, m, "j", nil)
		m = pressKeys(t, m, "y", nil)
		assert.Contains(t, clip.Content, "new 2.24")
		assert.Contains(t, clip.Content, "new 2.25")
		assert.NotContains(t, clip.Content, "new 2.23")
		assert.NotContains(t, clip.Content, "new 2.26")
	})
	t.Run("search", func(t *testing.T) {
		m := pressKeys(t, dirty(t), "/", nil)
		m = loadFile(m, 3) // while the search is typed
		for _, k := range []string{"e", "space", "1", "2"} {
			m = pressKeys(t, m, k, nil)
		}
		require.Equal(t, "e 12", m.searchInput)
		assert.True(t, m.w().rowsDirty, "typing doesn't rebuild")
		m = pressKeys(t, m, "enter", nil)
		// Line 12 is a row the load added. The old rows have it only in the
		// files above the cursor.
		assertRowIs(t, m.w(), m.w().scroll, 3, 12)
	})
	t.Run("fold", func(t *testing.T) {
		m := loadingModel(t)
		for i, row := range m.w().cachedRows {
			if row.kind == RowKindHeader && row.fileIndex == 2 {
				m.w().scroll = i
			}
		}
		m = loadFile(m, 0)
		m = loadFile(m, 1)
		was := m.fileFoldLevel(2)
		m = pressKeys(t, m, "tab", nil)
		assert.NotEqual(t, was, m.fileFoldLevel(2))
		for _, i := range []int{0, 1, 3} {
			assert.Equal(t, sidebyside.FoldHunks, m.fileFoldLevel(i), "file %d", i)
		}
		row := m.w().cachedRows[m.w().scroll]
		assert.Equal(t, RowKindHeader, row.kind)
		assert.Equal(t, 2, row.fileIndex)
	})
	t.Run("comment typed during a load", func(t *testing.T) {
		m := pressKeys(t, dirty(t), "enter", nil)
		m = pressKeys(t, m, "x", nil)
		m = loadFile(m, 2)
		require.True(t, m.w().rowsDirty)
		m = pressKeys(t, m, "ctrl+j", nil)
		require.False(t, m.w().commentMode)
		assert.Len(t, m.comments[commentKey{fileIndex: 2, newLineNum: 24}], 1)
		assertRowIs(t, m.w(), m.w().scroll, 2, 24)
		assertRowsCurrent(t, m)
	})
	t.Run("resize", func(t *testing.T) {
		m, _ := sendMsg(dirty(t), tea.WindowSizeMsg{Width: 120, Height: 30})
		assertRowIs(t, m.w(), m.w().scroll, 2, 24)
		assertRowsCurrent(t, m)
	})
}

// Every bound key leaves rows that are either current, or dirty with a rebuild
// due. Keys that do more than move around leave current ones.
func TestEveryKeyOnDirtyRows(t *testing.T) {
	for _, keys := range allBindings(DefaultKeyMap()) {
		for _, binding := range keys {
			m := loadingModel(t)
			m.clipboard = &MemoryClipboard{}
			m = loadFile(m, 0)
			require.True(t, m.w().rowsDirty)
			m = pressKeys(t, m, binding, nil)
			for i, w := range m.windows {
				assert.Truef(t, w.rowsCacheValid, "%q: window %d", binding, i)
				if w.rowsDirty {
					assert.Truef(t, m.rowsFlushPending, "%q: window %d has no rebuild due", binding, i)
				}
			}
			_ = m.View()
		}
	}
}

// A load is drawn with the next rebuild; a key in between draws at once.
func TestFrameHeldDuringLoads(t *testing.T) {
	m := loadingModel(t)
	first := m.View()

	m = loadFile(m, 0)
	require.True(t, m.reuseFrame)
	assert.Equal(t, first, m.View())

	moved := pressKeys(t, m, "j", nil)
	assert.False(t, moved.reuseFrame)
	assert.NotEqual(t, first, moved.View())

	// With no frame drawn since the key, a load draws rather than reuse the
	// one from before it.
	moved = pressKeys(t, moved, "j", nil)
	moved = loadFile(moved, 1)
	assert.Equal(t, moved.renderView(), moved.View())

	m, _ = sendMsg(moved, rowsFlushMsg{})
	assert.False(t, m.reuseFrame)
	assert.Equal(t, m.renderView(), m.View())
}

// Finding a row by its identity gives the same row, for every kind of row a
// view can hold, so a rebuild that changes nothing never moves the cursor.
func TestRowIdentityRoundTrip(t *testing.T) {
	commits := cacheTestCommits()
	commits[0].Info.Body = "one\n\ntwo\n\nthree"
	commits[0].Files = append(commits[0].Files,
		sidebyside.FilePair{OldPath: "a/x.png", NewPath: "b/x.png", IsBinary: true, FoldLevel: sidebyside.FoldHunks})
	commits[0].Files[1].Truncated = true
	commits[0].SkippedNotices = []string{"node_modules/ (2 untracked files skipped)", "tmp/ (600 untracked files skipped)"}
	m := NewWithCommits(commits, WithGit(&git.MockGit{}), WithPagination(2, 10))
	m, _ = sendMsg(m, tea.WindowSizeMsg{Width: 160, Height: 24})
	m.setCommitsToLevel(0, len(m.commits), sidebyside.CommitFileHunks)
	m.setCommitInfoExpanded(0, true)
	m.rebuildRowsCache()

	kinds := map[RowKind]bool{}
	for i, row := range m.w().cachedRows {
		kinds[row.kind] = true
		assert.Equalf(t, i, m.findRowOrNearestAbove(m.rowIdentityAt(i)), "row kind %d", row.kind)
	}
	for _, k := range []RowKind{
		RowKindBinaryIndicator, RowKindTruncationIndicator, RowKindSkippedNotice, RowKindPaginationIndicator,
		RowKindCommitInfoBottomBorder, RowKindCommitInfoBody, RowKindBlank, RowKindSeparator,
	} {
		assert.Truef(t, kinds[k], "row kind %d is covered", k)
	}
}

// Showing a full file loads its content, which the other window shows too.
func TestSyncLoadRebuildsOtherWindow(t *testing.T) {
	body := ""
	for n := 1; n <= 40; n++ {
		body += fmt.Sprintf("line %d\n", n)
	}
	mock := &git.MockGit{FileContents: map[string]string{"base:f0.go": body, "head:f0.go": body}}
	m := loadingModel(t, WithFetcher(content.NewFetcher(mock, content.ModeDiffRefs, "base", "head")))
	m = pressKeys(t, m, "ctrl+w %", nil)
	other := m.windows[1-m.activeWindowIdx]
	otherRows := len(other.cachedRows)
	cursorOn(t, m, 0, 24)

	nm, _ := m.dispatchWithModeChecks(ActionFullFileToggle)
	m = nm.(Model)
	require.True(t, m.files[0].HasContent())
	assert.True(t, other.rowsDirty)
	m, _ = sendMsg(m, rowsFlushMsg{})
	assertRowsCurrent(t, m)
	assert.Greater(t, len(other.cachedRows), otherRows)
}
