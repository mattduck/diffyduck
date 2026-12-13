package forge

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"time"
)

// CacheRef holds what dfd last fetched for every pull request in this repo:
// a single JSON blob (see cacheData). Each PR's commits are kept from gc by
// its own refs (LocalRefName, LocalBaseRefName); this ref only says which
// PR they belong to, so a later load needs no network.
//
// It is a rebuildable cache: lost or corrupt contents are a cache miss, and
// the next load rebuilds them from the forge.
const CacheRef = "refs/dfd/prs"

// cacheVersion is bumped when cacheData changes incompatibly; a blob with
// another version is treated as corrupt (a miss).
const cacheVersion = 1

// cacheData is the JSON stored at CacheRef.
type cacheData struct {
	Version int        `json:"version"`
	PRs     []cachedPR `json:"prs"`
	// Branches maps a head branch name (as looked up for bare pr / pr:) to
	// its PR, so the current-branch form also loads without a forge call.
	Branches []cachedBranch `json:"branches"`
}

type cachedPR struct {
	// Repo is the PR's canonical repo, as the forge reported it.
	Repo Repo `json:"repo"`
	// LookupRepos are the repos the PR has been looked up in, from the
	// remotes' URLs. One differs from Repo when a remote still names a
	// renamed or moved repo; Load finds the PR by any of them (see find), so
	// a lookup through one remote does not evict another's.
	LookupRepos []Repo `json:"lookup_repos,omitempty"`
	// LookupRepo is the single lookup repo older dfd versions wrote. readCache
	// moves it into LookupRepos; it is never written.
	LookupRepo    Repo   `json:"lookup_repo,omitempty"`
	Number        int    `json:"number"`
	HeadOID       string `json:"head_oid"`
	BaseOID       string `json:"base_oid"`
	HeadRefName   string `json:"head_ref_name"`
	HeadRemoteRef string `json:"head_remote_ref"`
}

type cachedBranch struct {
	Repo   Repo   `json:"repo"`
	Branch string `json:"branch"`
	Number int    `json:"number"`
}

// maxCacheWriteAttempts bounds the compare-and-swap retry loop in record.
const maxCacheWriteAttempts = 10

// find returns the PR numbered number in repo, matched by its canonical repo
// or the repo it was looked up in.
func (d *cacheData) find(repo Repo, number int) *cachedPR {
	for i := range d.PRs {
		if c := &d.PRs[i]; c.Number == number && c.knownAs(repo) {
			return c
		}
	}
	return nil
}

// knownAs reports whether repo is c's canonical repo or one it was looked
// up in.
func (c *cachedPR) knownAs(repo Repo) bool {
	if c.Repo.Same(repo) {
		return true
	}
	for _, r := range c.LookupRepos {
		if r.Same(repo) {
			return true
		}
	}
	return false
}

// addLookup adds repo to c's lookup repos unless c is already known by it.
func (c *cachedPR) addLookup(repo Repo) {
	if !repo.IsZero() && !c.knownAs(repo) {
		c.LookupRepos = append(c.LookupRepos, repo)
	}
}

func (d *cacheData) findBranch(repo Repo, branch string) *cachedBranch {
	for i := range d.Branches {
		if d.Branches[i].Repo.Same(repo) && d.Branches[i].Branch == branch {
			return &d.Branches[i]
		}
	}
	return nil
}

// readCache reads CacheRef. It returns the ref's oid ("" if the ref is
// missing) and its data, which is empty (not nil) when the ref is missing
// or its contents are corrupt. An error means git itself failed: callers
// that write must stop, not treat it as empty.
func readCache(g Git) (string, *cacheData, error) {
	oid, raw, err := g.ReadRefBlob(CacheRef)
	if err != nil {
		return "", nil, fmt.Errorf("read %s: %w", CacheRef, err)
	}
	d := &cacheData{Version: cacheVersion}
	if oid == "" || raw == nil {
		return oid, d, nil
	}
	var parsed cacheData
	if json.Unmarshal(raw, &parsed) != nil || parsed.Version != cacheVersion {
		return oid, d, nil // corrupt: a miss, replaced by the next write
	}
	for i := range parsed.PRs {
		c := &parsed.PRs[i]
		c.addLookup(c.LookupRepo)
		c.LookupRepo = Repo{}
	}
	return oid, &parsed, nil
}

// record stores pr in CacheRef, and maps branch to it when branch is set.
// lookup is the repo the PR was looked up in (the remote's); the branch
// mapping is keyed by it, and it joins the PR's lookup repos, so the PR is
// found by its canonical pr.Repo and by every remote it was looked up
// through, including one that still names a renamed repo.
//
// remote is the local remote the PR was fetched from. The head and base
// recorded are what its LocalRefName and LocalBaseRefName hold when each
// write is attempted, not pr's: a concurrent Resolve of the same PR may have
// moved them since this one fetched, and Load needs the record to match
// the refs. pr's are used only when a ref cannot be read.
//
// It is a read-modify-write with compare-and-swap on the ref, retried a
// bounded number of times when another process wrote in between.
func record(g Git, pr *PR, lookup Repo, remote, branch string) error {
	for attempt := 0; attempt < maxCacheWriteAttempts; attempt++ {
		oldOID, d, err := readCache(g)
		if err != nil {
			return fmt.Errorf("record PR #%d: %w", pr.Number, err)
		}
		entry := cachedPR{
			Repo:          pr.Repo,
			Number:        pr.Number,
			HeadOID:       pr.HeadOID,
			BaseOID:       pr.BaseOID,
			HeadRefName:   pr.HeadRefName,
			HeadRemoteRef: pr.HeadRemoteRef,
		}
		if oid, err := g.RevParse(LocalRefName(remote, pr.HeadRemoteRef)); err == nil {
			entry.HeadOID = oid
		}
		if oid, err := g.RevParse(LocalBaseRefName(remote, pr.HeadRemoteRef)); err == nil {
			entry.BaseOID = oid
		}
		c := d.find(pr.Repo, pr.Number)
		if c == nil {
			c = d.find(lookup, pr.Number)
		}
		if c != nil {
			entry.LookupRepos = c.LookupRepos
			entry.addLookup(c.Repo) // the repo's old canonical name, after a rename
			*c = entry
		} else {
			d.PRs = append(d.PRs, entry)
			c = &d.PRs[len(d.PRs)-1]
		}
		c.addLookup(lookup)
		if branch != "" {
			if b := d.findBranch(lookup, branch); b != nil {
				b.Number = pr.Number
			} else {
				d.Branches = append(d.Branches, cachedBranch{Repo: lookup, Branch: branch, Number: pr.Number})
			}
		}
		raw, err := json.Marshal(d)
		if err != nil {
			return fmt.Errorf("record PR #%d: %w", pr.Number, err)
		}
		newOID, err := g.WriteBlob(raw)
		if err != nil {
			return fmt.Errorf("record PR #%d: write blob: %w", pr.Number, err)
		}
		reason := fmt.Sprintf("dfd: record PR #%d (%d PRs)", pr.Number, len(d.PRs))
		swapped, err := g.CompareAndSwapRef(CacheRef, newOID, oldOID, reason)
		if err != nil {
			return fmt.Errorf("record PR #%d: %w", pr.Number, err)
		}
		if swapped {
			return nil
		}
		// Another process wrote in between: re-read and retry, with a
		// little jitter so two writers do not retry in lockstep.
		time.Sleep(time.Duration(rand.IntN(5)+1) * time.Millisecond)
	}
	return fmt.Errorf("record PR #%d: %s kept changing (%d attempts)", pr.Number, CacheRef, maxCacheWriteAttempts)
}

// Load returns spec's pull request as last recorded by Resolve, with no
// network call. ok is false on a cache miss: no record (for bare pr / pr:,
// none for the current branch), or the PR's local refs no longer point at
// the recorded commits (deleted, or moved by a fetch that did not record).
// A broken cache ref is a miss too. err is set only for problems Resolve
// would also hit, such as a detached HEAD for bare pr: or no usable remote.
func Load(g Git, spec Spec) (res *Resolved, ok bool, err error) {
	loc, err := locate(g, spec)
	if err != nil {
		return nil, false, err
	}
	_, d, readErr := readCache(g)
	if readErr != nil {
		return nil, false, nil
	}
	number := spec.Number
	if spec.Current {
		b := d.findBranch(loc.repo, loc.lookup)
		if b == nil {
			return nil, false, nil
		}
		number = b.Number
	}
	c := d.find(loc.repo, number)
	if c == nil || c.HeadOID == "" || c.BaseOID == "" || c.HeadRemoteRef == "" {
		return nil, false, nil
	}
	// A branch mapping whose PR has another head branch is a miss (a cache
	// written before PRForBranch checked the head branch could map branch
	// "123" to PR #123); Resolve looks the branch up again.
	if spec.Current && c.HeadRefName != loc.lookup {
		return nil, false, nil
	}
	// The record holds the head last fetched through any remote. Any
	// remote whose refs hold it will do: they keep its commits from gc.
	remote := ""
	for _, r := range loc.remotesFirst() {
		if refAt(g, LocalRefName(r, c.HeadRemoteRef), c.HeadOID) &&
			refAt(g, LocalBaseRefName(r, c.HeadRemoteRef), c.BaseOID) {
			remote = r
			break
		}
	}
	if remote == "" {
		return nil, false, nil
	}
	pr := &PR{
		Repo:          c.Repo,
		Number:        c.Number,
		HeadRefName:   c.HeadRefName,
		HeadOID:       c.HeadOID,
		BaseOID:       c.BaseOID,
		HeadRemoteRef: c.HeadRemoteRef,
	}
	mb, err := mergeBase(g, pr, c.HeadOID)
	if err != nil || mb == "" {
		return nil, false, nil // a miss: Resolve refetches and reports
	}
	res = loc.resolved(pr, c.HeadOID, mb)
	res.LocalRef = LocalRefName(remote, c.HeadRemoteRef)
	return res, true, nil
}

func refAt(g Git, ref, oid string) bool {
	got, err := g.RevParse(ref)
	return err == nil && got == oid
}

// Check asks the forge whether a pull request loaded from the cache has
// changed since it was recorded. It fetches nothing and writes nothing. It
// returns a message for the user when the head or base moved, or when the
// current branch now maps to a different PR (bare pr / pr:), and "" when
// nothing changed.
func Check(ctx context.Context, g Git, f Forge, spec Spec, loaded *Resolved) (string, error) {
	loc, err := locate(g, spec)
	if err != nil {
		return "", err
	}
	pr, err := loc.lookupPR(ctx, f, spec)
	if err != nil {
		return "", err
	}
	n := loaded.PR.Number
	switch {
	case pr.Number != n:
		return fmt.Sprintf("Branch %s now has PR #%d (showing #%d): press R to load", loc.lookup, pr.Number, n), nil
	case pr.HeadOID != loaded.PR.HeadOID:
		return fmt.Sprintf("PR #%d has new commits: press R to load", n), nil
	case pr.BaseOID != loaded.PR.BaseOID:
		return fmt.Sprintf("PR #%d's base has moved: press R to load", n), nil
	}
	return "", nil
}
