package git

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// An inherited GIT_COMMON_DIR (a linked worktree, a hook) must not redirect a
// command pinned to a directory: refs would be read from, and written to, the
// other repository.
func TestNewWithDirIgnoresInheritedCommonDir(t *testing.T) {
	other := t.TempDir()
	runGit(t, other, "init", "-b", "master")
	runGit(t, other, "config", "user.email", "test@test.com")
	runGit(t, other, "config", "user.name", "Test")
	writeFile(t, other, "f.txt", "other\n")
	runGit(t, other, "add", "f.txt")
	runGit(t, other, "commit", "-m", "other")
	runGit(t, other, "branch", "only-in-other")

	dir := t.TempDir()
	runGit(t, dir, "init", "-b", "master")
	runGit(t, dir, "config", "user.email", "test@test.com")
	runGit(t, dir, "config", "user.name", "Test")
	writeFile(t, dir, "f.txt", "mine\n")
	runGit(t, dir, "add", "f.txt")
	runGit(t, dir, "commit", "-m", "mine")

	t.Setenv("GIT_COMMON_DIR", filepath.Join(other, ".git"))
	branches, err := NewWithDir(dir).LocalBranches()
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range branches {
		if b.Name == "only-in-other" {
			t.Fatalf("LocalBranches listed the GIT_COMMON_DIR repo's branches: %v", branches)
		}
	}
}

// Without a Dir, adding GIT_INDEX_FILE must keep the inherited environment.
// An Env of just that one variable loses HOME and XDG_CONFIG_HOME, so
// `add -A` in CreateSnapshot would ignore the user's global excludes.
func TestCommandWithEnvKeepsInheritedEnvWithoutDir(t *testing.T) {
	t.Setenv("DFD_TEST_SENTINEL", "1")
	cmd := New().commandWithEnv([]string{"GIT_INDEX_FILE=/tmp/idx"}, "status")
	if !slices.Contains(cmd.Env, "DFD_TEST_SENTINEL=1") {
		t.Errorf("commandWithEnv dropped the inherited environment (%d entries)", len(cmd.Env))
	}
	if home := os.Getenv("HOME"); home != "" && !slices.Contains(cmd.Env, "HOME="+home) {
		t.Errorf("commandWithEnv dropped HOME")
	}
	if !slices.Contains(cmd.Env, "GIT_INDEX_FILE=/tmp/idx") {
		t.Errorf("commandWithEnv lost the GIT_INDEX_FILE override")
	}
}
