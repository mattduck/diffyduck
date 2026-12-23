package tui

import (
	"fmt"
	"math/rand"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/mattduck/diffyduck/pkg/sidebyside"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Reading a waiting commit's diff for one file still loads its other files.
func TestFoldAllLog_TabOnWaitingFileLoadsSiblings(t *testing.T) {
	paths := [][]string{{"a.go", "b.go"}, {"c.go"}}
	m, _ := logModel(t, paths, paths)
	m, cmd := shiftTab(t, m)
	cursorOnHeader(t, m, 0)
	m, cmd2 := sendMsg(m, keyMsg(t, "tab"))
	require.True(t, m.commits[0].FilesLoaded)
	assert.True(t, m.isFileWaiting(1))
	m = runLoads(m, tea.Batch(cmd, cmd2))
	assert.Len(t, m.highlightSpans, 3)
	assert.False(t, m.filesLoading())
	assertRowsCurrent(t, m)
}

// Tab and F act on the file under the cursor when reading its commit's diff
// moves it, and F is not undone by the background read.
func TestFoldAllLog_KeysOnWaitingFileThatMoves(t *testing.T) {
	for _, key := range []string{"tab", "F"} {
		t.Run(key, func(t *testing.T) {
			m, _ := logModel(t, [][]string{{"a.go", "z.go"}}, [][]string{{"new.go", "a.go", "z.go"}})
			m, cmd := shiftTab(t, m)
			cursorOnHeader(t, m, 1)
			m, cmd2 := sendMsg(m, keyMsg(t, key))
			check := func(when string) {
				assert.Equal(t, 2, m.getCursorRowIdentity().fileIndex, when)
				assert.Equal(t, sidebyside.FoldHunks, m.fileFoldLevel(2), when)
				assert.NotNil(t, m.highlightSpans[2], when)
				for i := range m.files {
					assert.Equal(t, key == "F" && i == 2, m.files[i].ShowFullFile, "%s: file %d", when, i)
				}
			}
			check("after the key")
			m = runLoads(m, tea.Batch(cmd, cmd2))
			check("after loading")
			assert.Len(t, m.highlightSpans, 3)
			assertRowsCurrent(t, m)
		})
	}
}

// Narrowing to a file unfolds that file when its commit's diff moves it.
func TestUnfoldNarrowTarget_FileThatMoves(t *testing.T) {
	m, _ := logModel(t, [][]string{{"a.go", "z.go"}}, [][]string{{"new.go", "a.go", "z.go"}})
	m.w().narrow = NarrowScope{Active: true, CommitIdx: 0, FileIdx: 1}
	m.unfoldNarrowTarget()
	assert.Equal(t, 2, m.w().narrow.FileIdx)
	assert.Equal(t, sidebyside.FoldHunks, m.fileFoldLevel(2))
	assert.Equal(t, sidebyside.FoldHeader, m.fileFoldLevel(1))
	assert.NotNil(t, m.highlightSpans[2])
	assert.Nil(t, m.highlightSpans[1])
}

// In a horizontal split each window shows only its own part of the terminal.
func TestLoadOrder_HorizontalSplit(t *testing.T) {
	m := foldModel(t, "go")
	m.height = 60
	nm, _ := m.windowSplitHorizontal()
	m = nm.(Model)
	m.height = 30 // 14 and 15 rows, with 9 and 10 for content
	m.activeWindowIdx = 1
	m.rebuildRowsCache()
	cursorOnHeader(t, m, 20)
	m.activeWindowIdx = 0
	m.rebuildRowsCache()
	m.w().scroll = 0

	want := map[int]bool{}
	for wi, h := range []int{14, 15} {
		p := m
		p.activeWindowIdx, p.height = wi, h
		rows := p.w().cachedRows
		for r := p.contentStartLine(); r < min(p.contentStartLine()+p.contentHeight(), len(rows)); r++ {
			if rows[r].fileIndex >= 0 {
				want[rows[r].fileIndex] = true
			}
		}
	}
	require.Less(t, len(want), foldTestFiles)
	assert.Equal(t, want, m.loadOrder().files)
	assert.Equal(t, 30, m.height)
	assert.False(t, want[17], "above the lower window")
}

// Context expanded while a file waits for its highlights is undone by a fold.
func TestContextExpandedBeforeHighlights_ResetByFold(t *testing.T) {
	load := func(expand bool) Model {
		m := foldModel(t, "go")
		m.setFileFoldLevel(0, sidebyside.FoldHunks)
		m.calculateTotalLines()
		m.startupInFlight = map[int]bool{0: true}
		m, highlight := sendMsg(m, m.FetchFileContent(0)())
		if expand {
			m.flushDirtyRows()
			before := len(m.files[0].Pairs)
			for i, row := range m.w().cachedRows {
				if row.kind == RowKindSeparatorTop && row.fileIndex == 0 {
					m.adjustScrollToRow(i) // the last one is after the hunk
				}
			}
			m, _ = sendMsg(m, keyMsg(t, "tab"))
			require.Greater(t, len(m.files[0].Pairs), before)
		}
		return runLoads(m, highlight)
	}
	want := load(false).files[0].Pairs
	m := load(true)
	assert.Greater(t, len(m.files[0].Pairs), len(want), "the expansion is kept until the fold")
	cursorOnHeader(t, m, 0)
	m, _ = sendMsg(m, keyMsg(t, "tab"))
	assert.Equal(t, want, m.files[0].Pairs)
}

// Loads run in goroutines alongside Update and View, as Bubble Tea runs them,
// while keys fold, move and load files, and commit diffs move file indices.
// Every result has to end up on its own file. Most useful under -race.
func TestConcurrentLoads_ReachTheirOwnFiles(t *testing.T) {
	name := func(side, path string) string {
		return side + strings.TrimSuffix(cleanFilePath(path), ".go")
	}
	text := func(side, path string) string {
		return fmt.Sprintf("package p\n\nfunc %s() {\n\tx()\n}\n", name(side, path))
	}
	for seed := int64(0); seed < 6; seed++ {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			rng := rand.New(rand.NewSource(seed))
			var skeletons, diffs [][]string
			for c := 0; c < 14; c++ {
				var paths []string
				for f := 0; f < 5; f++ {
					paths = append(paths, fmt.Sprintf("C%dF%d.go", c, f))
				}
				// The diff has more files than the skeletons, fewer, or as many.
				skeletons = append(skeletons, paths[c%2:4])
				diffs = append(diffs, paths[c%3:])
			}
			m, g := logModel(t, skeletons, diffs)
			g.FileContents = map[string]string{}
			for c, paths := range diffs {
				sha, diff := fmt.Sprintf("sha%d", c), ""
				for _, p := range append(append([]string{}, paths...), skeletons[c]...) {
					g.FileContents[sha+"^:"+p] = text("Old", p)
					g.FileContents[sha+":"+p] = text("New", p)
				}
				for _, p := range paths {
					diff += fmt.Sprintf("diff --git a/%s b/%s\n--- a/%s\n+++ b/%s\n@@ -3 +3 @@\n-func %s() {\n+func %s() {\n",
						p, p, p, p, name("Old", p), name("New", p))
				}
				g.diffs[sha] = diff
			}
			m = splitWindow(m)

			checkFile := func(i int, loaded bool) {
				fp, s := m.files[i], m.structureMaps[i]
				if loaded || fp.HasContent() {
					require.Equal(t, strings.Split(strings.TrimSuffix(text("Old", fp.OldPath), "\n"), "\n"), fp.OldContent, fp.NewPath)
					require.Equal(t, strings.Split(strings.TrimSuffix(text("New", fp.NewPath), "\n"), "\n"), fp.NewContent, fp.NewPath)
				}
				if loaded {
					require.NotNil(t, s, fp.NewPath)
					require.NotEmpty(t, m.highlightSpans[i].NewSpans, fp.NewPath)
				}
				if s != nil && s.NewStructure != nil {
					require.Equal(t, name("Old", fp.OldPath), s.OldStructure.Entries[0].Name)
					require.Equal(t, name("New", fp.NewPath), s.NewStructure.Entries[0].Name)
				} else {
					require.False(t, loaded, "no structure for %s", fp.NewPath)
				}
			}

			ch := make(chan tea.Msg)
			running := 0
			run := func(cmd tea.Cmd) {
				if cmd != nil {
					running++
					go func() { ch <- cmd() }()
				}
			}
			t.Cleanup(func() { // after a failure, before the highlighter closes
				for ; running > 0; running-- {
					<-ch
				}
			})
			keys := []string{"shift+tab", "shift+tab", "tab", "tab", "j", "k", "F", "G"}
			presses := 60
			var cmd tea.Cmd
			m, cmd = shiftTab(t, m)
			run(cmd)
			drain := func() {
				for running > 0 {
					msg := <-ch
					running--
					if batch, ok := msg.(tea.BatchMsg); ok {
						for _, c := range batch {
							run(c)
						}
						continue
					}
					if msg != nil {
						m, cmd = sendMsg(m, msg)
						run(cmd)
						_ = m.View()
					}
					if presses > 0 {
						presses--
						m, cmd = sendMsg(m, keyMsg(t, keys[rng.Intn(len(keys))]))
						run(cmd)
						_ = m.View()
						if rng.Intn(6) == 0 {
							m.w().narrow = NarrowScope{} // F narrows
							m.activeWindowIdx = rng.Intn(len(m.windows))
							m.invalidateAllRowCaches()
						}
					}
					for i := range m.files {
						checkFile(i, false)
					}
				}
			}
			drain()

			// Unfold everything, and all of it has to have loaded.
			m.w().narrow = NarrowScope{}
			m.setCommitsToLevel(0, len(m.commits), sidebyside.CommitFileStructure)
			m.invalidateAllRowCaches()
			run(m.queueCommitsForFold(0, len(m.commits)))
			drain()
			assert.False(t, m.filesLoading())
			i := 0
			for _, paths := range diffs {
				for _, p := range paths {
					require.Equal(t, p, cleanFilePath(m.files[i].NewPath))
					checkFile(i, true)
					i++
				}
			}
			assert.Len(t, m.files, i)
		})
	}
}
