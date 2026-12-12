package tui

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mattduck/diffyduck/pkg/sidebyside"
	"github.com/mattduck/diffyduck/pkg/ticketdb"
)

// Tests for how the TUI writes comments to the store: failed writes are
// reported and change nothing, edits and resolves are read-modify-writes of
// the stored comment, and every displayed copy of a comment moves together.

func contextPairs(lines ...string) []sidebyside.LinePair {
	pairs := make([]sidebyside.LinePair, len(lines))
	for i, l := range lines {
		pairs[i] = sidebyside.LinePair{
			Old: sidebyside.Line{Num: i + 1, Content: l, Type: sidebyside.Context},
			New: sidebyside.Line{Num: i + 1, Content: l, Type: sidebyside.Context},
		}
	}
	return pairs
}

// lockCommentsRef makes the comments ref's directory read-only, so git can't
// create the ref's lock file and every store write fails at once (a held
// lock file would fail too, but only after the store's 32 retries).
func lockCommentsRef(t *testing.T, dir string) func() {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("root can write to a read-only directory, so the write can't be made to fail this way")
	}
	refDir := filepath.Dir(filepath.Join(dir, ".git", filepath.FromSlash(ticketdb.RefPath)))
	require.NoError(t, os.MkdirAll(refDir, 0o755))
	require.NoError(t, os.Chmod(refDir, 0o555))
	unlock := func() { _ = os.Chmod(refDir, 0o755) }
	t.Cleanup(unlock) // t.TempDir's cleanup needs it writable again
	return unlock
}

// storedCommentModel builds a one-file model over store with the comment c
// written to the store first and matched into its thread.
func storedCommentModel(t *testing.T, store *ticketdb.Store, c *ticketdb.Comment, lines ...string) (Model, commentKey) {
	t.Helper()
	if c != nil {
		c.File = "test.go"
		c.Line = 1
		c.Context = ticketdb.ExtractContextForLine(lines, 1)
		_, err := store.WriteComment(c)
		require.NoError(t, err)
	}
	m := New([]sidebyside.FilePair{
		{OldPath: "a/test.go", NewPath: "b/test.go", FoldLevel: sidebyside.FoldHunks, Pairs: contextPairs(lines...)},
	}, WithCommentStore(store))
	m.width = 80
	m.height = 30
	m.commentBranchFilter = CommentBranchAll
	m.commentDisplayMode = CommentShowAll
	m.matchCommentsForFiles(0, len(m.files))
	m.calculateTotalLines()
	m.w().rowsCacheValid = false
	m.rebuildRowsCache()
	return m, commentKey{fileIndex: 0, newLineNum: 1}
}

// cursorToComment puts the cursor on the first comment row for lineNum.
func cursorToComment(t *testing.T, m *Model, lineNum int) {
	t.Helper()
	for i, r := range m.getRows() {
		if r.kind == RowKindComment && r.commentLineNum == lineNum {
			m.w().scroll = i
			return
		}
	}
	t.Fatalf("no comment row for line %d", lineNum)
}

// editComment opens comment mode on key with text, editing editID (or adding
// when it's empty), and submits it.
func editComment(m *Model, key commentKey, editID, text string) {
	m.w().commentMode = true
	m.w().commentKey = key
	m.w().commentEditID = editID
	m.w().commentInput = text
	m.w().commentCursor = len(text)
	m.submitComment()
}

func TestSubmitCommentKeepsDraftWhenSaveFails(t *testing.T) {
	dir := setupTestRepo(t)
	store := ticketdb.NewStore(dir)
	m, key := storedCommentModel(t, store, nil, "line 1", "line 2")
	defer lockCommentsRef(t, dir)()

	editComment(&m, key, "", "my draft")

	assert.True(t, m.w().commentMode, "comment input should stay open")
	assert.Equal(t, "my draft", m.w().commentInput, "draft should be kept")
	assert.Empty(t, m.comments[key], "no unsaved comment should be shown")
	assert.NotEmpty(t, m.statusError)
	assert.Equal(t, m.statusError, m.statusMessage)
}

func TestSubmitCommentEditKeepsDraftWhenSaveFails(t *testing.T) {
	dir := setupTestRepo(t)
	store := ticketdb.NewStore(dir)
	m, key := storedCommentModel(t, store, &ticketdb.Comment{Text: "original"}, "line 1", "line 2")
	require.Len(t, m.comments[key], 1)
	id := m.comments[key][0].ID
	defer lockCommentsRef(t, dir)()

	editComment(&m, key, id, "edited")

	assert.True(t, m.w().commentMode)
	assert.Equal(t, "edited", m.w().commentInput)
	assert.Equal(t, "original", m.comments[key][0].Text)
	assert.NotEmpty(t, m.statusError)
}

func TestSubmitCommentDeleteFailureKeepsComment(t *testing.T) {
	dir := setupTestRepo(t)
	store := ticketdb.NewStore(dir)
	m, key := storedCommentModel(t, store, &ticketdb.Comment{Text: "keep me"}, "line 1", "line 2")
	id := m.comments[key][0].ID
	defer lockCommentsRef(t, dir)()

	editComment(&m, key, id, "")

	require.Len(t, m.comments[key], 1, "comment should stay shown when the delete failed")
	assert.True(t, m.commentIndex.Contains(id), "index should still list the comment")
	assert.True(t, m.w().commentMode)
	assert.NotEmpty(t, m.statusError)
}

func TestToggleResolveFailureLeavesCommentUnresolved(t *testing.T) {
	dir := setupTestRepo(t)
	store := ticketdb.NewStore(dir)
	m, key := storedCommentModel(t, store, &ticketdb.Comment{Text: "todo"}, "line 1", "line 2")
	id := m.comments[key][0].ID
	cursorToComment(t, &m, 1)
	unlock := lockCommentsRef(t, dir)

	m.toggleResolveComment()
	unlock()

	assert.False(t, m.comments[key][0].Resolved, "local copy should stay unresolved")
	assert.NotEmpty(t, m.statusError)
	stored, err := store.ReadComment(id)
	require.NoError(t, err)
	assert.False(t, stored.Resolved)
}

func TestToggleResolveKeepsChangeMadeElsewhere(t *testing.T) {
	dir := setupTestRepo(t)
	store := ticketdb.NewStore(dir)
	m, key := storedCommentModel(t, store, &ticketdb.Comment{Text: "old body"}, "line 1", "line 2")
	id := m.comments[key][0].ID
	cursorToComment(t, &m, 1)

	// tdb edit changes the body after the TUI loaded it.
	_, err := store.UpdateComment(id, func(c *ticketdb.Comment) error {
		c.Text = "new body"
		return nil
	})
	require.NoError(t, err)

	m.toggleResolveComment()

	stored, err := store.ReadComment(id)
	require.NoError(t, err)
	assert.True(t, stored.Resolved)
	assert.Equal(t, "new body", stored.Text, "the edit made elsewhere should survive")
	assert.Equal(t, "new body", m.comments[key][0].Text, "the TUI should show what was stored")
	assert.True(t, m.comments[key][0].Resolved)
}

func TestToggleResolveDoesNotRecreateDeletedComment(t *testing.T) {
	dir := setupTestRepo(t)
	store := ticketdb.NewStore(dir)
	m, key := storedCommentModel(t, store, &ticketdb.Comment{Text: "gone soon"}, "line 1", "line 2")
	id := m.comments[key][0].ID
	cursorToComment(t, &m, 1)
	require.NoError(t, store.DeleteComment(id))

	m.toggleResolveComment()

	_, err := store.ReadComment(id)
	assert.Error(t, err, "the deleted comment should not be written back")
	assert.Empty(t, m.comments[key], "the deleted comment should leave the view")
	assert.NotEmpty(t, m.statusError)
}

func TestEditCommentChangesOnlyText(t *testing.T) {
	dir := setupTestRepo(t)
	store := ticketdb.NewStore(dir)
	orig := &ticketdb.Comment{
		Text: "before", Resolved: true, Status: ticketdb.StatusClosed, Author: "agent",
		Prefix: "RVW", Scope: "rvw-1", Type: "fix", Ticket: "ABC-1", Title: "a title",
		Branch: "feat", CommitSHA: "abc123",
	}
	m, key := storedCommentModel(t, store, orig, "line 1", "line 2")
	id := m.comments[key][0].ID

	editComment(&m, key, id, "after")
	require.False(t, m.w().commentMode, "save should succeed: %s", m.statusError)

	stored, err := store.ReadComment(id)
	require.NoError(t, err)
	assert.Equal(t, "after", stored.Text)
	assert.True(t, stored.Resolved)
	assert.Equal(t, ticketdb.StatusClosed, stored.Status)
	assert.Equal(t, "agent", stored.Author)
	assert.Equal(t, "RVW", stored.Prefix)
	assert.Equal(t, "rvw-1", stored.Scope)
	assert.Equal(t, "fix", stored.Type)
	assert.Equal(t, "ABC-1", stored.Ticket)
	assert.Equal(t, "a title", stored.Title)
	assert.Equal(t, "feat", stored.Branch)
	assert.Equal(t, "abc123", stored.CommitSHA)
	assert.Equal(t, "after", m.comments[key][0].Text)
	assert.True(t, m.comments[key][0].Resolved)
}

func TestCommentAfterLastHunkInFullFileViewIsSaved(t *testing.T) {
	dir := setupTestRepo(t)
	store := ticketdb.NewStore(dir)
	content := make([]string, 30)
	for i := range content {
		content[i] = "line " + string(rune('A'+i))
	}
	file := sidebyside.FilePair{
		OldPath: "a/test.go", NewPath: "b/test.go", FoldLevel: sidebyside.FoldHunks,
		Pairs:      contextPairs(content[:2]...),
		OldContent: content, NewContent: content,
	}
	m := New([]sidebyside.FilePair{file}, WithCommentStore(store))
	m.width = 80
	m.height = 30
	key := commentKey{fileIndex: 0, newLineNum: 25}

	editComment(&m, key, "", "past the last hunk")
	require.False(t, m.w().commentMode, "save should succeed: %s", m.statusError)

	m2 := New([]sidebyside.FilePair{file}, WithCommentStore(store))
	m2.matchCommentsForFiles(0, 1)
	require.Len(t, m2.comments[key], 1, "comment should be found again on line 25")
	assert.Equal(t, "past the last hunk", m2.comments[key][0].Text)
}

func TestDeleteRemovesEveryDisplayedCopy(t *testing.T) {
	dir := setupTestRepo(t)
	store := ticketdb.NewStore(dir)
	pairs := contextPairs("line 1")
	m := NewWithCommits([]sidebyside.CommitSet{
		{Files: []sidebyside.FilePair{{OldPath: "a/test.go", NewPath: "b/test.go", FoldLevel: sidebyside.FoldHunks, Pairs: pairs}}, FilesLoaded: true},
		{Files: []sidebyside.FilePair{{OldPath: "a/test.go", NewPath: "b/test.go", FoldLevel: sidebyside.FoldHunks, Pairs: pairs}}, FilesLoaded: true},
	}, WithCommentStore(store))
	m.width = 80
	m.height = 30
	key0 := commentKey{fileIndex: 0, newLineNum: 1}
	key1 := commentKey{fileIndex: 1, newLineNum: 1}

	editComment(&m, key0, "", "shown twice")
	require.Len(t, m.comments[key0], 1)
	id := m.comments[key0][0].ID
	require.Equal(t, 1, m.matchCommentsForFiles(1, 2))
	require.Len(t, m.comments[key1], 1)

	editComment(&m, key0, id, "")

	assert.Empty(t, m.comments[key0])
	assert.Empty(t, m.comments[key1], "the other copy should go too")
	_, err := store.ReadComment(id)
	assert.Error(t, err)
}

func TestUnmatchedCommentStillMatchesALaterFile(t *testing.T) {
	dir := setupTestRepo(t)
	store := ticketdb.NewStore(dir)
	target := []string{"alpha", "target line", "omega"}
	c := &ticketdb.Comment{Text: "on target", File: "x.go", Line: 2, Context: ticketdb.ExtractContextForLine(target, 2)}
	_, err := store.WriteComment(c)
	require.NoError(t, err)

	m := NewWithCommits([]sidebyside.CommitSet{
		{Files: []sidebyside.FilePair{{OldPath: "a/x.go", NewPath: "b/x.go", FoldLevel: sidebyside.FoldHunks, Pairs: contextPairs("unrelated", "content")}}, FilesLoaded: true},
		{Files: []sidebyside.FilePair{{OldPath: "a/x.go", NewPath: "b/x.go", FoldLevel: sidebyside.FoldHunks, Pairs: contextPairs(target...)}}, FilesLoaded: true},
	}, WithCommentStore(store))

	assert.Equal(t, 0, m.matchCommentsForFiles(0, 1), "the first commit lacks the line")
	assert.Equal(t, 1, m.matchCommentsForFiles(1, 2), "the second commit should still show it")
	assert.Len(t, m.comments[commentKey{fileIndex: 1, newLineNum: 2}], 1)
}

func TestUnreadableCommentIndexShowsUnknownCount(t *testing.T) {
	dir := setupTestRepo(t)
	// Point the comments ref at an empty tree: it exists but has no index.
	mktree := exec.Command("git", "mktree")
	mktree.Dir = dir
	mktree.Env = cleanGitEnv()
	mktree.Stdin = strings.NewReader("")
	out, err := mktree.Output()
	require.NoError(t, err)
	upd := exec.Command("git", "update-ref", ticketdb.RefPath, strings.TrimSpace(string(out)))
	upd.Dir = dir
	upd.Env = cleanGitEnv()
	require.NoError(t, upd.Run())

	m := New([]sidebyside.FilePair{
		{OldPath: "a/test.go", NewPath: "b/test.go", FoldLevel: sidebyside.FoldHunks, Pairs: contextPairs("line 1")},
	}, WithCommentStore(ticketdb.NewStore(dir)))
	m.loadCommentIndex()

	assert.Nil(t, m.commentIndex)
	assert.True(t, m.storeCommentsLoad.failed)
	assert.NotEmpty(t, m.statusError)
	stats, _ := m.renderCommentStats()
	assert.Contains(t, stats, "?", "the count should show as unknown, not zero")
}

func TestCommentMoveUpDownByRune(t *testing.T) {
	m := makeCommentableTestModel(10)
	m.w().commentInput = "ab\néx"
	m.w().commentCursor = 1 // after "a"

	m.commentMoveDown()
	assert.Equal(t, len("ab\né"), m.w().commentCursor, "should land after é, not inside it")

	m.commentMoveUp()
	assert.Equal(t, 1, m.w().commentCursor)

	m.w().commentCursor = len("ab\néx") // end of "éx"
	m.commentMoveUp()
	assert.Equal(t, 2, m.w().commentCursor, "column 2 on the line above is its end")
}

func TestDeleteOfCommentDeletedElsewhereRemovesIt(t *testing.T) {
	dir := setupTestRepo(t)
	store := ticketdb.NewStore(dir)
	m, key := storedCommentModel(t, store, &ticketdb.Comment{Text: "gone soon"}, "line 1", "line 2")
	id := m.comments[key][0].ID
	require.NoError(t, store.DeleteComment(id))

	editComment(&m, key, id, "")

	assert.False(t, m.w().commentMode, "the delete already happened, so the prompt should close")
	assert.Empty(t, m.comments[key])
	assert.False(t, m.commentIndex.Contains(id))
	assert.Empty(t, m.statusMessage)
}

func TestEditOfCommentDeletedElsewhereDropsItFromCount(t *testing.T) {
	dir := setupTestRepo(t)
	store := ticketdb.NewStore(dir)
	m, key := storedCommentModel(t, store, &ticketdb.Comment{Text: "gone soon"}, "line 1", "line 2")
	id := m.comments[key][0].ID
	m.applyStoreCommentsLoaded(m.loadStoreCommentsCmd()().(StoreCommentsLoadedMsg))
	require.Equal(t, 1, m.cachedUnresolved)
	require.NoError(t, store.DeleteComment(id))

	editComment(&m, key, id, "edited")

	assert.Empty(t, m.comments[key])
	assert.Equal(t, 0, m.cachedUnresolved, "the deleted comment should leave the count")
	assert.NotEmpty(t, m.statusError)
}

func TestEditRefusedWhenTextChangedElsewhere(t *testing.T) {
	dir := setupTestRepo(t)
	store := ticketdb.NewStore(dir)
	m, key := storedCommentModel(t, store, &ticketdb.Comment{Text: "old"}, "line 1", "line 2")
	id := m.comments[key][0].ID
	_, err := store.UpdateComment(id, func(c *ticketdb.Comment) error {
		c.Text = "new"
		return nil
	})
	require.NoError(t, err)

	// The draft still holds the text the TUI showed, unchanged.
	editComment(&m, key, id, "old")

	stored, err := store.ReadComment(id)
	require.NoError(t, err)
	assert.Equal(t, "new", stored.Text, "the edit made elsewhere should survive")
	assert.True(t, m.w().commentMode, "the draft should stay open")
	assert.NotEmpty(t, m.statusError)
}

func TestSuccessfulRetryClearsEarlierSaveError(t *testing.T) {
	dir := setupTestRepo(t)
	store := ticketdb.NewStore(dir)
	m, key := storedCommentModel(t, store, nil, "line 1", "line 2")
	unlock := lockCommentsRef(t, dir)
	editComment(&m, key, "", "my draft")
	require.NotEmpty(t, m.statusMessage)
	unlock()

	m.submitComment()

	assert.False(t, m.w().commentMode, "retry should succeed: %s", m.statusMessage)
	assert.Empty(t, m.statusMessage, "the earlier error should not stay showing")
}

func TestCommentPromptShowsSaveError(t *testing.T) {
	dir := setupTestRepo(t)
	store := ticketdb.NewStore(dir)
	m, key := storedCommentModel(t, store, nil, "line 1", "line 2")
	m.width = 200
	defer lockCommentsRef(t, dir)()

	editComment(&m, key, "", "my draft")

	require.True(t, m.w().commentMode)
	assert.Contains(t, ansi.Strip(m.renderStatusBar()), "Comment not saved")
}

func TestDeleteRemovesDuplicateInSameThread(t *testing.T) {
	dir := setupTestRepo(t)
	store := ticketdb.NewStore(dir)
	m, key := storedCommentModel(t, store, &ticketdb.Comment{Text: "twice"}, "line 1", "line 2")
	c := m.comments[key][0]
	m.comments[key] = append(m.comments[key], c)

	editComment(&m, key, c.ID, "")

	assert.Empty(t, m.comments[key])
}

func TestRefreshKeepsCommentIndexError(t *testing.T) {
	dir := setupTestRepo(t)
	mktree := exec.Command("git", "mktree")
	mktree.Dir = dir
	mktree.Env = cleanGitEnv()
	mktree.Stdin = strings.NewReader("")
	out, err := mktree.Output()
	require.NoError(t, err)
	upd := exec.Command("git", "update-ref", ticketdb.RefPath, strings.TrimSpace(string(out)))
	upd.Dir = dir
	upd.Env = cleanGitEnv()
	require.NoError(t, upd.Run())

	m := New([]sidebyside.FilePair{
		{OldPath: "a/test.go", NewPath: "b/test.go", FoldLevel: sidebyside.FoldHunks, Pairs: contextPairs("line 1")},
	}, WithCommentStore(ticketdb.NewStore(dir)))
	m.width = 80
	m.height = 30

	res, _ := m.dispatchAction(ActionRefreshLayout)
	m = res.(Model)

	assert.NotEqual(t, "Refreshed", m.statusMessage)
	assert.Equal(t, m.statusError, m.statusMessage, "the index error should stay showing")
}

func TestCommentAfterLastHunkMatchesWhenContentArrives(t *testing.T) {
	dir := setupTestRepo(t)
	store := ticketdb.NewStore(dir)
	content := make([]string, 30)
	for i := range content {
		content[i] = "line " + string(rune('A'+i))
	}
	c := &ticketdb.Comment{Text: "past the last hunk", File: "test.go", Line: 25, Context: ticketdb.ExtractContextForLine(content, 25)}
	_, err := store.WriteComment(c)
	require.NoError(t, err)

	// Reopened: the hunks are matched before the full content is fetched.
	m := New([]sidebyside.FilePair{
		{OldPath: "a/test.go", NewPath: "b/test.go", FoldLevel: sidebyside.FoldHunks, Pairs: contextPairs(content[:2]...)},
	}, WithCommentStore(store))
	m.width = 80
	m.height = 30
	m.loadCommentIndex()
	require.Equal(t, 0, m.matchCommentsForFiles(0, 1))

	res, _ := m.Update(FileContentLoadedMsg{FileIndex: 0, OldContent: content, NewContent: content, Gen: m.reloadGen})
	m = res.(Model)

	key := commentKey{fileIndex: 0, newLineNum: 25}
	require.Len(t, m.comments[key], 1, "the comment should match once the content arrives")
}

func TestTruncatedContentKeepsLateHunkLines(t *testing.T) {
	file := sidebyside.FilePair{
		Pairs: []sidebyside.LinePair{
			{New: sidebyside.Line{Num: 8, Content: "late", Type: sidebyside.Added}},
		},
		NewContent:          []string{"a", "b", "c"},
		NewContentTruncated: true,
	}

	lines := getFileLinesForMatching(file)

	require.Len(t, lines, 8)
	assert.Equal(t, []string{"a", "b", "c"}, lines[:3])
	assert.Equal(t, "late", lines[7])
}
