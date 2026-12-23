package git

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mattduck/diffyduck/pkg/untracked"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// diffAll is DiffWithUntracked with every untracked file the pathspec selects.
func diffAll(g *RealGit, baseRef string, pathspec ...string) (string, error) {
	l, err := g.UntrackedFiles(untracked.Policy{}, baseRef, pathspec...)
	if err != nil {
		return "", err
	}
	return g.DiffWithUntracked(baseRef, l.Files, pathspec...)
}

// plainRepo is initRepo without the developer's own ignore patterns.
func plainRepo(t *testing.T) string {
	t.Helper()
	dir := initRepo(t)
	runGit(t, dir, "config", "core.excludesFile", os.DevNull)
	return dir
}

func writeNested(t *testing.T, dir, name, body string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755))
	writeFile(t, dir, name, body)
}

// gitDirFiles lists every file in the git dir, for checking none is left.
func gitDirFiles(t *testing.T, dir string) []string {
	t.Helper()
	var files []string
	require.NoError(t, filepath.WalkDir(filepath.Join(dir, ".git"), func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			files = append(files, p)
		}
		return err
	}))
	return files
}

func defaultPolicy(t *testing.T, maxFiles int) untracked.Policy {
	t.Helper()
	p, err := untracked.New(nil, maxFiles, untracked.DefaultMaxMB)
	require.NoError(t, err)
	return p
}

// Diffing untracked files, with a nested repository among them, leaves the
// index and the git dir as they were, split index or not.
func TestRealGit_UntrackedDiffsLeaveNothingBehind(t *testing.T) {
	for _, split := range []string{"false", "true"} {
		t.Run("splitIndex="+split, func(t *testing.T) {
			dir := plainRepo(t)
			commitFile(t, dir, "a.txt", "a\n", "A")
			runGit(t, dir, "config", "core.splitIndex", split)
			if split == "true" {
				runGit(t, dir, "update-index", "--split-index")
				shared, err := filepath.Glob(filepath.Join(dir, ".git", "sharedindex.*"))
				require.NoError(t, err)
				require.NotEmpty(t, shared)
			}
			writeFile(t, dir, "new.txt", "n\n")
			writeFile(t, dir, "empty", "")
			nested := filepath.Join(dir, "nested")
			require.NoError(t, os.Mkdir(nested, 0o755))
			runGit(t, nested, "init", "-q")
			commitFile(t, nested, "n.txt", "n\n", "N")
			before := gitDirFiles(t, dir)
			index, err := os.ReadFile(filepath.Join(dir, ".git", "index"))
			require.NoError(t, err)

			g := NewWithDir(dir)
			l, err := g.UntrackedFiles(untracked.Policy{}, "")
			require.NoError(t, err)
			assert.Equal(t, []string{"empty", "nested/", "new.txt"}, l.Files)

			out, err := g.DiffUntracked(l.Files)
			require.NoError(t, err)
			assert.Contains(t, out, "+++ b/new.txt")
			assert.Contains(t, out, "diff --git a/empty b/empty\nnew file mode 100644")
			assert.NotContains(t, out, "nested")

			out, err = g.DiffWithUntracked("HEAD", l.Files)
			require.NoError(t, err)
			assert.Contains(t, out, "+++ b/new.txt")
			assert.Contains(t, out, "diff --git a/empty b/empty\nnew file mode 100644")
			assert.Contains(t, out, "+Subproject commit ")

			assert.Equal(t, before, gitDirFiles(t, dir))
			after, err := os.ReadFile(filepath.Join(dir, ".git", "index"))
			require.NoError(t, err)
			assert.Equal(t, index, after)
		})
	}
}

// An untracked directory in place of a tracked file, and the reverse.
func TestRealGit_DiffWithUntracked_FileAndDirectorySwap(t *testing.T) {
	dir := plainRepo(t)
	commitFile(t, dir, "f", "f\n", "F")
	require.NoError(t, os.Mkdir(filepath.Join(dir, "d"), 0o755))
	commitFile(t, dir, "d/x", "x\n", "D")
	require.NoError(t, os.Remove(filepath.Join(dir, "f")))
	require.NoError(t, os.RemoveAll(filepath.Join(dir, "d")))
	writeNested(t, dir, "f/new", "new\n")
	writeFile(t, dir, "d", "file\n")

	out, err := diffAll(NewWithDir(dir), "HEAD")
	require.NoError(t, err)
	assert.Contains(t, out, "+++ b/f/new")
	assert.Contains(t, out, "+++ b/d\n")
	assert.Contains(t, out, "--- a/d/x")
	assert.Contains(t, out, "--- a/f\n")
}

func TestRealGit_DiffUntracked_UnreadableNamesFile(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root reads every file")
	}
	dir := plainRepo(t)
	commitFile(t, dir, "a.txt", "a\n", "A")
	writeFile(t, dir, "secret", "s\n")
	require.NoError(t, os.Chmod(filepath.Join(dir, "secret"), 0))
	_, err := NewWithDir(dir).DiffUntracked([]string{"secret"})
	assert.ErrorContains(t, err, "secret")
}

// Only untracked files are skipped: a tracked file under node_modules still
// diffs, and so does one the base ref tracks that is untracked here.
func TestRealGit_UntrackedFiles_TrackedNeverSkipped(t *testing.T) {
	dir := plainRepo(t)
	writeNested(t, dir, "node_modules/kept.js", "1\n")
	writeNested(t, dir, "node_modules/dropped.js", "1\n")
	runGit(t, dir, "add", ".")
	commitFile(t, dir, "a.txt", "a\n", "A")
	runGit(t, dir, "rm", "-q", "--cached", "node_modules/dropped.js")
	writeFile(t, dir, "node_modules/kept.js", "2\n")
	writeFile(t, dir, "node_modules/new.js", "3\n")

	g := NewWithDir(dir)
	l, err := g.UntrackedFiles(defaultPolicy(t, 500), "HEAD")
	require.NoError(t, err)
	assert.Equal(t, []string{"node_modules/dropped.js"}, l.Files)
	assert.Equal(t, []untracked.Skipped{{Dir: "node_modules", Files: 1}}, l.Skipped)

	out, err := g.DiffWithUntracked("HEAD", l.Files)
	require.NoError(t, err)
	assert.Contains(t, out, "node_modules/kept.js")
	assert.NotContains(t, out, "dropped.js") // unchanged since HEAD
	assert.NotContains(t, out, "new.js")
}

// The pathspec narrows the listing before the limits apply, as git diff reads
// it: from a subdirectory, and with only excludes.
func TestRealGit_UntrackedFiles_Pathspec(t *testing.T) {
	dir := plainRepo(t)
	commitFile(t, dir, "a.txt", "a\n", "A")
	for i := range 4 {
		writeNested(t, dir, fmt.Sprintf("big/one/%d", i), "x\n")
	}
	writeNested(t, dir, "big/two/x", "x\n")
	writeNested(t, dir, "sub/y", "y\n")
	policy := defaultPolicy(t, 3)

	l, err := NewWithDir(dir).UntrackedFiles(policy, "HEAD")
	require.NoError(t, err)
	assert.Equal(t, []string{"big/two/x", "sub/y"}, l.Files)
	assert.Equal(t, []untracked.Skipped{{Dir: "big/one", Files: 4}}, l.Skipped)

	l, err = NewWithDir(dir).UntrackedFiles(policy, "HEAD", "--", "big/one/2")
	require.NoError(t, err)
	assert.Equal(t, []string{"big/one/2"}, l.Files)
	assert.Empty(t, l.Skipped)

	for _, exclude := range []string{":!/big", ":^/big", ":(top,exclude)big"} {
		l, err = NewWithDir(filepath.Join(dir, "big")).UntrackedFiles(policy, "HEAD", "--", exclude)
		require.NoError(t, err, exclude)
		assert.Equal(t, []string{"sub/y"}, l.Files, exclude)
		assert.Empty(t, l.Skipped, exclude)
	}
}

// The limits also see sizes, and an ignored file is neither shown nor counted.
func TestRealGit_UntrackedFiles_SizeAndIgnored(t *testing.T) {
	dir := plainRepo(t)
	commitFile(t, dir, ".gitignore", "*.log\n", "ignore")
	writeNested(t, dir, "dump/a.bin", strings.Repeat("x", 2<<20))
	writeNested(t, dir, "dump/a.log", "x")
	writeNested(t, dir, "small/b", "x")
	policy, err := untracked.New(nil, 500, 1)
	require.NoError(t, err)

	l, err := NewWithDir(dir).UntrackedFiles(policy, "")
	require.NoError(t, err)
	assert.Equal(t, []string{"small/b"}, l.Files)
	require.Len(t, l.Skipped, 1)
	assert.Equal(t, "dump/ (1 untracked file skipped, 2 MB)", l.Skipped[0].Notice())
}

// A same-size edit made in the same second as git add still shows: the
// temporary index is not newer than the file.
func TestRealGit_DiffWithUntracked_SameSecondEdit(t *testing.T) {
	dir := plainRepo(t)
	runGit(t, dir, "config", "core.trustctime", "false") // the test can't set a ctime
	at := time.Now().Add(-time.Hour).Truncate(time.Second)
	setTime := func(name string) { require.NoError(t, os.Chtimes(filepath.Join(dir, name), at, at)) }
	writeFile(t, dir, "a.txt", "1\n")
	setTime("a.txt")
	runGit(t, dir, "add", "a.txt")
	runGit(t, dir, "commit", "-q", "-m", "A")
	writeFile(t, dir, "a.txt", "2\n")
	setTime("a.txt")
	setTime(".git/index")
	writeFile(t, dir, "new.txt", "n\n")
	out, err := diffAll(NewWithDir(dir), "HEAD")
	require.NoError(t, err)
	assert.Contains(t, out, "-1\n+2\n")
	assert.Contains(t, out, "+++ b/new.txt")
}

// With diff.relative set, git diff covers only the current directory, so the
// files and notices do too. status (no base ref) still covers the repo.
func TestRealGit_UntrackedFiles_DiffRelative(t *testing.T) {
	dir := plainRepo(t)
	commitFile(t, dir, "a.txt", "a\n", "A")
	runGit(t, dir, "config", "diff.relative", "true")
	writeNested(t, dir, "node_modules/x", "x\n")
	writeNested(t, dir, "sub/venv/x", "x\n")
	writeNested(t, dir, "sub/y", "y\n")
	g := NewWithDir(filepath.Join(dir, "sub"))

	l, err := g.UntrackedFiles(defaultPolicy(t, 500), "HEAD")
	require.NoError(t, err)
	assert.Equal(t, []string{"sub/y"}, l.Files)
	assert.Equal(t, []untracked.Skipped{{Dir: "sub/venv", Files: 1}}, l.Skipped)

	l, err = g.UntrackedFiles(defaultPolicy(t, 500), "")
	require.NoError(t, err)
	assert.Len(t, l.Skipped, 2)
}

// A submodule the base tracks, no longer in the index but still checked out,
// is unchanged, not deleted.
func TestRealGit_UntrackedFiles_BaseSubmoduleKept(t *testing.T) {
	dir := plainRepo(t)
	nested := filepath.Join(dir, "node_modules", "nested")
	require.NoError(t, os.MkdirAll(nested, 0o755))
	runGit(t, nested, "init", "-q")
	runGit(t, nested, "config", "user.email", "test@test.com")
	runGit(t, nested, "config", "user.name", "Test")
	runGit(t, nested, "config", "commit.gpgsign", "false")
	commitFile(t, nested, "n.txt", "n\n", "N")
	runGit(t, dir, "-c", "advice.addEmbeddedRepo=false", "add", "node_modules/nested")
	commitFile(t, dir, "a.txt", "a\n", "A")
	runGit(t, dir, "rm", "-q", "--cached", "node_modules/nested")

	g := NewWithDir(dir)
	l, err := g.UntrackedFiles(defaultPolicy(t, 500), "HEAD")
	require.NoError(t, err)
	assert.Equal(t, []string{"node_modules/nested/"}, l.Files)
	assert.Empty(t, l.Skipped)
	out, err := g.DiffWithUntracked("HEAD", l.Files)
	require.NoError(t, err)
	assert.Empty(t, out)
}

func TestRealGit_UntrackedBatches(t *testing.T) {
	dir := plainRepo(t)
	for name, size := range map[string]int{"a": 4, "b": 4, "c": 4, "d": 20, "e": 1} {
		writeFile(t, dir, name, strings.Repeat("x", size))
	}
	g := NewWithDir(dir)
	got, err := g.UntrackedBatches([]string{"a", "b", "c", "d", "e"}, 8)
	require.NoError(t, err)
	assert.Equal(t, [][]string{{"a", "b"}, {"c"}, {"d"}, {"e"}}, got)
	got, err = g.UntrackedBatches(nil, 8)
	require.NoError(t, err)
	assert.Empty(t, got)
}
