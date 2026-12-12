package forge

import (
	"context"
	"fmt"
)

// Mock is an in-memory Forge for tests.
type Mock struct {
	// PRs maps a PR number to the PR returned for it. A PR with a zero Repo
	// is returned with the requested repo filled in.
	PRs map[int]*PR
	// Branches maps a head branch name to a PR number, for PRForBranch.
	Branches map[string]int
	// Err, when set, is returned by every call.
	Err error
	// Calls records each call as "pr <repo> <n>" or "branch <repo> <name>".
	Calls []string
}

// PR implements Forge.
func (m *Mock) PR(_ context.Context, repo Repo, number int) (*PR, error) {
	m.Calls = append(m.Calls, fmt.Sprintf("pr %s %d", repo, number))
	if m.Err != nil {
		return nil, m.Err
	}
	pr, ok := m.PRs[number]
	if !ok {
		return nil, fmt.Errorf("%w: #%d in %s", ErrNoPR, number, repo)
	}
	return withRepo(pr, repo), nil
}

// PRForBranch implements Forge.
func (m *Mock) PRForBranch(_ context.Context, repo Repo, branch string) (*PR, error) {
	m.Calls = append(m.Calls, fmt.Sprintf("branch %s %s", repo, branch))
	if m.Err != nil {
		return nil, m.Err
	}
	n, ok := m.Branches[branch]
	if !ok {
		return nil, fmt.Errorf("%w for branch %q in %s", ErrNoPR, branch, repo)
	}
	pr, ok := m.PRs[n]
	if !ok {
		return nil, fmt.Errorf("%w: #%d in %s", ErrNoPR, n, repo)
	}
	return withRepo(pr, repo), nil
}

func withRepo(pr *PR, repo Repo) *PR {
	cp := *pr
	if cp.Repo.IsZero() {
		cp.Repo = repo
	}
	if cp.HeadRemoteRef == "" {
		cp.HeadRemoteRef = fmt.Sprintf("refs/pull/%d/head", cp.Number)
	}
	return &cp
}
