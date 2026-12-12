package main

import (
	"context"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/mattduck/diffyduck/internal/tui"
	"github.com/mattduck/diffyduck/pkg/forge"
	"github.com/mattduck/diffyduck/pkg/git"
)

// prResolver looks up a pull request spec and makes its commits available
// locally.
type prResolver func(forge.Spec) (*forge.Resolved, error)

// prFetchTimeout bounds one gh lookup plus fetch.
const prFetchTimeout = 2 * time.Minute

// prCheckTimeout bounds the background check for a newer version of a PR
// loaded from the cache.
const prCheckTimeout = 30 * time.Second

// newPRResolver returns a resolver backed by gh and the repo in cwd that
// always looks the PR up and fetches it (first load, and R). When progress
// is non-nil it prints a line before each lookup (not during the TUI, where
// it would corrupt the screen).
func newPRResolver(g *git.RealGit, f forge.Forge, progress io.Writer) prResolver {
	return func(spec forge.Spec) (*forge.Resolved, error) {
		if progress != nil {
			fmt.Fprintf(progress, "Fetching %s...\n", spec.Raw)
		}
		ctx, cancel := context.WithTimeout(context.Background(), prFetchTimeout)
		defer cancel()
		return forge.Resolve(ctx, g, f, spec)
	}
}

// newCachedPRResolver returns a resolver that loads a PR from the local
// cache (forge.Load) with no network call when it can, and otherwise falls
// back to fetch. Each cache hit is passed to onHit, so it can be checked
// for a newer version once the TUI is up.
func newCachedPRResolver(g *git.RealGit, fetch prResolver, onHit func(forge.Spec, *forge.Resolved)) prResolver {
	return func(spec forge.Spec) (*forge.Resolved, error) {
		res, ok, err := forge.Load(g, spec)
		if err != nil {
			return nil, err
		}
		if ok {
			onHit(spec, res)
			return res, nil
		}
		return fetch(spec)
	}
}

// splitRange splits a revision range "a..b" or "a...b" into its sides. op is
// empty when ref is not a range. A ref that is itself a well-formed PR spec is
// never split, so a PR URL with ".." in its query or fragment stays whole.
func splitRange(ref string) (left, op, right string) {
	if _, ok, err := forge.ParseSpec(ref); ok && err == nil {
		return ref, "", ""
	}
	if i := strings.Index(ref, "..."); i >= 0 {
		return ref[:i], "...", ref[i+3:]
	}
	if i := strings.Index(ref, ".."); i >= 0 {
		return ref[:i], "..", ref[i+2:]
	}
	return ref, "", ""
}

// isPRSpec reports whether s is written as a pull request (well-formed or not).
func isPRSpec(s string) bool {
	_, ok, _ := forge.ParseSpec(s)
	return ok
}

// hasPRRefs reports whether any ref, or either side of a range, names a pull
// request.
func hasPRRefs(refs []string) bool {
	for _, ref := range refs {
		left, op, right := splitRange(ref)
		if isPRSpec(left) || (op != "" && isPRSpec(right)) {
			return true
		}
	}
	return false
}

// expandPRRefs rewrites pull request specs (pr:N, bare pr:, PR URLs) in refs
// into commit SHAs, resolving each distinct spec once:
//
//   - a lone spec becomes the PR's commits: <merge-base>..<head> for log,
//     <merge-base> <head> for diff (git diff A..B is git diff A B, and two
//     refs keep the content fetcher off the working tree), and the head
//     for show;
//   - a spec inside a range or next to another ref becomes the head.
//
// The head is the SHA the PR's local ref held when it was resolved, not the
// ref name, so a fetch from another worktree cannot change an open view.
//
// It returns the new refs and the distinct PRs whose commits are shown, in
// order: a PR named only on the excluded (left) side of a ".." range, as in
// pr:N..main, is resolved but not returned, so comments are not tagged with it.
func expandPRRefs(cmd string, refs []string, resolve prResolver) ([]string, []*forge.Resolved, error) {
	cache := map[string]*forge.Resolved{}
	var prs []*forge.Resolved
	get := func(s string, shown bool) (*forge.Resolved, bool, error) {
		spec, ok, err := forge.ParseSpec(s)
		if !ok {
			return nil, false, nil
		}
		if err != nil {
			return nil, true, err
		}
		// Bare pr is keyed apart from pr:, so it always reaches the check
		// that refuses it when pr is also a git ref.
		key := fmt.Sprintf("%t|%t|%s|%d", spec.Current, spec.Raw == forge.BareSpec, spec.URLRepo, spec.Number)
		r, seen := cache[key]
		if !seen {
			r, err = resolve(spec)
			if err != nil {
				return nil, true, fmt.Errorf("%s: %w", s, err)
			}
			cache[key] = r
		}
		if !shown {
			return r, true, nil
		}
		dup := false
		for _, p := range prs {
			if p.PR.Repo.Same(r.PR.Repo) && p.PR.Number == r.PR.Number {
				dup = true
			}
		}
		if !dup {
			prs = append(prs, r)
		}
		return r, true, nil
	}

	if _, op, _ := splitRange(firstOr(refs)); len(refs) == 1 && op == "" {
		r, ok, err := get(refs[0], true)
		if err != nil {
			return nil, nil, err
		}
		if ok {
			switch cmd {
			case "log":
				return []string{r.MergeBase + ".." + r.HeadOID}, prs, nil
			case "diff":
				return []string{r.MergeBase, r.HeadOID}, prs, nil
			default: // show
				return []string{r.HeadOID}, prs, nil
			}
		}
	}

	out := make([]string, len(refs))
	for i, ref := range refs {
		left, op, right := splitRange(ref)
		sides := []string{left}
		if op != "" {
			sides = append(sides, right)
		}
		for j, side := range sides {
			// The left side of a ".." range is excluded from what is shown
			// ("..." shows both sides).
			r, ok, err := get(side, op != ".." || j == 1)
			if err != nil {
				return nil, nil, err
			}
			if ok {
				sides[j] = r.HeadOID
			}
		}
		out[i] = strings.Join(sides, op)
	}
	return out, prs, nil
}

func firstOr(refs []string) string {
	if len(refs) == 0 {
		return ""
	}
	return refs[0]
}

// prSession keeps what dfd needs to refetch the pull request(s) named on the
// command line when the view is reloaded (R).
type prSession struct {
	orig    []string    // refs as the user wrote them
	resolve prResolver  // used on reload: always refetches, prints nothing
	current *tui.PRInfo // the single PR being viewed; nil if none or several
	// cached are the PRs the first load took from the local cache; the
	// TUI checks them for a newer version in the background.
	cached []cachedPR
	check  func(forge.Spec, *forge.Resolved) (string, error)
}

// cachedPR is a PR loaded from the cache: the spec as written and what was
// loaded for it.
type cachedPR struct {
	spec forge.Spec
	res  *forge.Resolved
}

// apply expands the PR specs in s.orig into args.refs, re-derives the mode,
// and records the PR to tag comments with.
func (s *prSession) apply(args *parsedArgs, resolve prResolver) error {
	refs, prs, err := expandPRRefs(args.cmd, s.orig, resolve)
	if err != nil {
		return err
	}
	args.refs = refs
	args.deriveMode()
	s.current = nil
	if len(prs) == 1 {
		r := prs[0]
		s.current = &tui.PRInfo{
			Repo:    r.PR.Repo.String(),
			Number:  r.PR.Number,
			Branch:  r.Branch,
			HeadOID: r.HeadOID,
		}
	}
	return nil
}

// reload refetches the PR(s) and returns args with refreshed refs.
func (s *prSession) reload(args parsedArgs) (parsedArgs, error) {
	if s == nil {
		return args, nil
	}
	err := s.apply(&args, s.resolve)
	return args, err
}

// options returns the TUI options for the PR being viewed: tag new comments
// with it and, unless -b chose a branch, show comments on its branch.
func (s *prSession) options(filterBranch string) []tui.Option {
	if s == nil || s.current == nil {
		return nil
	}
	opts := []tui.Option{tui.WithPR(*s.current)}
	if filterBranch == "" {
		opts = append(opts, tui.WithCommentBranch(s.current.Branch))
	}
	return opts
}

// checkOptions returns the TUI option that checks, in the background, whether
// any PR the first load took from the cache has changed on the forge. It is
// added at startup only: R refetches, so a reloaded view is current.
func (s *prSession) checkOptions() []tui.Option {
	if s == nil || len(s.cached) == 0 || s.check == nil {
		return nil
	}
	cached := append([]cachedPR(nil), s.cached...)
	check := s.check
	return []tui.Option{tui.WithBackgroundCheck(func() (string, error) {
		// Every PR is checked even when one fails, so one failure cannot
		// hide another PR's update.
		var msgs []string
		var errs []error
		for _, c := range cached {
			msg, err := check(c.spec, c.res)
			if err != nil {
				errs = append(errs, fmt.Errorf("checking PR #%d for updates: %w", c.res.PR.Number, err))
				continue
			}
			if msg != "" {
				msgs = append(msgs, msg)
			}
		}
		if len(errs) == 0 {
			return strings.Join(msgs, "; "), nil
		}
		if len(msgs) > 0 {
			// An update is what the user can act on: show it, with the
			// failures after it, rather than only the error.
			for _, err := range errs {
				msgs = append(msgs, err.Error())
			}
			return strings.Join(msgs, "; "), nil
		}
		err := errs[0]
		for _, e := range errs[1:] {
			err = fmt.Errorf("%w; %w", err, e)
		}
		return "", err
	})}
}

// refetchIfCached refetches the PRs, from args as written, when the first
// load took any of them from the cache. It is for a view that came up empty:
// dfd then exits without starting the TUI, so neither the background check
// nor R would ever notice a newer version, and a stale "No changes" would
// persist. ok is false when nothing came from the cache. Afterwards the
// session holds no cached PRs, so a second call does nothing.
func (s *prSession) refetchIfCached(args parsedArgs) (parsedArgs, bool, error) {
	if s == nil || len(s.cached) == 0 {
		return args, false, nil
	}
	s.cached = nil
	out, err := s.reload(args)
	if err != nil {
		return args, false, err
	}
	return out, true, nil
}

// startPRSession resolves any PR specs in args.refs, from the local cache
// where possible (see newCachedPRResolver). It returns nil when there are
// none.
func startPRSession(args *parsedArgs, g *git.RealGit, f forge.Forge, progress io.Writer) (*prSession, error) {
	if args.cmd != "diff" && args.cmd != "show" && args.cmd != "log" {
		return nil, nil
	}
	if !hasPRRefs(args.refs) {
		return nil, nil
	}
	if args.unstaged || args.allMode {
		// These diff the working tree and ignore the refs, so comments
		// would be tagged with a PR whose commits are not on screen.
		return nil, fmt.Errorf("--unstaged and --all cannot be used with a pull request ref")
	}
	s := &prSession{
		orig:    append([]string(nil), args.refs...),
		resolve: newPRResolver(g, f, nil),
		check: func(spec forge.Spec, res *forge.Resolved) (string, error) {
			ctx, cancel := context.WithTimeout(context.Background(), prCheckTimeout)
			defer cancel()
			return forge.Check(ctx, g, f, spec, res)
		},
	}
	first := newCachedPRResolver(g, newPRResolver(g, f, progress), func(spec forge.Spec, res *forge.Resolved) {
		s.cached = append(s.cached, cachedPR{spec: spec, res: res})
	})
	if err := s.apply(args, first); err != nil {
		return nil, err
	}
	return s, nil
}
