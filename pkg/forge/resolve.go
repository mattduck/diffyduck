package forge

import (
	"context"
	"fmt"
	"sort"
	"strings"
)

// Git is the subset of git operations Resolve needs. *git.RealGit satisfies
// it; the interface lives here so this package does not import pkg/git.
type Git interface {
	CurrentBranch() (string, error)
	BranchUpstream(branch string) (remote, merge string, err error)
	RemoteURLs() (map[string]string, error)
	Fetch(ctx context.Context, remote string, refspecs ...string) error
	HasCommit(oid string) bool
	RevParse(ref string) (string, error)
	MergeBase(a, b string) (string, error)
}

// Resolved is a pull request whose commits have been fetched locally.
type Resolved struct {
	PR *PR
	// Remote is the local remote name the PR was fetched from.
	Remote string
	// LocalRef holds the PR head locally, e.g.
	// refs/dfd/remotes/origin/pull/123/head.
	LocalRef string
	// HeadOID is the commit LocalRef points at after the fetch.
	HeadOID string
	// MergeBase is merge-base(PR base, head): the PR's commits are
	// MergeBase..LocalRef.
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

// Resolve looks spec up on the forge, fetches the PR head (and its base
// commit, if missing) from the matching remote into LocalRefName, and
// computes the merge base.
//
// The remote is the one whose URL matches the spec's repo for a URL spec;
// otherwise the current branch's upstream remote, else "origin".
func Resolve(ctx context.Context, g Git, f Forge, spec Spec) (*Resolved, error) {
	branch, _ := g.CurrentBranch()
	if branch == "HEAD" {
		branch = "" // detached
	}
	var upRemote, upMerge string
	if branch != "" {
		upRemote, upMerge, _ = g.BranchUpstream(branch)
	}

	remotes, err := g.RemoteURLs()
	if err != nil {
		return nil, fmt.Errorf("list remotes: %w", err)
	}
	remote, repo, err := pickRemote(spec, remotes, upRemote)
	if err != nil {
		return nil, err
	}

	var pr *PR
	if spec.Current {
		if branch == "" {
			return nil, fmt.Errorf("bare %s needs a checked-out branch (HEAD is detached)", SpecPrefix)
		}
		lookup := branch
		if upRemote == remote && strings.HasPrefix(upMerge, "refs/heads/") {
			lookup = strings.TrimPrefix(upMerge, "refs/heads/")
		}
		pr, err = f.PRForBranch(ctx, repo, lookup)
	} else {
		pr, err = f.PR(ctx, repo, spec.Number)
	}
	if err != nil {
		return nil, err
	}

	localRef := LocalRefName(remote, pr.HeadRemoteRef)
	refspecs := []string{"+" + pr.HeadRemoteRef + ":" + localRef}
	if !g.HasCommit(pr.BaseOID) {
		refspecs = append(refspecs, pr.BaseOID)
	}
	if err := g.Fetch(ctx, remote, refspecs...); err != nil {
		return nil, fmt.Errorf("fetch PR #%d from %s: %w", pr.Number, remote, err)
	}
	head, err := g.RevParse(localRef)
	if err != nil {
		return nil, fmt.Errorf("read fetched PR head: %w", err)
	}
	mb, err := g.MergeBase(pr.BaseOID, head)
	if err != nil {
		return nil, fmt.Errorf("merge base of PR #%d: %w", pr.Number, err)
	}
	if mb == "" {
		return nil, fmt.Errorf("PR #%d: head %s has no common ancestor with base %s", pr.Number, short(head), short(pr.BaseOID))
	}

	res := &Resolved{
		PR:        pr,
		Remote:    remote,
		LocalRef:  localRef,
		HeadOID:   head,
		MergeBase: mb,
		Branch:    pr.HeadRefName,
	}
	if branch != "" && (branch == pr.HeadRefName ||
		(upRemote == remote && upMerge == "refs/heads/"+pr.HeadRefName)) {
		res.Branch = branch
	}
	return res, nil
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
