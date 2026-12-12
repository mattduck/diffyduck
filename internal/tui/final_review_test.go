package tui

import (
	"testing"

	"github.com/mattduck/diffyduck/pkg/ticketdb"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Emptying a draft to delete a comment whose text changed elsewhere is
// refused, as a text edit would be.
func TestEmptyDraftDeleteRefusedWhenTextChangedElsewhere(t *testing.T) {
	dir := setupTestRepo(t)
	store := ticketdb.NewStore(dir)
	m, key := storedCommentModel(t, store, &ticketdb.Comment{Text: "old"}, "line 1", "line 2")
	id := m.comments[key][0].ID
	_, err := store.UpdateComment(id, func(c *ticketdb.Comment) error {
		c.Text = "new"
		return nil
	})
	require.NoError(t, err)

	editComment(&m, key, id, "")

	stored, err := store.ReadComment(id)
	require.NoError(t, err, "the comment changed elsewhere should not be deleted")
	assert.Equal(t, "new", stored.Text)
	assert.True(t, m.w().commentMode, "the draft should stay open")
	assert.NotEmpty(t, m.statusError)
}

// A comment already in a thread isn't added to it again.
func TestAppendCommentToThreadSkipsSameID(t *testing.T) {
	m := &Model{comments: make(map[commentKey][]*ticketdb.Comment)}
	key := commentKey{fileIndex: 0, newLineNum: 3}
	c := &ticketdb.Comment{ID: "1", Text: "x"}
	m.appendCommentToThread(key, c)
	m.appendCommentToThread(key, &ticketdb.Comment{ID: "1", Text: "x"})
	assert.Len(t, m.comments[key], 1)
}

// A header path git quoted is stored under its real name.
func TestCleanFilePathUnquotes(t *testing.T) {
	assert.Equal(t, "café.go", cleanFilePath(`"b/caf\303\251.go"`))
	assert.Equal(t, "src/a.go", cleanFilePath("b/src/a.go"))
}
