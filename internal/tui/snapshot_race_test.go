package tui

import (
	"fmt"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/mattduck/diffyduck/pkg/diff"
	"github.com/mattduck/diffyduck/pkg/git"
	"github.com/mattduck/diffyduck/pkg/sidebyside"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// 8727104: s while the timeline is being built again (S on its working-tree
// entry) doesn't cache the stale timeline; the next s builds it, so the new
// snapshot is in it.
func TestSnapshotToggle_DoesNotCacheTimelineBeingRebuilt(t *testing.T) {
	g := &historyGit{MockGit: &git.MockGit{}, infos: []git.SnapshotInfo{{SHA: "s1"}},
		diffs: map[string]string{"base..s1": genTestDiff, "s1..tmp": genTestDiff}, createSHA: "tmp"}
	m := NewWithCommits([]sidebyside.CommitSet{fileCommit("normal", "n.go")},
		WithAutoSnapshots(true), WithBaseSHA("base"), WithBranch("main"),
		WithPersistedSnapshots([]string{"s1"}), WithGit(g))
	m.keys = DefaultKeyMap()
	s := tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("s")}
	m, cmd := updateModel(t, m, s)
	m, _ = updateModel(t, m, cmd())
	require.True(t, isWorkingTreeEntry(m.commits[0]))

	m, rebuild := updateModel(t, m, SnapshotDiffReadyMsg{CommitSet: fileCommit("Diff 1", "f.go"), SnapshotSHA: "s2",
		PrevRef: "s1", Branch: "main", BaseSHA: "base", Gen: m.reloadGen})
	require.NotNil(t, rebuild)

	m, _ = updateModel(t, m, s)
	assert.False(t, m.showSnapshots)
	assert.Nil(t, m.snapshotViewCommits, "the timeline being rebuilt isn't cached")

	m, cmd = updateModel(t, m, s)
	require.NotNil(t, cmd, "s builds the timeline again")
	assert.Equal(t, 2, findHistoryMsg(cmd).ChainLen)
}

// The timeline is still cached when no build is pending.
func TestSnapshotToggle_CachesTimelineWhenNoBuildPending(t *testing.T) {
	g := &historyGit{MockGit: &git.MockGit{}, infos: []git.SnapshotInfo{{SHA: "s1"}},
		diffs: map[string]string{"base..s1": genTestDiff}, createSHA: "tmp"}
	m := NewWithCommits([]sidebyside.CommitSet{fileCommit("normal", "n.go")},
		WithAutoSnapshots(true), WithBaseSHA("base"), WithBranch("main"),
		WithPersistedSnapshots([]string{"s1"}), WithGit(g))
	m.keys = DefaultKeyMap()
	s := tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("s")}
	m, cmd := updateModel(t, m, s)
	m, _ = updateModel(t, m, cmd())
	m, _ = updateModel(t, m, s)
	assert.NotNil(t, m.snapshotViewCommits)
}

// 8727404: an empty timeline built before S took a snapshot doesn't leave
// the snapshot view; the build that includes the snapshot is shown.
func TestSnapshotHistoryReady_EmptyStaleBuildWaitsForNewer(t *testing.T) {
	g := &historyGit{MockGit: &git.MockGit{}, infos: []git.SnapshotInfo{{SHA: "s1"}},
		diffs: map[string]string{}, createSHA: "tmp"}
	m := NewWithCommits([]sidebyside.CommitSet{fileCommit("normal", "n.go")},
		WithAutoSnapshots(true), WithBaseSHA("base"), WithBranch("main"),
		WithPersistedSnapshots([]string{"s1"}), WithGit(g))
	m.keys = DefaultKeyMap()
	m, build := updateModel(t, m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("s")})
	early := build().(SnapshotHistoryReadyMsg)
	require.Empty(t, early.Commits)

	m, newer := updateModel(t, m, SnapshotDiffReadyMsg{CommitSet: fileCommit("Diff 1", "f.go"), SnapshotSHA: "s2",
		PrevRef: "s1", Branch: "main", BaseSHA: "base", Gen: m.reloadGen})
	require.NotNil(t, newer)

	m, cmd := updateModel(t, m, early)
	assert.True(t, m.showSnapshots, "the old empty build doesn't leave the view")
	assert.Nil(t, cmd, "the build S asked for is still coming")
	assert.NotEqual(t, "No snapshot history", m.statusMessage)

	g.infos = append(g.infos, git.SnapshotInfo{SHA: "s2"})
	g.diffs["s1..s2"] = genTestDiff
	m, _ = updateModel(t, m, findHistoryMsg(newer))
	require.NotNil(t, m.snapshotViewCommits)
	assert.Equal(t, "s2", m.commits[0].SnapshotNewRef)
}

// RVW 1797156762531: an older build's error doesn't leave the snapshot view
// while a newer build S asked for is still coming.
func TestSnapshotHistoryReady_OlderBuildErrorWaitsForNewer(t *testing.T) {
	g := &historyGit{MockGit: &git.MockGit{}, infos: []git.SnapshotInfo{{SHA: "s1"}},
		diffs: map[string]string{}, createSHA: "tmp"}
	m := NewWithCommits([]sidebyside.CommitSet{fileCommit("normal", "n.go")},
		WithAutoSnapshots(true), WithBaseSHA("base"), WithBranch("main"),
		WithPersistedSnapshots([]string{"s1"}), WithGit(g))
	m.keys = DefaultKeyMap()
	m, build := updateModel(t, m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("s")})
	early := build().(SnapshotHistoryReadyMsg)
	early.Commits, early.Err = nil, fmt.Errorf("listing snapshot refs failed")

	m, newer := updateModel(t, m, SnapshotDiffReadyMsg{CommitSet: fileCommit("Diff 1", "f.go"), SnapshotSHA: "s2",
		PrevRef: "s1", Branch: "main", BaseSHA: "base", Gen: m.reloadGen})
	require.NotNil(t, newer)

	m, cmd := updateModel(t, m, early)
	assert.True(t, m.showSnapshots, "the old build's error doesn't leave the view")
	assert.Nil(t, cmd)

	g.infos = append(g.infos, git.SnapshotInfo{SHA: "s2"})
	g.diffs["s1..s2"] = genTestDiff
	m, _ = updateModel(t, m, findHistoryMsg(newer))
	require.NotNil(t, m.snapshotViewCommits)
	assert.Equal(t, "s2", m.commits[0].SnapshotNewRef)
}

// An empty stale build with no newer build pending asks for one.
func TestSnapshotHistoryReady_EmptyStaleBuildAsksForNewer(t *testing.T) {
	g := &historyGit{MockGit: &git.MockGit{}, infos: []git.SnapshotInfo{{SHA: "s1"}},
		diffs: map[string]string{}, createSHA: "tmp"}
	m := NewWithCommits([]sidebyside.CommitSet{fileCommit("normal", "n.go")},
		WithAutoSnapshots(true), WithBaseSHA("base"), WithBranch("main"),
		WithPersistedSnapshots([]string{"s1"}), WithGit(g))
	m.keys = DefaultKeyMap()
	m, build := updateModel(t, m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("s")})
	early := build().(SnapshotHistoryReadyMsg)
	m.snapshots = append(m.snapshots, "s2")

	m, cmd := updateModel(t, m, early)
	assert.True(t, m.showSnapshots)
	require.NotNil(t, cmd)
	assert.Equal(t, 2, findHistoryMsg(cmd).ChainLen)
}

// 6314627: a startup snapshot taken for branch A before R switched to B and
// back to A is dropped, so it can't be saved over the new chain's tip.
func TestHardReset_SnapshotFromAbandonedChainDropped(t *testing.T) {
	mock := &git.MockGit{}
	m := NewWithCommits([]sidebyside.CommitSet{fileCommit("normal", "a.go")},
		WithAutoSnapshots(true), WithBaseSHA("base"), WithBranch("A"),
		WithPersistedSnapshots([]string{"a1"}), WithGit(mock))
	old := m.createSnapshot()
	oldMsg := old().(SnapshotCreatedMsg)
	oldMsg.SHA = "a-old"

	reloadTo := func(branch string, chain []string) tea.Cmd {
		m.reloadFn = func() ([]sidebyside.CommitSet, []Option, error) {
			return []sidebyside.CommitSet{fileCommit("normal", "a.go")},
				[]Option{WithBranch(branch), WithBaseSHA("base"), WithPersistedSnapshots(chain)}, nil
		}
		return m.handleHardReset()
	}
	reloadTo("B", []string{"b1"})
	cmd := reloadTo("A", []string{"a1"})

	var created *SnapshotCreatedMsg
	for _, msg := range executeBatchCmd(t, cmd) {
		if c, ok := msg.(SnapshotCreatedMsg); ok {
			created = &c
		}
	}
	require.NotNil(t, created)
	created.SHA = "a-new"
	m, _ = updateModel(t, m, *created)
	require.Equal(t, []string{"a1", "a-new"}, m.snapshots)
	updates := len(mock.SnapshotRefUpdates)

	mock.UpdateSnapshotRefErr = git.ErrSnapshotRefMoved
	mock.SnapshotRefTipVal = "a-new"
	m, _ = updateModel(t, m, oldMsg)
	assert.Equal(t, []string{"a1", "a-new"}, m.snapshots, "the abandoned chain's snapshot is dropped")
	assert.Len(t, mock.SnapshotRefUpdates, updates, "the ref isn't moved")
}

// 2967697: a status message that arrives behind the search prompt shows
// once the prompt closes, however long it was open.
func TestStatusMessage_SurvivesSearchPrompt(t *testing.T) {
	m := NewWithCommits([]sidebyside.CommitSet{fileCommit("normal", "a.go")})
	m.keys = DefaultKeyMap()
	m.searchMode = true
	m, _ = updateModel(t, m, BackgroundCheckMsg{Text: "Reload to see changes", Gen: m.reloadGen})
	m.statusMessageTime = time.Now().Add(-2 * time.Second)

	m, _ = updateModel(t, m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("x")})
	m.statusMessageTime = m.statusMessageTime.Add(-2 * time.Second)
	m, _ = updateModel(t, m, tea.KeyMsg{Type: tea.KeyEsc})
	require.False(t, m.searchMode)
	assert.Equal(t, "Reload to see changes", m.statusMessage, "shown once the prompt closes")

	m.statusMessageTime = time.Now().Add(-2 * time.Second)
	m, _ = updateModel(t, m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("j")})
	assert.Empty(t, m.statusMessage, "a key after it has shown clears it")
}

// 6395754: R keeps the cursor on its hunk separator when an edit adds a hunk
// above it: the separator is found by the hunk below it, not by ordinal.
func TestHardReset_CursorPreservation_SeparatorAfterNewHunkAbove(t *testing.T) {
	hunk := func(start int) []sidebyside.LinePair {
		var pairs []sidebyside.LinePair
		for n := start; n < start+3; n++ {
			pairs = append(pairs, sidebyside.LinePair{
				Old: sidebyside.Line{Num: n, Content: fmt.Sprint("l", n)},
				New: sidebyside.Line{Num: n, Content: fmt.Sprint("l", n)},
			})
		}
		return pairs
	}
	var before, after []sidebyside.LinePair
	for _, start := range []int{100, 200, 300} {
		before = append(before, hunk(start)...)
	}
	after = append(hunk(20), before...)
	file := func(pairs []sidebyside.LinePair) []sidebyside.FilePair {
		return []sidebyside.FilePair{{OldPath: "a/foo.go", NewPath: "b/foo.go", FoldLevel: sidebyside.FoldHunks, Pairs: pairs}}
	}

	m := makeReloadTestModel(file(before))
	m.setCommitsToLevel(0, len(m.commits), sidebyside.CommitFileHunks)
	m.calculateTotalLines()
	rows := m.buildRows()
	target := -1
	for i, r := range rows {
		if r.kind == RowKindSeparator && r.chunkStartLine == 300 {
			target = i
		}
	}
	require.GreaterOrEqual(t, target, 0)
	m.w().scroll = target
	m.w().rowsCacheValid = false
	m.reloadFn = func() ([]sidebyside.CommitSet, []Option, error) {
		return []sidebyside.CommitSet{{Files: file(after), FoldLevel: sidebyside.CommitFolded, FilesLoaded: true}}, nil, nil
	}

	m.handleHardReset()

	newRows := m.buildRows()
	require.Less(t, m.cursorLine(), len(newRows))
	got := newRows[m.cursorLine()]
	assert.Equal(t, RowKindSeparator, got.kind)
	assert.Equal(t, 300, got.chunkStartLine, "the cursor stays on the separator above line 300")
}

// capGit serves snapshot diffs over many files: one hunk per path, limited
// to the literal pathspecs it is given, and records each diff's arguments.
type capGit struct {
	*git.MockGit
	tracked, untracked []string
	emptyDiffs         bool
	diffCalls          [][]string
}

func (g *capGit) ListUntrackedFiles() ([]string, error) { return g.untracked, nil }

func (g *capGit) DiffSnapshots(sha1, sha2 string, args ...string) (string, error) {
	all := append(append([]string(nil), g.untracked...), g.tracked...) // git's order: a/ before z/
	if len(args) > 0 && args[0] == "--name-only" {
		return strings.Join(all, "\x00") + "\x00", nil
	}
	g.diffCalls = append(g.diffCalls, args)
	if g.emptyDiffs {
		return "", nil
	}
	paths := all
	var literal []string
	for _, a := range args {
		if p, ok := strings.CutPrefix(a, ":(top,literal)"); ok {
			literal = append(literal, p)
		}
	}
	if len(literal) > 0 {
		paths = literal
	}
	var b strings.Builder
	for _, p := range paths {
		fmt.Fprintf(&b, "diff --git a/%s b/%s\n--- a/%s\n+++ b/%s\n@@ -1,1 +1,1 @@\n-old\n+new\n", p, p, p, p)
	}
	return b.String(), nil
}

func numbered(prefix string, n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf("%s%04d.go", prefix, i)
	}
	return out
}

func countPrefix(files []sidebyside.FilePair, prefix string) int {
	n := 0
	for _, f := range files {
		if strings.HasPrefix(f.NewPath, "b/"+prefix) {
			n++
		}
	}
	return n
}

// 6315361 (D2): over the file cap, tracked edits are kept first. Outside
// --all the untracked files are left out and the tracked ones past the cap
// are counted as truncated.
func TestSnapshotDiffFiles_OverCapKeepsTrackedFirst(t *testing.T) {
	g := &capGit{MockGit: &git.MockGit{}, untracked: numbered("a/u", 1100), tracked: numbered("z/t", diff.MaxFiles+1)}
	untracked, err := untrackedSet(g, false)
	require.NoError(t, err)
	files, truncated, err := snapshotDiffFiles(g, "s1", "s2", nil, untracked, false)
	require.NoError(t, err)
	assert.Len(t, files, diff.MaxFiles)
	assert.Equal(t, diff.MaxFiles, countPrefix(files, "z/t"))
	assert.Equal(t, 1, truncated)
}

// In --all, untracked files fill what the tracked ones leave of the cap.
func TestSnapshotDiffFiles_AllModeOverCapFillsWithUntracked(t *testing.T) {
	g := &capGit{MockGit: &git.MockGit{}, untracked: numbered("a/u", 1100), tracked: numbered("z/t", 600)}
	untracked, err := untrackedSet(g, true)
	require.NoError(t, err)
	files, truncated, err := snapshotDiffFiles(g, "s1", "s2", nil, untracked, true)
	require.NoError(t, err)
	assert.Equal(t, 600, countPrefix(files, "z/t"))
	assert.Equal(t, diff.MaxFiles-600, countPrefix(files, "a/u"))
	assert.Equal(t, 1100+600-diff.MaxFiles, truncated)
}

// A list of names too long for one command line is diffed in batches.
func TestSnapshotDiffFiles_LongNamesDiffedInBatches(t *testing.T) {
	long := strings.Repeat("x", 60<<10)
	g := &capGit{MockGit: &git.MockGit{}, untracked: []string{"a/u.go"},
		tracked: []string{"z/" + long + "1", "z/" + long + "2", "z/" + long + "3"}}
	untracked, err := untrackedSet(g, false)
	require.NoError(t, err)
	files, truncated, err := snapshotDiffFiles(g, "s1", "s2", nil, untracked, false)
	require.NoError(t, err)
	assert.Len(t, files, 3)
	assert.Zero(t, truncated)
	assert.Len(t, g.diffCalls, 2)
}

// An entry left with no files by the cap stays in the timeline, so the
// truncation notice still counts them.
func TestBuildSnapshotHistory_KeepsTruncatedEntryWithNoFiles(t *testing.T) {
	g := &capGit{MockGit: &git.MockGit{}, untracked: []string{"a/u.go"}, tracked: numbered("z/t", diff.MaxFiles+5),
		emptyDiffs: true}
	commits, err := BuildSnapshotHistory(g, []git.SnapshotInfo{{SHA: "s1"}}, "base", nil, false)
	require.NoError(t, err)
	require.NotEmpty(t, commits)
	for _, c := range commits {
		assert.Empty(t, c.Files)
		assert.Equal(t, 5, c.TruncatedFileCount)
	}
	m := NewWithCommits(commits)
	assert.Equal(t, 5*len(commits), m.truncatedFileCount)
}
