package tui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/mattduck/diffyduck/pkg/git"
	"github.com/mattduck/diffyduck/pkg/sidebyside"
	"github.com/mattduck/diffyduck/pkg/ticketdb"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The notices are drawn with or without files to diff, and after a reload.
func TestSkippedNotices(t *testing.T) {
	const notice = "node_modules/ (6,000 untracked files skipped)"
	empty := func() []sidebyside.CommitSet {
		return []sidebyside.CommitSet{{FilesLoaded: true, SkippedNotices: []string{notice}}}
	}
	for name, commits := range map[string][]sidebyside.CommitSet{"files": cacheTestCommits(), "none": empty()} {
		t.Run(name, func(t *testing.T) {
			commits[0].SkippedNotices = []string{notice}
			m := NewWithCommits(commits, WithGit(&git.MockGit{}), WithReloadFunc(func() ([]sidebyside.CommitSet, []Option, error) {
				return empty(), nil, nil
			}))
			m, _ = sendMsg(m, tea.WindowSizeMsg{Width: 120, Height: 40})
			rows := m.buildRows()
			require.NotEmpty(t, rows)
			assert.Equal(t, RowKindSkippedNotice, rows[len(rows)-1].kind)
			for range len(rows) {
				m = pressKeys(t, m, "j", nil)
			}
			assert.Contains(t, m.View(), notice)

			m = pressKeys(t, m, "R", nil)
			assert.Contains(t, m.View(), notice)
		})
	}
}

func TestRenderSkippedNotice_LongPathKeepsCount(t *testing.T) {
	m := Model{width: 60}
	line := m.renderSkippedNotice(strings.Repeat("dir/", 40)+" (600 untracked files skipped)", false)
	assert.Contains(t, line, "…")
	assert.Contains(t, line, "(600 untracked files skipped)")
	assert.LessOrEqual(t, lipgloss.Width(line), 60)
}

// A reload keeps the cursor on a directory's notice when its count changes,
// and at the end of the view when the notice is gone.
func TestSkippedNotice_CursorAfterReload(t *testing.T) {
	for name, tt := range map[string]struct{ after, want []string }{
		"count changed": {[]string{"a/ (9 untracked files skipped)", "b/ (3 untracked files skipped)", "c/ (1 untracked file skipped)"}, []string{"b/ (3 untracked files skipped)"}},
		"gone":          {[]string{"a/ (9 untracked files skipped)"}, []string{"a/ (9 untracked files skipped)"}},
	} {
		t.Run(name, func(t *testing.T) {
			commits := cacheTestCommits()[:1]
			commits[0].SkippedNotices = []string{"a/ (1 untracked file skipped)", "b/ (2 untracked files skipped)", "c/ (1 untracked file skipped)"}
			m := NewWithCommits(commits, WithGit(&git.MockGit{}), WithReloadFunc(func() ([]sidebyside.CommitSet, []Option, error) {
				after := cacheTestCommits()[:1]
				after[0].SkippedNotices = tt.after
				return after, nil, nil
			}))
			m, _ = sendMsg(m, tea.WindowSizeMsg{Width: 120, Height: 40})
			for range len(m.buildRows()) {
				m = pressKeys(t, m, "j", nil)
			}
			m = pressKeys(t, m, "k", nil)
			require.Equal(t, "b/ (2 untracked files skipped)", m.getRows()[m.cursorLine()].truncationMessage)
			m = pressKeys(t, m, "R", nil)
			assert.Equal(t, tt.want[0], m.getRows()[m.cursorLine()].truncationMessage)
		})
	}
}

// With notices and no files, the status bar still gives the cursor's line.
func TestStatusInfo_OnlyNotices(t *testing.T) {
	m := NewWithCommits([]sidebyside.CommitSet{{FilesLoaded: true, SkippedNotices: []string{"a/ (1 untracked file skipped)"}}})
	m, _ = sendMsg(m, tea.WindowSizeMsg{Width: 120, Height: 40})
	info := m.StatusInfo()
	assert.Equal(t, m.cursorLine()+1, info.CurrentLine)
	assert.Equal(t, 1, info.CurrentLine)
	assert.True(t, info.AtEnd)
	assert.Zero(t, info.CurrentFile)
}

// From a notice, after the last file, the previous comment is the last one
// and there is no next.
func TestSkippedNotice_CommentNavigation(t *testing.T) {
	commits := cacheTestCommits()[:1]
	commits[0].SkippedNotices = []string{"a/ (1 untracked file skipped)"}
	m := NewWithCommits(commits)
	m, _ = sendMsg(m, tea.WindowSizeMsg{Width: 120, Height: 40})
	key := commentKey{fileIndex: 1, newLineNum: 12}
	m.appendCommentToThread(key, &ticketdb.Comment{Text: "c"})
	m.w().rowsCacheValid = false
	m.calculateTotalLines()
	m.w().scroll = m.maxScroll()
	require.Equal(t, RowKindSkippedNotice, m.getRows()[m.cursorLine()].kind)

	_, ok := m.findNextCommentTarget(true, false)
	assert.False(t, ok)
	target, ok := m.findNextCommentTarget(false, false)
	assert.True(t, ok)
	assert.Equal(t, key, target.key)
}
