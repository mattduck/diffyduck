package tui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/mattduck/diffyduck/pkg/git"
	"github.com/mattduck/diffyduck/pkg/sidebyside"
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
