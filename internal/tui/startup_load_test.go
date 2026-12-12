package tui

import (
	"fmt"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/mattduck/diffyduck/pkg/git"
	"github.com/mattduck/diffyduck/pkg/sidebyside"
	"github.com/mattduck/diffyduck/pkg/ticketdb"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// seedStore writes one unresolved and one resolved comment and returns the
// store and the unresolved comment.
func seedStore(t *testing.T) (*ticketdb.Store, *ticketdb.Comment) {
	t.Helper()
	store := ticketdb.NewStore(setupTestRepo(t))
	// The model counts only comments on the current branch by default.
	branch, err := store.CurrentBranch()
	require.NoError(t, err)
	now := time.Now()
	open := &ticketdb.Comment{Text: "open", File: "foo.go", Line: 1, Branch: branch, Created: now, Updated: now}
	done := &ticketdb.Comment{Text: "done", File: "foo.go", Line: 2, Branch: branch, Created: now, Updated: now, Resolved: true}
	for _, c := range []*ticketdb.Comment{open, done} {
		_, err := store.WriteComment(c)
		require.NoError(t, err)
	}
	return store, open
}

func storeTestFiles() []sidebyside.FilePair {
	return []sidebyside.FilePair{{OldPath: "a/foo.go", NewPath: "b/foo.go", FoldLevel: sidebyside.FoldHunks}}
}

func runStoreCommentsLoad(t *testing.T, m Model) StoreCommentsLoadedMsg {
	t.Helper()
	cmd := m.loadStoreCommentsCmd()
	require.NotNil(t, cmd, "expected a pending store comments load")
	msg, ok := cmd().(StoreCommentsLoadedMsg)
	require.True(t, ok)
	return msg
}

func TestStoreCommentsLoadAfterFirstPaint(t *testing.T) {
	store, _ := seedStore(t)
	m := New(storeTestFiles(), WithCommentStore(store))

	// Construction doesn't read the comments; the count shows a placeholder.
	assert.Nil(t, m.allStoreComments)
	assert.True(t, m.storeCommentsLoad.pending)
	stats, width := m.renderCommentStats()
	assert.Contains(t, stats, "…")
	assert.Equal(t, 3, width)

	newM, _ := m.Update(runStoreCommentsLoad(t, m))
	m = newM.(Model)
	assert.False(t, m.storeCommentsLoad.pending)
	assert.Len(t, m.allStoreComments, 2)
	assert.Equal(t, 1, m.cachedUnresolved)
	assert.Equal(t, 1, m.cachedResolved)
	stats, _ = m.renderCommentStats()
	assert.NotContains(t, stats, "…")
}

func TestStoreCommentsLoadEmptyIndexSettledAtConstruction(t *testing.T) {
	store := ticketdb.NewStore(setupTestRepo(t))
	m := New(storeTestFiles(), WithCommentStore(store))

	assert.False(t, m.storeCommentsLoad.pending)
	assert.NotNil(t, m.allStoreComments)
	assert.Nil(t, m.loadStoreCommentsCmd())
}

// Mutations made while the load runs are replayed over its result, whether or
// not the read saw their writes.
func TestStoreCommentsLoadReplaysMutations(t *testing.T) {
	store, open := seedStore(t)
	m := New(storeTestFiles(), WithCommentStore(store))
	// The read happens before the mutations below are written.
	msg := runStoreCommentsLoad(t, m)

	now := time.Now()
	added := &ticketdb.Comment{Text: "new", File: "foo.go", Line: 3, Branch: open.Branch, Created: now, Updated: now}
	_, err := store.WriteComment(added)
	require.NoError(t, err)
	m.upsertStoreComment(added)
	require.NoError(t, store.DeleteComment(open.ID))
	m.removeStoreComment(open.ID)
	m.recomputeCommentCounts()

	assert.Nil(t, m.allStoreComments, "mutations while pending are queued, not applied")
	assert.Len(t, m.storeCommentsLoad.ops, 2)

	newM, _ := m.Update(msg)
	m = newM.(Model)
	var gotIDs []string
	for _, c := range m.allStoreComments {
		gotIDs = append(gotIDs, c.ID)
	}
	assert.Contains(t, gotIDs, added.ID, "queued upsert replayed")
	assert.NotContains(t, gotIDs, open.ID, "queued remove replayed")
	assert.Len(t, m.allStoreComments, 2)
	assert.Equal(t, 1, m.cachedUnresolved, "the added comment counts, the removed one doesn't")
	assert.Equal(t, 1, m.cachedResolved)
	assert.Empty(t, m.storeCommentsLoad.ops)
}

// A reload reads the store itself; an older async result must not overwrite it.
func TestStoreCommentsLoadDroppedAfterReload(t *testing.T) {
	store, open := seedStore(t)
	m := New(storeTestFiles(), WithCommentStore(store))
	stale := runStoreCommentsLoad(t, m)

	require.NoError(t, store.DeleteComment(open.ID))
	m.reloadComments()
	require.Len(t, m.allStoreComments, 1)
	assert.False(t, m.storeCommentsLoad.pending)

	newM, _ := m.Update(stale)
	m = newM.(Model)
	assert.Len(t, m.allStoreComments, 1, "stale result dropped")
	assert.Equal(t, 0, m.cachedUnresolved)
	assert.Equal(t, 1, m.cachedResolved)
}

// A failed read settles the load (no retry) but shows the count as unknown,
// not as zero.
func TestStoreCommentsLoadErrorShowsUnknown(t *testing.T) {
	store, _ := seedStore(t)
	m := New(storeTestFiles(), WithCommentStore(store))
	newM, _ := m.Update(StoreCommentsLoadedMsg{Err: fmt.Errorf("boom"), Gen: m.storeCommentsLoad.gen})
	m = newM.(Model)
	assert.False(t, m.storeCommentsLoad.pending)
	assert.NotNil(t, m.allStoreComments)
	stats, width := m.renderCommentStats()
	assert.Contains(t, stats, "?")
	assert.NotContains(t, stats, "0")
	assert.Equal(t, 3, width)

	// A reload that reads the store successfully shows the count again.
	m.reloadComments()
	stats, _ = m.renderCommentStats()
	assert.NotContains(t, stats, "?")
	assert.Equal(t, 1, m.cachedUnresolved)
}

// collectMsgs runs cmd and every command a tea.BatchMsg it returns holds,
// and returns the non-batch messages.
func collectMsgs(cmd tea.Cmd) []tea.Msg {
	if cmd == nil {
		return nil
	}
	switch msg := cmd().(type) {
	case tea.BatchMsg:
		var out []tea.Msg
		for _, c := range msg {
			out = append(out, collectMsgs(c)...)
		}
		return out
	case nil:
		return nil
	default:
		return []tea.Msg{msg}
	}
}

// Init is what issues the after-first-paint read, and its result settles the count.
func TestInitIssuesStoreCommentsLoad(t *testing.T) {
	store, _ := seedStore(t)
	m := New(storeTestFiles(), WithCommentStore(store))
	require.True(t, m.storeCommentsLoad.pending)

	var loaded *StoreCommentsLoadedMsg
	for _, msg := range collectMsgs(m.Init()) {
		if l, ok := msg.(StoreCommentsLoadedMsg); ok {
			loaded = &l
		}
	}
	require.NotNil(t, loaded, "Init should issue the store comments load")
	newM, _ := m.Update(*loaded)
	m = newM.(Model)
	assert.False(t, m.storeCommentsLoad.pending)
	assert.Equal(t, 1, m.cachedUnresolved)
	assert.Equal(t, 1, m.cachedResolved)
}

// statsTestCommits builds n log-mode skeleton commits without stats, as
// main.go's fetchLogSkeletons does, and the matching MockGit stats.
func statsTestCommits(n int) ([]sidebyside.CommitSet, *git.MockGit) {
	commits := make([]sidebyside.CommitSet, n)
	mock := &git.MockGit{}
	for i := range commits {
		sha := fmt.Sprintf("%040d", i)
		commits[i] = sidebyside.CommitSet{
			Info:      sidebyside.CommitInfo{SHA: sha, Subject: fmt.Sprintf("commit %d", i)},
			Files:     []sidebyside.FilePair{sidebyside.SkeletonFilePairNoStats("f.go")},
			FoldLevel: sidebyside.CommitFolded,
		}
		mock.LogStats = append(mock.LogStats, git.CommitWithStats{
			Meta:  &git.CommitMeta{SHA: sha},
			Files: []git.FileStats{{Path: "f.go", Added: i + 1, Removed: 1}},
		})
	}
	return commits, mock
}

func applyStatsCmds(t *testing.T, m Model, cmds []tea.Cmd) Model {
	t.Helper()
	for _, cmd := range cmds {
		require.NotNil(t, cmd)
		newM, _ := m.Update(cmd())
		m = newM.(Model)
	}
	return m
}

func TestInitialCommitStatsSplitsFirstPage(t *testing.T) {
	commits, mock := statsTestCommits(statsFirstPageSize + 40)
	m := NewWithCommits(commits, WithGit(mock))
	require.True(t, m.needsStatsLoad())

	cmds := m.fetchInitialCommitStats()
	require.Len(t, cmds, 2, "first page read on its own, then the rest")

	// The first read alone fills the first page.
	m1 := applyStatsCmds(t, m, cmds[:1])
	for i, c := range m1.commits {
		assert.Equal(t, i < statsFirstPageSize, c.StatsLoaded, "commit %d", i)
	}

	m = applyStatsCmds(t, m1, cmds[1:])
	assert.False(t, m.needsStatsLoad())
	for i, c := range m.commits {
		assert.Equal(t, i+1, c.TotalAdded, "commit %d", i)
		assert.Equal(t, i+1, m.files[m.commitFileStarts[i]].TotalAdded, "commit %d file", i)
	}
}

func TestInitialCommitStatsSingleReadWhenShort(t *testing.T) {
	commits, mock := statsTestCommits(5)
	m := NewWithCommits(commits, WithGit(mock))
	cmds := m.fetchInitialCommitStats()
	require.Len(t, cmds, 1)
	m = applyStatsCmds(t, m, cmds)
	assert.False(t, m.needsStatsLoad())
}

// The first frame of a log without stats renders the placeholder rather than
// a count, so it can't read as "no changes".
func TestLogFirstFrameWithoutStats(t *testing.T) {
	commits, mock := statsTestCommits(3)
	m := NewWithCommits(commits, WithGit(mock))
	m.width = 100
	m.height = 20
	view := m.View()
	assert.Contains(t, view, "+?", "stats placeholder shown")
	assert.Contains(t, view, "commit 0")
}

// R replaces the log with skeletons that carry no stats, so the reset itself
// must queue the stats reads, as Init does at startup.
func TestHardResetQueuesStats(t *testing.T) {
	commits, mock := statsTestCommits(3)
	m := NewWithCommits(commits[:1], WithGit(mock))
	m.width = 80
	m.height = 40
	replacement, _ := statsTestCommits(3)
	m.reloadFn = func() ([]sidebyside.CommitSet, []Option, error) {
		return replacement, nil, nil
	}

	cmd := m.handleHardReset()
	require.True(t, m.needsStatsLoad())
	for _, msg := range collectMsgs(cmd) {
		if stats, ok := msg.(CommitStatsLoadedMsg); ok {
			newM, _ := m.Update(stats)
			m = newM.(Model)
		}
	}
	assert.False(t, m.needsStatsLoad(), "stats for the reloaded commits were read")
	for i, c := range m.commits {
		assert.Equal(t, i+1, c.TotalAdded, "commit %d", i)
	}
}

// numstat reports a binary file as -1/-1; the async stats must mark it binary
// (as SkeletonFilePair does) so it keeps its change indicator.
func TestCommitStatsMarksBinaryFile(t *testing.T) {
	commits, mock := statsTestCommits(1)
	mock.LogStats[0].Files = []git.FileStats{{Path: "f.go", Added: -1, Removed: -1}}
	m := NewWithCommits(commits, WithGit(mock))
	m = applyStatsCmds(t, m, m.fetchInitialCommitStats())

	fp := m.files[m.commitFileStarts[0]]
	assert.True(t, fp.IsBinary)
	assert.Equal(t, 0, fp.TotalAdded)
	assert.Equal(t, 0, fp.TotalRemoved)
	added, removed := countFileStats(fp)
	assert.Equal(t, 1, added)
	assert.Equal(t, 1, removed)
}
