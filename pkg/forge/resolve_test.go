package forge

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mattduck/diffyduck/pkg/git"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// gitEnv strips variables that would redirect git to another repo (e.g.
// GIT_DIR set by a pre-commit hook) and isolates the tests from user config.
func gitEnv() []string {
	var env []string
	for _, e := range os.Environ() {
		if strings.HasPrefix(e, "GIT_DIR=") || strings.HasPrefix(e, "GIT_WORK_TREE=") ||
			strings.HasPrefix(e, "GIT_INDEX_FILE=") {
			continue
		}
		env = append(env, e)
	}
	return append(env,
		"GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@test.com",
		"GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@test.com",
		"GIT_CONFIG_NOSYSTEM=1")
}

func run(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = gitEnv()
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "git %v: %s", args, out)
	return strings.TrimSpace(string(out))
}

func commit(t *testing.T, dir, msg string) string {
	t.Helper()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "f.txt"), []byte(msg+"\n"), 0o644))
	run(t, dir, "add", "f.txt")
	run(t, dir, "-c", "commit.gpgsign=false", "commit", "-q", "-m", msg)
	return run(t, dir, "rev-parse", "HEAD")
}

// githubURLs makes the "origin" remote look like a GitHub repo for remote
// resolution, while fetches still go to its real (local path) URL.
type githubURLs struct {
	*git.RealGit
	urls map[string]string
}

func (g githubURLs) RemoteURLs() (map[string]string, error) { return g.urls, nil }

type prFixture struct {
	clone            string
	remote           string
	author           string
	base, head, main string // merge base, PR head, base OID GitHub reports
	g                githubURLs
	forge            *Mock
}

// newPRFixture builds a bare "remote" holding a PR whose branch was deleted
// (only refs/pull/7/head keeps it) and whose base moved on after the clone.
func newPRFixture(t *testing.T) *prFixture {
	t.Helper()
	root := t.TempDir()
	f := &prFixture{
		remote: filepath.Join(root, "remote.git"),
		author: filepath.Join(root, "author"),
		clone:  filepath.Join(root, "clone"),
	}
	run(t, root, "init", "-q", "--bare", "-b", "main", f.remote)
	run(t, root, "init", "-q", "-b", "main", f.author)
	f.base = commit(t, f.author, "A")
	run(t, f.author, "push", "-q", f.remote, "main")
	run(t, root, "clone", "-q", f.remote, f.clone)

	run(t, f.author, "checkout", "-q", "-b", "feat")
	commit(t, f.author, "B")
	f.head = commit(t, f.author, "C")
	run(t, f.author, "push", "-q", f.remote, "feat:refs/pull/7/head")
	run(t, f.author, "checkout", "-q", "main")
	f.main = commit(t, f.author, "D")
	run(t, f.author, "push", "-q", f.remote, "main")

	f.g = githubURLs{RealGit: git.NewWithDir(f.clone), urls: map[string]string{"origin": "https://github.com/o/r.git"}}
	f.forge = &Mock{
		PRs: map[int]*PR{7: {
			Number: 7, HeadRefName: "feat", HeadOID: f.head, BaseRefName: "main", BaseOID: f.main,
		}},
		Branches: map[string]int{"feat": 7},
	}
	return f
}

func TestResolveFetchesPRHead(t *testing.T) {
	f := newPRFixture(t)
	require.False(t, f.g.HasCommit(f.head))
	require.False(t, f.g.HasCommit(f.main))

	res, err := Resolve(context.Background(), f.g, f.forge, Spec{Raw: "pr:7", Number: 7})
	require.NoError(t, err)

	assert.Equal(t, "origin", res.Remote)
	assert.Equal(t, "refs/dfd/remotes/origin/pull/7/head", res.LocalRef)
	assert.Equal(t, f.head, res.HeadOID)
	assert.Equal(t, f.base, res.MergeBase)
	assert.Equal(t, "feat", res.Branch, "not checked out: the PR's head branch name")
	assert.Equal(t, "github.com/o/r", res.PR.Repo.String())
	assert.Equal(t, f.head, run(t, f.clone, "rev-parse", res.LocalRef))
	assert.True(t, f.g.HasCommit(f.main), "base OID fetched")
	assert.Equal(t, []string{"pr github.com/o/r 7"}, f.forge.Calls)

	// The PR's commits are exactly merge-base..head.
	assert.Equal(t, "2", run(t, f.clone, "rev-list", "--count", res.MergeBase+".."+res.LocalRef))
}

func TestResolveRefetchesMovedHead(t *testing.T) {
	f := newPRFixture(t)
	_, err := Resolve(context.Background(), f.g, f.forge, Spec{Raw: "pr:7", Number: 7})
	require.NoError(t, err)

	// Force-push a rewritten head: the + refspec must update the local ref.
	run(t, f.author, "checkout", "-q", "feat")
	run(t, f.author, "reset", "-q", "--hard", "HEAD~1")
	newHead := commit(t, f.author, "C2")
	run(t, f.author, "push", "-q", "-f", f.remote, "feat:refs/pull/7/head")
	f.forge.PRs[7].HeadOID = newHead

	res, err := Resolve(context.Background(), f.g, f.forge, Spec{Raw: "pr:7", Number: 7})
	require.NoError(t, err)
	assert.Equal(t, newHead, res.HeadOID)
	assert.Equal(t, newHead, run(t, f.clone, "rev-parse", res.LocalRef))
}

func TestResolveCurrentBranch(t *testing.T) {
	f := newPRFixture(t)
	// A local branch with a different name tracking origin/feat.
	run(t, f.clone, "checkout", "-q", "-b", "my-feat")
	run(t, f.clone, "config", "branch.my-feat.remote", "origin")
	run(t, f.clone, "config", "branch.my-feat.merge", "refs/heads/feat")

	res, err := Resolve(context.Background(), f.g, f.forge, Spec{Raw: "pr:", Current: true})
	require.NoError(t, err)
	assert.Equal(t, []string{"branch github.com/o/r feat"}, f.forge.Calls, "looked up by upstream branch name")
	assert.Equal(t, 7, res.PR.Number)
	assert.Equal(t, "my-feat", res.Branch, "PR is the checked-out branch: tag with the local name")

	// pr:N for the checked-out PR is tagged the same way.
	res, err = Resolve(context.Background(), f.g, f.forge, Spec{Raw: "pr:7", Number: 7})
	require.NoError(t, err)
	assert.Equal(t, "my-feat", res.Branch)
}

func TestResolveLocalNameMatchesHeadRef(t *testing.T) {
	f := newPRFixture(t)
	run(t, f.clone, "checkout", "-q", "-b", "feat")
	res, err := Resolve(context.Background(), f.g, f.forge, Spec{Raw: "pr:", Current: true})
	require.NoError(t, err)
	assert.Equal(t, []string{"branch github.com/o/r feat"}, f.forge.Calls)
	assert.Equal(t, "feat", res.Branch)
}

func TestResolveBareDetached(t *testing.T) {
	f := newPRFixture(t)
	run(t, f.clone, "checkout", "-q", "--detach")
	_, err := Resolve(context.Background(), f.g, f.forge, Spec{Raw: "pr:", Current: true})
	assert.ErrorContains(t, err, "detached")
	assert.Empty(t, f.forge.Calls)
}

func TestResolveURL(t *testing.T) {
	f := newPRFixture(t)
	f.g.urls["upstream"] = "git@github.com:other/r.git"

	spec, _, err := ParseSpec("https://github.com/O/R/pull/7")
	require.NoError(t, err)
	res, err := Resolve(context.Background(), f.g, f.forge, spec)
	require.NoError(t, err)
	assert.Equal(t, "origin", res.Remote, "remote chosen by matching the URL's repo")

	spec, _, err = ParseSpec("https://github.com/someone/else/pull/7")
	require.NoError(t, err)
	_, err = Resolve(context.Background(), f.g, f.forge, spec)
	assert.ErrorContains(t, err, "not a remote of this repo")
}

func TestResolveRemoteChoice(t *testing.T) {
	remotes := map[string]string{
		"origin": "https://github.com/o/r.git",
		"fork":   "git@github.com:me/r.git",
		"local":  "/some/path.git",
	}
	name, repo, err := pickRemote(Spec{Number: 1}, remotes, "fork")
	require.NoError(t, err)
	assert.Equal(t, "fork", name, "upstream remote first")
	assert.Equal(t, "github.com/me/r", repo.String())

	name, _, err = pickRemote(Spec{Number: 1}, remotes, "")
	require.NoError(t, err)
	assert.Equal(t, "origin", name)

	name, _, err = pickRemote(Spec{Number: 1}, remotes, "local")
	require.NoError(t, err)
	assert.Equal(t, "origin", name, "unparseable upstream falls back to origin")

	_, _, err = pickRemote(Spec{Raw: "pr:1", Number: 1}, map[string]string{"fork": remotes["fork"]}, "")
	assert.ErrorContains(t, err, "no origin remote")
}

func TestResolveForgeError(t *testing.T) {
	f := newPRFixture(t)
	_, err := Resolve(context.Background(), f.g, f.forge, Spec{Raw: "pr:99", Number: 99})
	assert.ErrorIs(t, err, ErrNoPR)
	assert.Equal(t, "", run(t, f.clone, "for-each-ref", LocalRefPrefix), "nothing fetched")
}
