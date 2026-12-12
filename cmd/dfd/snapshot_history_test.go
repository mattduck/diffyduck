package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mattduck/diffyduck/internal/tui"
	"github.com/mattduck/diffyduck/pkg/git"
	"github.com/mattduck/diffyduck/pkg/gitenv"
	"github.com/mattduck/diffyduck/pkg/sidebyside"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func runTestGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(gitenv.Strip(os.Environ()),
		"GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@test.com",
		"GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@test.com")
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "git %v: %s", args, out)
	return strings.TrimSpace(string(out))
}

func filePaths(c sidebyside.CommitSet) []string {
	var paths []string
	for _, f := range c.Files {
		paths = append(paths, f.OldPath+" -> "+f.NewPath)
	}
	return paths
}

// Reopening --snapshots must not show an unchanged untracked file as deleted:
// the startup timeline compares the way the in-app build does.
func TestBuildSnapshotHistory_UntrackedFileUnchanged(t *testing.T) {
	dir := t.TempDir()
	runTestGit(t, dir, "init")
	runTestGit(t, dir, "config", "user.name", "Test")
	runTestGit(t, dir, "config", "user.email", "test@test.com")
	require.NoError(t, os.WriteFile(filepath.Join(dir, "test.txt"), []byte("hello\n"), 0o644))
	runTestGit(t, dir, "add", "test.txt")
	runTestGit(t, dir, "commit", "--no-verify", "-m", "initial")
	base := runTestGit(t, dir, "rev-parse", "HEAD")
	require.NoError(t, os.WriteFile(filepath.Join(dir, "u.txt"), []byte("untracked\n"), 0o644))

	g := git.NewWithDir(dir)
	snap, err := g.CreateSnapshot(base, "dfd: s0")
	require.NoError(t, err)
	infos := []git.SnapshotInfo{{SHA: snap, Subject: "dfd: s0"}}

	// Nothing changed since the snapshot: no working tree entry, and the
	// untracked file is left out of base→S0 outside --all.
	commits, err := tui.BuildSnapshotHistory(g, infos, base, nil, false)
	require.NoError(t, err)
	for _, c := range commits {
		assert.NotEqual(t, "Working tree changes", c.Info.Subject, "files: %v", filePaths(c))
		assert.NotContains(t, strings.Join(filePaths(c), " "), "u.txt")
	}

	// With --all the untracked file is part of base→S0, and still unchanged.
	commits, err = tui.BuildSnapshotHistory(g, infos, base, nil, true)
	require.NoError(t, err)
	require.Len(t, commits, 1)
	assert.Contains(t, strings.Join(filePaths(commits[0]), " "), "u.txt")

	// A real change shows up, compared tree to tree.
	require.NoError(t, os.WriteFile(filepath.Join(dir, "test.txt"), []byte("changed\n"), 0o644))
	commits, err = tui.BuildSnapshotHistory(g, infos, base, nil, false)
	require.NoError(t, err)
	require.NotEmpty(t, commits)
	wt := commits[0]
	assert.Equal(t, "Working tree changes", wt.Info.Subject)
	assert.Equal(t, []string{"a/test.txt -> b/test.txt"}, filePaths(wt))
	assert.Equal(t, snap, wt.SnapshotOldRef)
	assert.NotEmpty(t, wt.SnapshotNewRef)
}

// newSnapshotRepo makes a repo with one commit holding test.txt, and a
// snapshot of that clean working tree.
func newSnapshotRepo(t *testing.T) (dir, base string, g git.Git, infos []git.SnapshotInfo) {
	t.Helper()
	dir = t.TempDir()
	runTestGit(t, dir, "init")
	runTestGit(t, dir, "config", "user.name", "Test")
	runTestGit(t, dir, "config", "user.email", "test@test.com")
	require.NoError(t, os.WriteFile(filepath.Join(dir, "test.txt"), []byte("hello\n"), 0o644))
	runTestGit(t, dir, "add", "test.txt")
	runTestGit(t, dir, "commit", "--no-verify", "-m", "initial")
	base = runTestGit(t, dir, "rev-parse", "HEAD")
	g = git.NewWithDir(dir)
	snap, err := g.CreateSnapshot(base, "dfd: s0")
	require.NoError(t, err)
	return dir, base, g, []git.SnapshotInfo{{SHA: snap, Subject: "dfd: s0"}}
}

func workingTreeEntry(t *testing.T, commits []sidebyside.CommitSet) sidebyside.CommitSet {
	t.Helper()
	require.NotEmpty(t, commits)
	require.Equal(t, "Working tree changes", commits[0].Info.Subject)
	return commits[0]
}

// More untracked files than the parser's file cap must not crowd a tracked
// edit out of the timeline: untracked paths are dropped before the diff.
func TestBuildSnapshotHistory_ManyUntrackedKeepTrackedEdit(t *testing.T) {
	dir, base, g, infos := newSnapshotRepo(t)
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "gen"), 0o755))
	for i := 0; i < 1100; i++ {
		require.NoError(t, os.WriteFile(filepath.Join(dir, "gen", fmt.Sprintf("u%04d.txt", i)), []byte("x\n"), 0o644))
	}
	require.NoError(t, os.WriteFile(filepath.Join(dir, "test.txt"), []byte("changed\n"), 0o644))

	commits, err := tui.BuildSnapshotHistory(g, infos, base, nil, false)
	require.NoError(t, err)
	assert.Equal(t, []string{"a/test.txt -> b/test.txt"}, filePaths(workingTreeEntry(t, commits)))
}

// Renaming a tracked file to a new, untracked name shows the deletion even
// when diff.renames would pair the two.
func TestBuildSnapshotHistory_RenameToUntrackedShowsDeletion(t *testing.T) {
	dir, base, g, infos := newSnapshotRepo(t)
	runTestGit(t, dir, "config", "diff.renames", "true")
	require.NoError(t, os.Rename(filepath.Join(dir, "test.txt"), filepath.Join(dir, "moved.txt")))

	commits, err := tui.BuildSnapshotHistory(g, infos, base, nil, false)
	require.NoError(t, err)
	paths := strings.Join(filePaths(workingTreeEntry(t, commits)), " ")
	assert.Contains(t, paths, "a/test.txt")
	assert.NotContains(t, paths, "moved.txt")
}

// An untracked name git quotes (core.quotePath) is still left out.
func TestBuildSnapshotHistory_QuotedUntrackedName(t *testing.T) {
	dir, base, g, infos := newSnapshotRepo(t)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "café.txt"), []byte("x\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "test.txt"), []byte("changed\n"), 0o644))

	commits, err := tui.BuildSnapshotHistory(g, infos, base, nil, false)
	require.NoError(t, err)
	assert.Equal(t, []string{"a/test.txt -> b/test.txt"}, filePaths(workingTreeEntry(t, commits)))
}

// When the temporary working tree snapshot can't be made, the history is
// still returned and the caller is told the working tree changes are
// missing, rather than the timeline silently looking current.
func TestBuildSnapshotHistory_TempSnapshotFailureWarns(t *testing.T) {
	dir, base, g, infos := newSnapshotRepo(t)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "test.txt"), []byte("snapped\n"), 0o644))
	s1, err := g.CreateSnapshot(infos[0].SHA, "dfd: s1")
	require.NoError(t, err)
	infos = append(infos, git.SnapshotInfo{SHA: s1, Subject: "dfd: s1"})
	require.NoError(t, os.WriteFile(filepath.Join(dir, "test.txt"), []byte("changed\n"), 0o644))
	t.Setenv("TMPDIR", filepath.Join(dir, "missing"))

	commits, err := tui.BuildSnapshotHistory(g, infos, base, nil, false)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "working tree changes not shown")
	require.Len(t, commits, 1, "the s0→s1 entry is kept")
	assert.Equal(t, s1, commits[0].SnapshotNewRef)
}
