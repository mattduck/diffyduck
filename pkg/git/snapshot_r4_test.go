package git

import (
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// newSnapshotTestRepo makes a repo with one commit and returns it and the
// commit's SHA.
func newSnapshotTestRepo(t *testing.T) (*RealGit, string, string) {
	t.Helper()
	// CreateSnapshot's commit-tree needs an identity too, which a config
	// with user.useConfigOnly and no user set doesn't give.
	for _, kv := range [][2]string{
		{"GIT_AUTHOR_NAME", "Test"}, {"GIT_AUTHOR_EMAIL", "test@test.com"},
		{"GIT_COMMITTER_NAME", "Test"}, {"GIT_COMMITTER_EMAIL", "test@test.com"},
	} {
		t.Setenv(kv[0], kv[1])
	}
	dir := t.TempDir()
	runGit(t, dir, "init")
	writeFile(t, dir, "test.txt", "hello")
	runGit(t, dir, "add", "test.txt")
	runGitWithEnv(t, dir, []string{
		"GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@test.com",
		"GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@test.com",
	}, "commit", "--no-verify", "-m", "initial")
	base := strings.TrimSpace(runGit(t, dir, "rev-parse", "HEAD"))
	return NewWithDir(dir), dir, base
}

// Two snapshots taken at once in one process (S batches a history build and
// a new snapshot) must not share a temporary index.
func TestRealGit_CreateSnapshot_Concurrent(t *testing.T) {
	g, dir, base := newSnapshotTestRepo(t)
	writeFile(t, dir, "test.txt", "changed")
	writeFile(t, dir, "new.txt", "untracked")

	const n = 8
	var wg sync.WaitGroup
	errs := make([]error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, errs[i] = g.CreateSnapshot(base, "dfd: concurrent")
		}(i)
	}
	wg.Wait()
	for i, err := range errs {
		assert.NoError(t, err, "snapshot %d", i)
	}
}

// Deleting a snapshot ref that is a symbolic ref must delete only that ref,
// never the branch it points at.
func TestRealGit_DeleteSnapshotRefs_SymbolicRefKeepsBranch(t *testing.T) {
	g, dir, base := newSnapshotTestRepo(t)
	runGit(t, dir, "branch", "topic", base)
	runGit(t, dir, "symbolic-ref", "refs/dfd/snapshots/x/"+base, "refs/heads/topic")

	require.NoError(t, g.DeleteSnapshotRefs("x", base))
	runGit(t, dir, "rev-parse", "--verify", "refs/heads/topic")
	assert.Empty(t, strings.TrimSpace(runGit(t, dir, "for-each-ref", "refs/dfd/snapshots/")), "single delete removes the snapshot ref")

	runGit(t, dir, "symbolic-ref", "refs/dfd/snapshots/x/"+base, "refs/heads/topic")
	require.NoError(t, g.DeleteSnapshotRefs("", ""))
	runGit(t, dir, "rev-parse", "--verify", "refs/heads/topic")
	assert.Empty(t, strings.TrimSpace(runGit(t, dir, "for-each-ref", "refs/dfd/snapshots/")), "bulk delete removes the snapshot ref")
}

// Expiry reads branch names with non-ASCII spaces intact.
func TestRealGit_ExpireSnapshotRefs_UnicodeSpaceInBranch(t *testing.T) {
	g, dir, base := newSnapshotTestRepo(t)
	old := strings.TrimSpace(runGitWithEnv(t, dir, []string{
		"GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@test.com",
		"GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@test.com",
		"GIT_COMMITTER_DATE=2000-01-01T00:00:00Z",
	}, "commit-tree", base+"^{tree}", "-p", base, "-m", "dfd: old"))
	ref := "refs/dfd/snapshots/release\u00a0candidate/" + base
	runGit(t, dir, "update-ref", ref, old)

	expired, err := g.expiredSnapshotRefs(time.Now().AddDate(0, 0, -14))
	require.NoError(t, err)
	require.Len(t, expired, 1)
	assert.Equal(t, ref, expired[0].ref)
}

// Two sessions that both chose tip P as parent: the second update must fail
// and leave the first session's snapshot as the tip.
func TestRealGit_UpdateSnapshotRef_RejectsStaleParent(t *testing.T) {
	g, _, base := newSnapshotTestRepo(t)

	p, err := g.CreateSnapshot(base, "dfd: p")
	require.NoError(t, err)
	require.NoError(t, g.UpdateSnapshotRef("main", base, p, ""))

	c1, err := g.CreateSnapshot(p, "dfd: c1")
	require.NoError(t, err)
	c2, err := g.CreateSnapshot(p, "dfd: c2")
	require.NoError(t, err)

	require.NoError(t, g.UpdateSnapshotRef("main", base, c1, p))
	err = g.UpdateSnapshotRef("main", base, c2, p)
	require.ErrorIs(t, err, ErrSnapshotRefMoved)

	// A first snapshot must not replace a chain it didn't see.
	err = g.UpdateSnapshotRef("main", base, c2, "")
	require.ErrorIs(t, err, ErrSnapshotRefMoved)

	refs, err := g.ListSnapshotRefs("main", base)
	require.NoError(t, err)
	require.Len(t, refs, 2)
	assert.Equal(t, c1, refs[1].SHA)
}

// Publishing through a symbolic snapshot ref must not move the branch it
// points at.
func TestRealGit_UpdateSnapshotRef_SymbolicRefKeepsBranch(t *testing.T) {
	g, dir, base := newSnapshotTestRepo(t)
	runGit(t, dir, "branch", "topic", base)
	runGit(t, dir, "symbolic-ref", "refs/dfd/snapshots/x/"+base, "refs/heads/topic")

	snap, err := g.CreateSnapshot(base, "dfd: s")
	require.NoError(t, err)
	require.NoError(t, g.UpdateSnapshotRef("x", base, snap, base))

	assert.Equal(t, base, strings.TrimSpace(runGit(t, dir, "rev-parse", "refs/heads/topic")))
}

// Expiry must not delete a ref that was moved to a fresh snapshot after it
// was judged old, nor delete the branch a symbolic snapshot ref points at.
func TestRealGit_ExpireSnapshotRefs_KeepsMovedRefAndBranch(t *testing.T) {
	g, dir, base := newSnapshotTestRepo(t)
	old := strings.TrimSpace(runGitWithEnv(t, dir, []string{
		"GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@test.com",
		"GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@test.com",
		"GIT_COMMITTER_DATE=2000-01-01T00:00:00Z",
	}, "commit-tree", base+"^{tree}", "-p", base, "-m", "dfd: old"))
	runGit(t, dir, "update-ref", "refs/dfd/snapshots/a/"+base, old)
	runGit(t, dir, "branch", "topic", old)
	runGit(t, dir, "symbolic-ref", "refs/dfd/snapshots/b/"+base, "refs/heads/topic")

	expired, err := g.expiredSnapshotRefs(time.Now().AddDate(0, 0, -14))
	require.NoError(t, err)
	require.Len(t, expired, 2)

	// Another session saves a new snapshot under a's name before deletion.
	fresh, err := g.CreateSnapshot(old, "dfd: fresh")
	require.NoError(t, err)
	require.NoError(t, g.UpdateSnapshotRef("a", base, fresh, old))

	assert.Equal(t, 1, g.deleteRefTips(expired))
	assert.Equal(t, fresh, strings.TrimSpace(runGit(t, dir, "rev-parse", "refs/dfd/snapshots/a/"+base)))
	assert.Equal(t, old, strings.TrimSpace(runGit(t, dir, "rev-parse", "refs/heads/topic")))
	out := runGit(t, dir, "for-each-ref", "refs/dfd/snapshots/b/")
	assert.Empty(t, strings.TrimSpace(out), "the symbolic ref itself is expired")
}

// Failing to read the snapshot ref is an error, not an empty history.
func TestRealGit_ListSnapshotRefs_ReadFailureIsError(t *testing.T) {
	g := NewWithDir(t.TempDir()) // not a repository
	refs, err := g.ListSnapshotRefs("main", strings.Repeat("a", 40))
	assert.Error(t, err)
	assert.Nil(t, refs)
}

// A ref deleted since the caller read it (startup expiry) is reported as
// moved, so the TUI can tell it from a real failure.
func TestRealGit_UpdateSnapshotRef_DeletedRefIsMoved(t *testing.T) {
	g, _, base := newSnapshotTestRepo(t)
	p, err := g.CreateSnapshot(base, "dfd: p")
	require.NoError(t, err)
	require.NoError(t, g.UpdateSnapshotRef("main", base, p, ""))
	require.NoError(t, g.DeleteSnapshotRefs("main", base))

	c, err := g.CreateSnapshot(p, "dfd: c")
	require.NoError(t, err)
	require.ErrorIs(t, g.UpdateSnapshotRef("main", base, c, p), ErrSnapshotRefMoved)

	tip, err := g.SnapshotRefTip("main", base)
	require.NoError(t, err)
	assert.Equal(t, "", tip)
	require.NoError(t, g.UpdateSnapshotRef("main", base, c, tip))
}
