package diff

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Inside a hunk, an added "++ x" (written "+++ x") and a removed "-- y"
// (written "--- y") are content, not file headers (RVW 1797157743154).
func TestParse_HeaderLikeLinesInHunkAreContent(t *testing.T) {
	input := "diff --git a/f.go b/f.go\n--- a/f.go\n+++ b/f.go\n@@ -1,2 +1,2 @@\n ctx\n--- y\n+++ literal\n"
	d, err := Parse(input)
	require.NoError(t, err)
	require.Len(t, d.Files, 1)
	f := d.Files[0]
	assert.Equal(t, "b/f.go", f.NewPath)
	assert.Equal(t, "a/f.go", f.OldPath)
	assert.Equal(t, 1, f.TotalAdded)
	assert.Equal(t, 1, f.TotalRemoved)
	require.Len(t, f.Hunks, 1)
	assert.Len(t, f.Hunks[0].Lines, 3)
}

// Once a hunk's counts are used up, the next file's headers are read again,
// also in a standard unified diff with no "diff --git" line.
func TestParse_HeadersAfterHunkStillRead(t *testing.T) {
	input := "--- a/x\n+++ b/x\n@@ -1 +1 @@\n-a\n+b\n--- a/y\n+++ b/y\n@@ -1 +1 @@\n-c\n+d\n"
	d, err := Parse(input)
	require.NoError(t, err)
	require.Len(t, d.Files, 2)
	assert.Equal(t, "b/y", d.Files[1].NewPath)
}

// Git ends a header path holding a space with a tab (RVW 1797157255616).
func TestParse_HeaderPathWithSpaceDropsTab(t *testing.T) {
	input := "diff --git a/two words.go b/two words.go\n--- a/two words.go\t\n+++ b/two words.go\t\n@@ -1 +1 @@\n-a\n+b\n"
	d, err := Parse(input)
	require.NoError(t, err)
	require.Len(t, d.Files, 1)
	assert.Equal(t, "a/two words.go", d.Files[0].OldPath)
	assert.Equal(t, "b/two words.go", d.Files[0].NewPath)
}
