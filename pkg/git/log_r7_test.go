package git

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRealGit_LogPathsOnly_BodyCannotRedirectSHA(t *testing.T) {
	dir := initRepo(t)
	writeFile(t, dir, "a.txt", "a\n")
	runGit(t, dir, "add", "a.txt")
	runGit(t, dir, "commit", "-q", "-m", "first")
	first := strings.TrimSpace(runGit(t, dir, "rev-parse", "HEAD"))
	writeFile(t, dir, "b.txt", "b\n")
	runGit(t, dir, "add", "b.txt")
	runGit(t, dir, "commit", "-q", "-m", "second", "-m", "DIFFYDUCK_SHA:"+first)
	second := strings.TrimSpace(runGit(t, dir, "rev-parse", "HEAD"))

	commits, err := NewWithDir(dir).LogPathsOnlyRange(0, 1)
	require.NoError(t, err)
	require.Len(t, commits, 1)
	assert.Equal(t, second, commits[0].Meta.SHA)
}

func initRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	runGit(t, dir, "init", "-q", "-b", "main")
	runGit(t, dir, "config", "user.email", "test@test.com")
	runGit(t, dir, "config", "user.name", "Test")
	runGit(t, dir, "config", "commit.gpgsign", "false")
	return dir
}

func commitFile(t *testing.T, dir, name, content, msg string) {
	t.Helper()
	writeFile(t, dir, name, content)
	runGit(t, dir, "add", name)
	runGit(t, dir, "commit", "-q", "-m", msg)
}

// A range counts that range only, not HEAD's commits as well.
func TestRealGit_CommitCount_RangeExcludesHEAD(t *testing.T) {
	dir := initRepo(t)
	commitFile(t, dir, "a.txt", "a\n", "A")
	runGit(t, dir, "branch", "topic")
	runGit(t, dir, "checkout", "-q", "-b", "local")
	commitFile(t, dir, "l1.txt", "1\n", "L1")
	commitFile(t, dir, "l2.txt", "2\n", "L2")
	runGit(t, dir, "checkout", "-q", "topic")
	commitFile(t, dir, "t.txt", "t\n", "T")
	runGit(t, dir, "checkout", "-q", "local")

	g := NewWithDir(dir)
	n, err := g.CommitCount("main..topic")
	require.NoError(t, err)
	assert.Equal(t, 1, n)

	n, err = g.CommitCount()
	require.NoError(t, err)
	assert.Equal(t, 3, n, "no revision counts HEAD")

	n, err = g.CommitCount("--", "l1.txt")
	require.NoError(t, err)
	assert.Equal(t, 1, n, "a pathspec alone still counts HEAD")
}

func TestRealGit_DefaultBranch_KeepsSlashes(t *testing.T) {
	dir := initRepo(t)
	commitFile(t, dir, "a.txt", "a\n", "A")
	runGit(t, dir, "update-ref", "refs/remotes/origin/release/main", "HEAD")
	runGit(t, dir, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/release/main")

	name, err := NewWithDir(dir).DefaultBranch()
	require.NoError(t, err)
	assert.Equal(t, "release/main", name)
}

// From a subdirectory, a repo-relative untracked path is found from the root.
func TestRealGit_DiffNewFile_FromSubdirectory(t *testing.T) {
	dir := initRepo(t)
	commitFile(t, dir, "a.txt", "a\n", "A")
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "sub"), 0o755))
	writeFile(t, dir, "x.txt", "root\n")
	writeFile(t, dir, "sub/y.txt", "nested\n")

	g := NewWithDir(filepath.Join(dir, "sub"))
	untracked, err := g.ListUntrackedFiles()
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"x.txt", "sub/y.txt"}, untracked)

	for _, p := range untracked {
		out, err := g.DiffNewFile(p)
		require.NoError(t, err, p)
		assert.Contains(t, out, "+++ b/"+p)
	}
}

// The pathspec limits the conflict files rather than adding to them.
func TestRealGit_MergeConflictFiles_Pathspec(t *testing.T) {
	dir := initRepo(t)
	writeFile(t, dir, "a.go", "a0\n")
	commitFile(t, dir, "b.go", "b0\n", "base")
	runGit(t, dir, "checkout", "-q", "-b", "side")
	writeFile(t, dir, "a.go", "a-side\n")
	commitFile(t, dir, "b.go", "b-side\n", "side")
	runGit(t, dir, "checkout", "-q", "main")
	writeFile(t, dir, "a.go", "a-main\n")
	commitFile(t, dir, "b.go", "b-main\n", "main")
	// --no-ff: a merge.ff=only config would refuse the merge outright.
	runGitAllowFail(dir, "merge", "-q", "--no-ff", "side")
	writeFile(t, dir, "a.go", "a-merged\n")
	writeFile(t, dir, "b.go", "b-merged\n")
	runGit(t, dir, "add", "a.go", "b.go")
	runGit(t, dir, "commit", "-q", "--no-edit")
	sha := strings.TrimSpace(runGit(t, dir, "rev-parse", "HEAD"))

	g := NewWithDir(dir)
	all, err := g.MergeConflictFiles(sha)
	require.NoError(t, err)
	assert.Equal(t, []string{"a.go", "b.go"}, all)

	some, err := g.MergeConflictFiles(sha, "--", "a.go")
	require.NoError(t, err)
	assert.Equal(t, []string{"a.go"}, some)
}

// Conflict files come back repo-relative and unquoted, and as literal
// top-rooted pathspecs they name exactly those files from a subdirectory,
// even with quotes, non-ASCII and glob characters (RVW 1797097762861).
func TestRealGit_MergeConflictFiles_ExactPathsFromSubdirectory(t *testing.T) {
	dir := initRepo(t)
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "sub"), 0o755))
	names := []string{"sub/a.go", "sub/q\"é*.go"}
	extra := "sub/q\"éx.go" // matched by the glob in the second name
	writeFile(t, dir, extra, "x0\n")
	for _, n := range names {
		writeFile(t, dir, n, "0\n")
	}
	runGit(t, dir, "add", ".")
	runGit(t, dir, "commit", "-q", "-m", "base")
	runGit(t, dir, "checkout", "-q", "-b", "side")
	for _, n := range names {
		writeFile(t, dir, n, "side\n")
	}
	writeFile(t, dir, extra, "x-side\n")
	runGit(t, dir, "commit", "-q", "-am", "side")
	runGit(t, dir, "checkout", "-q", "main")
	for _, n := range names {
		writeFile(t, dir, n, "main\n")
	}
	runGit(t, dir, "commit", "-q", "-am", "main")
	runGitAllowFail(dir, "merge", "-q", "--no-ff", "side")
	for _, n := range names {
		writeFile(t, dir, n, "merged\n")
	}
	runGit(t, dir, "add", ".")
	runGit(t, dir, "commit", "-q", "--no-edit")
	sha := strings.TrimSpace(runGit(t, dir, "rev-parse", "HEAD"))

	g := NewWithDir(filepath.Join(dir, "sub"))
	files, err := g.MergeConflictFiles(sha, "--", "a.go", "q\"é*.go")
	require.NoError(t, err)
	assert.Equal(t, names, files)

	out, err := g.Diff(append([]string{sha + "^", sha, "--"}, LiteralPathspecs(files)...)...)
	require.NoError(t, err)
	assert.Equal(t, 2, strings.Count(out, "diff --git "), out)
	assert.Contains(t, out, "+++ b/sub/a.go")
	assert.NotContains(t, out, `\303\251x.go`, "the glob character was taken as a pattern")
}

func runGitAllowFail(dir string, args ...string) {
	cmd := NewWithDir(dir).command(args...)
	_ = cmd.Run()
}

func TestRealGit_Fetch_LeavesFetchHead(t *testing.T) {
	root := t.TempDir()
	remote := filepath.Join(root, "remote.git")
	work := initRepo(t)
	runGit(t, root, "init", "-q", "--bare", "-b", "main", remote)
	commitFile(t, work, "a.txt", "a\n", "A")
	runGit(t, work, "push", "-q", remote, "main:refs/pull/3/head")

	clone := initRepo(t)
	runGit(t, clone, "remote", "add", "origin", remote)
	g := NewWithDir(clone)
	require.NoError(t, g.Fetch(context.Background(), "origin", "+refs/pull/3/head:refs/dfd/pull/3"))
	_, err := os.Stat(filepath.Join(clone, ".git", "FETCH_HEAD"))
	assert.True(t, os.IsNotExist(err), "the PR fetch must not write FETCH_HEAD")
}

// diffAllRepo has main tracking config.go and keep.go; topic deletes
// config.go and edits keep.go. The working tree then holds config.go again
// (untracked, edited), a new root file and a new file in sub/.
func diffAllRepo(t *testing.T) string {
	t.Helper()
	dir := initRepo(t)
	writeFile(t, dir, "config.go", "a\nb\n")
	runGit(t, dir, "add", "config.go")
	commitFile(t, dir, "keep.go", "x\n", "base")
	runGit(t, dir, "checkout", "-q", "-b", "topic")
	runGit(t, dir, "rm", "-q", "config.go")
	commitFile(t, dir, "keep.go", "x\ny\n", "topic")
	writeFile(t, dir, "config.go", "a\nb\nc\n")
	writeFile(t, dir, "new.go", "new\n")
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "sub"), 0o755))
	writeFile(t, dir, "sub/u.go", "u\n")
	return dir
}

// A file the ref tracks that is untracked here is one change from the ref's
// content, not a deletion plus an addition (RVW 1797097762564, decision D5).
// The real index is left alone.
func TestRealGit_DiffWithUntracked_RefTrackedFileIsOneChange(t *testing.T) {
	dir := diffAllRepo(t)
	before := runGit(t, dir, "ls-files", "--stage")

	out, err := NewWithDir(dir).DiffWithUntracked("main")
	require.NoError(t, err)
	assert.Equal(t, 1, strings.Count(out, "diff --git a/config.go b/config.go"), out)
	assert.NotContains(t, out, "deleted file mode")
	assert.Contains(t, out, " a\n b\n+c\n")
	assert.Contains(t, out, "diff --git a/new.go b/new.go\nnew file mode")
	assert.Contains(t, out, "diff --git a/sub/u.go b/sub/u.go")
	assert.Contains(t, out, "diff --git a/keep.go b/keep.go")

	assert.Equal(t, before, runGit(t, dir, "ls-files", "--stage"), "the real index changed")
}

// From a subdirectory, the pathspec selects untracked files as git selects
// tracked ones: relative to that directory (RVW 1797098442824). Excludes
// apply too.
func TestRealGit_DiffWithUntracked_PathspecFromSubdirectory(t *testing.T) {
	dir := diffAllRepo(t)
	g := NewWithDir(filepath.Join(dir, "sub"))

	out, err := g.DiffWithUntracked("main", "--", ".")
	require.NoError(t, err)
	assert.Contains(t, out, "diff --git a/sub/u.go b/sub/u.go")
	assert.NotContains(t, out, "new.go")
	assert.NotContains(t, out, "keep.go")

	out, err = NewWithDir(dir).DiffWithUntracked("main", "--", ":!sub/**", ":!config.go")
	require.NoError(t, err)
	assert.Contains(t, out, "a/new.go")
	assert.Contains(t, out, "a/keep.go")
	assert.NotContains(t, out, "sub/u.go")
	assert.NotContains(t, out, "config.go")
}
