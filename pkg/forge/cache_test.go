package forge

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var pr7 = Spec{Raw: "pr:7", Number: 7}

func TestResolveRecordsAndLoadHits(t *testing.T) {
	f := newPRFixture(t)
	_, ok, err := Load(f.g, pr7)
	require.NoError(t, err)
	assert.False(t, ok, "nothing recorded yet")

	res, err := Resolve(context.Background(), f.g, f.forge, pr7)
	require.NoError(t, err)
	assert.Equal(t, f.main, run(t, f.clone, "rev-parse", "refs/dfd/remotes/origin/pull/7/base"), "base kept by a ref")

	f.forge.Calls = nil
	loaded, ok, err := Load(f.g, pr7)
	require.NoError(t, err)
	require.True(t, ok)
	assert.Empty(t, f.forge.Calls, "a cache hit makes no forge call")
	assert.Equal(t, res.HeadOID, loaded.HeadOID)
	assert.Equal(t, res.MergeBase, loaded.MergeBase)
	assert.Equal(t, res.LocalRef, loaded.LocalRef)
	assert.Equal(t, "feat", loaded.Branch)
	assert.Equal(t, f.main, loaded.PR.BaseOID)
	assert.Equal(t, "github.com/o/r", loaded.PR.Repo.String())
}

func TestLoadMissWhenRefsGone(t *testing.T) {
	for _, ref := range []string{"refs/dfd/remotes/origin/pull/7/head", "refs/dfd/remotes/origin/pull/7/base"} {
		f := newPRFixture(t)
		_, err := Resolve(context.Background(), f.g, f.forge, pr7)
		require.NoError(t, err)
		run(t, f.clone, "update-ref", "-d", ref)
		_, ok, err := Load(f.g, pr7)
		require.NoError(t, err)
		assert.False(t, ok, "%s deleted: a miss", ref)
	}
}

func TestLoadMissWhenHeadRefMoved(t *testing.T) {
	f := newPRFixture(t)
	_, err := Resolve(context.Background(), f.g, f.forge, pr7)
	require.NoError(t, err)
	// Something other than Resolve moved the head ref (an older dfd, say):
	// the record no longer describes it.
	run(t, f.clone, "update-ref", "refs/dfd/remotes/origin/pull/7/head", f.base)
	_, ok, err := Load(f.g, pr7)
	require.NoError(t, err)
	assert.False(t, ok)
}

func TestCorruptCacheIsAMissAndIsRebuilt(t *testing.T) {
	f := newPRFixture(t)
	_, err := Resolve(context.Background(), f.g, f.forge, pr7)
	require.NoError(t, err)

	junk, err := f.g.WriteBlob([]byte("not json"))
	require.NoError(t, err)
	run(t, f.clone, "update-ref", CacheRef, junk)
	_, ok, err := Load(f.g, pr7)
	require.NoError(t, err)
	assert.False(t, ok)

	_, err = Resolve(context.Background(), f.g, f.forge, pr7)
	require.NoError(t, err)
	_, ok, err = Load(f.g, pr7)
	require.NoError(t, err)
	assert.True(t, ok, "the next load rebuilt it")
}

// failingRead makes reading the cache ref fail, as a broken repo would.
type failingRead struct{ githubURLs }

func (failingRead) ReadRefBlob(string) (string, []byte, error) {
	return "", nil, errors.New("cat-file exploded")
}

func TestRecordFailsOnReadError(t *testing.T) {
	f := newPRFixture(t)
	_, err := Resolve(context.Background(), f.g, f.forge, pr7)
	require.NoError(t, err)
	before := run(t, f.clone, "rev-parse", CacheRef)

	f.forge.PRs[8] = &PR{Number: 8, HeadRefName: "feat", HeadOID: f.head, BaseOID: f.main, HeadRemoteRef: "refs/pull/7/head"}
	_, err = Resolve(context.Background(), failingRead{f.g}, f.forge, Spec{Raw: "pr:8", Number: 8})
	assert.ErrorContains(t, err, "cat-file exploded")
	assert.Equal(t, before, run(t, f.clone, "rev-parse", CacheRef), "a read error must not be written over as empty")
}

// racingWriter records another PR just before the first compare-and-swap,
// as a second dfd process would.
type racingWriter struct {
	githubURLs
	raced bool
	other *PR
}

func (r *racingWriter) CompareAndSwapRef(ref, newOID, oldOID, reason string) (bool, error) {
	if !r.raced {
		r.raced = true
		if err := record(r.githubURLs, r.other, r.other.Repo, "origin", ""); err != nil {
			return false, err
		}
	}
	return r.githubURLs.CompareAndSwapRef(ref, newOID, oldOID, reason)
}

func TestRecordRetriesOnConflict(t *testing.T) {
	f := newPRFixture(t)
	other := &PR{Repo: Repo{Host: "github.com", Owner: "o", Name: "r"}, Number: 99, HeadOID: f.head, BaseOID: f.main, HeadRemoteRef: "refs/pull/99/head"}
	g := &racingWriter{githubURLs: f.g, other: other}
	_, err := Resolve(context.Background(), g, f.forge, pr7)
	require.NoError(t, err)
	require.True(t, g.raced)

	_, d, err := readCache(f.g)
	require.NoError(t, err)
	assert.NotNil(t, d.find(other.Repo, 99), "the concurrent write survived")
	assert.NotNil(t, d.find(other.Repo, 7), "and so did ours")
	// The ref holds a blob, so read its reflog file directly (git reflog
	// walks commits).
	reflog, err := os.ReadFile(filepath.Join(f.clone, ".git", "logs", CacheRef))
	require.NoError(t, err)
	assert.Contains(t, string(reflog), "dfd: record PR #7")
}

func TestLoadCurrentBranch(t *testing.T) {
	f := newPRFixture(t)
	run(t, f.clone, "checkout", "-q", "-b", "feat")
	cur := Spec{Raw: "pr", Current: true}

	_, ok, err := Load(f.g, cur)
	require.NoError(t, err)
	assert.False(t, ok)

	_, err = Resolve(context.Background(), f.g, f.forge, cur)
	require.NoError(t, err)
	f.forge.Calls = nil
	res, ok, err := Load(f.g, cur)
	require.NoError(t, err)
	require.True(t, ok, "the branch -> PR map answers bare pr")
	assert.Equal(t, 7, res.PR.Number)
	assert.Equal(t, "feat", res.Branch)
	assert.Empty(t, f.forge.Calls)

	// pr:7 was recorded too, but a pr:7 load records no branch mapping:
	// on another branch, bare pr is still a miss.
	run(t, f.clone, "checkout", "-q", "-b", "other")
	_, ok, err = Load(f.g, cur)
	require.NoError(t, err)
	assert.False(t, ok)
}

func TestBarePRRefusedWhenItIsAlsoARef(t *testing.T) {
	f := newPRFixture(t)
	run(t, f.clone, "checkout", "-q", "-b", "feat")
	run(t, f.clone, "branch", "pr")
	cur := Spec{Raw: "pr", Current: true}
	_, err := Resolve(context.Background(), f.g, f.forge, cur)
	assert.ErrorContains(t, err, "both a git ref")
	assert.ErrorContains(t, err, "refs/heads/pr")
	assert.Empty(t, f.forge.Calls)
	_, _, err = Load(f.g, cur)
	assert.ErrorContains(t, err, "both a git ref")

	// pr: still means the PR.
	_, err = Resolve(context.Background(), f.g, f.forge, Spec{Raw: "pr:", Current: true})
	assert.NoError(t, err)
}

func TestCheck(t *testing.T) {
	f := newPRFixture(t)
	_, err := Resolve(context.Background(), f.g, f.forge, pr7)
	require.NoError(t, err)
	loaded, ok, err := Load(f.g, pr7)
	require.NoError(t, err)
	require.True(t, ok)
	cacheBefore := run(t, f.clone, "rev-parse", CacheRef)
	refsBefore := run(t, f.clone, "for-each-ref", LocalRefPrefix)

	msg, err := Check(context.Background(), f.g, f.forge, pr7, loaded)
	require.NoError(t, err)
	assert.Empty(t, msg, "unchanged")

	f.forge.PRs[7].BaseOID = f.base
	msg, err = Check(context.Background(), f.g, f.forge, pr7, loaded)
	require.NoError(t, err)
	assert.Equal(t, "PR #7's base has moved: press R to load", msg)

	f.forge.PRs[7].HeadOID = "0123456789abcdef0123456789abcdef01234567"
	msg, err = Check(context.Background(), f.g, f.forge, pr7, loaded)
	require.NoError(t, err)
	assert.Equal(t, "PR #7 has new commits: press R to load", msg)

	f.forge.Err = ErrNotAuthenticated
	_, err = Check(context.Background(), f.g, f.forge, pr7, loaded)
	assert.ErrorIs(t, err, ErrNotAuthenticated)

	assert.Equal(t, cacheBefore, run(t, f.clone, "rev-parse", CacheRef), "the check never writes")
	assert.Equal(t, refsBefore, run(t, f.clone, "for-each-ref", LocalRefPrefix), "nor fetches")
}

func TestCheckCurrentBranchNowAnotherPR(t *testing.T) {
	f := newPRFixture(t)
	run(t, f.clone, "checkout", "-q", "-b", "feat")
	cur := Spec{Raw: "pr", Current: true}
	_, err := Resolve(context.Background(), f.g, f.forge, cur)
	require.NoError(t, err)
	loaded, ok, err := Load(f.g, cur)
	require.NoError(t, err)
	require.True(t, ok)

	f.forge.PRs[8] = &PR{Number: 8, HeadRefName: "feat", HeadOID: f.head, BaseOID: f.main}
	f.forge.Branches["feat"] = 8
	msg, err := Check(context.Background(), f.g, f.forge, cur, loaded)
	require.NoError(t, err)
	assert.Equal(t, "Branch feat now has PR #8 (showing #7): press R to load", msg)
}
