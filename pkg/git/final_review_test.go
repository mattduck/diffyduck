package git

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// An untracked file named "-" is diffed with its contents, not stdin's.
func TestRealGit_DiffUntracked_Dash(t *testing.T) {
	dir := initRepo(t)
	commitFile(t, dir, "a.txt", "a\n", "A")
	writeFile(t, dir, "-", "hello\n")
	out, err := NewWithDir(dir).DiffUntracked([]string{"-"})
	require.NoError(t, err)
	assert.Contains(t, out, "+hello")
}
