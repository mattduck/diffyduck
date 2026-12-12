package forge

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const prJSON = `{"number":12,"url":"https://github.com/Owner/Repo/pull/12",
"baseRefName":"main","baseRefOid":"b0","headRefName":"feat","headRefOid":"h0"}`

func TestGitHubPR(t *testing.T) {
	var gotArgs []string
	gh := &GitHub{Run: func(_ context.Context, args ...string) ([]byte, error) {
		gotArgs = args
		return []byte(prJSON), nil
	}}
	repo := Repo{Host: "github.com", Owner: "owner", Name: "repo"}
	pr, err := gh.PR(context.Background(), repo, 12)
	require.NoError(t, err)

	// Spelled out rather than prJSONFields, so dropping a field PR needs fails.
	assert.Equal(t, []string{"pr", "view", "12", "-R", "github.com/owner/repo", "--json",
		"number,url,baseRefName,baseRefOid,headRefName,headRefOid"}, gotArgs)
	assert.Equal(t, &PR{
		Repo:          Repo{Host: "github.com", Owner: "Owner", Name: "Repo"}, // canonical, from the URL
		Number:        12,
		URL:           "https://github.com/Owner/Repo/pull/12",
		BaseRefName:   "main",
		BaseOID:       "b0",
		HeadRefName:   "feat",
		HeadOID:       "h0",
		HeadRemoteRef: "refs/pull/12/head",
	}, pr)
}

func TestGitHubPRForBranch(t *testing.T) {
	var gotArgs []string
	gh := &GitHub{Run: func(_ context.Context, args ...string) ([]byte, error) {
		gotArgs = args
		return []byte(prJSON), nil
	}}
	pr, err := gh.PRForBranch(context.Background(), Repo{Host: "github.com", Owner: "o", Name: "r"}, "feat")
	require.NoError(t, err)
	assert.Equal(t, "feat", gotArgs[2])
	assert.Equal(t, 12, pr.Number)
}

func TestGitHubErrors(t *testing.T) {
	repo := Repo{Host: "github.com", Owner: "o", Name: "r"}
	cases := []struct {
		name string
		err  error
		want error
	}{
		{"missing gh", &ghError{err: exec.ErrNotFound}, ErrNoCLI},
		{"not authenticated", &ghError{stderr: "To get started with GitHub CLI, please run:  gh auth login", err: errors.New("exit status 4")}, ErrNotAuthenticated},
		{"no PR for branch", &ghError{stderr: `no pull requests found for branch "x"`, err: errors.New("exit status 1")}, ErrNoPR},
		{"no PR number", &ghError{stderr: "GraphQL: Could not resolve to a PullRequest with the number of 999.", err: errors.New("exit status 1")}, ErrNoPR},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gh := &GitHub{Run: func(context.Context, ...string) ([]byte, error) { return nil, tc.err }}
			_, err := gh.PR(context.Background(), repo, 1)
			assert.ErrorIs(t, err, tc.want)
		})
	}

	t.Run("other errors pass through", func(t *testing.T) {
		boom := fmt.Errorf("boom")
		gh := &GitHub{Run: func(context.Context, ...string) ([]byte, error) { return nil, boom }}
		_, err := gh.PR(context.Background(), repo, 1)
		assert.ErrorIs(t, err, boom)
	})

	t.Run("incomplete data", func(t *testing.T) {
		gh := &GitHub{Run: func(context.Context, ...string) ([]byte, error) { return []byte(`{"number":1}`), nil }}
		_, err := gh.PR(context.Background(), repo, 1)
		assert.Error(t, err)
	})
}

func TestMock(t *testing.T) {
	m := &Mock{
		PRs:      map[int]*PR{5: {Number: 5, HeadRefName: "feat", BaseOID: "b", HeadOID: "h"}},
		Branches: map[string]int{"feat": 5},
	}
	repo := Repo{Host: "github.com", Owner: "o", Name: "r"}
	pr, err := m.PR(context.Background(), repo, 5)
	require.NoError(t, err)
	assert.Equal(t, repo, pr.Repo)
	assert.Equal(t, "refs/pull/5/head", pr.HeadRemoteRef)

	pr, err = m.PRForBranch(context.Background(), repo, "feat")
	require.NoError(t, err)
	assert.Equal(t, 5, pr.Number)

	_, err = m.PR(context.Background(), repo, 6)
	assert.ErrorIs(t, err, ErrNoPR)
	_, err = m.PRForBranch(context.Background(), repo, "other")
	assert.ErrorIs(t, err, ErrNoPR)
	assert.Equal(t, []string{"pr github.com/o/r 5", "branch github.com/o/r feat", "pr github.com/o/r 6", "branch github.com/o/r other"}, m.Calls)
}
