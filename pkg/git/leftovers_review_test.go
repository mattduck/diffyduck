package git

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// An inherited GIT_LITERAL_PATHSPECS=1 doesn't make ":/" a filename, so
// untracked files are still listed and diffed (RVW 1797157254921).
func TestRealGit_UntrackedUnderLiteralEnv(t *testing.T) {
	dir := initRepo(t)
	commitFile(t, dir, "a.go", "a\n", "A")
	writeFile(t, dir, "new.go", "n\n")
	t.Setenv("GIT_LITERAL_PATHSPECS", "1")

	g := NewWithDir(dir)
	untracked, err := g.ListUntrackedFiles()
	require.NoError(t, err)
	assert.Equal(t, []string{"new.go"}, untracked)
	out, err := g.DiffWithUntracked("HEAD", untracked)
	require.NoError(t, err)
	assert.Contains(t, out, "+n")
}

// A record marker straight after a record's last metadata field (only a NUL
// inside a patch can put one there) doesn't panic (RVW 1797157680326).
func TestParseRecords_AdjacentMarkerNoPanic(t *testing.T) {
	fields := []string{"", recordMarker, "sha", "a", "e", "d", "s", "b", "r", "", recordMarker, "sha2", "a", "e", "d", "s", "b", "r", ""}
	assert.NotPanics(t, func() { parseRecords(strings.Join(fields, "\x00")) })
}
