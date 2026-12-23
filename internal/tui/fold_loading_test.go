package tui

import (
	"errors"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/charmbracelet/bubbles/spinner"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"github.com/mattduck/diffyduck/pkg/content"
	"github.com/mattduck/diffyduck/pkg/git"
	"github.com/mattduck/diffyduck/pkg/sidebyside"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// runLoads runs cmd and everything it leads to, one message at a time.
func runLoads(m Model, cmd tea.Cmd) Model {
	cmds := []tea.Cmd{cmd}
	for len(cmds) > 0 {
		c := cmds[0]
		cmds = cmds[1:]
		if c == nil {
			continue
		}
		switch msg := c().(type) {
		case nil, spinner.TickMsg:
		case tea.BatchMsg:
			cmds = append(cmds, msg...)
		default:
			var next tea.Cmd
			m, next = sendMsg(m, msg)
			cmds = append(cmds, next)
		}
	}
	return m
}

const foldTestFiles = 30

// foldFile is a file whose structure appears only once it has loaded.
func foldFile(i int, ext string) sidebyside.FilePair {
	fp := sidebyside.FilePair{OldPath: fmt.Sprintf("a/f%02d.%s", i, ext), NewPath: fmt.Sprintf("b/f%02d.%s", i, ext), Similarity: -1}
	for n := 20; n < 24; n++ {
		fp.Pairs = append(fp.Pairs, sidebyside.LinePair{
			Old: sidebyside.Line{Num: n, Content: fmt.Sprintf("\told%d()", n), Type: sidebyside.Removed},
			New: sidebyside.Line{Num: n, Content: fmt.Sprintf("\tnew%d()", n), Type: sidebyside.Added},
		})
	}
	return fp
}

func foldContent(side string) string {
	var b strings.Builder
	b.WriteString("package p\n")
	for n := 2; n <= 40; n++ {
		switch {
		case n == 12:
			b.WriteString("func f() {\n")
		case n == 38:
			b.WriteString("}\n")
		case n >= 20 && n < 24:
			fmt.Fprintf(&b, "\t%s%d()\n", side, n)
		case n > 12 && n < 38:
			fmt.Fprintf(&b, "\tsame%d()\n", n)
		default:
			b.WriteString("\n")
		}
	}
	return b.String()
}

// foldModel returns a diff view at file headers with nothing loaded or queued.
func foldModel(t *testing.T, ext string) Model {
	t.Helper()
	mock := &git.MockGit{FileContents: map[string]string{}}
	var files []sidebyside.FilePair
	for i := 0; i < foldTestFiles; i++ {
		files = append(files, foldFile(i, ext))
		mock.FileContents[fmt.Sprintf("base:f%02d.%s", i, ext)] = foldContent("old")
		mock.FileContents[fmt.Sprintf("head:f%02d.%s", i, ext)] = foldContent("new")
	}
	m := New(files, WithGit(mock), WithFetcher(content.NewFetcher(mock, content.ModeDiffRefs, "base", "head")))
	t.Cleanup(m.highlighter.Close)
	m.initialFoldSet = true
	m.width, m.height, m.focused = 160, 16, true
	m.setCommitsToLevel(0, len(m.commits), sidebyside.CommitFileHeaders)
	m.calculateTotalLines()
	return m
}

func cursorOnHeader(t *testing.T, m Model, file int) {
	t.Helper()
	for i, row := range m.w().cachedRows {
		if row.isHeader && row.fileIndex == file {
			m.adjustScrollToRow(i)
			return
		}
	}
	t.Fatalf("no header for file %d", file)
}

func splitWindow(m Model) Model {
	nm, _ := m.windowSplitVertical()
	return nm.(Model)
}

func shiftTab(t *testing.T, m Model) (Model, tea.Cmd) {
	t.Helper()
	return sendMsg(m, keyMsg(t, "shift+tab"))
}

func TestFoldAll_DoesNotWaitForLoads(t *testing.T) {
	m, cmd := shiftTab(t, foldModel(t, "go"))
	assert.Equal(t, sidebyside.FoldStructure, m.fileFoldLevel(0))
	assert.Empty(t, m.highlightSpans)
	assert.Len(t, m.startupInFlight, MaxStartupConcurrent)
	assert.Len(t, m.startupQueue, foldTestFiles-MaxStartupConcurrent)

	rows := len(m.w().cachedRows)
	m = runLoads(m, cmd)
	assert.Len(t, m.highlightSpans, foldTestFiles)
	assert.False(t, m.filesLoading())
	assert.Greater(t, len(m.w().cachedRows), rows, "the structure is filled in")
	assertRowsCurrent(t, m)
}

func TestFoldAll_LoadsUnsupportedFiles(t *testing.T) {
	m, cmd := shiftTab(t, foldModel(t, "nolang"))
	assert.True(t, m.isFileWaiting(0))
	m = runLoads(m, cmd)
	assert.Len(t, m.highlightSpans, foldTestFiles)
	assert.True(t, m.files[foldTestFiles-1].HasContent())
	assert.False(t, m.isFileWaiting(0))
}

func TestFoldAll_LoadsNearestCursorFirst(t *testing.T) {
	m := foldModel(t, "go")
	cursorOnHeader(t, m, 20)
	m, _ = shiftTab(t, m)
	for i := range m.startupInFlight {
		assert.InDelta(t, 20, i, float64(MaxStartupConcurrent), "file %d", i)
	}
	assert.True(t, m.startupInFlight[20])
	require.Len(t, m.startupInFlight, MaxStartupConcurrent)

	// Moving the cursor changes what is next.
	cursorOnHeader(t, m, 2)
	m = loadFile(m, 20)
	assert.True(t, m.startupInFlight[2])
}

func TestPopNearest(t *testing.T) {
	var got []int
	queue := []int{0, 3, 5, 9, 7, 20}
	for len(queue) > 0 {
		var i int
		i, queue = popNearest(queue, map[int]bool{9: true, 20: true}, 5)
		got = append(got, i)
	}
	assert.Equal(t, []int{9, 20, 5, 3, 7, 0}, got)
}

func TestFoldAll_RepeatedPressesShareLoads(t *testing.T) {
	m := foldModel(t, "go")
	var cmds []tea.Cmd
	for i := 0; i < 7; i++ {
		var cmd tea.Cmd
		m, cmd = shiftTab(t, m)
		cmds = append(cmds, cmd)
		assert.Len(t, m.startupInFlight, MaxStartupConcurrent)
		seen := map[int]bool{}
		for _, q := range m.startupQueue {
			assert.False(t, seen[q] || m.startupInFlight[q], "file %d is queued twice", q)
			seen[q] = true
		}
		assert.Len(t, seen, foldTestFiles-MaxStartupConcurrent)
	}
	m = runLoads(m, tea.Batch(cmds...))
	assert.Len(t, m.highlightSpans, foldTestFiles)
	assert.False(t, m.filesLoading())

	_, cmd := shiftTab(t, m)
	assert.Nil(t, cmd, "nothing left to load")
}

// The marker shows on an unfolded file until its rows are drawn.
func TestFoldAll_MarksWaitingFiles(t *testing.T) {
	m := foldModel(t, "go")
	header := func(m Model, i int) string {
		return m.renderHeader("f", m.fileFoldLevel(i), HeaderThreeLine, FileStatusModified, 1, 1, 40, i, i, false, TreePath{})
	}
	assert.NotContains(t, header(m, 0), "loading")
	m, _ = shiftTab(t, m)
	assert.Contains(t, header(m, 0), "loading", "in flight")
	assert.Contains(t, header(m, foldTestFiles-1), "loading", "queued")

	m = loadFile(m, 0)
	require.True(t, m.w().rowsDirty)
	assert.Contains(t, header(m, 0), "loading", "its rows are not built yet")
	m, _ = sendMsg(m, rowsFlushMsg{})
	assert.NotContains(t, header(m, 0), "loading")
	assert.Contains(t, header(m, 1), "loading")
}

func TestFoldAll_FailedLoadClearsMarker(t *testing.T) {
	m := foldModel(t, "go")
	mock := &git.MockGit{} // has none of the files
	m.fetcher = content.NewFetcher(mock, content.ModeDiffRefs, "base", "head")
	m, cmd := shiftTab(t, m)
	m = runLoads(m, cmd)
	assert.False(t, m.filesLoading())
	for i := range m.files {
		assert.False(t, m.isFileWaiting(i))
	}
}

func TestFoldAll_NothingToReadFrom(t *testing.T) {
	m := foldModel(t, "go")
	m.git, m.fetcher = nil, nil
	m, cmd := shiftTab(t, m)
	assert.Nil(t, cmd)
	assert.False(t, m.filesLoading())
	assert.False(t, m.isFileWaiting(0))
}

// The cursor stays on its row through the fold and the loads, at every level
// and in both windows.
func TestFoldAll_KeepsCursor(t *testing.T) {
	for presses := 1; presses <= 3; presses++ {
		t.Run(fmt.Sprint(presses), func(t *testing.T) {
			m := foldModel(t, "go")
			cursorOnHeader(t, m, 20)
			m = splitWindow(m)
			require.Len(t, m.windows, 2)
			m.activeWindowIdx = 1
			m.rebuildRowsCache()
			cursorOnHeader(t, m, 12)
			// The other window shows structure, so loads add rows to it too.
			m.activeWindowIdx = 0
			m.setCommitsToLevel(0, len(m.commits), sidebyside.CommitFileStructure)
			m.calculateTotalLines()
			cursorOnHeader(t, m, 20)
			m.activeWindowIdx = 1

			check := func(when string) {
				for wi, file := range []int{20, 12} {
					m.activeWindowIdx = wi
					id := m.getCursorRowIdentity()
					assert.Equal(t, file, id.fileIndex, "%s, window %d", when, wi)
					assert.Equal(t, RowKindHeader, id.kind, "%s, window %d", when, wi)
				}
				m.activeWindowIdx = 1
			}
			var cmds []tea.Cmd
			for i := 0; i < presses; i++ {
				var cmd tea.Cmd
				m, cmd = shiftTab(t, m)
				cmds = append(cmds, cmd)
				check("after the key")
			}
			m = runLoads(m, tea.Batch(cmds...))
			require.Len(t, m.highlightSpans, foldTestFiles)
			check("after the loads")
			assertRowsCurrent(t, m)
		})
	}
}

// Tab loads the file at once, and the background load of it changes nothing.
func TestFoldAll_TabOnWaitingFile(t *testing.T) {
	m := foldModel(t, "go")
	m, cmd := shiftTab(t, m)
	m, cmd2 := sendMsg(m, keyMsg(t, "tab"))
	require.NotNil(t, m.highlightSpans[0])
	assert.False(t, m.isFileWaiting(0))
	pairs := append([]sidebyside.LinePair{}, m.files[0].Pairs...)

	m = runLoads(m, tea.Batch(cmd, cmd2))
	assert.Equal(t, pairs, m.files[0].Pairs)
	assert.Len(t, m.highlightSpans, foldTestFiles)
	assert.False(t, m.filesLoading())
}

// Tab and F don't wait for a background file to be highlighted first. Jobs take
// turns in order, so a key that queued would come after all of these.
func TestFoldOne_DoesNotWaitForBackgroundHighlights(t *testing.T) {
	was := runtime.GOMAXPROCS(2) // so that one job fills the highlighter
	m := foldModel(t, "go")
	runtime.GOMAXPROCS(was)

	const jobs = 20
	big := []byte("package p\n" + strings.Repeat("func f() { return g(1, \"a\") }\n", 50_000))
	var started, done atomic.Int32
	for range jobs {
		go func() {
			started.Add(1)
			_, _, _ = m.highlighter.HighlightWithStructure("x.go", big)
			done.Add(1)
		}()
	}
	require.Eventually(t, func() bool { return started.Load() == jobs }, 10*time.Second, time.Millisecond)
	time.Sleep(20 * time.Millisecond) // for the jobs to queue: too short only hides a failure

	for file, key := range []string{"tab", "F"} {
		cursorOnHeader(t, m, file)
		m, _ = sendMsg(m, keyMsg(t, key))
		require.NotNil(t, m.highlightSpans[file], key)
		require.Less(t, done.Load(), int32(jobs/2), "%s waited for the background jobs", key)
	}
}

func TestFoldAll_NarrowedToFileLoadsIt(t *testing.T) {
	m := foldModel(t, "go")
	m.w().narrow = NarrowScope{Active: true, CommitIdx: 0, FileIdx: 5}
	m.calculateTotalLines()
	m, cmd := shiftTab(t, m)
	require.NotEqual(t, sidebyside.FoldHeader, m.fileFoldLevel(5))
	assert.Equal(t, map[int]bool{5: true}, m.startupInFlight)
	m = runLoads(m, cmd)
	assert.NotNil(t, m.highlightSpans[5])
}

// showGit returns a diff per commit, and counts the reads.
type showGit struct {
	*git.MockGit
	mu    sync.Mutex
	diffs map[string]string
	fail  map[string]bool
	calls map[string]int
}

func (g *showGit) Show(args ...string) (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.calls[args[0]]++
	if g.fail[args[0]] {
		return "", errors.New("boom")
	}
	return g.diffs[args[0]], nil
}

func fileDiff(paths ...string) string {
	var b strings.Builder
	for _, p := range paths {
		fmt.Fprintf(&b, "diff --git a/%s b/%s\n--- a/%s\n+++ b/%s\n@@ -1 +1 @@\n-x\n+y\n", p, p, p, p)
	}
	return b.String()
}

// logModel returns a log view at file headers. Commit i has skeletons for the
// files in skeletons[i], and its diff has those in diffs[i].
func logModel(t *testing.T, skeletons, diffs [][]string) (Model, *showGit) {
	t.Helper()
	g := &showGit{MockGit: &git.MockGit{}, diffs: map[string]string{}, fail: map[string]bool{}, calls: map[string]int{}}
	var commits []sidebyside.CommitSet
	for i := range skeletons {
		sha := fmt.Sprintf("sha%d", i)
		c := sidebyside.CommitSet{Info: sidebyside.CommitInfo{SHA: sha, Subject: sha, ParentCount: 1}, FoldLevel: sidebyside.CommitFolded}
		for _, p := range skeletons[i] {
			c.Files = append(c.Files, sidebyside.SkeletonFilePairNoStats(p))
		}
		commits = append(commits, c)
		g.diffs[sha] = fileDiff(diffs[i]...)
	}
	m := NewWithCommits(commits, WithGit(g))
	t.Cleanup(m.highlighter.Close)
	m.initialFoldSet = true
	m.width, m.height, m.focused = 160, 30, true
	m.setCommitsToLevel(0, len(m.commits), sidebyside.CommitFileHeaders)
	m.calculateTotalLines()
	return m, g
}

func TestFoldAllLog_ReadsDiffsInBackground(t *testing.T) {
	var paths [][]string
	for i := 0; i < 12; i++ {
		paths = append(paths, []string{fmt.Sprintf("c%d.go", i)})
	}
	m, g := logModel(t, paths, paths)
	m, cmd := shiftTab(t, m)
	assert.Empty(t, g.calls, "the key reads nothing itself")
	assert.Equal(t, sidebyside.CommitFileStructure, m.commitFoldLevel(0))
	assert.Len(t, m.commitInFlight, MaxStartupConcurrent)
	assert.True(t, m.isFileWaiting(0))
	assert.True(t, m.isFileWaiting(11))

	m, cmd2 := shiftTab(t, m)
	m = runLoads(m, tea.Batch(cmd, cmd2))
	assert.Len(t, m.highlightSpans, 12)
	assert.False(t, m.filesLoading())
	for i := range m.commits {
		assert.True(t, m.commits[i].FilesLoaded)
		assert.Equal(t, 1, g.calls[m.commits[i].Info.SHA])
	}
	assertRowsCurrent(t, m)
}

func TestFoldAllLog_FailedDiffIsRetried(t *testing.T) {
	paths := [][]string{{"a.go"}, {"b.go"}}
	m, g := logModel(t, paths, paths)
	g.fail["sha0"] = true
	m, cmd := shiftTab(t, m)
	m = runLoads(m, cmd)
	assert.False(t, m.commits[0].FilesLoaded)
	assert.True(t, m.commits[1].FilesLoaded)
	assert.Contains(t, m.statusError, "boom")
	assert.False(t, m.isFileWaiting(0))
	assert.False(t, m.filesLoading())

	g.fail["sha0"] = false
	m, cmd = shiftTab(t, m)
	m = runLoads(m, cmd)
	assert.True(t, m.commits[0].FilesLoaded)
}

// A diff with a different number of files than its skeletons moves the later
// files, and with them each window's cursor and folds and the loads in flight.
func TestFoldAllLog_DiffMovesLaterFiles(t *testing.T) {
	m, _ := logModel(t,
		[][]string{{"a.go", "gone.go"}, {"x.go", "y.go"}},
		[][]string{{"new1.go", "a.go", "new2.go", "new3.go"}, {"x.go", "y.go"}})
	m.loadCommitDiff(1)
	m.calculateTotalLines()
	cursorOnHeader(t, m, 3) // y.go
	m = splitWindow(m)
	m.activeWindowIdx = 1
	m.rebuildRowsCache()
	cursorOnHeader(t, m, 1) // gone.go
	m.setFileFoldLevel(3, sidebyside.FoldHunks)
	m.rebuildRowsPreservingCursor()
	m.activeWindowIdx = 0

	loadY := m.FetchFileContent(3) // asked for under the old index
	m.startupInFlight = map[int]bool{3: true}
	m.startupQueue = []int{2}
	m.queueCommitDiff(0)
	msg := m.fetchCommitDiffCmd(0)()
	m.commitQueue, m.commitInFlight = nil, map[int]bool{0: true}
	m, cmd := sendMsg(m, msg)

	require.Len(t, m.files, 6)
	assert.Equal(t, "b/y.go", m.files[5].NewPath)
	assert.True(t, m.startupInFlight[5])
	assert.Equal(t, 5, m.getCursorRowIdentity().fileIndex)
	m.activeWindowIdx = 1
	id := m.getCursorRowIdentity()
	assert.Equal(t, RowKindCommitHeader, id.kind, "its file has gone")
	assert.Equal(t, 0, id.commitIndex)
	assert.Equal(t, sidebyside.FoldHunks, m.fileFoldLevel(5))
	assert.Equal(t, sidebyside.FoldHeader, m.fileFoldLevel(0))
	m.activeWindowIdx = 0

	m = runLoads(m, tea.Batch(cmd, loadY))
	assert.NotNil(t, m.highlightSpans[5])
	assert.NotNil(t, m.highlightSpans[4])
	assert.False(t, m.filesLoading())
	assertRowsCurrent(t, m)
}

// Tab on a commit whose diff is still on its way reads it at once. The other
// window's cursor and selection stay on their rows as files are added above.
func TestFoldAllLog_TabOvertakingKeepsOtherWindow(t *testing.T) {
	for name, diffs := range map[string][]string{
		"more files": {"new1.go", "a.go", "new2.go"},
		"same files": {"a.go"},
	} {
		t.Run(name, func(t *testing.T) {
			m, g := logModel(t, [][]string{{"a.go"}, {"x.go", "y.go"}}, [][]string{diffs, {"x.go", "y.go"}})
			m = splitWindow(m)
			m.activeWindowIdx = 0
			// Both windows show hunks, so the diff adds rows even for a.go.
			for i := range m.windows {
				m.activeWindowIdx = i
				m.setCommitsToLevel(0, len(m.commits), sidebyside.CommitFileHunks)
				m.rebuildRowsCache()
			}
			m.activeWindowIdx = 0
			other := m.windows[1]
			m.activeWindowIdx = 1
			cursorOnHeader(t, m, 2) // y.go
			anchor := other.scroll
			cursorOnHeader(t, m, 1) // x.go
			other.visualSelection.Active, other.visualSelection.AnchorRow = true, anchor
			m.activeWindowIdx = 0
			m.commitInFlight = map[int]bool{0: true}
			late := m.fetchCommitDiffCmd(0)()

			m.setFileFoldLevel(0, sidebyside.FoldHeader)
			m.rebuildRowsCache()
			cursorOnHeader(t, m, 0) // a.go, which Tab unfolds
			m, cmd := sendMsg(m, keyMsg(t, "tab"))
			require.True(t, m.commits[0].FilesLoaded)
			require.Equal(t, 2, g.calls["sha0"], "the key read it too")

			check := func(when string) {
				t.Helper()
				m := m
				m.activeWindowIdx = 1
				assert.Equal(t, "b/x.go", m.files[m.getCursorRowIdentity().fileIndex].NewPath, when)
				at := m.rowIdentityAt(other.visualSelection.AnchorRow)
				assert.Equal(t, RowKindHeader, at.kind, when)
				assert.Equal(t, "b/y.go", m.files[at.fileIndex].NewPath, when)
			}
			check("after the key")
			m, cmd2 := sendMsg(m, late)
			m = runLoads(m, tea.Batch(cmd, cmd2))
			check("after the loads")
			assertRowsCurrent(t, m)
		})
	}
}

// A diff can list the files of its skeletons in another order (diff.orderFile
// changed in between). The cursor and the folds go with each file.
func TestFoldAllLog_DiffReordersFiles(t *testing.T) {
	m, _ := logModel(t, [][]string{{"a.go", "z.go"}}, [][]string{{"z.go", "a.go"}})
	cursorOnHeader(t, m, 0) // a.go
	m.setFileFoldLevel(0, sidebyside.FoldHunks)
	m.rebuildRowsPreservingCursor()
	msg := m.fetchCommitDiffCmd(0)()
	m.commitInFlight = map[int]bool{0: true}
	m, cmd := sendMsg(m, msg)
	m = runLoads(m, cmd)

	id := m.getCursorRowIdentity()
	assert.Equal(t, RowKindHeader, id.kind)
	assert.Equal(t, "b/a.go", m.files[id.fileIndex].NewPath)
	assert.Equal(t, sidebyside.FoldHeader, m.fileFoldLevel(0))
	assert.Equal(t, sidebyside.FoldHunks, m.fileFoldLevel(1))
	assertRowsCurrent(t, m)
}

func TestFileIndexAfterReplace(t *testing.T) {
	pairs := func(paths ...string) (files []sidebyside.FilePair) {
		for _, p := range paths {
			files = append(files, sidebyside.SkeletonFilePairNoStats(p))
		}
		return files
	}
	for _, tc := range []struct {
		name     string
		old, new []sidebyside.FilePair
		want     []int // of each old file, from index 10
	}{
		{"same", pairs("a", "b"), pairs("a", "b"), []int{10, 11}},
		{"reordered", pairs("a", "b"), pairs("b", "a"), []int{11, 10}},
		{"named differently", pairs("a", "b"), pairs("a", "c"), []int{10, 11}},
		{"gone, and another moved into its place", pairs("a", "b"), pairs("b", "c"), []int{-1, 10}},
		{"listed twice", pairs("a", "a"), pairs("a", "a"), []int{10, 11}},
		{"fewer", pairs("a", "b"), pairs("b"), []int{-1, 10}},
	} {
		moveTo := fileIndexAfterReplace(tc.old, tc.new, 10)
		for i, want := range tc.want {
			assert.Equal(t, want, moveTo(10+i), "%s: %d", tc.name, i)
		}
		assert.Equal(t, 9, moveTo(9), tc.name)
		assert.Equal(t, 10+len(tc.old)+len(tc.new)-len(tc.old), moveTo(10+len(tc.old)), tc.name)
	}
}

// Content asked for before the file was replaced is dropped, and its slot goes
// to the next load.
func TestReplacedFileDropsItsLoad(t *testing.T) {
	paths := [][]string{{"a.go"}, {"b.go"}}
	m, _ := logModel(t, paths, paths)
	m.startupInFlight = map[int]bool{0: true}
	m.markFileLoading(0)
	stale := FileContentLoadedMsg{FileIndex: 0, NewContent: []string{"stale"}, Gen: m.reloadGen}
	m.loadCommitDiff(0)
	assert.False(t, m.filesLoading())
	m.startupQueue = []int{1}
	m, _ = sendMsg(m, stale)
	assert.Empty(t, m.files[0].NewContent)
	assert.True(t, m.startupInFlight[1])
}

func TestFileIndexNow_ReplacedFiles(t *testing.T) {
	m := Model{fileMoves: []fileMove{{delta: 2}, {start: 3, end: 5, delta: 1}}}
	assert.Equal(t, 2, m.fileIndexNow(0, 0))
	assert.Equal(t, -1, m.fileIndexNow(1, 0))
	assert.Equal(t, 6, m.fileIndexNow(3, 0))
	assert.Equal(t, 6, m.fileIndexNow(5, 1))
	assert.Equal(t, 5, m.fileIndexNow(5, 2))
	assert.Equal(t, -1, m.fileIndexNow(-1, 1), "an index already dropped stays dropped")
}

func TestLoadingMarker_NotCutOff(t *testing.T) {
	m := foldModel(t, "go")
	m, _ = shiftTab(t, m)
	for _, width := range []int{30, 160} {
		m.width = width
		line := ansi.Strip(m.renderHeader(strings.Repeat("p", 40), sidebyside.FoldStructure, HeaderThreeLine, FileStatusModified, 1, 1, 60, 0, 0, false, TreePath{}))
		assert.Contains(t, ansi.Truncate(line, width, ""), strings.TrimSpace(loadingMarker), "width %d", width)
	}
}
