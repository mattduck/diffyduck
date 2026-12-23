package main

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/mattduck/diffyduck/pkg/config"
	"github.com/mattduck/diffyduck/pkg/diff"
	"github.com/mattduck/diffyduck/pkg/git"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func writeUntracked(t *testing.T, dir, sub string, n int) {
	t.Helper()
	runTestGit(t, dir, "config", "core.excludesFile", os.DevNull) // not the developer's own ignores
	require.NoError(t, os.MkdirAll(filepath.Join(dir, sub), 0o755))
	for i := range n {
		require.NoError(t, os.WriteFile(filepath.Join(dir, sub, fmt.Sprintf("f%04d.txt", i)), []byte("x\n"), 0o644))
	}
}

func TestParseArgs_IncludeSkipped(t *testing.T) {
	for _, ok := range [][]string{{"status", "--include-skipped"}, {"diff", "--all", "--include-skipped"}, {"diff", "--include-skipped", "-a", "main"}} {
		args, err := parseArgs(ok)
		require.NoError(t, err, ok)
		assert.True(t, args.includeSkipped)
	}
	for _, bad := range [][]string{{"diff", "--include-skipped"}, {"log", "--include-skipped"}, {"show", "--include-skipped"}} {
		_, err := parseArgs(bad)
		assert.ErrorContains(t, err, "--include-skipped", bad)
	}
}

func TestUntrackedPolicy(t *testing.T) {
	zero, mb := 0, 3
	p, err := untrackedPolicy(config.FeaturesConfig{UntrackedSkipDirs: []string{"gen"}, UntrackedMaxFiles: &zero, UntrackedMaxMB: &mb}, false)
	require.NoError(t, err)
	assert.Contains(t, p.Dirs, "node_modules")
	assert.Contains(t, p.Dirs, "gen")
	assert.Zero(t, p.MaxFiles)
	assert.Equal(t, int64(3<<20), p.MaxBytes)

	_, err = untrackedPolicy(config.FeaturesConfig{UntrackedSkipDirs: []string{"[x"}}, false)
	assert.ErrorContains(t, err, "untracked_skip_dirs")
}

// Both listing modes say what was skipped, even when nothing else changed,
// and --include-skipped shows it.
func TestRunStatus_SkippedNotices(t *testing.T) {
	dir := newR7Repo(t)
	writeUntracked(t, dir, "node_modules", 3)
	writeUntracked(t, dir, "tmp/big", 501)
	chdirClean(t, dir)
	policy, err := untrackedPolicy(config.FeaturesConfig{}, false)
	require.NoError(t, err)

	for _, mode := range []string{"all", "normal"} {
		out := captureStdout(func() { err = runStatus(mode, 0, false, policy) })
		require.NoError(t, err)
		assert.Contains(t, out, "node_modules/ (3 untracked files skipped)", mode)
		assert.Contains(t, out, "tmp/big/ (501 untracked files skipped)", mode)
		assert.Contains(t, out, "--include-skipped", mode)
		assert.NotContains(t, out, "No changes", mode)
	}

	all, err := untrackedPolicy(config.FeaturesConfig{}, true)
	require.NoError(t, err)
	out := captureStdout(func() { err = runStatus("normal", 0, false, all) })
	require.NoError(t, err)
	assert.Contains(t, out, "node_modules/f0002.txt")
	assert.NotContains(t, out, "skipped")
}

// Over the file limit, diff --all keeps the tracked change and drops new
// untracked files, though git lists the tracked one last.
func TestGetDiffAll_CapKeepsTracked(t *testing.T) {
	dir := newR7Repo(t)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "zz.txt"), []byte("1\n"), 0o644))
	runTestGit(t, dir, "add", "zz.txt")
	runTestGit(t, dir, "-c", "commit.gpgsign=false", "commit", "-q", "-m", "zz")
	require.NoError(t, os.WriteFile(filepath.Join(dir, "zz.txt"), []byte("2\n"), 0o644))
	writeUntracked(t, dir, "new", diff.MaxFiles+10)
	writeUntracked(t, dir, "venv", 2)
	all, err := untrackedPolicy(config.FeaturesConfig{UntrackedMaxFiles: new(int)}, false)
	require.NoError(t, err)

	d, skipped, err := getDiffAll(git.NewWithDir(dir), "HEAD", nil, nil, all)
	require.NoError(t, err)
	assert.Len(t, d.Files, diff.MaxFiles)
	assert.Equal(t, 11, d.TruncatedFileCount)
	assert.Equal(t, "b/zz.txt", d.Files[diff.MaxFiles-1].NewPath)
	assert.Equal(t, []string{"venv/ (2 untracked files skipped)"}, skipped)
}

// With nothing but skipped files, diff --all still returns the notices, for
// the reload as well as the first load.
func TestFetchDiffCommits_OnlySkipped(t *testing.T) {
	dir := newR7Repo(t)
	writeUntracked(t, dir, "node_modules", 3)
	args, err := parseArgs([]string{"diff", "--all"})
	require.NoError(t, err)
	args.untracked, err = untrackedPolicy(config.FeaturesConfig{}, false)
	require.NoError(t, err)

	commits, _, _, _, err := fetchDiffCommits(git.NewWithDir(dir), args, nil, false)
	require.NoError(t, err)
	require.Len(t, commits, 1)
	assert.Empty(t, commits[0].Files)
	assert.Equal(t, "node_modules/ (3 untracked files skipped)", skippedSummary(commits))
}
