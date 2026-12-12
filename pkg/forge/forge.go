// Package forge looks up pull requests on a code-hosting service (a "forge")
// and fetches their commits into the local repo.
//
// The only implementation today is GitHub, via the gh CLI (see GitHub). The
// Forge interface keeps callers independent of it, and Mock stands in for it
// in tests. The package is CGO-free so tdb can import it.
package forge

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// Repo identifies a repository on a forge.
type Repo struct {
	Host  string `json:"host"` // e.g. "github.com"
	Owner string `json:"owner"`
	Name  string `json:"name"`
}

// String returns the normalised identity "host/owner/name". It is what dfd
// stores in a comment's PR_REMOTE field: unlike a remote name such as
// "origin", it is the same in every clone.
func (r Repo) String() string {
	if r.IsZero() {
		return ""
	}
	return r.Host + "/" + r.Owner + "/" + r.Name
}

// IsZero reports whether r is unset.
func (r Repo) IsZero() bool { return r == Repo{} }

// Same reports whether r and o name the same repository. Hosts and names are
// compared case-insensitively, as GitHub treats them.
func (r Repo) Same(o Repo) bool {
	return strings.EqualFold(r.Host, o.Host) &&
		strings.EqualFold(r.Owner, o.Owner) &&
		strings.EqualFold(r.Name, o.Name)
}

// PR is what dfd needs to know about a pull request.
type PR struct {
	Repo        Repo // the repo the PR belongs to (its base repo)
	Number      int
	URL         string
	BaseRefName string
	BaseOID     string // base commit GitHub compares against
	HeadRefName string // the PR's branch name
	HeadOID     string // the PR's head commit
	// HeadRemoteRef is the ref on the base repo's remote that holds the head
	// commit, e.g. "refs/pull/123/head". It survives the branch's deletion.
	HeadRemoteRef string
}

// Forge looks up pull requests.
type Forge interface {
	// PR returns pull request number in repo.
	PR(ctx context.Context, repo Repo, number int) (*PR, error)
	// PRForBranch returns the pull request whose head branch is branch.
	PRForBranch(ctx context.Context, repo Repo, branch string) (*PR, error)
}

// ErrNoPR is returned (wrapped) when no pull request matches.
var ErrNoPR = errors.New("no pull request found")

// ErrNoCLI is returned (wrapped) when the forge's CLI is not installed.
var ErrNoCLI = errors.New("gh not found")

// ErrNotAuthenticated is returned (wrapped) when the forge's CLI has no
// credentials for the host.
var ErrNotAuthenticated = errors.New("gh is not authenticated")

func (p *PR) validate() error {
	if p.Number <= 0 || p.HeadOID == "" || p.BaseOID == "" || p.HeadRemoteRef == "" {
		return fmt.Errorf("incomplete pull request data for #%d", p.Number)
	}
	return nil
}
