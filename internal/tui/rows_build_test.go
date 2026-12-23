package tui

import (
	"testing"

	"github.com/mattduck/diffyduck/pkg/git"
	"github.com/mattduck/diffyduck/pkg/sidebyside"
	"github.com/mattn/go-runewidth"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDisplayWidthMatchesRunewidth(t *testing.T) {
	for _, s := range []string{
		"", "internal/tui/view.go", " ~!", "a\tb", "a\x00b", "a\x7fb", "\x1b[1mx",
		"old.go → new.go (90%)", "日本語.txt", "café", "e\u0301", "👩‍👩‍👧", "\xff\xfe",
	} {
		assert.Equalf(t, runewidth.StringWidth(s), displayWidth(s), "%q", s)
	}
}

// The estimate covers a diff's rows at each fold level, so building them
// allocates the slice once, and it doesn't reserve far more than it needs.
func TestEstimateRowCountCoversDiff(t *testing.T) {
	for _, l := range benchLevels {
		t.Run(l.name, func(t *testing.T) {
			m, _ := benchModel(t, l.level, false)
			est, rows := m.estimateRowCount(), len(m.buildRows())
			assert.GreaterOrEqual(t, est, rows)
			assert.Less(t, est, rows+rows/10+100)
		})
	}
}

// Narrowing to a file shows it even when its commit is folded, and its header
// is measured like any other.
func TestNarrowedFileOfFoldedCommitHasHeader(t *testing.T) {
	m := NewWithCommits(cacheTestCommits(), WithGit(&git.MockGit{}))
	m.setCommitsToLevel(0, 2, sidebyside.CommitFolded)
	m.w().narrow = NarrowScope{Active: true, CommitIdx: 0, FileIdx: 1}
	rows := m.buildRows()
	require.NotEmpty(t, rows)
	assert.Equal(t, RowKindHeader, rows[0].kind)
	assert.Equal(t, "two.txt", rows[0].header)
	assert.Equal(t, 16, rows[0].added)
}
