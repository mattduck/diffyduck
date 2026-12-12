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

// A commit message line that looks like a metadata marker stays body text:
// it must not replace the commit's SHA or other fields.
func TestParseMeta_BodyMarkerLinesStayInBody(t *testing.T) {
	block := strings.Join([]string{
		metaSHA + "aaaa",
		metaAuthor + "Jane",
		metaEmail + "j@x",
		metaDate + "2024-01-01T00:00:00Z",
		metaSubject + "subject",
		metaBodyStart,
		metaSHA + "bbbb",
		metaAuthor + "Mallory",
		metaSubject + "other",
		"diff --git a/x b/x",
		metaBodyEnd,
		metaRefs + "HEAD -> main",
		metaParents + "p1",
	}, "\n") + "\n"

	meta, files := parsePathsOnlyOutput(block + "\nfile.go\n")
	assert.Equal(t, "aaaa", meta.SHA)
	assert.Equal(t, "Jane", meta.Author)
	assert.Equal(t, "subject", meta.Subject)
	assert.Equal(t, "p1", meta.Parents)
	assert.Contains(t, meta.Body, metaSHA+"bbbb")
	assert.Equal(t, []FilePath{{Path: "file.go"}}, files)

	smeta, _ := parseMetaOnlyOutput(block)
	assert.Equal(t, "aaaa", smeta.SHA)

	show, diff := parseShowOutput(block + "diff --git a/f b/f\n")
	assert.Equal(t, "aaaa", show.SHA)
	assert.Contains(t, show.Body, "diff --git a/x b/x", "a diff line in the message is body text")
	assert.True(t, strings.HasPrefix(diff, "diff --git a/f b/f"), diff)
}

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
