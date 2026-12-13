//go:build unix

package status

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A tracked symlink reads as its target text, as git diffs it, so one that
// points at a FIFO can't block dfd status -S (RVW 1797097764974). A FIFO named
// directly is an error, not a read that blocks.
func TestReadWorkingFile_SymlinkAndFIFO(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, syscall.Mkfifo(filepath.Join(dir, "pipe"), 0o644))
	require.NoError(t, os.Symlink("pipe", filepath.Join(dir, "link.go")))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "a.go"), []byte("package a\n"), 0o644))
	read := ReadWorkingFile(dir)

	type result struct {
		s   string
		err error
	}
	done := make(chan result, 3)
	go func() {
		for _, p := range []string{"link.go", "pipe", "a.go"} {
			s, err := read(p)
			done <- result{s, err}
		}
	}()
	var got []result
	for range 3 {
		select {
		case r := <-done:
			got = append(got, r)
		case <-time.After(5 * time.Second):
			t.Fatal("reading a FIFO blocked")
		}
	}
	assert.Equal(t, result{"pipe", nil}, got[0])
	assert.ErrorContains(t, got[1].err, "not a regular file")
	assert.Equal(t, result{"package a\n", nil}, got[2])
}
