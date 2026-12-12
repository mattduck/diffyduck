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
	// LookupRepo is the repo the PR was looked up in, from the remote's URL.
	// It differs from Repo when the remote still names a renamed or moved
	// repo, and Load looks the PR up by it (see find).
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
		c := &d.PRs[i]
		if c.Number == number && (c.Repo.Same(repo) || c.LookupRepo.Same(repo)) {
			return &d.PRs[i]
		}
	}
	return nil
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
	return oid, &parsed, nil
}

// record stores pr in CacheRef, and maps branch to it when branch is set.
// lookup is the repo the PR was looked up in (the remote's); the branch
// mapping is keyed by it, and the PR can be found by it as well as by its
// canonical pr.Repo, so a remote that still names a renamed repo hits.
// It is a read-modify-write with compare-and-swap on the ref, retried a
// bounded number of times when another process wrote in between.
func record(g Git, pr *PR, lookup Repo, branch string) error {
	entry := cachedPR{
		Repo:          pr.Repo,
		LookupRepo:    lookup,
		Number:        pr.Number,
		HeadOID:       pr.HeadOID,
		BaseOID:       pr.BaseOID,
		HeadRefName:   pr.HeadRefName,
		HeadRemoteRef: pr.HeadRemoteRef,
	}
	for attempt := 0; attempt < maxCacheWriteAttempts; attempt++ {
		oldOID, d, err := readCache(g)
		if err != nil {
			return fmt.Errorf("record PR #%d: %w", pr.Number, err)
		}
		c := d.find(lookup, pr.Number)
		if c == nil {
			c = d.find(pr.Repo, pr.Number) // recorded before lookup_repo
		}
		if c != nil {
			*c = entry
		} else {
			d.PRs = append(d.PRs, entry)
		}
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
	if !refAt(g, LocalRefName(loc.remote, c.HeadRemoteRef), c.HeadOID) ||
		!refAt(g, LocalBaseRefName(loc.remote, c.HeadRemoteRef), c.BaseOID) {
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
	if err != nil {
		return nil, false, nil // a miss: Resolve refetches and reports
	}
	return loc.resolved(pr, c.HeadOID, mb), true, nil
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
