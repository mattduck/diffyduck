package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/mattduck/diffyduck/pkg/git"
	"github.com/mattduck/diffyduck/pkg/gitenv"
	"github.com/mattduck/diffyduck/pkg/untracked"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// newR7Repo makes a repo with a.txt committed on main and returns its path.
func newR7Repo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	runTestGit(t, dir, "init", "-q", "-b", "main")
	require.NoError(t, os.WriteFile(filepath.Join(dir, "a.txt"), []byte("a\n"), 0o644))
	runTestGit(t, dir, "add", "a.txt")
	runTestGit(t, dir, "-c", "commit.gpgsign=false", "commit", "-q", "-m", "A")
	return dir
}

// chdirClean runs the rest of the test from dir with no repo-location git
// variables inherited, so git.New() (no Dir) finds dir's repo and nothing else.
func chdirClean(t *testing.T, dir string) {
	t.Helper()
	for _, v := range gitenv.RepoVars {
		t.Setenv(v, "")
		require.NoError(t, os.Unsetenv(v))
	}
	t.Chdir(dir)
}

func TestParseArgs_AllWithTwoRefs(t *testing.T) {
	_, err := parseArgs([]string{"diff", "--all", "main", "topic"})
	assert.ErrorContains(t, err, "--all compares one ref")
	_, err = parseArgs([]string{"diff", "--all", "main"})
	assert.NoError(t, err)
}

// diff --all <ref> compares the working tree with that ref, not HEAD.
func TestFetchDiffCommits_AllModeUsesRef(t *testing.T) {
	dir := newR7Repo(t)
	runTestGit(t, dir, "checkout", "-q", "-b", "feature")
	require.NoError(t, os.WriteFile(filepath.Join(dir, "b.txt"), []byte("b\n"), 0o644))
	runTestGit(t, dir, "add", "b.txt")
	runTestGit(t, dir, "-c", "commit.gpgsign=false", "commit", "-q", "-m", "B")

	args, err := parseArgs([]string{"diff", "--all", "main"})
	require.NoError(t, err)
	commits, _, ref1, _, err := fetchDiffCommits(git.NewWithDir(dir), args, nil, false)
	require.NoError(t, err)
	assert.Equal(t, "main", ref1)
	require.Len(t, commits, 1)
	require.Len(t, commits[0].Files, 1, "%v", filePaths(commits[0]))
	assert.Contains(t, commits[0].Files[0].NewPath, "b.txt")
}

// dfd status reports a git failure instead of "No changes".
func TestRunStatus_GitErrorIsAnError(t *testing.T) {
	dir := newR7Repo(t)
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".git", "index"), []byte("DIRC"), 0o644))
	chdirClean(t, dir)

	var err error
	out := captureStdout(func() { err = runStatus("all", 0, false, untracked.Policy{}) })
	assert.Error(t, err)
	assert.NotContains(t, out, "No changes")
}

// Run from a subdirectory, status still shows untracked files anywhere in the
// repo, found from the repo root.
func TestRunStatus_FromSubdirectoryShowsUntracked(t *testing.T) {
	dir := newR7Repo(t)
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "sub"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "root-new.txt"), []byte("x\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "sub", "nested-new.txt"), []byte("y\n"), 0o644))
	chdirClean(t, filepath.Join(dir, "sub"))

	var err error
	out := captureStdout(func() { err = runStatus("all", 0, false, untracked.Policy{}) })
	require.NoError(t, err)
	assert.Contains(t, out, "root-new.txt")
	assert.Contains(t, out, "nested-new.txt")
}

// --all with an A..B range is refused, not run as a two-commit diff.
func TestParseArgs_AllWithRange(t *testing.T) {
	_, err := parseArgs([]string{"diff", "--all", "main..topic"})
	assert.ErrorContains(t, err, "not a range")
}

// An overflowing --since is refused even in a repo with no branches yet.
func TestRunBranches_SinceOverflowUnbornRepo(t *testing.T) {
	dir := t.TempDir()
	runTestGit(t, dir, "init", "-q", "-b", "main")
	chdirClean(t, dir)

	var err error
	captureStdout(func() { err = runBranches(false, "586y") })
	assert.ErrorContains(t, err, "too large")
}

// With diff.relative set, status run from a subdirectory still reads the
// changed file at its repo path, so its new symbols are shown.
func TestRunStatus_DiffRelativeFromSubdirectory(t *testing.T) {
	dir := newR7Repo(t)
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "sub"), 0o755))
	goFile := filepath.Join(dir, "sub", "a.go")
	require.NoError(t, os.WriteFile(goFile, []byte("package sub\n\nfunc Old() {}\n"), 0o644))
	runTestGit(t, dir, "add", "sub/a.go")
	runTestGit(t, dir, "-c", "commit.gpgsign=false", "commit", "-q", "-m", "go")
	runTestGit(t, dir, "config", "diff.relative", "true")
	require.NoError(t, os.WriteFile(goFile, []byte("package sub\n\nfunc Old() {}\n\nfunc AddedHere() {}\n"), 0o644))
	chdirClean(t, filepath.Join(dir, "sub"))

	var err error
	out := captureStdout(func() { err = runStatus("all", 10, false, untracked.Policy{}) })
	require.NoError(t, err)
	assert.Contains(t, out, "AddedHere")
}
