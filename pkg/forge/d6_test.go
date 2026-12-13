package forge

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/mattduck/diffyduck/pkg/git"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// addRemote adds a second remote to the fixture's clone, fetching from the
// same bare repo, that looks like url to remote resolution.
func (f *prFixture) addRemote(t *testing.T, name, url string) {
	t.Helper()
	run(t, f.clone, "remote", "add", name, f.remote)
	f.g.urls[name] = url
}

// After a rename, with one remote on the old name and one on the new,
// resolving through either keeps the PR loadable through both, in either
// order (RVW 7764363, 2925623).
func TestLoadHitsThroughBothRemotesAfterRename(t *testing.T) {
	renamed := Repo{Host: "github.com", Owner: "o", Name: "renamed"}
	viaNew := Spec{Raw: "https://github.com/o/renamed/pull/7", Number: 7, URLRepo: renamed}
	for _, order := range [][]Spec{{pr7, viaNew}, {viaNew, pr7}} {
		f := newPRFixture(t)
		f.forge.PRs[7].Repo = renamed
		f.addRemote(t, "new", "https://github.com/o/renamed.git")
		for _, spec := range order {
			_, err := Resolve(context.Background(), f.g, f.forge, spec)
			require.NoError(t, err, spec.Raw)
		}
		f.forge.Calls = nil
		for _, spec := range order {
			res, ok, err := Load(f.g, spec)
			require.NoError(t, err)
			require.True(t, ok, "%s after resolving %s then %s", spec.Raw, order[0].Raw, order[1].Raw)
			assert.Equal(t, renamed, res.PR.Repo)
		}
		assert.Empty(t, f.forge.Calls)
	}
}

// A refresh through a second remote for the same repo moves the record on;
// a load through the first remote still hits, from the second remote's
// refs (RVW 2925902).
func TestLoadHitsThroughAnotherRemotesRefs(t *testing.T) {
	f := newPRFixture(t)
	f.addRemote(t, "upstream", "https://github.com/o/r.git")
	_, err := Resolve(context.Background(), f.g, f.forge, pr7) // origin: main tracks it
	require.NoError(t, err)

	run(t, f.author, "checkout", "-q", "feat")
	h2 := commit(t, f.author, "E")
	run(t, f.author, "push", "-q", f.remote, "feat:refs/pull/7/head")
	f.forge.PRs[7].HeadOID = h2

	run(t, f.clone, "checkout", "-q", "-b", "other")
	run(t, f.clone, "config", "branch.other.remote", "upstream")
	run(t, f.clone, "config", "branch.other.merge", "refs/heads/main")
	res, err := Resolve(context.Background(), f.g, f.forge, pr7)
	require.NoError(t, err)
	require.Equal(t, "upstream", res.Remote)

	run(t, f.clone, "checkout", "-q", "main")
	f.forge.Calls = nil
	loaded, ok, err := Load(f.g, pr7)
	require.NoError(t, err)
	require.True(t, ok)
	assert.Empty(t, f.forge.Calls)
	assert.Equal(t, h2, loaded.HeadOID)
	assert.Equal(t, "origin", loaded.Remote)
	assert.Equal(t, "refs/dfd/remotes/upstream/pull/7/head", loaded.LocalRef)
}

// concurrentRefresh runs a second Resolve of the same PR (fetch h2, then
// record) between this one's first cache write and its compare-and-swap, so
// that write fails and record retries against the new cache.
type concurrentRefresh struct {
	githubURLs
	t     *testing.T
	clone string
	h2    string
	pr    *PR
	done  bool
}

func (c *concurrentRefresh) CompareAndSwapRef(ref, newOID, oldOID, reason string) (bool, error) {
	if !c.done {
		c.done = true
		run(c.t, c.clone, "update-ref", LocalRefName("origin", c.pr.HeadRemoteRef), c.h2)
		pr := *c.pr
		pr.HeadOID = c.h2
		if err := record(c.githubURLs, &pr, pr.Repo, "origin", ""); err != nil {
			return false, err
		}
	}
	return c.githubURLs.CompareAndSwapRef(ref, newOID, oldOID, reason)
}

// A refresh that fetched H1 and records after a concurrent one fetched and
// recorded H2 records H2, which the head ref holds, so Load still hits
// (RVW 2925033). The concurrent write lands after this one's first read, so
// the head is chosen again on the retry (RVW 4610162).
func TestRecordTakesHeadFromRefUnderCAS(t *testing.T) {
	f := newPRFixture(t)
	h2 := run(t, f.clone, "commit-tree", "-p", f.base, "-m", "H2", f.base+"^{tree}")
	pr := &PR{Repo: Repo{Host: "github.com", Owner: "o", Name: "r"}, Number: 7, HeadRefName: "feat",
		HeadOID: f.head, BaseOID: f.main, HeadRemoteRef: "refs/pull/7/head"}
	g := &concurrentRefresh{githubURLs: f.g, t: t, clone: f.clone, h2: h2, pr: pr}
	res, err := Resolve(context.Background(), g, f.forge, pr7)
	require.NoError(t, err)
	require.True(t, g.done)
	assert.Equal(t, f.head, res.HeadOID, "this view shows what it fetched")

	loaded, ok, err := Load(f.g, pr7)
	require.NoError(t, err)
	require.True(t, ok, "the record matches the head ref")
	assert.Equal(t, h2, loaded.HeadOID)
}

// A cache written with the single lookup_repo field still finds the PR by it.
func TestReadCacheMovesLegacyLookupRepo(t *testing.T) {
	f := newPRFixture(t)
	old := Repo{Host: "github.com", Owner: "o", Name: "old"}
	raw, err := json.Marshal(map[string]any{
		"version": cacheVersion,
		"prs": []map[string]any{{
			"repo": Repo{Host: "github.com", Owner: "o", Name: "r"}, "lookup_repo": old, "number": 7,
		}},
	})
	require.NoError(t, err)
	oid, err := f.g.WriteBlob(raw)
	require.NoError(t, err)
	run(t, f.clone, "update-ref", CacheRef, oid)

	_, d, err := readCache(f.g)
	require.NoError(t, err)
	c := d.find(old, 7)
	require.NotNil(t, c)
	assert.Equal(t, []Repo{old}, c.LookupRepos)
}

// In a depth-1 clone whose tip is the PR's base, the merge base lies behind
// the shallow boundary; Resolve deepens until it finds it (RVW 5855566).
func TestResolveDeepensShallowCloneForMergeBase(t *testing.T) {
	root := t.TempDir()
	remote := filepath.Join(root, "remote.git")
	author := filepath.Join(root, "author")
	clone := filepath.Join(root, "clone")
	run(t, root, "init", "-q", "--bare", "-b", "main", remote)
	run(t, root, "init", "-q", "-b", "main", author)
	a := commit(t, author, "A")
	run(t, author, "checkout", "-q", "-b", "feat")
	commit(t, author, "X")
	head := commit(t, author, "Y")
	run(t, author, "push", "-q", remote, "feat:refs/pull/7/head")
	run(t, author, "checkout", "-q", "main")
	base := commit(t, author, "B")
	run(t, author, "push", "-q", remote, "main")
	run(t, root, "clone", "-q", "--depth", "1", "file://"+remote, clone)

	g := githubURLs{RealGit: git.NewWithDir(clone), urls: map[string]string{"origin": "https://github.com/o/r.git"}}
	require.True(t, g.IsShallow())
	fg := &Mock{PRs: map[int]*PR{7: {Number: 7, HeadRefName: "feat", HeadOID: head, BaseRefName: "main", BaseOID: base}}}
	res, err := Resolve(context.Background(), g, fg, pr7)
	require.NoError(t, err)
	assert.Equal(t, a, res.MergeBase)
	assert.Equal(t, head, res.HeadOID)
}

// Unrelated histories in a full clone are still an error, without the
// shallow-clone hint.
func TestResolveNoMergeBaseInFullClone(t *testing.T) {
	f := newPRFixture(t)
	orphan := run(t, f.clone, "commit-tree", "-m", "orphan", f.base+"^{tree}")
	run(t, f.clone, "update-ref", "refs/heads/orphan", orphan)
	f.forge.PRs[7].BaseOID = orphan
	_, err := Resolve(context.Background(), f.g, f.forge, pr7)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no common ancestor")
	assert.NotContains(t, err.Error(), "shallow")
}

// A refresh that fetched H1/B1 and records after a concurrent one recorded
// H2/B2, having overwritten the base ref with B1, keeps H2/B2 rather than
// pairing H2 with B1; Load then misses on the base ref and refetches
// (RVW 4588153).
func TestRecordNeverPairsHeadAndBaseOfTwoFetches(t *testing.T) {
	f := newPRFixture(t)
	repo := Repo{Host: "github.com", Owner: "o", Name: "r"}
	h2 := run(t, f.clone, "commit-tree", "-p", f.base, "-m", "H2", f.base+"^{tree}")
	b1 := run(t, f.clone, "commit-tree", "-p", f.base, "-m", "B1", f.base+"^{tree}")
	b2 := run(t, f.clone, "commit-tree", "-p", f.base, "-m", "B2", f.base+"^{tree}")
	pr := &PR{Repo: repo, Number: 7, HeadRefName: "feat", HeadRemoteRef: "refs/pull/7/head"}
	headRef, baseRef := LocalRefName("origin", pr.HeadRemoteRef), LocalBaseRefName("origin", pr.HeadRemoteRef)

	other := *pr
	other.HeadOID, other.BaseOID = h2, b2
	run(t, f.clone, "update-ref", headRef, h2)
	run(t, f.clone, "update-ref", baseRef, b2)
	require.NoError(t, record(f.g, &other, repo, "origin", ""))

	run(t, f.clone, "update-ref", baseRef, b1) // this refresh's base write
	mine := *pr
	mine.HeadOID, mine.BaseOID = f.head, b1
	require.NoError(t, record(f.g, &mine, repo, "origin", ""))

	_, d, err := readCache(f.g)
	require.NoError(t, err)
	c := d.find(repo, 7)
	require.NotNil(t, c)
	assert.Equal(t, []string{h2, b2}, []string{c.HeadOID, c.BaseOID})
	_, ok, err := Load(f.g, pr7)
	require.NoError(t, err)
	assert.False(t, ok)
}

// An entry recorded before a rename, under the old name, is merged into the
// renamed one when the PR is refreshed through the old name's redirect, so
// a load through the old name finds the new head (RVW 4588518).
func TestPreRenameEntryDoesNotShadowRefreshed(t *testing.T) {
	renamed := Repo{Host: "github.com", Owner: "o", Name: "renamed"}
	viaNew := Spec{Raw: "https://github.com/o/renamed/pull/7", Number: 7, URLRepo: renamed}
	f := newPRFixture(t)
	f.addRemote(t, "new", "https://github.com/o/renamed.git")
	_, err := Resolve(context.Background(), f.g, f.forge, pr7) // before the rename
	require.NoError(t, err)

	f.forge.PRs[7].Repo = renamed
	_, err = Resolve(context.Background(), f.g, f.forge, viaNew)
	require.NoError(t, err)
	run(t, f.author, "checkout", "-q", "feat")
	h2 := commit(t, f.author, "E")
	run(t, f.author, "push", "-q", f.remote, "feat:refs/pull/7/head")
	f.forge.PRs[7].HeadOID = h2
	_, err = Resolve(context.Background(), f.g, f.forge, pr7) // through the redirect
	require.NoError(t, err)

	_, d, err := readCache(f.g)
	require.NoError(t, err)
	assert.Len(t, d.PRs, 1)
	loaded, ok, err := Load(f.g, pr7)
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, h2, loaded.HeadOID)
	assert.Equal(t, renamed, loaded.PR.Repo)
}

// When a renamed repo's old name is taken by another repo, resolving that
// repo's PR of the same number adds an entry for it rather than replacing
// the renamed repo's, and each name loads its own PR (RVW 4588838).
func TestReusedOldNameKeepsRenamedRepoEntry(t *testing.T) {
	renamed := Repo{Host: "github.com", Owner: "o", Name: "renamed"}
	reused := Repo{Host: "github.com", Owner: "o", Name: "r"}
	viaNew := Spec{Raw: "https://github.com/o/renamed/pull/7", Number: 7, URLRepo: renamed}
	f := newPRFixture(t)
	f.addRemote(t, "new", "https://github.com/o/renamed.git")
	f.forge.PRs[7].Repo = renamed
	for _, spec := range []Spec{pr7, viaNew} {
		_, err := Resolve(context.Background(), f.g, f.forge, spec)
		require.NoError(t, err)
	}

	run(t, f.author, "checkout", "-q", "feat")
	h3 := commit(t, f.author, "other repo's PR")
	run(t, f.author, "push", "-q", f.remote, "feat:refs/pull/7/head")
	f.forge.PRs[7].Repo, f.forge.PRs[7].HeadOID = reused, h3
	_, err := Resolve(context.Background(), f.g, f.forge, pr7)
	require.NoError(t, err)

	loaded, ok, err := Load(f.g, viaNew)
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, renamed, loaded.PR.Repo)
	assert.Equal(t, f.head, loaded.HeadOID)
	loaded, ok, err = Load(f.g, pr7)
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, reused, loaded.PR.Repo)
	assert.Equal(t, h3, loaded.HeadOID)
}
