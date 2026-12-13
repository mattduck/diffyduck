package tui

import (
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
