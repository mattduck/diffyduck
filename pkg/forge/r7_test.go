package forge

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// gh reads a numeric branch name as a PR number; a PR on another branch is
// no match.
func TestGitHubPRForBranch_NumericBranchChecksHeadRef(t *testing.T) {
	gh := &GitHub{Run: func(_ context.Context, args ...string) ([]byte, error) {
		return []byte(prJSON), nil // PR #12 on branch "feat"
	}}
	_, err := gh.PRForBranch(context.Background(), Repo{Host: "github.com", Owner: "o", Name: "r"}, "12")
	require.Error(t, err)
	assert.True(t, errors.Is(err, ErrNoPR), err)
}

// A PR the forge reports under a new (renamed) repo is still found by the
// remote's old name, for both pr:N and bare pr.
func TestLoadHitsAfterRepoRename(t *testing.T) {
	f := newPRFixture(t)
	f.forge.PRs[7].Repo = Repo{Host: "github.com", Owner: "o", Name: "renamed"}
	run(t, f.clone, "checkout", "-q", "-b", "feat")
	cur := Spec{Raw: "pr", Current: true}

	for _, spec := range []Spec{pr7, cur} {
		_, err := Resolve(context.Background(), f.g, f.forge, spec)
		require.NoError(t, err)
		f.forge.Calls = nil
		res, ok, err := Load(f.g, spec)
		require.NoError(t, err)
		require.True(t, ok, spec.Raw)
		assert.Equal(t, "github.com/o/renamed", res.PR.Repo.String(), "the PR keeps its canonical repo")
		assert.Empty(t, f.forge.Calls)
	}
}

// A cached branch mapping to a PR on another head branch (as a cache written
// before PRForBranch checked the head branch could hold) is a miss.
func TestLoadMissesBranchMappingToOtherHead(t *testing.T) {
	f := newPRFixture(t)
	f.forge.Branches = map[string]int{"123": 7} // PR #7's head is "feat"
	run(t, f.clone, "checkout", "-q", "-b", "123")
	cur := Spec{Raw: "pr", Current: true}

	_, err := Resolve(context.Background(), f.g, f.forge, cur)
	require.NoError(t, err)
	_, ok, err := Load(f.g, cur)
	require.NoError(t, err)
	assert.False(t, ok)
}
