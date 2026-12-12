package content

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mattduck/diffyduck/pkg/git"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Lines read within the byte cap are all kept.
func TestReadLimitedLines_ByteCapKeepsCompleteLines(t *testing.T) {
	lines, truncated, err := ReadLimitedLinesWithLimits(strings.NewReader("a\nb\nc\n"), 10, 6)
	require.NoError(t, err)
	assert.False(t, truncated, "input of exactly the cap is not truncated")
	assert.Equal(t, []string{"a", "b", "c"}, lines)

	lines, truncated, err = ReadLimitedLinesWithLimits(strings.NewReader("a\nb\nc\nd\n"), 10, 6)
	require.NoError(t, err)
	assert.True(t, truncated)
	assert.Equal(t, []string{"a", "b", "c"}, lines)
}

// A symlink in the working tree reads as its target text, as git diffs it.
func TestFetcher_WorkingTreeSymlinkReadsLinkText(t *testing.T) {
	outside := t.TempDir()
	secret := filepath.Join(outside, "secret.txt")
	require.NoError(t, os.WriteFile(secret, []byte("not this\n"), 0o644))
	dir := t.TempDir()
	require.NoError(t, os.Symlink(secret, filepath.Join(dir, "config.go")))

	f := NewFetcher(&git.MockGit{}, ModeDiffUnstaged, "", "")
	f.WorkDir = dir

	got, err := f.GetNewContent("config.go")
	require.NoError(t, err)
	assert.Equal(t, secret, got)

	lines, _, err := f.GetNewContentLines("config.go")
	require.NoError(t, err)
	assert.Equal(t, []string{secret}, lines)
}
