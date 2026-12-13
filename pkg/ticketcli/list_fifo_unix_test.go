//go:build unix

package ticketcli

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/mattduck/diffyduck/pkg/gitenv"
)

// A comment-store error reaches the caller when the worktree holds a tracked
// symlink to a FIFO: the marker scan, which gatherRows always waits for,
// skips the FIFO instead of blocking on it (RVW 1797070867841).
func TestGatherRows_StoreErrorWithFIFOSymlink(t *testing.T) {
	dir := setupCwdRepo(t)
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	if err := syscall.Mkfifo(filepath.Join(dir, "pipe"), 0o644); err != nil {
		t.Skip("mkfifo:", err)
	}
	if err := os.Symlink("pipe", filepath.Join(dir, "stream.go")); err != nil {
		t.Fatal(err)
	}
	cliGit(t, dir, "add", "stream.go")
	cliGit(t, dir, "commit", "-qm", "link")
	// refs/dfd/comments at a commit whose tree has no index blob.
	cmd := exec.Command("git", "commit-tree", "4b825dc642cb6eb9a060e54bf8d69288fbee4904", "-m", "bad")
	cmd.Dir = dir
	cmd.Env = append(gitenv.Strip(os.Environ()),
		"GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@test.com",
		"GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@test.com")
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	cliGit(t, dir, "update-ref", "refs/dfd/comments", strings.TrimSpace(string(out)))

	done := make(chan error, 1)
	go func() {
		_, err := gatherRows(ListOptions{Store: StoreAll}, gatherTickets, gatherMarkers)
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("gatherRows hid the comment-store error")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("gatherRows blocked on the FIFO")
	}
}
