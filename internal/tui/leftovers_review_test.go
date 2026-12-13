package tui

import (
	"fmt"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/mattduck/diffyduck/pkg/git"
	"github.com/mattduck/diffyduck/pkg/sidebyside"
	"github.com/mattduck/diffyduck/pkg/ticketdb"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A timeline built over a shorter chain doesn't replace a deferred one built
// over a longer chain (RVW 1797157467430).
func TestSnapshotHistoryReady_DeferredKeepsLongerChain(t *testing.T) {
	m := sizedModel(NewWithCommits([]sidebyside.CommitSet{fileCommit("old timeline", "a.go")}))
	m.showSnapshots = true
	m.snapshotBuild.chainLen = 2
	m.snapshotBuild.pending = true
	openDraft(&m, 0, "d")

	m, _ = updateModel(t, m, SnapshotHistoryReadyMsg{Gen: m.reloadGen, ChainLen: 2,
		Commits: []sidebyside.CommitSet{fileCommit("new timeline", "b.go")}})
	m, _ = updateModel(t, m, SnapshotHistoryReadyMsg{Gen: m.reloadGen, ChainLen: 1, Err: fmt.Errorf("boom")})
	m, _ = updateModel(t, m, tea.KeyMsg{Type: tea.KeyEsc})
	assert.Equal(t, "new timeline", m.commits[0].Info.Subject)
}

// No editor opens while the snapshot view is still blank (RVW 1797157514903).
func TestStartComment_NotWhileTimelineBuilds(t *testing.T) {
	l := sidebyside.Line{Num: 1, Content: "x", Type: sidebyside.Context}
	file := sidebyside.FilePair{OldPath: "a/a.go", NewPath: "b/a.go", FoldLevel: sidebyside.FoldHunks,
		Pairs: []sidebyside.LinePair{{Old: l, New: l}}}
	onContentRow := func() Model {
		m := sizedModel(New([]sidebyside.FilePair{file}))
		for i, r := range m.buildRows() {
			if r.kind == RowKindContent {
				m.w().scroll = i
				break
			}
		}
		return m
	}
	shown := onContentRow()
	require.True(t, shown.startComment(), "the row takes a comment while drawn")

	m := onContentRow()
	m.showSnapshots = true
	m.snapshotViewCommits = nil
	assert.False(t, m.startComment())
	assert.False(t, m.w().commentMode)
}

// The file-cap notice is drawn, not two blank halves (RVW 1797157514352).
func TestView_TruncationNoticeIsDrawn(t *testing.T) {
	m := sizedModel(NewWithCommits([]sidebyside.CommitSet{fileCommit("c", "a.go")}))
	m.truncatedFileCount = 3
	m.w().rowsCacheValid = false
	m.calculateTotalLines()
	m.w().scroll = m.maxScroll()
	assert.Contains(t, m.View(), "[3 files truncated]")
}

// A save checks the store against the text the editor opened on, even after
// a rematch put the store's newer text in the thread (RVW 1797157428288).
func TestEditShownText_PrefersTextAtEditStart(t *testing.T) {
	m := sizedModel(NewWithCommits([]sidebyside.CommitSet{fileCommit("c", "a.go")}))
	key := commentKey{fileIndex: 0, newLineNum: 1}
	m.comments[key] = []*ticketdb.Comment{{ID: "x", Text: "newer"}}
	m.w().commentEditID = "x"
	m.w().commentEditShown = "older"
	assert.Equal(t, "older", m.editShownText(key, "x"))
}

// A loaded commit's binary file counts +1/-1 whichever of stats and the
// diff arrives first (RVW 1797157636428).
func TestLoadCommitDiff_BinaryCountsAsCommitRow(t *testing.T) {
	out := "diff --git a/b.bin b/b.bin\nindex 1..2 100644\nBinary files a/b.bin and b/b.bin differ\n"
	m := NewWithCommits([]sidebyside.CommitSet{r7Commit(1)}, WithGit(&git.MockGit{ShowOutput: out}))
	m.loadCommitDiff(0)
	require.True(t, m.commits[0].FilesLoaded)
	assert.Equal(t, 1, m.commits[0].TotalAdded)
	assert.Equal(t, 1, m.commits[0].TotalRemoved)
}

// Before the full content arrives, an anchor match on a placeholder line
// between hunks is provisional, so the content can still move the comment
// (RVW 1797157428700).
func TestGapMatchBeforeContentIsProvisional(t *testing.T) {
	dir := setupTestRepo(t)
	store := ticketdb.NewStore(dir)
	old := append(make([]string, 22), "z")
	c := &ticketdb.Comment{Text: "blank", File: "test.go", Line: 20, Context: ticketdb.ExtractContextForLine(old, 20)}
	id, err := store.WriteComment(c)
	require.NoError(t, err)

	var content []string
	for i := 1; i <= 29; i++ {
		content = append(content, fmt.Sprintf("l%d", i))
	}
	content = append(content, "", "", "", "z")
	var pairs []sidebyside.LinePair
	for n := 30; n <= 33; n++ {
		l := sidebyside.Line{Num: n, Content: content[n-1], Type: sidebyside.Context}
		pairs = append(pairs, sidebyside.LinePair{Old: l, New: l})
	}
	file := sidebyside.FilePair{OldPath: "a/test.go", NewPath: "b/test.go", FoldLevel: sidebyside.FoldHunks, Pairs: pairs}
	m := New([]sidebyside.FilePair{file}, WithCommentStore(store))
	m.reloadComments()
	assert.False(t, m.loadedCommentIDs[id])

	m.files[0].NewContent = content
	m.matchCommentsForLoadedContent(0)
	require.Len(t, m.comments[commentKey{fileIndex: 0, newLineNum: 30}], 1)
	assert.True(t, m.loadedCommentIDs[id])
	for key, thread := range m.comments {
		if key.newLineNum != 30 {
			assert.False(t, threadHasComment(thread, id), "left on line %d", key.newLineNum)
		}
	}
}

// A hunk separator row's reload identity names its file's commit, not
// commit 0 (RVW 1797157636757).
func TestCursorIdentity_SeparatorNamesItsFilesCommit(t *testing.T) {
	m := sizedModel(NewWithCommits([]sidebyside.CommitSet{fileCommit("one", "a.go"), fileCommit("two", "b.go")}))
	m.commits[0].Info.SHA, m.commits[1].Info.SHA = "sha1", "sha2"
	m.setCommitsToLevel(0, 2, sidebyside.CommitFileHeaders)
	rows := m.buildRows()
	for i, r := range rows {
		if r.fileIndex == 1 {
			rows[i].commitIndex = 0 // as a separator row carries it
			m.w().scroll = i
			break
		}
	}
	require.NotZero(t, m.w().scroll, "file b.go has a row")
	m.w().cachedRows, m.w().rowsCacheValid = rows, true
	require.Equal(t, 1, rows[m.cursorLine()].fileIndex)
	id := m.getReloadCursorIdentity()
	assert.Equal(t, "sha2", id.commitSHA)
}
