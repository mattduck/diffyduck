//go:build unix

package git

import (
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/mattduck/diffyduck/pkg/gitenv"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// An untracked symlink to a FIFO is diffed as its link text: git diff
// --no-index would follow it and block reading the pipe.
func TestRealGit_DiffUntracked_SymlinkToFIFO(t *testing.T) {
	dir := initRepo(t)
	commitFile(t, dir, "a.txt", "a\n", "A")
	fifo := filepath.Join(t.TempDir(), "p")
	require.NoError(t, syscall.Mkfifo(fifo, 0o644))
	require.NoError(t, os.Symlink(fifo, filepath.Join(dir, "link")))

	type result struct {
		out string
		err error
	}
	done := make(chan result, 1)
	go func() {
		out, err := NewWithDir(dir).DiffUntracked([]string{"link"})
		done <- result{out, err}
	}()
	select {
	case r := <-done:
		require.NoError(t, r.err)
		assert.Contains(t, r.out, "new file mode 120000")
		assert.Contains(t, r.out, "+"+fifo+"\n")
	case <-time.After(10 * time.Second):
		// Unblock git so the test process can exit.
		if f, err := os.OpenFile(fifo, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
			f.Close()
		}
		t.Fatal("DiffUntracked blocked on a symlink to a FIFO")
	}
}

// The symlink diff matches git's own for a symlink git can read safely, from
// a subdirectory and with a name git quotes.
func TestRealGit_DiffUntracked_SymlinkMatchesGit(t *testing.T) {
	dir := initRepo(t)
	// git's own output is compared byte for byte, and git diff quotes every
	// non-ASCII byte as core.quotePath=true (git's default) does.
	runGit(t, dir, "config", "core.quotePath", "true")
	commitFile(t, dir, "a.txt", "a\n", "A")
	sub := filepath.Join(dir, "sub")
	require.NoError(t, os.Mkdir(sub, 0o755))
	for _, name := range []string{"sub/link", "sub/lé \"q\"\tx"} {
		require.NoError(t, os.Symlink("../a.txt", filepath.Join(dir, name)))
		cmd := exec.Command("git", "diff", "--no-index", "--", "/dev/null", name)
		cmd.Dir = dir
		cmd.Env = gitenv.Strip(os.Environ())
		want, _ := cmd.Output() // exit 1: the files differ
		require.Contains(t, string(want), "120000", name)

		got, err := NewWithDir(sub).DiffUntracked([]string{name})
		require.NoError(t, err)
		assert.Equal(t, string(want), got, name)
	}
}

// A link text holding newlines is diffed as that many lines, as git diffs a
// blob: a two-line hunk, and the no-newline marker only when the text does
// not end in one.
func TestRealGit_DiffUntracked_SymlinkMultiLineTarget(t *testing.T) {
	dir := initRepo(t)
	commitFile(t, dir, "a.txt", "a\n", "A")
	require.NoError(t, os.Symlink("x\ny", filepath.Join(dir, "two")))
	require.NoError(t, os.Symlink("x\n", filepath.Join(dir, "one")))
	g := NewWithDir(dir)

	got, err := g.DiffUntracked([]string{"two"})
	require.NoError(t, err)
	assert.Contains(t, got, "@@ -0,0 +1,2 @@\n+x\n+y\n\\ No newline at end of file\n")

	got, err = g.DiffUntracked([]string{"one"})
	require.NoError(t, err)
	assert.Contains(t, got, "@@ -0,0 +1 @@\n+x\n")
	assert.NotContains(t, got, "No newline")
}
