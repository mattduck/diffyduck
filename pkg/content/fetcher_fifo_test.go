//go:build unix

package content

import (
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/mattduck/diffyduck/pkg/git"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A FIFO in the working tree is an error, not a read that blocks.
func TestFetcher_WorkingTreeFIFOIsAnError(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, syscall.Mkfifo(filepath.Join(dir, "pipe"), 0o644))
	f := NewFetcher(&git.MockGit{}, ModeDiffUnstaged, "", "")
	f.WorkDir = dir

	done := make(chan error, 2)
	go func() {
		_, err := f.GetNewContent("pipe")
		done <- err
		_, _, err = f.GetNewContentLines("pipe")
		done <- err
	}()
	for i := 0; i < 2; i++ {
		select {
		case err := <-done:
			assert.ErrorContains(t, err, "not a regular file")
		case <-time.After(5 * time.Second):
			t.Fatal("reading a FIFO blocked")
		}
	}
}
