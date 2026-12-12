package ticketcli

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseListArgs_Defaults(t *testing.T) {
	o, err := ParseListArgs([]string{"list"})
	require.NoError(t, err)
	assert.Equal(t, StoreAll, o.Store)
	assert.Empty(t, o.Prefixes)
	assert.False(t, o.NSet)
}

func TestParseListArgs_Flags(t *testing.T) {
	o, err := ParseListArgs([]string{
		"list",
		"--store", "code",
		"--prefix", "TODO,FIXME",
		"--file=pkg/",
		"--grep", "buffer",
		"-n5",
	})
	require.NoError(t, err)
	assert.Equal(t, StoreFile, o.Store)
	assert.Equal(t, []string{"TODO", "FIXME"}, o.Prefixes)
	assert.Equal(t, "pkg/", o.File)
	assert.Equal(t, "buffer", o.Grep)
	assert.True(t, o.NSet)
	assert.Equal(t, 5, o.N)
}

func TestParseListArgs_StoreAliases(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want string
	}{
		{"tickets", StoreDB},
		{"state", StoreDB},
		{"markers", StoreFile},
		{"code", StoreFile},
		{"all", StoreAll},
	} {
		o, err := ParseListArgs([]string{"list", "--store", tc.in})
		require.NoError(t, err, tc.in)
		assert.Equal(t, tc.want, o.Store, tc.in)
	}
}

func TestParseListArgs_Errors(t *testing.T) {
	cases := [][]string{
		{"list", "--store", "bogus"},
		{"list", "--status", "bogus"},
		{"list", "--bogus"},
		{"list", "--all-branches", "--branch", "main"},
		{"list", "-nfoo"},
	}
	for _, c := range cases {
		_, err := ParseListArgs(c)
		assert.Error(t, err, "%v", c)
	}
}

func TestParseListArgs_Help(t *testing.T) {
	_, err := ParseListArgs([]string{"list", "-h"})
	assert.True(t, errors.Is(err, errHelp))
}

func TestParseListArgs_BranchValueVsAll(t *testing.T) {
	o, err := ParseListArgs([]string{"list", "-b", "feature"})
	require.NoError(t, err)
	assert.Equal(t, "feature", o.Branch)
	assert.False(t, o.AllBranches)

	o, err = ParseListArgs([]string{"list", "-b"})
	require.NoError(t, err)
	assert.True(t, o.AllBranches)
	assert.Empty(t, o.Branch)
}

func TestParseListArgs_JSON(t *testing.T) {
	// --json parses and is valid for every source.
	for _, src := range []string{"all", "state", "code"} {
		o, err := ParseListArgs([]string{"list", "--store", src, "--json"})
		require.NoError(t, err, src)
		assert.True(t, o.JSON, src)
	}

	// --json is mutually exclusive with the human-only detail modes and ID lookup.
	for _, c := range [][]string{
		{"list", "--json", "--raw"},
		{"list", "--json", "-v"},
		{"list", "--store", "state", "--json", "--raw"},
		{"list", "--json", "abc123"},
	} {
		_, err := ParseListArgs(c)
		assert.Error(t, err, "%v", c)
	}
}

func TestParseListArgs_VerboseAnyStore_RawDBOnly(t *testing.T) {
	// -v (verbose block) is valid for every store.
	for _, store := range []string{"all", "db", "file"} {
		o, err := ParseListArgs([]string{"list", "--store", store, "-v"})
		require.NoError(t, err, store)
		assert.True(t, o.Verbose, store)
	}
	// --raw dumps the git-ref blob, so it stays db-only.
	for _, store := range []string{"all", "file"} {
		_, err := ParseListArgs([]string{"list", "--store", store, "--raw"})
		require.Error(t, err, store)
		assert.Contains(t, err.Error(), "--store db", store)
	}
	o, err := ParseListArgs([]string{"list", "--store", "db", "--raw"})
	require.NoError(t, err)
	assert.True(t, o.Raw)
}

func TestParseListArgs_Random(t *testing.T) {
	o, err := ParseListArgs([]string{"list", "--random"})
	require.NoError(t, err)
	assert.True(t, o.Random)

	// Valid alongside -n and filters.
	o, err = ParseListArgs([]string{"list", "--random", "-n3", "--prefix", "RPT"})
	require.NoError(t, err)
	assert.True(t, o.Random)
	assert.Equal(t, 3, o.N)

	// --random is mutually exclusive with ID lookup and the detail modes.
	for _, c := range [][]string{
		{"list", "--random", "abc123"},
		{"list", "--random", "-v"},
		{"list", "--random", "--raw"},
	} {
		_, err := ParseListArgs(c)
		assert.Error(t, err, "%v", c)
	}
}

func TestParseListArgs_Stats(t *testing.T) {
	o, err := ParseListArgs([]string{"list", "--stats"})
	require.NoError(t, err)
	assert.True(t, o.Stats)
	assert.Empty(t, o.StatsGroup)

	// --stats-group implies --stats and sets the field.
	o, err = ParseListArgs([]string{"list", "--stats-group", "scope"})
	require.NoError(t, err)
	assert.True(t, o.Stats)
	assert.Equal(t, "scope", o.StatsGroup)

	o, err = ParseListArgs([]string{"list", "--stats-group=prefix"})
	require.NoError(t, err)
	assert.Equal(t, "prefix", o.StatsGroup)

	// Invalid combinations / unknown field.
	for _, c := range [][]string{
		{"list", "--stats-group", "bogus"},
		{"list", "--stats", "abc123"},
		{"list", "--stats", "-v"},
		{"list", "--stats", "--random"},
	} {
		_, err := ParseListArgs(c)
		assert.Error(t, err, "%v", c)
	}
}

func TestCountStatDim(t *testing.T) {
	rows := []listRow{
		{code: true, marker: "RPT", mtype: "refactor", scope: "rule-a"},
		{code: true, marker: "RPT", mtype: "refactor", scope: "rule-a"},
		{code: true, marker: "TODO", mtype: "fix", scope: "rule-b"},
		{code: false, tkind: "comment", author: "Claude"},
	}

	// store: 3 file comments, 1 db entry → ordered by count desc.
	src := countStatDim(rows, "store")
	require.Len(t, src, 2)
	assert.Equal(t, statCount{"file", 3}, src[0])
	assert.Equal(t, statCount{"db", 1}, src[1])

	// scope: rule-a (2), rule-b (1), and the ticket with no scope ("").
	sc := countStatDim(rows, "scope")
	require.Len(t, sc, 3)
	assert.Equal(t, statCount{"rule-a", 2}, sc[0])
	// count-1 buckets tie-break alphabetically: "" sorts before "rule-b".
	assert.Equal(t, statCount{"", 1}, sc[1])
	assert.Equal(t, statCount{"rule-b", 1}, sc[2])

	assert.True(t, validStatField("scope"))
	assert.False(t, validStatField("bogus"))
}

func TestSelectRows(t *testing.T) {
	mkRows := func() []listRow {
		return []listRow{
			{kind: "comment", file: "a.go", line: 1, created: time.Unix(300, 0)},
			{kind: "comment", file: "b.go", line: 2, created: time.Unix(100, 0)},
			{kind: "RPT", file: "c.go", line: 3, code: true},
			{kind: "TODO", file: "d.go", line: 4, code: true},
		}
	}

	// Default ordering: tickets (newest first) then markers (by file/line).
	sel, total, trunc := selectRows(mkRows(), ListOptions{})
	assert.Equal(t, 4, total)
	assert.False(t, trunc)
	assert.Equal(t, "a.go", sel[0].file)
	assert.Equal(t, "b.go", sel[1].file)
	assert.True(t, sel[2].code)

	// Deterministic stand-in for the shuffle: reverse the slice.
	orig := randShuffle
	randShuffle = func(n int, swap func(i, j int)) {
		for i := 0; i < n/2; i++ {
			swap(i, n-1-i)
		}
	}
	defer func() { randShuffle = orig }()

	// --random implies exactly one result unless -n overrides.
	sel, total, trunc = selectRows(mkRows(), ListOptions{Random: true})
	assert.Equal(t, 4, total)
	assert.True(t, trunc)
	require.Len(t, sel, 1)
	assert.Equal(t, "d.go", sel[0].file) // reversed → last element first

	// --random with -n returns that many.
	sel, _, trunc = selectRows(mkRows(), ListOptions{Random: true, N: 3, NSet: true})
	require.Len(t, sel, 3)
	assert.True(t, trunc)

	// -n above the available count returns all rows, untruncated.
	sel, _, trunc = selectRows(mkRows(), ListOptions{Random: true, N: 10, NSet: true})
	require.Len(t, sel, 4)
	assert.False(t, trunc)
}

func TestRowsToJSON(t *testing.T) {
	created := time.Date(2026, 5, 19, 17, 50, 18, 0, time.UTC)
	rows := []listRow{
		{
			kind: "comment", file: "pkg/foo.go", line: 12, id: "881",
			text: "refactor this", body: "refactor this\n\nsecond paragraph", created: created,
			fullID: "1779209418881", tkind: "comment", author: "Claude",
			status: "open", marker: "RPT", mtype: "refactor", scope: "no-bare-dict",
			branch: "main", resolved: false,
		},
		{
			kind: "RPT fix(rule-a)", file: "pkg/bar.go", line: 88, text: "fix this",
			code: true, marker: "RPT", mtype: "fix", scope: "rule-a",
		},
	}
	out := rowsToJSON(rows)
	require.Len(t, out, 2)

	// A db entry carries the actionable id + metadata; resolved is always present.
	tk := out[0]
	assert.Equal(t, "db", tk.Store)
	assert.Equal(t, "1779209418881", tk.ID)
	assert.Equal(t, "881", tk.ShortID)
	assert.Equal(t, "comment", tk.Kind)
	assert.Equal(t, "Claude", tk.Author)
	// A db entry carries the same shared tags a file comment does: prefix/type/scope.
	assert.Equal(t, "RPT", tk.Prefix)
	assert.Equal(t, "refactor", tk.Type)
	assert.Equal(t, "no-bare-dict", tk.Scope)
	require.NotNil(t, tk.Resolved)
	assert.False(t, *tk.Resolved)
	assert.Equal(t, "2026-05-19T17:50:18Z", tk.Created)
	// Body carries the full multi-line text; Text is only the one-line summary.
	assert.Equal(t, "refactor this\n\nsecond paragraph", tk.Body)
	assert.Equal(t, "refactor this", tk.Text)

	// A file comment carries no id or body; prefix/type/scope are split out.
	mk := out[1]
	assert.Equal(t, "file", mk.Store)
	assert.Empty(t, mk.ID)
	assert.Empty(t, mk.Body)
	assert.Nil(t, mk.Resolved)
	assert.Equal(t, "RPT", mk.Prefix)
	assert.Equal(t, "fix", mk.Type)
	assert.Equal(t, "rule-a", mk.Scope)

	// Marshalling drops the omitempty db-only fields from file comments, and
	// resolved:false survives on db entries (pointer, not bare bool).
	b, err := json.Marshal(out)
	require.NoError(t, err)
	s := string(b)
	assert.Contains(t, s, `"resolved":false`)
	assert.Contains(t, s, `"prefix":"RPT"`)
}

func TestFileMatches(t *testing.T) {
	assert.True(t, fileMatches("", "anything"))
	assert.True(t, fileMatches("pkg/foo.go", "pkg/foo.go"))
	assert.False(t, fileMatches("pkg/foo.go", "pkg/bar.go"))
	assert.True(t, fileMatches("pkg/", "pkg/foo.go"))
	assert.False(t, fileMatches("pkg/", "cmd/foo.go"))
}

func TestGrepMatches(t *testing.T) {
	assert.True(t, grepMatches("", "no needle"))
	assert.True(t, grepMatches("BUF", "fix the buffer"))
	assert.True(t, grepMatches("title", "", "Use a Title here"))
	assert.False(t, grepMatches("zzz", "nope", "also nope"))
}

func TestParseListArgs_Scope(t *testing.T) {
	o, err := ParseListArgs([]string{"list", "--scope", "no-bare-dict"})
	require.NoError(t, err)
	assert.Equal(t, "no-bare-dict", o.Scope)

	o, err = ParseListArgs([]string{"list", "--scope=other"})
	require.NoError(t, err)
	assert.Equal(t, "other", o.Scope)

	// --scope/--type/--marker are valid for every source: they filter ticket
	// tags and code-marker fields alike.
	for _, src := range []string{"state", "code", "all"} {
		o, err := ParseListArgs([]string{"list", "--store", src, "--scope", "r", "--type", "fix", "--prefix", "RPT"})
		require.NoError(t, err, src)
		assert.Equal(t, "r", o.Scope, src)
		assert.Equal(t, "fix", o.Type, src)
		assert.Equal(t, []string{"RPT"}, o.Prefixes, src)
	}
}

func TestParseListArgs_ExitCode(t *testing.T) {
	o, err := ParseListArgs([]string{"list"})
	require.NoError(t, err)
	assert.False(t, o.ExitCode)

	// Valid for every source.
	for _, src := range []string{"all", "state", "code"} {
		o, err := ParseListArgs([]string{"list", "--store", src, "--exit-code"})
		require.NoError(t, err, src)
		assert.True(t, o.ExitCode, src)
	}
}

func TestExitCodeResult(t *testing.T) {
	assert.Nil(t, exitCodeResult(false, true), "gate off → nil")
	assert.Nil(t, exitCodeResult(true, false), "no matches → nil")
	assert.Nil(t, exitCodeResult(false, false))
	assert.ErrorIs(t, exitCodeResult(true, true), ErrExitCode, "gate on + matches → sentinel")
}

func TestMarkerForKeyword(t *testing.T) {
	// All user-supplied keywords use the loose form in tdb list so malformed
	// annotations remain visible.
	for _, kw := range []string{"rpt", "todo", "FIXME", "RPT"} {
		m := markerForKeyword(kw)
		assert.Equal(t, strings.ToUpper(kw), m.Keyword)
		assert.False(t, m.Strict)
		assert.Empty(t, m.Suppress)
	}
}

func TestSplitList(t *testing.T) {
	assert.Equal(t, []string{"a", "b", "c"}, splitList("a, b ,c"))
	assert.Nil(t, splitList(" , "))
}

func TestFormatListRows(t *testing.T) {
	rows := []listRow{
		{kind: "comment", file: "pkg/foo.go", line: 12, text: "refactor this", created: time.Now()},
		{kind: "note", id: "a1b", text: "remember to bump version"},
		{kind: "TODO", file: "cmd/x/main.go", line: 88, text: "handle empty case", code: true},
		{kind: "comment", file: "pkg/bar.go", line: 3, text: "done", dim: true},
	}
	lines := formatListRows(rows, CommentListStyles{}, 120)
	require.Len(t, lines, 4)
	// With zero-value (no-color) styles the output is plain text we can assert on.
	assert.Contains(t, lines[0], "comment")
	assert.Contains(t, lines[0], "pkg/foo.go:12")
	assert.Contains(t, lines[0], "refactor this")
	assert.Contains(t, lines[1], "a1b")
	assert.Contains(t, lines[2], "TODO")
	assert.Contains(t, lines[2], "cmd/x/main.go:88")
	// Columns are aligned: the kind column is padded to the widest kind ("comment").
	for _, l := range lines {
		assert.True(t, strings.HasPrefix(l, "comment") || strings.HasPrefix(l, "note   ") || strings.HasPrefix(l, "TODO   "))
	}
}

// gatherFunc returns a source stub for gatherRows that records whether it ran.
func gatherFunc(ran *bool, rows []listRow, err error) func(ListOptions) ([]listRow, error) {
	return func(ListOptions) ([]listRow, error) {
		*ran = true
		return rows, err
	}
}

func TestGatherRows_OrderAndStoreSelection(t *testing.T) {
	db := []listRow{{id: "a"}, {id: "b"}}
	code := []listRow{{file: "x.go", code: true}}

	tests := []struct {
		name               string
		o                  ListOptions
		wantDB, wantMarker bool
		want               []listRow
	}{
		{"all", ListOptions{Store: StoreAll}, true, true, append(append([]listRow{}, db...), code...)},
		{"db only", ListOptions{Store: StoreDB}, true, false, db},
		{"file only", ListOptions{Store: StoreFile}, false, true, code},
		{"kind issue skips markers", ListOptions{Store: StoreAll, Kind: "issue"}, true, false, db},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var dbRan, markerRan bool
			rows, err := gatherRows(tt.o, gatherFunc(&dbRan, db, nil), gatherFunc(&markerRan, code, nil))
			require.NoError(t, err)
			assert.Equal(t, tt.want, rows)
			assert.Equal(t, tt.wantDB, dbRan)
			assert.Equal(t, tt.wantMarker, markerRan)
		})
	}
}

func TestGatherRows_ErrorPrecedence(t *testing.T) {
	dbErr := errors.New("reading tickets: boom")
	scanErr := errors.New("scanning code markers: boom")
	rows := []listRow{{id: "a"}}
	o := ListOptions{Store: StoreAll}

	t.Run("comment store error wins over scan error", func(t *testing.T) {
		var dbRan, markerRan bool
		_, err := gatherRows(o, gatherFunc(&dbRan, nil, dbErr), gatherFunc(&markerRan, nil, scanErr))
		assert.Same(t, dbErr, err)
		assert.True(t, markerRan, "the scan is waited for even after a comment-store error")
	})
	t.Run("comment store error alone", func(t *testing.T) {
		var dbRan, markerRan bool
		_, err := gatherRows(o, gatherFunc(&dbRan, nil, dbErr), gatherFunc(&markerRan, rows, nil))
		assert.Same(t, dbErr, err)
	})
	t.Run("scan error alone", func(t *testing.T) {
		var dbRan, markerRan bool
		_, err := gatherRows(o, gatherFunc(&dbRan, rows, nil), gatherFunc(&markerRan, nil, scanErr))
		assert.Same(t, scanErr, err)
	})
}

// TestGatherRows_Concurrent fails (by timing out) if the comment store and the
// marker scan run one after the other: each source waits for the other to start.
func TestGatherRows_Concurrent(t *testing.T) {
	dbStarted := make(chan struct{})
	markerStarted := make(chan struct{})
	wait := func(ch <-chan struct{}) error {
		select {
		case <-ch:
			return nil
		case <-time.After(5 * time.Second):
			return errors.New("other source never started")
		}
	}
	tickets := func(ListOptions) ([]listRow, error) {
		close(dbStarted)
		return []listRow{{id: "a"}}, wait(markerStarted)
	}
	markers := func(ListOptions) ([]listRow, error) {
		close(markerStarted)
		return []listRow{{file: "x.go", code: true}}, wait(dbStarted)
	}
	rows, err := gatherRows(ListOptions{Store: StoreAll}, tickets, markers)
	require.NoError(t, err)
	assert.Len(t, rows, 2)
}
