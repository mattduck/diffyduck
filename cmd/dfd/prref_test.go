package main

import (
	"errors"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/mattduck/diffyduck/internal/tui"
	"github.com/mattduck/diffyduck/pkg/content"
	"github.com/mattduck/diffyduck/pkg/forge"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeResolver resolves pr:N to refs/dfd/remotes/origin/pull/N/head with
// merge base "mbN", and bare pr: to PR 9. It counts calls.
type fakeResolver struct {
	calls  []forge.Spec
	err    error
	branch string
}

func (f *fakeResolver) resolve(spec forge.Spec) (*forge.Resolved, error) {
	f.calls = append(f.calls, spec)
	if f.err != nil {
		return nil, f.err
	}
	n := spec.Number
	if spec.Current {
		n = 9
	}
	pr := &forge.PR{Repo: forge.Repo{Host: "github.com", Owner: "o", Name: "r"}, Number: n, HeadRefName: "feat"}
	branch := f.branch
	if branch == "" {
		branch = "feat"
	}
	return &forge.Resolved{
		PR:        pr,
		Remote:    "origin",
		LocalRef:  forge.LocalRefName("origin", "refs/pull/"+itoa(n)+"/head"),
		HeadOID:   "head" + itoa(n),
		MergeBase: "mb" + itoa(n),
		Branch:    branch,
	}, nil
}

func itoa(n int) string { return string(rune('0'+n/10)) + string(rune('0'+n%10)) }

func TestSplitRange(t *testing.T) {
	cases := []struct{ in, l, op, r string }{
		{"main", "main", "", ""},
		{"main..pr:12", "main", "..", "pr:12"},
		{"pr:12...main", "pr:12", "...", "main"},
		{"pr:12..", "pr:12", "..", ""},
		{"https://github.com/o/r/pull/3", "https://github.com/o/r/pull/3", "", ""},
		{"https://github.com/o/r/pull/3?label=a..b", "https://github.com/o/r/pull/3?label=a..b", "", ""},
		{"main..https://github.com/o/r/pull/3", "main", "..", "https://github.com/o/r/pull/3"},
	}
	for _, c := range cases {
		l, op, r := splitRange(c.in)
		assert.Equal(t, []string{c.l, c.op, c.r}, []string{l, op, r}, c.in)
	}
}

func TestHasPRRefs(t *testing.T) {
	assert.False(t, hasPRRefs(nil))
	assert.False(t, hasPRRefs([]string{"main", "HEAD~2..HEAD"}))
	assert.True(t, hasPRRefs([]string{"pr:1"}))
	assert.True(t, hasPRRefs([]string{"pr:"}))
	assert.True(t, hasPRRefs([]string{"pr"}))
	assert.False(t, hasPRRefs([]string{"prfoo", "main..pr2"}))
	assert.True(t, hasPRRefs([]string{"main..pr:1"}))
	assert.True(t, hasPRRefs([]string{"main", "https://github.com/o/r/pull/3"}))
	assert.True(t, hasPRRefs([]string{"pr:bad"}), "malformed specs are caught so they error")
}

func TestExpandPRRefs(t *testing.T) {
	head := "head12" // the resolved SHA, not the ref name
	cases := []struct {
		cmd  string
		refs []string
		want []string
	}{
		{"log", []string{"pr:12"}, []string{"mb12.." + head}},
		{"diff", []string{"pr:12"}, []string{"mb12", head}},
		{"show", []string{"pr:12"}, []string{head}},
		{"log", []string{"https://github.com/o/r/pull/12/files"}, []string{"mb12.." + head}},
		{"log", []string{"main..pr:12"}, []string{"main.." + head}},
		{"log", []string{"pr:12...main"}, []string{head + "...main"}},
		{"diff", []string{"main", "pr:12"}, []string{"main", head}},
		{"diff", []string{"pr:12", "pr:12"}, []string{head, head}},
		{"log", []string{"main..feature"}, []string{"main..feature"}},
		{"log", []string{"pr:"}, []string{"mb09..head09"}},
		{"log", []string{"pr"}, []string{"mb09..head09"}},
		{"diff", []string{"main..pr"}, []string{"main..head09"}},
		{"log", []string{"prfoo"}, []string{"prfoo"}},
	}
	for _, c := range cases {
		f := &fakeResolver{}
		got, prs, err := expandPRRefs(c.cmd, c.refs, f.resolve)
		require.NoError(t, err, c.refs)
		assert.Equal(t, c.want, got, "%s %v", c.cmd, c.refs)
		if hasPRRefs(c.refs) {
			assert.Len(t, prs, 1, "%v", c.refs)
			assert.Len(t, f.calls, 1, "each spec resolved once: %v", c.refs)
		} else {
			assert.Empty(t, prs)
			assert.Empty(t, f.calls)
		}
	}
}

func TestExpandPRRefsExcludedSideNotTagged(t *testing.T) {
	f := &fakeResolver{}
	got, prs, err := expandPRRefs("log", []string{"pr:12..main"}, f.resolve)
	require.NoError(t, err)
	assert.Equal(t, []string{"head12..main"}, got)
	assert.Empty(t, prs, "a PR only on the excluded side is not the one being viewed")

	got, prs, err = expandPRRefs("log", []string{"pr:12..pr:13"}, f.resolve)
	require.NoError(t, err)
	assert.Equal(t, []string{"head12..head13"}, got)
	require.Len(t, prs, 1)
	assert.Equal(t, 13, prs[0].PR.Number)
}

func TestStartPRSessionRejectsWorkingTreeFlags(t *testing.T) {
	for _, flag := range []string{"--unstaged", "--all"} {
		args, err := parseArgs([]string{"diff", flag, "pr:12"})
		require.NoError(t, err, flag)
		_, err = startPRSession(&args, nil, &forge.Mock{}, nil)
		assert.ErrorContains(t, err, "pull request", flag)
	}
}

func TestExpandPRRefsURLWithDotsInQuery(t *testing.T) {
	f := &fakeResolver{}
	got, _, err := expandPRRefs("log", []string{"https://github.com/o/r/pull/12?label=a..b"}, f.resolve)
	require.NoError(t, err)
	assert.Equal(t, []string{"mb12..head12"}, got)
}

func TestExpandPRRefsTwoPRs(t *testing.T) {
	f := &fakeResolver{}
	got, prs, err := expandPRRefs("diff", []string{"pr:12", "pr:13"}, f.resolve)
	require.NoError(t, err)
	assert.Equal(t, []string{"head12", "head13"}, got)
	assert.Len(t, prs, 2)
}

func TestExpandPRRefsErrors(t *testing.T) {
	f := &fakeResolver{}
	_, _, err := expandPRRefs("log", []string{"pr:abc"}, f.resolve)
	assert.ErrorContains(t, err, "pr:abc")
	assert.Empty(t, f.calls)

	f = &fakeResolver{err: forge.ErrNoPR}
	_, _, err = expandPRRefs("log", []string{"main..pr:4"}, f.resolve)
	assert.True(t, errors.Is(err, forge.ErrNoPR))
}

func TestPRSessionApplyAndReload(t *testing.T) {
	args, err := parseArgs([]string{"diff", "pr:12"})
	require.NoError(t, err)

	f := &fakeResolver{}
	s := &prSession{orig: args.refs, resolve: f.resolve}
	require.NoError(t, s.apply(&args, f.resolve))
	assert.Equal(t, content.ModeDiffRefs, args.mode)
	assert.Equal(t, "mb12", args.ref1)
	assert.Equal(t, "head12", args.ref2)
	require.NotNil(t, s.current)
	assert.Equal(t, "github.com/o/r", s.current.Repo)
	assert.Equal(t, 12, s.current.Number)
	assert.Equal(t, "feat", s.current.Branch)
	assert.Equal(t, "head12", s.current.HeadOID)

	assert.Len(t, s.options(""), 2, "WithPR + comment branch filter")
	assert.Len(t, s.options("other"), 1, "-b wins over the PR's branch")

	// Reload resolves again from the original refs, not the expanded ones.
	rArgs, err := s.reload(args)
	require.NoError(t, err)
	assert.Equal(t, args.refs, rArgs.refs)
	assert.Len(t, f.calls, 2)

	var nilSession *prSession
	same, err := nilSession.reload(args)
	require.NoError(t, err)
	assert.Equal(t, args.refs, same.refs)
	assert.Nil(t, nilSession.options(""))
}

func TestStartPRSessionNoPRRefs(t *testing.T) {
	args, err := parseArgs([]string{"log", "main..feature"})
	require.NoError(t, err)
	s, err := startPRSession(&args, nil, &forge.Mock{}, nil)
	require.NoError(t, err)
	assert.Nil(t, s)
	assert.Equal(t, []string{"main..feature"}, args.refs)
}

func TestCheckOptions(t *testing.T) {
	var nilSession *prSession
	assert.Nil(t, nilSession.checkOptions())
	assert.Nil(t, (&prSession{}).checkOptions(), "nothing loaded from the cache: nothing to check")

	f := &fakeResolver{}
	r12, _ := f.resolve(forge.Spec{Number: 12})
	r13, _ := f.resolve(forge.Spec{Number: 13})
	var checked []int
	s := &prSession{
		cached: []cachedPR{{forge.Spec{Number: 12}, r12}, {forge.Spec{Number: 13}, r13}},
		check: func(_ forge.Spec, r *forge.Resolved) (string, error) {
			checked = append(checked, r.PR.Number)
			if r.PR.Number == 13 {
				return "PR #13 has new commits: press R to load", nil
			}
			return "", nil
		},
	}
	assert.Len(t, s.checkOptions(), 1)
	// Session wiring is exercised through the TUI tests; here, the
	// combined message and error wrapping.
	msg, err := runCheck(s)
	require.NoError(t, err)
	assert.Equal(t, "PR #13 has new commits: press R to load", msg)
	assert.Equal(t, []int{12, 13}, checked)

	s.check = func(forge.Spec, *forge.Resolved) (string, error) { return "", forge.ErrNotAuthenticated }
	_, err = runCheck(s)
	assert.ErrorIs(t, err, forge.ErrNotAuthenticated)
	assert.ErrorContains(t, err, "PR #12")
	assert.ErrorContains(t, err, "PR #13", "every PR is checked after a failure")

	// One PR fails, the other has an update: the update is shown, with the
	// failure after it.
	checked = nil
	s.check = func(_ forge.Spec, r *forge.Resolved) (string, error) {
		checked = append(checked, r.PR.Number)
		if r.PR.Number == 12 {
			return "", forge.ErrNotAuthenticated
		}
		return "PR #13 has new commits: press R to load", nil
	}
	msg, err = runCheck(s)
	require.NoError(t, err)
	assert.Equal(t, []int{12, 13}, checked)
	assert.Contains(t, msg, "PR #13 has new commits: press R to load")
	assert.Contains(t, msg, "checking PR #12 for updates")
}

// runCheck runs the background check checkOptions installs, by applying the
// option to a model and running the command its Init returns.
func runCheck(s *prSession) (string, error) {
	m := tui.New(nil, s.checkOptions()...)
	msg := findBackgroundCheck(m.Init())
	if msg == nil {
		return "", errors.New("no background check command")
	}
	return msg.Text, msg.Err
}

func findBackgroundCheck(cmd tea.Cmd) *tui.BackgroundCheckMsg {
	if cmd == nil {
		return nil
	}
	switch msg := cmd().(type) {
	case tui.BackgroundCheckMsg:
		return &msg
	case tea.BatchMsg:
		for _, c := range msg {
			if found := findBackgroundCheck(c); found != nil {
				return found
			}
		}
	}
	return nil
}

// fakeMergeBase returns mb as every merge base, and resolves only the refs
// in revs as single revisions.
type fakeMergeBase struct {
	mb   string
	revs []string
}

func (f fakeMergeBase) MergeBase(a, b string) (string, error) { return f.mb, nil }

func (f fakeMergeBase) RevParse(ref string) (string, error) {
	for _, r := range f.revs {
		if r == ref {
			return "sha-of-" + ref, nil
		}
	}
	return "", errors.New("not a single revision")
}

func TestSplitDiffRange(t *testing.T) {
	cases := []struct {
		args       []string
		mb         string
		ref1, ref2 string
		wantErr    string
	}{
		{[]string{"diff", "main..feature"}, "", "main", "feature", ""},
		{[]string{"diff", "main...feature"}, "base", "base", "feature", ""},
		{[]string{"diff", "main.."}, "", "main", "HEAD", ""},
		{[]string{"diff", "..feature"}, "", "HEAD", "feature", ""},
		{[]string{"diff", "main"}, "", "main", "", ""},
		{[]string{"diff", "main", "feature"}, "", "main", "feature", ""},
		{[]string{"diff", "a...b"}, "", "", "", "no merge base"},
		{[]string{"diff", "HEAD..--name-only"}, "", "", "", `starts with "-"`},
	}
	for _, c := range cases {
		args, err := parseArgs(c.args)
		require.NoError(t, err, c.args)
		err = splitDiffRange(fakeMergeBase{mb: c.mb}, &args)
		if c.wantErr != "" {
			assert.ErrorContains(t, err, c.wantErr, c.args)
			continue
		}
		require.NoError(t, err, c.args)
		assert.Equal(t, content.ModeDiffRefs, args.mode, c.args)
		assert.Equal(t, []string{c.ref1, c.ref2}, []string{args.ref1, args.ref2}, c.args)
	}

	// Other commands and working-tree diffs are left alone.
	args, err := parseArgs([]string{"log", "main..feature"})
	require.NoError(t, err)
	require.NoError(t, splitDiffRange(fakeMergeBase{}, &args))
	assert.Equal(t, []string{"main..feature"}, args.refs)

	// A single revision that contains ".." (a commit-message search) is
	// not split, as git diff would not split it.
	args, err = parseArgs([]string{"diff", "HEAD^{/fix..bug}"})
	require.NoError(t, err)
	require.NoError(t, splitDiffRange(fakeMergeBase{revs: []string{"HEAD^{/fix..bug}"}}, &args))
	assert.Equal(t, []string{"HEAD^{/fix..bug}"}, args.refs)
}

func TestExpandPRRefsBareAfterPrColonStillChecked(t *testing.T) {
	// pr: and bare pr name the same PR, but bare pr must reach the
	// resolver itself, which refuses it when pr is also a git ref.
	f := &fakeResolver{}
	_, _, err := expandPRRefs("diff", []string{"pr:", "pr"}, f.resolve)
	require.NoError(t, err)
	require.Len(t, f.calls, 2)
	assert.Equal(t, "pr", f.calls[1].Raw)

	f = &fakeResolver{}
	_, _, err = expandPRRefs("diff", []string{"pr:12", "pr:12"}, f.resolve)
	require.NoError(t, err)
	assert.Len(t, f.calls, 1, "a repeated spec is still resolved once")
}

func TestPRSessionRefetchIfCached(t *testing.T) {
	args, err := parseArgs([]string{"log", "pr:12"})
	require.NoError(t, err)
	f := &fakeResolver{}

	// Nothing came from the cache: nothing to refetch.
	s := &prSession{orig: args.refs, resolve: f.resolve}
	_, ok, err := s.refetchIfCached(args)
	require.NoError(t, err)
	assert.False(t, ok)
	assert.Empty(t, f.calls)

	var nilSession *prSession
	_, ok, err = nilSession.refetchIfCached(args)
	require.NoError(t, err)
	assert.False(t, ok)

	r12, _ := (&fakeResolver{}).resolve(forge.Spec{Number: 12})
	s.cached = []cachedPR{{forge.Spec{Number: 12}, r12}}
	got, ok, err := s.refetchIfCached(args)
	require.NoError(t, err)
	assert.True(t, ok)
	assert.Equal(t, []string{"mb12..head12"}, got.refs)
	assert.Len(t, f.calls, 1, "refetched through the session's resolver")

	// Once only: the session no longer holds cached PRs.
	_, ok, err = s.refetchIfCached(args)
	require.NoError(t, err)
	assert.False(t, ok)
	assert.Len(t, f.calls, 1)

	s.cached = []cachedPR{{forge.Spec{Number: 12}, r12}}
	s.resolve = (&fakeResolver{err: forge.ErrNoPR}).resolve
	_, _, err = s.refetchIfCached(args)
	assert.ErrorIs(t, err, forge.ErrNoPR)
}
