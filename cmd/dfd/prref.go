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

// prResolver looks up a pull request spec and fetches its commits.
type prResolver func(forge.Spec) (*forge.Resolved, error)

// prFetchTimeout bounds one gh lookup plus fetch.
const prFetchTimeout = 2 * time.Minute

// newPRResolver returns a resolver backed by gh and the repo in cwd. When
// progress is non-nil it prints a line before each lookup (not during the
// TUI, where it would corrupt the screen).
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
// into ordinary refs, resolving (and fetching) each distinct spec once:
//
//   - a lone spec becomes the PR's commits: <merge-base>..<head ref> for log,
//     <merge-base> <head ref> for diff (git diff A..B is git diff A B, and two
//     refs keep the content fetcher off the working tree), and the head ref
//     for show;
//   - a spec inside a range or next to another ref becomes the head ref.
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
		key := fmt.Sprintf("%t|%s|%d", spec.Current, spec.URLRepo, spec.Number)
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
				return []string{r.MergeBase + ".." + r.LocalRef}, prs, nil
			case "diff":
				return []string{r.MergeBase, r.LocalRef}, prs, nil
			default: // show
				return []string{r.LocalRef}, prs, nil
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
				sides[j] = r.LocalRef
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
	resolve prResolver  // used on reload; prints nothing
	current *tui.PRInfo // the single PR being viewed; nil if none or several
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

// startPRSession resolves any PR specs in args.refs. It returns nil when there
// are none.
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
	}
	if err := s.apply(args, newPRResolver(g, f, progress)); err != nil {
		return nil, err
	}
	return s, nil
}
