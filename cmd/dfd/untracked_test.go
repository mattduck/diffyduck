package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mattduck/diffyduck/pkg/config"
	"github.com/mattduck/diffyduck/pkg/diff"
	"github.com/mattduck/diffyduck/pkg/git"
	"github.com/mattduck/diffyduck/pkg/sidebyside"
	"github.com/mattduck/diffyduck/pkg/untracked"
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

	// Nor do the prefixes git is set to use change what is dropped.
	for _, setting := range []string{"diff.mnemonicPrefix", "diff.noprefix"} {
		runTestGit(t, dir, "config", setting, "true")
		d, _, err = getDiffAll(git.NewWithDir(dir), "HEAD", nil, nil, all)
		require.NoError(t, err)
		assert.Equal(t, 11, d.TruncatedFileCount, setting)
		assert.Equal(t, "b/zz.txt", d.Files[diff.MaxFiles-1].NewPath, setting)
		runTestGit(t, dir, "config", "--unset", setting)
	}

	// Below the root with diff.relative, the diff's paths lack the directory.
	runTestGit(t, dir, "config", "diff.relative", "true")
	require.NoError(t, os.WriteFile(filepath.Join(dir, "new", "zz.txt"), []byte("1\n"), 0o644))
	runTestGit(t, dir, "add", "new/zz.txt")
	runTestGit(t, dir, "-c", "commit.gpgsign=false", "commit", "-q", "-m", "new/zz")
	require.NoError(t, os.WriteFile(filepath.Join(dir, "new", "zz.txt"), []byte("2\n"), 0o644))
	d, skipped, err = getDiffAll(git.NewWithDir(filepath.Join(dir, "new")), "HEAD", nil, nil, all)
	require.NoError(t, err)
	assert.Equal(t, 11, d.TruncatedFileCount)
	assert.Equal(t, "b/zz.txt", d.Files[diff.MaxFiles-1].NewPath)
	assert.Empty(t, skipped)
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

// A nested repository has no diff, so status names it.
func TestRunStatus_NestedRepoListed(t *testing.T) {
	dir := newR7Repo(t)
	nested := filepath.Join(dir, "node_modules", "nested")
	require.NoError(t, os.MkdirAll(nested, 0o755))
	runTestGit(t, nested, "init", "-q")
	runTestGit(t, nested, "-c", "user.email=t@t.com", "-c", "user.name=T", "-c", "commit.gpgsign=false", "commit", "-q", "--allow-empty", "-m", "N")
	chdirClean(t, dir)

	var err error
	out := captureStdout(func() { err = runStatus("all", 0, false, untracked.Policy{}) })
	require.NoError(t, err)
	assert.Contains(t, out, "node_modules/nested/")
	assert.NotContains(t, out, "No changes")
}

// More content than one batch still lists every file, in order.
func TestRunStatus_UntrackedInBatches(t *testing.T) {
	dir := newR7Repo(t)
	writeUntracked(t, dir, "d", 0)
	line := strings.Repeat("x", 1023) + "\n"
	for i := range 3 {
		require.NoError(t, os.WriteFile(filepath.Join(dir, "d", fmt.Sprintf("f%d", i)), []byte(strings.Repeat(line, 5<<10)), 0o644))
	}
	chdirClean(t, dir)

	var err error
	out := captureStdout(func() { err = runStatus("all", 0, false, untracked.Policy{}) })
	require.NoError(t, err)
	assert.Regexp(t, `(?s)f0.*f1.*f2.*3 files.*\+15360`, out)
}

// A setting only diff --all and status use doesn't stop the command that
// would fix it.
func TestRun_BadSkipPatternLeavesConfigUsable(t *testing.T) {
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", home)
	path := config.Path()
	require.True(t, strings.HasPrefix(path, home), path)
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, []byte("[features]\nuntracked_skip_dirs = [\"[x\"]\n"), 0o644))
	chdirClean(t, newR7Repo(t))
	args := os.Args
	t.Cleanup(func() { os.Args = args })

	os.Args = []string{"dfd", "config", "--path"}
	var err error
	out := captureStdout(func() { err = run() })
	require.NoError(t, err)
	assert.Contains(t, out, path)

	os.Args = []string{"dfd", "status"}
	captureStdout(func() { err = run() })
	assert.ErrorContains(t, err, "untracked_skip_dirs")
}

// With only skipped files to report, a snapshot history that can't be read
// is still reported.
func TestRun_OnlySkippedKeepsSnapshotWarning(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	dir := newR7Repo(t)
	writeUntracked(t, dir, "node_modules", 1)
	g := git.NewWithDir(dir)
	head, err := g.RevParse("HEAD")
	require.NoError(t, err)
	branch, err := g.CurrentBranch()
	require.NoError(t, err)
	ref := filepath.Join(dir, ".git", "refs", "dfd", "snapshots", branch, strings.TrimSpace(head))
	require.NoError(t, os.MkdirAll(filepath.Dir(ref), 0o755))
	require.NoError(t, os.WriteFile(ref, []byte(strings.Repeat("1", 40)+"\n"), 0o644))
	chdirClean(t, dir)
	args, stderr := os.Args, os.Stderr
	t.Cleanup(func() { os.Args, os.Stderr = args, stderr })
	errFile, err := os.Create(filepath.Join(t.TempDir(), "stderr"))
	require.NoError(t, err)
	defer errFile.Close()

	os.Args, os.Stderr = []string{"dfd", "diff", "--all", "--snapshots"}, errFile
	out := captureStdout(func() { err = run() })
	require.NoError(t, err)
	assert.Contains(t, out, "No other changes")
	got, err := os.ReadFile(errFile.Name())
	require.NoError(t, err)
	assert.Contains(t, string(got), "reading snapshot history failed")
	assert.Contains(t, string(got), "node_modules/ (1 untracked file skipped)")
}

// Notices alone are printed without the TUI, unless it has a snapshot to
// take or to show.
func TestOnlySkippedToShow(t *testing.T) {
	skipped := []sidebyside.CommitSet{{SkippedNotices: []string{"node_modules/ (3 untracked files skipped)"}}}
	changed := []sidebyside.CommitSet{{Files: make([]sidebyside.FilePair, 1)}}
	assert.True(t, onlySkippedToShow(skipped, nil, false))
	assert.False(t, onlySkippedToShow(skipped, nil, true), "the first snapshot is still to be taken")
	assert.False(t, onlySkippedToShow(skipped, changed, false), "there is snapshot history to show")
	assert.False(t, onlySkippedToShow(changed, nil, false))
}
