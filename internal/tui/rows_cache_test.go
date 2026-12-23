package tui

import (
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/mattduck/diffyduck/pkg/git"
	"github.com/mattduck/diffyduck/pkg/sidebyside"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// keyMsg returns the message for one key as a binding names it: "j", "tab",
// "ctrl+w", "space".
func keyMsg(tb testing.TB, name string) tea.KeyMsg {
	tb.Helper()
	if name == "space" || name == " " {
		return tea.KeyMsg{Type: tea.KeySpace, Runes: []rune{' '}}
	}
	msg := tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(name)}
	if len(msg.Runes) > 1 {
		found := false
		for t := tea.KeyType(-100); t <= 127; t++ {
			if t != tea.KeyRunes && t.String() == name {
				msg, found = tea.KeyMsg{Type: t}, true
				break
			}
		}
		if !found {
			tb.Fatalf("no key message for %q", name)
		}
	}
	if msg.String() != name {
		tb.Fatalf("key message for %q reads as %q", name, msg.String())
	}
	return msg
}

// pressKeys sends a binding (one key, or a sequence such as "space c j")
// through Update and calls check after each key.
func pressKeys(tb testing.TB, m Model, binding string, check func(Model, string)) Model {
	tb.Helper()
	keys := parseBinding(binding)
	if len(keys) == 0 {
		keys = []string{binding} // " "
	}
	for _, k := range keys {
		nm, _ := m.Update(keyMsg(tb, k))
		m = nm.(Model)
		if check != nil {
			check(m, k)
		}
	}
	return m
}

// assertRowCachesValid checks that no window would have to build its rows
// while it is drawn.
func assertRowCachesValid(t *testing.T, m Model, after string) {
	t.Helper()
	for i, w := range m.windows {
		assert.Truef(t, w.rowsCacheValid, "window %d: row cache invalid after %s", i, after)
		assert.Equalf(t, len(w.cachedRows), w.totalLines, "window %d: totalLines after %s", i, after)
	}
}

func cacheTestCommits() []sidebyside.CommitSet {
	pairs := func(start int) []sidebyside.LinePair {
		var ps []sidebyside.LinePair
		for i := 0; i < 8; i++ {
			n := start + i
			ps = append(ps, sidebyside.LinePair{
				Old: sidebyside.Line{Num: n, Content: "old", Type: sidebyside.Removed},
				New: sidebyside.Line{Num: n, Content: "new", Type: sidebyside.Added},
			})
		}
		return ps
	}
	file := func(name string) sidebyside.FilePair {
		return sidebyside.FilePair{
			OldPath: "a/" + name, NewPath: "b/" + name, FoldLevel: sidebyside.FoldHunks,
			Pairs: append(pairs(10), pairs(40)...),
		}
	}
	return []sidebyside.CommitSet{
		{
			Info:  sidebyside.CommitInfo{SHA: "aaaaaaaaaa", Author: "A", Subject: "first", Date: "2024-01-01T10:00:00Z"},
			Files: []sidebyside.FilePair{file("one.txt"), file("two.txt")}, FilesLoaded: true,
		},
		{
			Info:  sidebyside.CommitInfo{SHA: "bbbbbbbbbb", Author: "B", Subject: "second", Date: "2024-01-02T10:00:00Z"},
			Files: []sidebyside.FilePair{file("three.txt")}, FilesLoaded: true,
		},
	}
}

// Every bound key leaves every window's row cache valid. An invalid cache is
// rebuilt and thrown away on each View, so one such key makes every later one
// slow on a large diff.
func TestEveryKeyLeavesRowCacheValid(t *testing.T) {
	views := []struct {
		name  string
		setup func(t *testing.T) Model
	}{
		{"log", func(t *testing.T) Model {
			return NewWithCommits(cacheTestCommits(), WithGit(&git.MockGit{}), WithPagination(2, 10))
		}},
		{"diff", func(t *testing.T) Model {
			return New(cacheTestCommits()[0].Files, WithGit(&git.MockGit{}))
		}},
		{"split", func(t *testing.T) Model {
			m := NewWithCommits(cacheTestCommits(), WithGit(&git.MockGit{}))
			return pressKeys(t, m, "ctrl+w %", nil)
		}},
	}
	for _, v := range views {
		t.Run(v.name, func(t *testing.T) {
			for _, keys := range allBindings(DefaultKeyMap()) {
				for _, binding := range keys {
					m := v.setup(t)
					m.clipboard = &MemoryClipboard{}
					nm, _ := m.Update(tea.WindowSizeMsg{Width: 160, Height: 24})
					m = nm.(Model)
					m.setCommitsToLevel(0, len(m.commits), sidebyside.CommitFileHunks)
					m.rebuildAllRowCachesPreservingCursor()
					m = pressKeys(t, m, "j", nil)
					assertRowCachesValid(t, m, "setup")
					m = pressKeys(t, m, binding, func(m Model, k string) {
						assertRowCachesValid(t, m, "\""+binding+"\" (at "+k+")")
					})
					_ = m.View()
				}
			}
		})
	}
}

// splitCacheModel returns a log view in two windows, focused on the second.
func splitCacheModel(t *testing.T, commits []sidebyside.CommitSet, opts ...Option) Model {
	t.Helper()
	m := NewWithCommits(commits, append([]Option{WithGit(&git.MockGit{})}, opts...)...)
	nm, _ := m.Update(tea.WindowSizeMsg{Width: 160, Height: 24})
	m = pressKeys(t, nm.(Model), "ctrl+w %", nil)
	require.Len(t, m.windows, 2)
	return m
}

// assertRowsCurrent checks that every window's cached rows are the rows its
// data gives now, so none is showing older data.
func assertRowsCurrent(t *testing.T, m Model) {
	t.Helper()
	assertRowCachesValid(t, m, "update")
	for i, w := range m.windows {
		m.activeWindowIdx = i
		assert.Equalf(t, m.buildWindowRows(), w.cachedRows, "window %d: rows out of date", i)
	}
}

func TestRefreshLayoutRebuildsEveryWindow(t *testing.T) {
	m := splitCacheModel(t, cacheTestCommits())
	// Every window's rows hold the column widths r recalculates.
	m = pressKeys(t, m, "r", nil)
	assertRowsCurrent(t, m)
	assert.Equal(t, len("first"), m.windows[0].cachedRows[0].maxCommitSubjectWidth-1,
		"the unfocused window has the refreshed subject width")
}

func TestCommitStatsRebuildEveryWindow(t *testing.T) {
	commits := cacheTestCommits()
	for i := range commits {
		commits[i].FilesLoaded = false
	}
	m := splitCacheModel(t, commits)
	for i := range m.windows {
		m.activeWindowIdx = i
		m.setCommitsToLevel(0, len(m.commits), sidebyside.CommitFileHeaders)
	}
	m.rebuildAllRowCachesPreservingCursor()

	nm, _ := m.Update(CommitStatsLoadedMsg{Stats: map[string]CommitStats{
		"aaaaaaaaaa": {TotalAdded: 77, TotalRemoved: 5, FileStats: []FileStats{{Added: 77, Removed: 5}}},
	}})
	m = nm.(Model)
	assertRowsCurrent(t, m)
	for i, w := range m.windows {
		var added []int
		for _, row := range w.cachedRows {
			if row.isHeader && row.fileIndex == 0 {
				added = append(added, row.added)
			}
		}
		assert.Equalf(t, []int{77}, added, "window %d", i)
	}
}

// Loading one commit's diff can change its file count, which moves the file
// indices of every later commit, in both windows.
func TestCommitLoadRebuildsEveryWindow(t *testing.T) {
	commits := cacheTestCommits()
	commits[0].Files = []sidebyside.FilePair{sidebyside.SkeletonFilePairNoStats("one.txt")}
	commits[0].FilesLoaded = false
	diff := ""
	for _, name := range []string{"one.txt", "two.txt"} {
		diff += "diff --git a/" + name + " b/" + name + "\n--- a/" + name + "\n+++ b/" + name + "\n@@ -1 +1 @@\n-old\n+new\n"
	}
	m := splitCacheModel(t, commits, WithGit(&git.MockGit{ShowOutput: diff}))

	// The cursor is on the first commit: fold it, then expand it, which loads
	// its diff.
	m = pressKeys(t, m, "tab tab", nil)
	require.Len(t, m.files, 3)
	assertRowsCurrent(t, m)
}
