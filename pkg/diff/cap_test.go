package diff

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseLimitAndPreferring(t *testing.T) {
	var b strings.Builder
	for i := range MaxFiles + 5 {
		fmt.Fprintf(&b, "diff --git a/f%d b/f%d\n--- a/f%d\n+++ b/f%d\n@@ -1 +1 @@\n-a\n+b\n", i, i, i, i)
	}
	d, err := ParseLimit(b.String(), 0)
	require.NoError(t, err)
	require.Len(t, d.Files, MaxFiles+5)
	assert.Zero(t, d.TruncatedFileCount)

	// f0-f2 go first, then the end of the rest.
	early := func(f File) bool { return f.NewPath == "b/f0" || f.NewPath == "b/f1" || f.NewPath == "b/f2" }
	d, err = ParsePreferring(b.String(), MaxFiles, early)
	require.NoError(t, err)
	assert.Len(t, d.Files, MaxFiles)
	assert.Equal(t, 5, d.TruncatedFileCount)
	assert.Equal(t, "b/f3", d.Files[0].NewPath)
	assert.Equal(t, fmt.Sprintf("b/f%d", MaxFiles+2), d.Files[MaxFiles-1].NewPath)

	// With room left, the first of them are kept, in place.
	d, err = ParsePreferring(b.String(), 4, func(f File) bool { return f.NewPath != "b/f7" && f.NewPath != "b/f9" })
	require.NoError(t, err)
	assert.Equal(t, MaxFiles+1, d.TruncatedFileCount)
	var got []string
	for _, f := range d.Files {
		got = append(got, f.NewPath)
	}
	assert.Equal(t, []string{"b/f0", "b/f1", "b/f7", "b/f9"}, got)
}
