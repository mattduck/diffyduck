package tui

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mattduck/diffyduck/pkg/sidebyside"
	"github.com/mattduck/diffyduck/pkg/ticketdb"
)

func xFile(path string, lines ...string) sidebyside.CommitSet {
	return sidebyside.CommitSet{Files: []sidebyside.FilePair{
		{OldPath: "a/" + path, NewPath: "b/" + path, FoldLevel: sidebyside.FoldHunks, Pairs: contextPairs(lines...)},
	}, FilesLoaded: true}
}

func countCopies(m Model, id string) int {
	n := 0
	for _, thread := range m.comments {
		for _, c := range thread {
			if c.ID == id {
				n++
			}
		}
	}
	return n
}

// 4787339 (D3): a text-only match on the wrong revision is shown but
// provisional: the exact match on the comment's own revision, found later,
// moves it there, and it is never shown twice.
func TestTextOnlyMatchMovesToLaterExactMatch(t *testing.T) {
	dir := setupTestRepo(t)
	store := ticketdb.NewStore(dir)
	own := []string{"alpha", "target line", "omega"}
	c := &ticketdb.Comment{Text: "on target", File: "x.go", Line: 2, Context: ticketdb.ExtractContextForLine(own, 2)}
	id, err := store.WriteComment(c)
	require.NoError(t, err)

	m := NewWithCommits([]sidebyside.CommitSet{
		xFile("x.go", "unrelated", "target line", "block"),
		xFile("x.go", "other", "target line", "text"),
		xFile("x.go", own...),
	}, WithCommentStore(store))
	m.loadCommentIndex()

	assert.Equal(t, 1, m.matchCommentsForFiles(0, 1), "a text-only match is shown")
	assert.Len(t, m.comments[commentKey{fileIndex: 0, newLineNum: 2}], 1)
	assert.False(t, m.loadedCommentIDs[id], "but not marked loaded")

	m.matchCommentsForFiles(1, 2)
	assert.Equal(t, 1, countCopies(m, id), "a second text-only match doesn't show it again")

	assert.Equal(t, 1, m.matchCommentsForFiles(2, 3))
	assert.Empty(t, m.comments[commentKey{fileIndex: 0, newLineNum: 2}], "moved off the wrong revision")
	assert.Len(t, m.comments[commentKey{fileIndex: 2, newLineNum: 2}], 1)
	assert.Equal(t, 1, countCopies(m, id))
	assert.True(t, m.loadedCommentIDs[id])

	assert.Equal(t, 0, m.matchCommentsForFiles(0, 2), "an exact match is final")
	assert.Equal(t, 1, countCopies(m, id))
}

// Within one range an exact match wins over a text-only one.
func TestExactMatchWinsInSameRange(t *testing.T) {
	dir := setupTestRepo(t)
	store := ticketdb.NewStore(dir)
	own := []string{"alpha", "target line", "omega"}
	c := &ticketdb.Comment{Text: "on target", File: "x.go", Line: 2, Context: ticketdb.ExtractContextForLine(own, 2)}
	id, err := store.WriteComment(c)
	require.NoError(t, err)

	m := NewWithCommits([]sidebyside.CommitSet{
		xFile("x.go", "unrelated", "target line", "block"),
		xFile("x.go", own...),
	}, WithCommentStore(store))
	m.loadCommentIndex()

	m.matchCommentsForFiles(0, 2)
	assert.Equal(t, 1, countCopies(m, id))
	assert.Len(t, m.comments[commentKey{fileIndex: 1, newLineNum: 2}], 1)
}

// 4820539 (D4): a comment on a blank line saved when its anchor was hashed
// over the hunk's lines only still matches once the full content is loaded.
func TestBlankLineAnchorFromPairsOnlyWindowMatchesFullContent(t *testing.T) {
	dir := setupTestRepo(t)
	store := ticketdb.NewStore(dir)
	content := []string{"one", "two", "three", "four", "", "six", "seven", "eight"}
	file := sidebyside.FilePair{OldPath: "a/test.go", NewPath: "b/test.go", FoldLevel: sidebyside.FoldHunks,
		Pairs: contextPairs(content[:5]...)}
	old := pairLinesForMatching(file) // the window the old save path hashed
	c := &ticketdb.Comment{Text: "blank", File: "test.go", Line: 5, Context: ticketdb.ExtractContextForLine(old, 5)}
	id, err := store.WriteComment(c)
	require.NoError(t, err)
	require.False(t, ticketdb.FindCommentPosition(c, content).Found, "the full window no longer matches by itself")

	file.NewContent = content
	m := New([]sidebyside.FilePair{file}, WithCommentStore(store))
	m.reloadComments()

	require.Len(t, m.comments[commentKey{fileIndex: 0, newLineNum: 5}], 1)
	assert.True(t, m.loadedCommentIDs[id], "an anchor match, so final")
}

// 4787664: a comment tdb edit moved to another file goes to that file's
// thread, and the index's, once the TUI writes it.
func TestResolveRekeysCommentMovedToAnotherFile(t *testing.T) {
	dir := setupTestRepo(t)
	store := ticketdb.NewStore(dir)
	xLines := []string{"x one", "x two"}
	yLines := []string{"y one", "y two"}
	c := &ticketdb.Comment{Text: "moving", File: "x.go", Line: 1, Context: ticketdb.ExtractContextForLine(xLines, 1)}
	id, err := store.WriteComment(c)
	require.NoError(t, err)

	m := NewWithCommits([]sidebyside.CommitSet{{Files: []sidebyside.FilePair{
		{OldPath: "a/x.go", NewPath: "b/x.go", FoldLevel: sidebyside.FoldHunks, Pairs: contextPairs(xLines...)},
		{OldPath: "a/y.go", NewPath: "b/y.go", FoldLevel: sidebyside.FoldHunks, Pairs: contextPairs(yLines...)},
	}, FilesLoaded: true}}, WithCommentStore(store))
	m.width, m.height = 80, 30
	m.commentBranchFilter = CommentBranchAll
	m.commentDisplayMode = CommentShowAll
	m.loadCommentIndex()
	m.matchCommentsForFiles(0, len(m.files))
	m.calculateTotalLines()
	m.w().rowsCacheValid = false
	m.rebuildRowsCache()
	require.Len(t, m.comments[commentKey{fileIndex: 0, newLineNum: 1}], 1)

	// tdb edit moves it to y.go line 2.
	_, err = store.UpdateComment(id, func(sc *ticketdb.Comment) error {
		sc.File = "y.go"
		sc.Line = 2
		sc.Context = ticketdb.ExtractContextForLine(yLines, 2)
		return nil
	})
	require.NoError(t, err)

	cursorToComment(t, &m, 1)
	m.toggleResolveComment()

	assert.Empty(t, m.comments[commentKey{fileIndex: 0, newLineNum: 1}], "no longer under x.go")
	moved := m.comments[commentKey{fileIndex: 1, newLineNum: 2}]
	require.Len(t, moved, 1)
	assert.True(t, moved[0].Resolved)
	assert.Equal(t, 1, countCopies(m, id))
	assert.Contains(t, m.commentIndex.Get("y.go"), id)
	assert.NotContains(t, m.commentIndex.Get("x.go"), id)
}

// An edit of a comment that stayed on its file keeps its place.
func TestEditKeepsCommentOnItsFile(t *testing.T) {
	dir := setupTestRepo(t)
	store := ticketdb.NewStore(dir)
	m, key := storedCommentModel(t, store, &ticketdb.Comment{Text: "before"}, "line 1", "line 2")
	m.loadCommentIndex()
	id := m.comments[key][0].ID

	editComment(&m, key, id, "after")

	require.Len(t, m.comments[key], 1)
	assert.Equal(t, "after", m.comments[key][0].Text)
	assert.Equal(t, 1, countCopies(m, id))
}

// commentModel builds a model over commits with the store's comments indexed
// and matched, sized so its rows can be built.
func commentModel(store *ticketdb.Store, commits ...sidebyside.CommitSet) Model {
	m := NewWithCommits(commits, WithCommentStore(store))
	m.width, m.height = 80, 30
	m.commentBranchFilter = CommentBranchAll
	m.commentDisplayMode = CommentShowAll
	m.loadCommentIndex()
	return m
}

func rebuildRows(m *Model) {
	m.calculateTotalLines()
	m.w().rowsCacheValid = false
	m.rebuildRowsCache()
}

// RVW 1797156762143: an edit opened on a provisional copy, which a rematch
// then moves to its exact line, still refuses to overwrite a text changed
// elsewhere since the edit began.
func TestEditOfMovedProvisionalCommentKeepsStaleCheck(t *testing.T) {
	dir := setupTestRepo(t)
	store := ticketdb.NewStore(dir)
	own := []string{"alpha", "target line", "omega"}
	c := &ticketdb.Comment{Text: "on target", File: "x.go", Line: 2, Context: ticketdb.ExtractContextForLine(own, 2)}
	id, err := store.WriteComment(c)
	require.NoError(t, err)

	m := commentModel(store, xFile("x.go", "other", "target line", "text"), xFile("x.go", own...))
	m.matchCommentsForFiles(0, 1)
	require.True(t, m.provisionalComments[id])
	rebuildRows(&m)
	cursorToComment(t, &m, 2)
	require.True(t, m.startComment())
	m.w().commentMode = true

	_, err = store.UpdateComment(id, func(sc *ticketdb.Comment) error { sc.Text = "changed elsewhere"; return nil })
	require.NoError(t, err)
	m.matchCommentsForFiles(1, 2) // the exact match moves it off the editor's line
	require.Empty(t, m.comments[commentKey{fileIndex: 0, newLineNum: 2}])

	m.w().commentInput = "mine"
	m.submitComment()

	assert.True(t, m.w().commentMode, "the edit is refused, the draft kept")
	stored, err := store.ReadComment(id)
	require.NoError(t, err)
	assert.Equal(t, "changed elsewhere", stored.Text)
}

// RVW 1797156763582: a comment saved in the TUI isn't shown again by its
// text on another revision.
func TestSavedCommentNotShownAgainByText(t *testing.T) {
	dir := setupTestRepo(t)
	store := ticketdb.NewStore(dir)
	m := commentModel(store, xFile("x.go", "alpha", "target line", "omega"), xFile("x.go", "other", "target line", "text"))
	rebuildRows(&m)

	editComment(&m, commentKey{fileIndex: 0, newLineNum: 2}, "", "saved here")
	require.Len(t, m.comments[commentKey{fileIndex: 0, newLineNum: 2}], 1)
	id := m.comments[commentKey{fileIndex: 0, newLineNum: 2}][0].ID

	m.matchCommentsForFiles(1, 2)
	assert.Equal(t, 1, countCopies(m, id))
}

// RVW 1797156763939: a comment tdb edit made a standalone issue leaves every
// thread, and the file index, once the TUI writes it.
func TestResolveDropsCommentMadeStandalone(t *testing.T) {
	dir := setupTestRepo(t)
	store := ticketdb.NewStore(dir)
	m, _ := storedCommentModel(t, store, &ticketdb.Comment{Text: "inline"}, "line 1", "line 2")
	m.loadCommentIndex()
	id := m.comments[commentKey{fileIndex: 0, newLineNum: 1}][0].ID

	_, err := store.UpdateComment(id, func(sc *ticketdb.Comment) error { sc.File = ""; sc.Line = 0; return nil })
	require.NoError(t, err)
	cursorToComment(t, &m, 1)
	m.toggleResolveComment()

	assert.Equal(t, 0, countCopies(m, id))
	assert.NotContains(t, m.commentIndex.Get("test.go"), id)
}

// RVW 1797156764390: a comment tdb edit moved across a displayed rename
// (x.go to y.go, both paths on one file) goes to its new line.
func TestResolveRekeysCommentMovedAcrossRename(t *testing.T) {
	dir := setupTestRepo(t)
	store := ticketdb.NewStore(dir)
	lines := []string{"one", "two", "three"}
	c := &ticketdb.Comment{Text: "moving", File: "x.go", Line: 1, Context: ticketdb.ExtractContextForLine(lines, 1)}
	id, err := store.WriteComment(c)
	require.NoError(t, err)

	m := commentModel(store, sidebyside.CommitSet{Files: []sidebyside.FilePair{
		{OldPath: "a/x.go", NewPath: "b/y.go", FoldLevel: sidebyside.FoldHunks, Pairs: contextPairs(lines...)},
	}, FilesLoaded: true})
	m.matchCommentsForFiles(0, 1)
	rebuildRows(&m)
	require.Len(t, m.comments[commentKey{fileIndex: 0, newLineNum: 1}], 1)

	_, err = store.UpdateComment(id, func(sc *ticketdb.Comment) error {
		sc.File, sc.Line, sc.Context = "y.go", 2, ticketdb.ExtractContextForLine(lines, 2)
		return nil
	})
	require.NoError(t, err)
	cursorToComment(t, &m, 1)
	m.toggleResolveComment()

	assert.Empty(t, m.comments[commentKey{fileIndex: 0, newLineNum: 1}])
	assert.Len(t, m.comments[commentKey{fileIndex: 0, newLineNum: 2}], 1)
	assert.Equal(t, 1, countCopies(m, id))
}

// RVW 1797156763235: a legacy (pairs-only) anchor whose first match falls in
// a gap no pair holds is still found at the line a pair does hold.
func TestLegacyAnchorSkipsMatchInGap(t *testing.T) {
	dir := setupTestRepo(t)
	store := ticketdb.NewStore(dir)
	// Saved on the first of three blank lines at 20, a hunk holding 20-23.
	old := append(make([]string, 22), "z")
	c := &ticketdb.Comment{Text: "blank", File: "test.go", Line: 20, Context: ticketdb.ExtractContextForLine(old, 20)}
	id, err := store.WriteComment(c)
	require.NoError(t, err)

	// The hunk is now at 30-33, and the full content has no blank run of five.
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
	file := sidebyside.FilePair{OldPath: "a/test.go", NewPath: "b/test.go", FoldLevel: sidebyside.FoldHunks,
		Pairs: pairs, NewContent: content}
	m := New([]sidebyside.FilePair{file}, WithCommentStore(store))
	m.reloadComments()

	require.Len(t, m.comments[commentKey{fileIndex: 0, newLineNum: 30}], 1)
	assert.True(t, m.loadedCommentIDs[id])
}
