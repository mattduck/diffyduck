package tui

import (
	"errors"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/mattduck/diffyduck/pkg/git"
	"github.com/mattduck/diffyduck/pkg/movedetect"
	"github.com/mattduck/diffyduck/pkg/sidebyside"
	"github.com/mattduck/diffyduck/pkg/ticketdb"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Tests for state that names a file or commit by index when S puts a new
// snapshot entry ahead of the timeline, and for the identity of snapshot
// entries in comment anchors.

func sizedModel(m Model) Model {
	m.width = 80
	m.height = 30
	m.calculateTotalLines()
	return m
}

// openDraft opens a new-comment editor on line 1 of file in the active window.
func openDraft(m *Model, file int, text string) {
	m.w().commentMode = true
	m.w().commentKey = commentKey{fileIndex: file, newLineNum: 1}
	m.w().commentEditID = ""
	m.w().commentInput = text
	m.w().commentCursor = len(text)
}

// 7727710: a narrow scope keeps naming its file and commit after a prepend.
func TestInsertSnapshotCommit_NarrowFollowsItsFile(t *testing.T) {
	m := sizedModel(NewWithCommits([]sidebyside.CommitSet{
		fileCommit("c0", "a.go", "b.go"), fileCommit("c1", "c.go"),
	}))
	m.w().narrow = NarrowScope{Active: true, CommitIdx: 0, FileIdx: 1, HunkIdx: -1}

	m.insertSnapshotCommit(fileCommit("snap", "n.go"))

	assert.Equal(t, NarrowScope{Active: true, CommitIdx: 1, FileIdx: 2, HunkIdx: -1}, m.w().narrow)
	shown := false
	for _, r := range m.getRows() {
		if r.fileIndex == 2 {
			shown = true
		}
		assert.NotEqual(t, 0, r.fileIndex, "the new snapshot's file is outside the narrow scope")
	}
	assert.True(t, shown, "the narrowed file is still shown")
}

// The same shift moves each window's fold overrides with their files and
// commits, so the new entry uses its own defaults.
func TestInsertSnapshotCommit_FoldOverridesFollowTheirFiles(t *testing.T) {
	m := sizedModel(NewWithCommits([]sidebyside.CommitSet{fileCommit("c0", "a.go")}))
	m.setFileFoldLevel(0, sidebyside.FoldHeader)
	m.setCommitFoldLevel(0, sidebyside.CommitFolded)

	m.insertSnapshotCommit(fileCommit("snap", "n.go"))

	assert.Equal(t, sidebyside.FoldHeader, m.fileFoldLevel(1))
	assert.Equal(t, sidebyside.FoldHunks, m.fileFoldLevel(0), "the new file has its own default")
	assert.Equal(t, sidebyside.CommitFolded, m.commitFoldLevel(1))
	assert.NotContains(t, m.w().commitFoldLevels, 0)
}

// 8568923: a draft open while S prepends a file is saved against the file
// it was started on, not the one that took its index.
func TestInsertSnapshotCommit_OpenDraftKeepsItsFile(t *testing.T) {
	store := ticketdb.NewStore(setupTestRepo(t))
	m := sizedModel(NewWithCommits([]sidebyside.CommitSet{fileCommit("c0", "a.go")}, WithCommentStore(store)))
	openDraft(&m, 0, "on a.go")

	m.insertSnapshotCommit(fileCommit("snap", "n.go"))
	require.Equal(t, commentKey{fileIndex: 1, newLineNum: 1}, m.w().commentKey)
	m.submitComment()

	require.False(t, m.w().commentMode, "the save succeeded")
	assert.Empty(t, m.comments[commentKey{fileIndex: 0, newLineNum: 1}])
	thread := m.comments[commentKey{fileIndex: 1, newLineNum: 1}]
	require.Len(t, thread, 1)
	assert.Equal(t, "a.go", thread[0].File)
}

// 8569284: a timeline that arrives while a draft is open waits for the
// editor to close, and is swapped in then.
func TestSnapshotHistoryReady_WaitsForOpenDraft(t *testing.T) {
	m := sizedModel(NewWithCommits([]sidebyside.CommitSet{fileCommit("old timeline", "a.go")}))
	m.showSnapshots = true
	openDraft(&m, 0, "draf")

	m, _ = updateModel(t, m, SnapshotHistoryReadyMsg{Gen: m.reloadGen,
		Commits: []sidebyside.CommitSet{fileCommit("new timeline", "b.go")}})
	assert.Equal(t, "old timeline", m.commits[0].Info.Subject)
	assert.True(t, m.w().commentMode)
	assert.Equal(t, "draf", m.w().commentInput)

	m, _ = updateModel(t, m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("t")})
	assert.Equal(t, "draft", m.w().commentInput, "typing goes on; the swap still waits")
	assert.Equal(t, "old timeline", m.commits[0].Info.Subject)

	m, _ = updateModel(t, m, tea.KeyMsg{Type: tea.KeyEsc})
	assert.False(t, m.w().commentMode)
	assert.Equal(t, "new timeline", m.commits[0].Info.Subject, "the timeline is swapped in once the editor closes")
	assert.Nil(t, m.deferredHistory)
}

// A deferred timeline built for a view replaced since is still dropped.
func TestSnapshotHistoryReady_DeferredStaleIsDropped(t *testing.T) {
	m := sizedModel(NewWithCommits([]sidebyside.CommitSet{fileCommit("old timeline", "a.go")}))
	m.showSnapshots = true
	openDraft(&m, 0, "x")
	m, _ = updateModel(t, m, SnapshotHistoryReadyMsg{Gen: m.reloadGen,
		Commits: []sidebyside.CommitSet{fileCommit("new timeline", "b.go")}})
	m.reloadGen++

	m, _ = updateModel(t, m, tea.KeyMsg{Type: tea.KeyEsc})
	assert.Equal(t, "old timeline", m.commits[0].Info.Subject)
}

// 8728312: S's entry carries its snapshot's SHA, as the rebuilt timeline's
// entry for the same snapshot does, so a comment on it is anchored to the
// snapshot both ways, never to HEAD.
func TestHandleSnapshot_EntryNamesItsSnapshot(t *testing.T) {
	const s2 = "2222222aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	g := &historyGit{MockGit: &git.MockGit{}, infos: []git.SnapshotInfo{{SHA: "s1"}},
		diffs: map[string]string{"s1.." + s2: genTestDiff}, createSHA: s2}
	store := ticketdb.NewStore(setupTestRepo(t))
	m := sizedModel(NewWithCommits([]sidebyside.CommitSet{fileCommit("normal", "n.go")},
		WithAutoSnapshots(true), WithAllMode(true), WithBaseSHA("base"), WithBranch("main"),
		WithPersistedSnapshots([]string{"s1"}), WithGit(g), WithCommentStore(store)))
	m.showSnapshots = true
	m.snapshotViewCommits = m.commits

	ready := m.handleSnapshot()().(SnapshotDiffReadyMsg)
	require.NoError(t, ready.Err)
	assert.Equal(t, "2222222", ready.CommitSet.Info.SHA)

	rebuilt, err := BuildSnapshotHistory(g, []git.SnapshotInfo{{SHA: "s1"}, {SHA: s2}}, "base", nil, true)
	require.NoError(t, err)
	require.NotEmpty(t, rebuilt)
	assert.Equal(t, rebuilt[0].Info.SHA, ready.CommitSet.Info.SHA)

	m, _ = updateModel(t, m, ready)
	require.Equal(t, "2222222", m.commits[0].Info.SHA)
	c, err := m.persistComment(commentKey{fileIndex: 0, newLineNum: 1}, "on the snapshot")
	require.NoError(t, err)
	assert.Equal(t, "2222222", c.CommitSHA)
	assert.Empty(t, c.BranchHead)
}

// 8726708: the startup snapshot doesn't relabel a working-tree entry that
// was diffed against a temporary snapshot, so its comments aren't saved
// against the startup snapshot.
func TestSnapshotCreated_KeepsWorkingTreeEntry(t *testing.T) {
	wt := snapshotCommit(sidebyside.CommitInfo{Subject: workingTreeSubject},
		fileCommit("", "a.go").Files, 0, sidebyside.CommitFileHeaders, "s1", "tempT")
	store := ticketdb.NewStore(setupTestRepo(t))
	m := sizedModel(NewWithCommits([]sidebyside.CommitSet{fileCommit("normal", "n.go")},
		WithAutoSnapshots(true), WithShowSnapshots(true), WithBaseSHA("base"), WithBranch("main"),
		WithPersistedSnapshots([]string{"s1"}), WithGit(&git.MockGit{}), WithCommentStore(store),
		WithSnapshotViewCommits([]sidebyside.CommitSet{wt})))

	m, _ = updateModel(t, m, SnapshotCreatedMsg{SHA: "uuuuuuu1234", Branch: "main", BaseSHA: "base"})

	assert.Equal(t, []string{"s1", "uuuuuuu1234"}, m.snapshots)
	require.True(t, isWorkingTreeEntry(m.commits[0]))
	assert.Equal(t, "tempT", m.commits[0].SnapshotNewRef)
	c, err := m.persistComment(commentKey{fileIndex: 0, newLineNum: 1}, "on the working tree")
	require.NoError(t, err)
	assert.Empty(t, c.CommitSHA)
}

// 8570938: content that arrives in a batch matches a comment past the last
// hunk, as content for one file does.
func TestAllContentLoaded_MatchesCommentPastLastHunk(t *testing.T) {
	store := ticketdb.NewStore(setupTestRepo(t))
	content := make([]string, 30)
	for i := range content {
		content[i] = "line " + string(rune('A'+i))
	}
	_, err := store.WriteComment(&ticketdb.Comment{Text: "past the last hunk", File: "test.go", Line: 25,
		Context: ticketdb.ExtractContextForLine(content, 25)})
	require.NoError(t, err)
	file := sidebyside.FilePair{OldPath: "a/test.go", NewPath: "b/test.go", FoldLevel: sidebyside.FoldHunks,
		Pairs: contextPairs(content[:2]...)}
	m := sizedModel(NewWithCommits([]sidebyside.CommitSet{fileCommit("c0", "a.go")}, WithCommentStore(store)))
	m.insertSnapshotCommit(sidebyside.CommitSet{Info: sidebyside.CommitInfo{Subject: "snap"}, Files: []sidebyside.FilePair{file}})
	require.Empty(t, m.comments)

	m, _ = updateModel(t, m, AllContentLoadedMsg{Gen: m.reloadGen, Prepended: m.filesPrepended,
		Contents: []FileContent{{FileIndex: 0, OldContent: content, NewContent: content}}})

	require.Len(t, m.comments[commentKey{fileIndex: 0, newLineNum: 25}], 1)
}

// A batch asked for before an insert highlights the files it filled, at
// their indices now.
func TestAllContentLoaded_HighlightsShiftedFiles(t *testing.T) {
	m := sizedModel(NewWithCommits([]sidebyside.CommitSet{fileCommit("c0", "a.go")}))
	all := AllContentLoadedMsg{Gen: m.reloadGen, Prepended: m.filesPrepended,
		Contents: []FileContent{{FileIndex: 0, NewContent: []string{"package a"}}}}
	m.insertSnapshotCommit(fileCommit("snap", "n.go"))

	m, cmd := updateModel(t, m, all)
	require.NotNil(t, cmd)
	var got []int
	for _, msg := range collectMsgs(cmd) {
		if h, ok := msg.(HighlightReadyMsg); ok {
			got = append(got, m.fileIndexNow(h.FileIndex, h.Prepended))
		}
	}
	assert.Equal(t, []int{1}, got)
}

type failingUntrackedGit struct{ historyGit }

func (g *failingUntrackedGit) ListUntrackedFiles() ([]string, error) {
	return nil, errors.New("ls-files interrupted")
}

// 8758296: a failed untracked listing fails S's diff and the history build
// outside --all, rather than letting untracked files in.
func TestUntrackedListingFailure_IsAnError(t *testing.T) {
	g := &failingUntrackedGit{historyGit{MockGit: &git.MockGit{}, infos: []git.SnapshotInfo{{SHA: "s1"}},
		diffs: map[string]string{"s1..s2": genTestDiff, "base..s1": genTestDiff}, createSHA: "s2"}}
	m := NewWithCommits([]sidebyside.CommitSet{fileCommit("normal", "n.go")},
		WithAutoSnapshots(true), WithBaseSHA("base"), WithBranch("main"),
		WithPersistedSnapshots([]string{"s1"}), WithGit(g))

	ready := m.handleSnapshot()().(SnapshotDiffReadyMsg)
	require.Error(t, ready.Err)
	assert.Contains(t, ready.Err.Error(), "ls-files interrupted")
	assert.Empty(t, ready.CommitSet.Files)

	commits, err := BuildSnapshotHistory(g, g.infos, "base", nil, false)
	require.Error(t, err)
	assert.Empty(t, commits)

	commits, err = BuildSnapshotHistory(g, g.infos, "base", nil, true)
	require.NoError(t, err, "--all doesn't list untracked files")
	assert.NotEmpty(t, commits)
}

// 8757363: a highlight asked for outside the startup queue (a snapshot's
// content, say) doesn't free a startup slot.
func TestStartupSlots_OnlyFreedByStartupLoads(t *testing.T) {
	paths := make([]string, 20)
	for i := range paths {
		paths[i] = "f" + strings.Repeat("x", i) + ".go"
	}
	c := fileCommit("c0", paths...)
	c.Info.SHA = "abc1234"
	m := NewWithCommits([]sidebyside.CommitSet{c}, WithGit(&git.MockGit{}))
	for i := range paths {
		m.startupQueue = append(m.startupQueue, i)
	}
	require.NotNil(t, m.processStartupQueue())
	require.Len(t, m.startupInFlight, MaxStartupConcurrent)
	queued := len(m.startupQueue)

	for i := 12; i < 20; i++ {
		m, _ = updateModel(t, m, HighlightReadyMsg{FileIndex: i, Gen: m.reloadGen, Prepended: m.filesPrepended})
	}
	assert.Len(t, m.startupInFlight, MaxStartupConcurrent)
	assert.Len(t, m.startupQueue, queued, "no queued load was started")

	m, _ = updateModel(t, m, HighlightReadyMsg{FileIndex: 0, Gen: m.reloadGen, Prepended: m.filesPrepended})
	assert.Len(t, m.startupInFlight, MaxStartupConcurrent, "a finished startup load starts the next")
	assert.Len(t, m.startupQueue, queued-1)
	assert.False(t, m.startupInFlight[0])
}

// Startup loads in flight keep their slots across an insert.
func TestInsertSnapshotCommit_StartupSlotsFollowTheirFiles(t *testing.T) {
	c := fileCommit("c0", "a.go", "b.go")
	c.Info.SHA = "abc1234"
	m := NewWithCommits([]sidebyside.CommitSet{c}, WithGit(&git.MockGit{}))
	m.startupQueue = []int{0, 1}
	m.processStartupQueue()
	hl := HighlightReadyMsg{FileIndex: 1, Gen: m.reloadGen, Prepended: m.filesPrepended}

	m.insertSnapshotCommit(fileCommit("snap", "n.go"))
	assert.Equal(t, map[int]bool{1: true, 2: true}, m.startupInFlight)
	m, _ = updateModel(t, m, hl)
	assert.Equal(t, map[int]bool{1: true}, m.startupInFlight)
}

// A stale timeline arriving after a current one was deferred doesn't take
// its place: the current one is still swapped in when the editor closes.
func TestSnapshotHistoryReady_StaleDoesNotReplaceDeferred(t *testing.T) {
	m := sizedModel(NewWithCommits([]sidebyside.CommitSet{fileCommit("old timeline", "a.go")}))
	m.showSnapshots = true
	m.reloadGen = 2
	openDraft(&m, 0, "x")
	m, _ = updateModel(t, m, SnapshotHistoryReadyMsg{Gen: m.reloadGen,
		Commits: []sidebyside.CommitSet{fileCommit("new timeline", "b.go")}})
	m, _ = updateModel(t, m, SnapshotHistoryReadyMsg{Gen: m.reloadGen - 1,
		Commits: []sidebyside.CommitSet{fileCommit("stale timeline", "c.go")}})

	m, _ = updateModel(t, m, tea.KeyMsg{Type: tea.KeyEsc})
	assert.Equal(t, "new timeline", m.commits[0].Info.Subject)
}

// Cached move-detection results name their lines' files by index, so they
// move with their files and the old commit keeps its highlights.
func TestInsertSnapshotCommit_MoveResultsFollowTheirFiles(t *testing.T) {
	m := sizedModel(NewWithCommits([]sidebyside.CommitSet{fileCommit("c0", "a.go")}))
	m.moveDetectCommits = map[int]bool{0: true}
	m.moveDetectResults = map[int]*movedetect.Result{0: {
		Groups: map[movedetect.Key]int{{FileIndex: 0, PairIndex: 0, Side: 0}: 1}, MaxGroup: 1}}

	m.insertSnapshotCommit(fileCommit("snap", "n.go"))

	r := m.moveDetectResultForFile(1)
	require.NotNil(t, r)
	assert.Equal(t, map[movedetect.Key]int{{FileIndex: 1, PairIndex: 0, Side: 0}: 1}, r.Groups)
	assert.Nil(t, m.moveDetectResultForFile(0), "the new snapshot has no move detection")
}

// Move detection toggled on a separator row is keyed -1, which names no
// commit: a prepend leaves it there rather than turning it on for the new
// snapshot.
func TestInsertSnapshotCommit_SeparatorMoveToggleStaysOffSnapshot(t *testing.T) {
	m := sizedModel(NewWithCommits([]sidebyside.CommitSet{fileCommit("c0", "a.go")}))
	m.moveDetectCommits = map[int]bool{-1: true}

	m.insertSnapshotCommit(fileCommit("snap", "n.go"))

	assert.False(t, m.moveDetectCommits[0])
	assert.True(t, m.moveDetectCommits[-1])
}

// A visual selection's anchor is a row, and a prepend puts rows ahead of
// it, so the selection ends rather than cover the new snapshot's rows.
func TestInsertSnapshotCommit_EndsVisualSelection(t *testing.T) {
	m := sizedModel(NewWithCommits([]sidebyside.CommitSet{fileCommit("c0", "a.go")}))
	m.w().visualSelection = VisualSelection{Active: true, AnchorRow: 3}

	m.insertSnapshotCommit(fileCommit("snap", "n.go"))

	assert.False(t, m.w().visualSelection.Active)
}
