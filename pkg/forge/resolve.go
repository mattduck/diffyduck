package forge

import (
	"context"
	"fmt"
	"sort"
	"strings"
)

// Git is the subset of git operations this package needs. *git.RealGit
// satisfies it; the interface lives here so this package does not import
// pkg/git.
type Git interface {
	CurrentBranch() (string, error)
	BranchUpstream(branch string) (remote, merge string, err error)
	RemoteURLs() (map[string]string, error)
	Fetch(ctx context.Context, remote string, refspecs ...string) error
	HasCommit(oid string) bool
	RevParse(ref string) (string, error)
	MergeBase(a, b string) (string, error)
	UpdateRef(ref, oid string) error
	ReadRefBlob(ref string) (oid string, data []byte, err error)
	WriteBlob(data []byte) (string, error)
	CompareAndSwapRef(ref, newOID, oldOID, reason string) (swapped bool, err error)
}

// Resolved is a pull request whose commits are present locally.
type Resolved struct {
	PR *PR
	// Remote is the local remote name the PR was fetched from.
	Remote string
	// LocalRef holds the PR head locally, e.g.
	// refs/dfd/remotes/origin/pull/123/head.
	LocalRef string
	// HeadOID is the PR head commit. Views use it rather than LocalRef, so
	// a fetch from another worktree cannot change what an open view shows.
	HeadOID string
	// MergeBase is merge-base(PR base, head): the PR's commits are
	// MergeBase..HeadOID.
	MergeBase string
	// Branch is the branch name to record on comments made while viewing the
	// PR: the local branch when the PR is the checked-out branch, else the
	// PR's head branch name.
	Branch string
}

// LocalRefPrefix is the namespace fetched pull request heads are stored
// under. It mirrors the remote's own ref path the way refs/remotes/<remote>/
// mirrors its branches.
const LocalRefPrefix = "refs/dfd/remotes/"

// LocalRefName returns where the head of remoteRef (e.g. refs/pull/123/head)
// on remote is stored locally.
func LocalRefName(remote, remoteRef string) string {
	return LocalRefPrefix + remote + "/" + strings.TrimPrefix(remoteRef, "refs/")
}

// LocalBaseRefName returns the sibling of LocalRefName(remote, headRemoteRef)
// that holds the PR's base commit, e.g. refs/dfd/remotes/origin/pull/123/base.
// Keeping a ref to it stops gc from reaping a base fetched by OID.
func LocalBaseRefName(remote, headRemoteRef string) string {
	head := LocalRefName(remote, headRemoteRef)
	if dir, ok := strings.CutSuffix(head, "/head"); ok {
		return dir + "/base"
	}
	return head + "-base"
}

// location is where a spec is looked up: worked out from local git state
// only, with no network.
type location struct {
	branch   string // checked-out branch; "" when detached
	upRemote string // its upstream remote and merge ref, if any
	upMerge  string
	remote   string // the remote to query and fetch from
	repo     Repo
	lookup   string // for a Current spec, the branch name to look the PR up by
}

func locate(g Git, spec Spec) (*location, error) {
	if spec.Raw == BareSpec {
		if _, err := g.RevParse(BareSpec); err == nil {
			return nil, fmt.Errorf("%q is both a git ref and the current branch's pull request: write %s for the pull request, or the full ref name (e.g. refs/heads/%s)", BareSpec, SpecPrefix, BareSpec)
		}
	}
	loc := &location{}
	loc.branch, _ = g.CurrentBranch()
	if loc.branch == "HEAD" {
		loc.branch = "" // detached
	}
	if loc.branch != "" {
		loc.upRemote, loc.upMerge, _ = g.BranchUpstream(loc.branch)
	}

	remotes, err := g.RemoteURLs()
	if err != nil {
		return nil, fmt.Errorf("list remotes: %w", err)
	}
	loc.remote, loc.repo, err = pickRemote(spec, remotes, loc.upRemote)
	if err != nil {
		return nil, err
	}
	if spec.Current {
		if loc.branch == "" {
			return nil, fmt.Errorf("bare %s needs a checked-out branch (HEAD is detached)", spec.Raw)
		}
		loc.lookup = loc.branch
		if loc.upRemote == loc.remote && strings.HasPrefix(loc.upMerge, "refs/heads/") {
			loc.lookup = strings.TrimPrefix(loc.upMerge, "refs/heads/")
		}
	}
	return loc, nil
}

// lookupPR asks the forge for spec's pull request.
func (loc *location) lookupPR(ctx context.Context, f Forge, spec Spec) (*PR, error) {
	if spec.Current {
		return f.PRForBranch(ctx, loc.repo, loc.lookup)
	}
	return f.PR(ctx, loc.repo, spec.Number)
}

// resolved builds the Resolved for pr with head and merge base mb.
func (loc *location) resolved(pr *PR, head, mb string) *Resolved {
	res := &Resolved{
		PR:        pr,
		Remote:    loc.remote,
		LocalRef:  LocalRefName(loc.remote, pr.HeadRemoteRef),
		HeadOID:   head,
		MergeBase: mb,
		Branch:    pr.HeadRefName,
	}
	if loc.branch != "" && (loc.branch == pr.HeadRefName ||
		(loc.upRemote == loc.remote && loc.upMerge == "refs/heads/"+pr.HeadRefName)) {
		res.Branch = loc.branch
	}
	return res
}

func mergeBase(g Git, pr *PR, head string) (string, error) {
	mb, err := g.MergeBase(pr.BaseOID, head)
	if err != nil {
		return "", fmt.Errorf("merge base of PR #%d: %w", pr.Number, err)
	}
	if mb == "" {
		return "", fmt.Errorf("PR #%d: head %s has no common ancestor with base %s", pr.Number, short(head), short(pr.BaseOID))
	}
	return mb, nil
}

// Resolve looks spec up on the forge, fetches the PR head into LocalRefName
// (and its base commit, if missing, into LocalBaseRefName), computes the
// merge base, and records the PR in the local cache (see Load).
//
// The remote is the one whose URL matches the spec's repo for a URL spec;
// otherwise the current branch's upstream remote, else "origin".
func Resolve(ctx context.Context, g Git, f Forge, spec Spec) (*Resolved, error) {
	loc, err := locate(g, spec)
	if err != nil {
		return nil, err
	}
	pr, err := loc.lookupPR(ctx, f, spec)
	if err != nil {
		return nil, err
	}

	localRef := LocalRefName(loc.remote, pr.HeadRemoteRef)
	refspecs := []string{"+" + pr.HeadRemoteRef + ":" + localRef}
	if !g.HasCommit(pr.BaseOID) {
		refspecs = append(refspecs, pr.BaseOID)
	}
	if err := g.Fetch(ctx, loc.remote, refspecs...); err != nil {
		return nil, fmt.Errorf("fetch PR #%d from %s: %w", pr.Number, loc.remote, err)
	}
	head, err := g.RevParse(localRef)
	if err != nil {
		return nil, fmt.Errorf("read fetched PR head: %w", err)
	}
	if err := g.UpdateRef(LocalBaseRefName(loc.remote, pr.HeadRemoteRef), pr.BaseOID); err != nil {
		return nil, fmt.Errorf("record PR #%d base: %w", pr.Number, err)
	}
	mb, err := mergeBase(g, pr, head)
	if err != nil {
		return nil, err
	}

	// Record what was fetched (head as fetched, which may be newer than
	// what gh reported a moment earlier).
	rec := *pr
	rec.HeadOID = head
	branch := ""
	if spec.Current {
		branch = loc.lookup
	}
	if err := record(g, &rec, loc.repo, branch); err != nil {
		return nil, err
	}
	return loc.resolved(&rec, head, mb), nil
}

// pickRemote chooses the remote to query and fetch from.
func pickRemote(spec Spec, remotes map[string]string, upstream string) (string, Repo, error) {
	if !spec.URLRepo.IsZero() {
		names := make([]string, 0, len(remotes))
		for name := range remotes {
			names = append(names, name)
		}
		sort.Strings(names) // deterministic when several remotes match
		for _, name := range names {
			if r, err := ParseRemoteURL(remotes[name]); err == nil && r.Same(spec.URLRepo) {
				return name, r, nil
			}
		}
		return "", Repo{}, fmt.Errorf("%s is not a remote of this repo (no remote URL matches)", spec.URLRepo)
	}
	var lastErr error
	for _, name := range []string{upstream, "origin"} {
		if name == "" {
			continue
		}
		u, ok := remotes[name]
		if !ok {
			continue
		}
		r, err := ParseRemoteURL(u)
		if err != nil {
			// An upstream on a non-forge remote (a local path, say) falls
			// through to origin.
			lastErr = fmt.Errorf("remote %s: %w", name, err)
			continue
		}
		return name, r, nil
	}
	if lastErr != nil {
		return "", Repo{}, lastErr
	}
	return "", Repo{}, fmt.Errorf("no remote to look up %s in: the branch has no upstream and there is no origin remote", spec.Raw)
}

func short(oid string) string {
	if len(oid) > 12 {
		return oid[:12]
	}
	return oid
}
