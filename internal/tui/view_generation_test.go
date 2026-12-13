package tui

import (
	"errors"
	"strings"
	"sync"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/mattduck/diffyduck/pkg/content"
	"github.com/mattduck/diffyduck/pkg/git"
	"github.com/mattduck/diffyduck/pkg/sidebyside"
	"github.com/mattduck/diffyduck/pkg/ticketdb"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// historyGit serves a snapshot chain and per-range diffs, and records the
// arguments of every snapshot diff.
type historyGit struct {
	*git.MockGit
	mu        sync.Mutex
	infos     []git.SnapshotInfo
	diffs     map[string]string // "old..new" -> diff output
	diffArgs  [][]string
	createSHA string
	untracked []string
}

func (g *historyGit) ListUntrackedFiles() ([]string, error) { return g.untracked, nil }

func (g *historyGit) ListSnapshotRefs(branch, baseSHA string) ([]git.SnapshotInfo, error) {
	return g.infos, nil
}

func (g *historyGit) CreateSnapshot(parentSHA, message string) (string, error) {
	return g.createSHA, nil
}

func (g *historyGit) DiffSnapshots(sha1, sha2 string, args ...string) (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.diffArgs = append(g.diffArgs, append([]string(nil), args...))
	return g.diffs[sha1+".."+sha2], nil
}

const genTestDiff = "diff --git a/f.go b/f.go\n--- a/f.go\n+++ b/f.go\n@@ -1,1 +1,1 @@\n-old\n+new\n"

func fileCommit(subject string, paths ...string) sidebyside.CommitSet {
	c := sidebyside.CommitSet{Info: sidebyside.CommitInfo{Subject: subject}}
	for _, p := range paths {
		c.Files = append(c.Files, sidebyside.FilePair{
			OldPath: "a/" + p, NewPath: "b/" + p, FoldLevel: sidebyside.FoldHunks,
			Pairs: []sidebyside.LinePair{{
				Old: sidebyside.Line{Num: 1, Content: "x", Type: sidebyside.Context},
				New: sidebyside.Line{Num: 1, Content: "x", Type: sidebyside.Context},
			}},
		})
	}
	return c
}

func updateModel(t *testing.T, m Model, msg tea.Msg) (Model, tea.Cmd) {
	t.Helper()
	nm, cmd := m.Update(msg)
	return nm.(Model), cmd
}

// 522: a load asked for before a view swap must not land on the file that
// now has its index.
func TestSwapToView_DropsLoadFromOldView(t *testing.T) {
	m := NewWithCommits([]sidebyside.CommitSet{fileCommit("normal", "a.go")})
	stale := FileContentLoadedMsg{FileIndex: 0, NewContent: []string{"a.go content"}, Gen: m.reloadGen}

	m.swapToView([]sidebyside.CommitSet{fileCommit("snap", "b.go")})
	m, _ = updateModel(t, m, stale)

	assert.Equal(t, "b/b.go", m.files[0].NewPath)
	assert.Empty(t, m.files[0].NewContent, "a.go's content must not be installed on b.go")
}

// 440: snapshot content is fetched under the current generation, so it is
// installed after an R.
func TestFetchSnapshotFilesContent_CarriesGeneration(t *testing.T) {
	mock := &git.MockGit{FileContents: map[string]string{"s1:f.go": "old\n", "s2:f.go": "new\n"}}
	m := NewWithCommits([]sidebyside.CommitSet{fileCommit("snap", "f.go")}, WithGit(mock))
	m.reloadGen = 3

	msg := m.FetchSnapshotFilesContent("s1", "s2", 0, 1)().(AllContentLoadedMsg)
	assert.Equal(t, uint64(3), msg.Gen)
	m, _ = updateModel(t, m, msg)
	assert.Equal(t, []string{"new"}, m.files[0].NewContent)
}

// 0945: R and a swap drop in-flight loads, so they must clear the spinner
// state those loads would have cleared.
func TestResetViewState_ClearsLoading(t *testing.T) {
	m := NewWithCommits([]sidebyside.CommitSet{fileCommit("normal", "a.go")})
	m.markFileLoading(0)
	m.swapToView([]sidebyside.CommitSet{fileCommit("snap", "b.go")})
	assert.False(t, m.hasAnyLoadingFiles())

	m.markFileLoading(0)
	m.reloadFn = func() ([]sidebyside.CommitSet, []Option, error) {
		return []sidebyside.CommitSet{fileCommit("normal", "c.go")}, nil, nil
	}
	m.handleHardReset()
	assert.False(t, m.hasAnyLoadingFiles())
}

// 224: a history build that finishes after s took the user back to the
// normal view must not swap the timeline in, and the normal view must not be
// cached as the timeline.
func TestSnapshotHistory_LateResultAfterToggleOutDropped(t *testing.T) {
	g := &historyGit{MockGit: &git.MockGit{}, infos: []git.SnapshotInfo{{SHA: "s1"}},
		diffs: map[string]string{"base..s1": genTestDiff}, createSHA: "tmp"}
	m := NewWithCommits([]sidebyside.CommitSet{fileCommit("normal", "n.go")},
		WithAutoSnapshots(true), WithBaseSHA("base"), WithBranch("main"),
		WithPersistedSnapshots([]string{"s1"}), WithGit(g))
	m.keys = DefaultKeyMap()

	m, build := updateModel(t, m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("s")})
	require.NotNil(t, build)
	m, _ = updateModel(t, m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("s")})
	require.False(t, m.showSnapshots)
	assert.Nil(t, m.snapshotViewCommits, "the normal view must not be cached as the timeline")

	m, _ = updateModel(t, m, build())
	assert.False(t, m.showSnapshots)
	assert.Equal(t, "normal", m.commits[0].Info.Subject)
}

// 107: toggling on with a chain schedules a history build, and its result
// swaps the timeline in.
func TestSnapshotToggle_BuildsHistoryAndSwaps(t *testing.T) {
	g := &historyGit{MockGit: &git.MockGit{}, infos: []git.SnapshotInfo{{SHA: "s1"}},
		diffs: map[string]string{"base..s1": genTestDiff}, createSHA: "tmp"}
	m := NewWithCommits([]sidebyside.CommitSet{fileCommit("normal", "n.go")},
		WithAutoSnapshots(true), WithBaseSHA("base"), WithBranch("main"),
		WithPersistedSnapshots([]string{"s1"}), WithGit(g))
	m.keys = DefaultKeyMap()

	m, cmd := updateModel(t, m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("s")})
	require.NotNil(t, cmd, "toggling on must schedule the history build")
	msg, ok := cmd().(SnapshotHistoryReadyMsg)
	require.True(t, ok)
	require.NoError(t, msg.Err)

	m, _ = updateModel(t, m, msg)
	require.NotNil(t, m.snapshotViewCommits)
	require.NotEmpty(t, m.commits)
	assert.True(t, m.commits[0].IsSnapshot)
	assert.Equal(t, "s1", m.commits[0].SnapshotNewRef)
}

// 821: S from the normal view switches to the timeline even when the new
// snapshot's incremental diff is empty.
func TestHandleSnapshot_EmptyIncrementalDiffStillShowsTimeline(t *testing.T) {
	g := &historyGit{MockGit: &git.MockGit{}, infos: []git.SnapshotInfo{{SHA: "s1"}},
		diffs: map[string]string{"base..s1": genTestDiff}, createSHA: "s2"}
	m := NewWithCommits([]sidebyside.CommitSet{fileCommit("normal", "n.go")},
		WithAutoSnapshots(true), WithBaseSHA("base"), WithBranch("main"),
		WithPersistedSnapshots([]string{"s1"}), WithGit(g))
	m.keys = DefaultKeyMap()

	m, cmd := updateModel(t, m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("S")})
	require.NotNil(t, cmd)
	ready, ok := cmd().(SnapshotDiffReadyMsg)
	require.True(t, ok)
	require.NoError(t, ready.Err)
	require.Empty(t, ready.CommitSet.Files, "s1..s2 has no changes")

	m, cmd = updateModel(t, m, ready)
	assert.Equal(t, []string{"s1", "s2"}, m.snapshots)
	require.NotNil(t, cmd, "the timeline is built once the snapshot is in the chain")
	m, _ = updateModel(t, m, cmd())

	require.True(t, m.showSnapshots)
	require.NotNil(t, m.snapshotViewCommits)
	assert.True(t, m.commits[0].IsSnapshot)
}

// 762: the in-app timeline and S's diff are limited to the CLI's pathspec.
func TestSnapshotDiffs_HonourPathspec(t *testing.T) {
	g := &historyGit{MockGit: &git.MockGit{}, infos: []git.SnapshotInfo{{SHA: "s1"}},
		diffs: map[string]string{"base..s1": genTestDiff}, createSHA: "s2", untracked: []string{"u.go"}}
	m := NewWithCommits([]sidebyside.CommitSet{fileCommit("normal", "n.go")},
		WithAutoSnapshots(true), WithBaseSHA("base"), WithBranch("main"),
		WithPersistedSnapshots([]string{"s1"}), WithGit(g),
		WithSnapshotPathspec([]string{"--", "src/"}))

	cmd := m.handleSnapshotToggle()
	require.NotNil(t, cmd)
	cmd()
	m.showSnapshots = false
	m.snapshotViewCommits = nil
	cmd = m.handleSnapshot()
	require.NotNil(t, cmd)
	cmd()

	require.NotEmpty(t, g.diffArgs)
	nameQueries := 0
	for _, args := range g.diffArgs {
		if len(args) > 0 && args[0] == "--name-only" {
			nameQueries++
		}
		require.GreaterOrEqual(t, len(args), 2)
		assert.Equal(t, []string{"--", "src/"}, args[len(args)-2:], "every diff, the untracked-file name query too")
	}
	assert.Positive(t, nameQueries, "an untracked file makes the build list names first")
}

// 116: a snapshot entry's full-file content comes from its snapshot trees,
// not the diff's persistent working-tree fetcher.
func TestFetcherForFile_SnapshotUsesSnapshotRefs(t *testing.T) {
	mock := &git.MockGit{FileContents: map[string]string{
		"s1:f.go": "old\n", "s2:f.go": "at s2\n", "HEAD:f.go": "head\n",
	}}
	snap := fileCommit("snap", "f.go")
	snap.IsSnapshot = true
	snap.SnapshotOldRef, snap.SnapshotNewRef = "s1", "s2"
	m := NewWithCommits([]sidebyside.CommitSet{snap}, WithGit(mock),
		WithFetcher(content.NewFetcher(mock, content.ModeShow, "HEAD", "")))

	require.True(t, m.loadFileContentSync(0))
	assert.Equal(t, []string{"at s2"}, m.files[0].NewContent)
	assert.Equal(t, []string{"old"}, m.files[0].OldContent)
}

// 644: R drops a cached timeline, so the next s builds it from the reloaded
// working tree.
func TestHardReset_DropsCachedSnapshotView(t *testing.T) {
	m := NewWithCommits([]sidebyside.CommitSet{fileCommit("normal", "a.go")})
	m.snapshotViewCommits = []sidebyside.CommitSet{fileCommit("old timeline", "a.go")}
	m.normalViewCommits = []sidebyside.CommitSet{fileCommit("normal", "a.go")}
	m.reloadFn = func() ([]sidebyside.CommitSet, []Option, error) {
		return []sidebyside.CommitSet{fileCommit("normal", "a.go")}, nil, nil
	}
	m.handleHardReset()
	assert.Nil(t, m.snapshotViewCommits)
	assert.Nil(t, m.normalViewCommits)
}

// 061: R after the checkout moved to another branch takes up that branch's
// chain; a snapshot still in flight for the old branch is not saved under
// the new one.
func TestHardReset_NewBranchTakesItsChain(t *testing.T) {
	mock := &git.MockGit{}
	m := NewWithCommits([]sidebyside.CommitSet{fileCommit("normal", "a.go")},
		WithAutoSnapshots(true), WithBaseSHA("base"), WithBranch("A"),
		WithPersistedSnapshots([]string{"a1"}), WithGit(mock))
	pending := m.handleSnapshot()
	require.NotNil(t, pending)

	m.reloadFn = func() ([]sidebyside.CommitSet, []Option, error) {
		return []sidebyside.CommitSet{fileCommit("normal", "a.go")},
			[]Option{WithBranch("B"), WithBaseSHA("base"), WithPersistedSnapshots([]string{"b1"})}, nil
	}
	cmd := m.handleHardReset()
	assert.Equal(t, "B", m.branch)
	assert.Equal(t, []string{"b1"}, m.snapshots)

	var created *SnapshotCreatedMsg
	for _, msg := range executeBatchCmd(t, cmd) {
		if c, ok := msg.(SnapshotCreatedMsg); ok {
			created = &c
		}
	}
	require.NotNil(t, created, "the new chain starts from a snapshot of the working tree")
	assert.Equal(t, "B", created.Branch)
	assert.Equal(t, "b1", created.PrevRef)

	m, _ = updateModel(t, m, pending())
	assert.Equal(t, []string{"b1"}, m.snapshots, "the old branch's snapshot is dropped")
	assert.Empty(t, mock.SnapshotRefUpdates)

	m, _ = updateModel(t, m, *created)
	assert.Equal(t, []string{"b1", created.SHA}, m.snapshots)
	require.Len(t, mock.SnapshotRefUpdates, 1)
	assert.Equal(t, "B", mock.SnapshotRefUpdates[0].Branch)

	// An R that leaves the branch and base alone keeps the chain in memory.
	m.reloadFn = func() ([]sidebyside.CommitSet, []Option, error) {
		return []sidebyside.CommitSet{fileCommit("normal", "a.go")},
			[]Option{WithBranch("B"), WithBaseSHA("base")}, nil
	}
	m.handleHardReset()
	assert.Equal(t, []string{"b1", created.SHA}, m.snapshots)
}

// 916: a failed first snapshot leaves a --snapshots view that was waiting
// for it, with the error shown, rather than a blank screen; and s can always
// leave a snapshot view.
func TestFirstSnapshotFailure_LeavesSnapshotView(t *testing.T) {
	m := NewWithCommits([]sidebyside.CommitSet{fileCommit("normal", "a.go")},
		WithAutoSnapshots(true), WithShowSnapshots(true), WithGit(&git.MockGit{}))
	m.width, m.height = 100, 30

	m, _ = updateModel(t, m, SnapshotCreatedMsg{Err: errors.New("no identity")})
	assert.False(t, m.showSnapshots)
	assert.False(t, m.autoSnapshots)
	assert.Contains(t, m.statusError, "no identity")
	assert.NotEmpty(t, m.View())

	// A timeline already showing when snapshots turn off can still be left.
	snap := fileCommit("snap", "a.go")
	snap.IsSnapshot = true
	m = NewWithCommits([]sidebyside.CommitSet{fileCommit("normal", "a.go")},
		WithAutoSnapshots(true), WithShowSnapshots(true), WithGit(&git.MockGit{}),
		WithSnapshotViewCommits([]sidebyside.CommitSet{snap}))
	m.keys = DefaultKeyMap()
	m, _ = updateModel(t, m, SnapshotCreatedMsg{Err: errors.New("no identity")})
	require.True(t, m.showSnapshots)
	m, _ = updateModel(t, m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("s")})
	assert.False(t, m.showSnapshots)
	assert.Equal(t, "normal", m.commits[0].Info.Subject)
}

// 827: a comment thread matched on one view's file must not stay on the
// file that takes its index in the other view.
func TestSwapToView_RematchesCommentThreads(t *testing.T) {
	dir := setupTestRepo(t)
	store := ticketdb.NewStore(dir)

	m := NewWithCommits([]sidebyside.CommitSet{fileCommit("normal", "a.go")}, WithCommentStore(store))
	key := commentKey{fileIndex: 0, newLineNum: 1}
	m.appendCommentToThread(key, &ticketdb.Comment{Text: "on a.go"})
	c, err := m.persistComment(key, "on a.go")
	require.NoError(t, err)
	require.NotNil(t, c)

	m.swapToView([]sidebyside.CommitSet{fileCommit("snap", "b.go", "a.go")})
	assert.Empty(t, m.comments[commentKey{fileIndex: 0, newLineNum: 1}], "b.go must not show a.go's comment")
	thread := m.comments[commentKey{fileIndex: 1, newLineNum: 1}]
	require.Len(t, thread, 1, "a.go's comment is matched again at its new index")
	assert.Equal(t, c.ID, thread[0].ID)
}

// 354: R derives the comment branch filter again from the checkout, unless
// the reload pins it (-b, a PR).
func TestHardReset_RederivesCommentBranch(t *testing.T) {
	dir := setupTestRepo(t)
	store := ticketdb.NewStore(dir)
	branch, err := store.CurrentBranch()
	require.NoError(t, err)

	m := NewWithCommits([]sidebyside.CommitSet{fileCommit("normal", "a.go")}, WithCommentStore(store))
	m.currentBranch = "old-branch" // the checkout's branch when dfd started
	m.reloadFn = func() ([]sidebyside.CommitSet, []Option, error) {
		return []sidebyside.CommitSet{fileCommit("normal", "a.go")}, nil, nil
	}
	m.handleHardReset()
	assert.Equal(t, branch, m.currentBranch)

	m.reloadFn = func() ([]sidebyside.CommitSet, []Option, error) {
		return []sidebyside.CommitSet{fileCommit("normal", "a.go")}, []Option{WithCommentBranch("pinned")}, nil
	}
	m.handleHardReset()
	assert.Equal(t, "pinned", m.currentBranch)
}

// The S path never asks for the untracked listing in --all; outside it, an
// untracked file is left out of S's diff (as from the timeline).
func TestSnapshotDiffFiles_LeavesOutUntracked(t *testing.T) {
	two := genTestDiff + strings.ReplaceAll(genTestDiff, "f.go", "u.go")
	g := &untrackedGit{historyGit: historyGit{MockGit: &git.MockGit{}, diffs: map[string]string{"s1..s2": two}},
		untracked: []string{"u.go"}}
	g.names = "f.go\x00u.go\x00"

	untracked, err := untrackedSet(g, false)
	require.NoError(t, err)
	files, _, err := snapshotDiffFiles(g, "s1", "s2", nil, untracked)
	require.NoError(t, err)
	require.Len(t, files, 1)
	assert.Equal(t, "b/f.go", files[0].NewPath)
	assert.Equal(t, []string{"--", ":(top,literal)f.go"}, g.diffArgs[len(g.diffArgs)-1])

	untracked, err = untrackedSet(g, true)
	require.NoError(t, err)
	files, _, err = snapshotDiffFiles(g, "s1", "s2", nil, untracked)
	require.NoError(t, err)
	assert.Len(t, files, 2)
}

type untrackedGit struct {
	historyGit
	untracked []string
	names     string
}

func (g *untrackedGit) ListUntrackedFiles() ([]string, error) { return g.untracked, nil }

func (g *untrackedGit) DiffSnapshots(sha1, sha2 string, args ...string) (string, error) {
	if len(args) > 0 && args[0] == "--name-only" {
		return g.names, nil
	}
	return g.historyGit.DiffSnapshots(sha1, sha2, args...)
}

// 2791: a name git quoted in the diff header is matched by its real name.
func TestFilterUntrackedFiles_QuotedPath(t *testing.T) {
	files := []sidebyside.FilePair{
		{OldPath: `"a/caf\303\251.txt"`, NewPath: `"b/caf\303\251.txt"`},
		{OldPath: "a/t.txt", NewPath: "b/t.txt"},
	}
	got := FilterUntrackedFiles(files, map[string]bool{"café.txt": true})
	require.Len(t, got, 1)
	assert.Equal(t, "b/t.txt", got[0].NewPath)
}

// A load asked for before a snapshot is inserted lands on the file it was
// asked for, which the insert moved down by the snapshot's file count.
func TestInsertSnapshotCommit_InFlightLoadFollowsItsFile(t *testing.T) {
	m := NewWithCommits([]sidebyside.CommitSet{fileCommit("snap 1", "a.go", "b.go")})
	m.startupQueue = []int{1}
	content := FileContentLoadedMsg{FileIndex: 1, NewContent: []string{"b.go content"}, Gen: m.reloadGen, Prepended: m.filesPrepended}
	all := AllContentLoadedMsg{Gen: m.reloadGen, Prepended: m.filesPrepended,
		Contents: []FileContent{{FileIndex: 0, NewContent: []string{"a.go content"}}}}
	hl := HighlightReadyMsg{FileIndex: 1, Gen: m.reloadGen, Prepended: m.filesPrepended,
		NewSpans: []HighlightSpan{{Start: 0, End: 1}}}

	m.insertSnapshotCommit(fileCommit("snap 2", "c.go"))
	require.Equal(t, []int{2}, m.startupQueue, "queued indices move with their files")

	m, _ = updateModel(t, m, content)
	m, _ = updateModel(t, m, all)
	m, _ = updateModel(t, m, hl)

	assert.Empty(t, m.files[0].NewContent, "c.go gets no other file's content")
	assert.Equal(t, []string{"a.go content"}, m.files[1].NewContent)
	assert.Equal(t, []string{"b.go content"}, m.files[2].NewContent)
	assert.Nil(t, m.highlightSpans[1], "the highlight is not stored on a.go")
	assert.NotNil(t, m.highlightSpans[2], "the highlight is stored on b.go")
}

// S in a timeline that shows a working-tree entry builds the timeline again:
// inserting the new snapshot would show its edits twice.
func TestSnapshotDiffReady_RebuildsOverWorkingTreeEntry(t *testing.T) {
	g := &historyGit{MockGit: &git.MockGit{}, infos: []git.SnapshotInfo{{SHA: "s1"}},
		diffs: map[string]string{"base..s1": genTestDiff, "s1..tmp": genTestDiff}, createSHA: "tmp"}
	m := NewWithCommits([]sidebyside.CommitSet{fileCommit("normal", "n.go")},
		WithAutoSnapshots(true), WithBaseSHA("base"), WithBranch("main"),
		WithPersistedSnapshots([]string{"s1"}), WithGit(g))
	m.keys = DefaultKeyMap()
	m, cmd := updateModel(t, m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("s")})
	m, _ = updateModel(t, m, cmd())
	require.True(t, isWorkingTreeEntry(m.commits[0]))
	entries := len(m.commits)

	wt := m.commits[0]
	m, cmd = updateModel(t, m, SnapshotDiffReadyMsg{CommitSet: fileCommit("Diff 1", "f.go"), SnapshotSHA: "s2",
		PrevRef: "s1", Branch: "main", BaseSHA: "base", Gen: m.reloadGen})
	assert.Len(t, m.commits, entries, "the new snapshot is not inserted above the stale entry")
	assert.Equal(t, wt.Info.Subject, m.commits[0].Info.Subject)
	require.NotNil(t, cmd)
	_, ok := cmd().(SnapshotHistoryReadyMsg)
	assert.True(t, ok, "the timeline is built again")
}

// A timeline built before a snapshot was taken is shown, and built again
// so it includes that snapshot.
func TestSnapshotHistoryReady_RebuildsWhenChainGrew(t *testing.T) {
	g := &historyGit{MockGit: &git.MockGit{}, infos: []git.SnapshotInfo{{SHA: "s1"}},
		diffs: map[string]string{"base..s1": genTestDiff}, createSHA: "tmp"}
	m := NewWithCommits([]sidebyside.CommitSet{fileCommit("normal", "n.go")},
		WithAutoSnapshots(true), WithBaseSHA("base"), WithBranch("main"),
		WithPersistedSnapshots([]string{"s1"}), WithGit(g))
	m.keys = DefaultKeyMap()
	m, build := updateModel(t, m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("s")})
	early := build().(SnapshotHistoryReadyMsg)
	m.snapshots = append(m.snapshots, "s2")

	m, cmd := updateModel(t, m, early)
	require.NotNil(t, m.snapshotViewCommits)
	require.NotNil(t, cmd)
	assert.Equal(t, 2, findHistoryMsg(cmd).ChainLen, "a build for the longer chain is asked for")
}

// findHistoryMsg runs cmd, unpacking a batch, and returns the
// SnapshotHistoryReadyMsg it produces.
func findHistoryMsg(cmd tea.Cmd) SnapshotHistoryReadyMsg {
	switch msg := cmd().(type) {
	case SnapshotHistoryReadyMsg:
		return msg
	case tea.BatchMsg:
		for _, c := range msg {
			if c == nil {
				continue
			}
			if h, ok := c().(SnapshotHistoryReadyMsg); ok {
				return h
			}
		}
	}
	return SnapshotHistoryReadyMsg{}
}

// A snapshot whose ref write failed is still in the timeline when the refs
// hold an earlier tip.
func TestBuildSnapshotHistoryCmd_IncludesUnsavedSnapshots(t *testing.T) {
	g := &historyGit{MockGit: &git.MockGit{}, infos: []git.SnapshotInfo{{SHA: "s1"}},
		diffs: map[string]string{"base..s1": genTestDiff, "s1..s2": genTestDiff}, createSHA: "tmp"}
	m := NewWithCommits([]sidebyside.CommitSet{fileCommit("normal", "n.go")},
		WithAutoSnapshots(true), WithBaseSHA("base"), WithBranch("main"),
		WithPersistedSnapshots([]string{"s1", "s2"}), WithGit(g))

	msg := m.buildSnapshotHistoryCmd()().(SnapshotHistoryReadyMsg)
	require.NoError(t, msg.Err)
	var newRefs []string
	for _, c := range msg.Commits {
		newRefs = append(newRefs, c.SnapshotNewRef)
	}
	assert.Contains(t, newRefs, "s2")
}

// An empty timeline whose working-tree entry failed shows that failure, not
// "No snapshot history".
func TestSnapshotHistoryReady_EmptyWithWarningShowsIt(t *testing.T) {
	m := NewWithCommits([]sidebyside.CommitSet{fileCommit("normal", "n.go")},
		WithAutoSnapshots(true), WithBaseSHA("base"), WithBranch("main"))
	m.showSnapshots = true
	m.normalViewCommits = m.commits

	m, _ = updateModel(t, m, SnapshotHistoryReadyMsg{Gen: m.reloadGen,
		Warning: errors.New("working tree changes not shown: boom")})
	assert.Contains(t, m.statusError, "boom")
	assert.False(t, m.showSnapshots)
}
