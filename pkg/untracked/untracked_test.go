package untracked

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func files(dir string, n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf("%s/f%d", dir, i)
	}
	return out
}

func join(lists ...[]string) []string {
	var out []string
	for _, l := range lists {
		out = append(out, l...)
	}
	return out
}

func notices(l Listing) []string {
	var out []string
	for _, s := range l.Skipped {
		out = append(out, s.Notice())
	}
	return out
}

func apply(t *testing.T, p Policy, paths, tracked []string) Listing {
	t.Helper()
	l, err := p.Apply(paths, Repo{
		Size:    func(string) int64 { return 1 },
		Tracked: func() ([]string, error) { return tracked, nil },
	})
	require.NoError(t, err)
	n := len(l.Files)
	for _, s := range l.Skipped {
		n += s.Files
	}
	assert.Equal(t, len(paths), n, "every file is shown or counted in a notice")
	return l
}

func policy(t *testing.T, maxFiles int, extra ...string) Policy {
	t.Helper()
	p, err := New(extra, maxFiles, 1)
	require.NoError(t, err)
	return p
}

func TestApply_Names(t *testing.T) {
	paths := []string{
		"node_modules/a/node_modules/b.js", // the outermost is named
		"node_modules/c.js",
		"pkg/__pycache__/m.pyc",
		"vendor/v.go", "build/b.go", // not skipped by name
		"my_node_modules/x.js",
		"venv",           // a file, or a link, by that name
		"lib/venv/repo/", // a nested repository
	}
	l := apply(t, policy(t, 500), paths, nil)
	assert.Equal(t, []string{"vendor/v.go", "build/b.go", "my_node_modules/x.js", "venv"}, l.Files)
	assert.Equal(t, []string{
		"lib/venv/ (1 untracked file skipped)",
		"node_modules/ (2 untracked files skipped)",
		"pkg/__pycache__/ (1 untracked file skipped)",
	}, notices(l))
}

func TestApply_ExtraPatterns(t *testing.T) {
	paths := []string{"a/fix/x", "data/raw/x", "sub/data/raw/x", "out-1/x", "gen/y", "keep/x"}
	l := apply(t, policy(t, 500, "fix/", "/data/raw", "out-*", "./gen"), paths, nil)
	assert.Equal(t, []string{"sub/data/raw/x", "keep/x"}, l.Files)
}

func TestNew_BadPattern(t *testing.T) {
	for _, bad := range []string{"[a", "", "/"} {
		_, err := New([]string{bad}, 1, 1)
		assert.Error(t, err, bad)
	}
}

func TestApply_Limits(t *testing.T) {
	tests := []struct {
		name    string
		paths   []string
		tracked []string
		notices []string
	}{
		{"at the limit", files("d", 5), nil, nil},
		{"over the limit", files("d", 6), nil, []string{"d/ (6 untracked files skipped)"}},
		{"deepest over the limit, sibling stays",
			join(files("d/big", 6), files("d/ok", 2)), nil, []string{"d/big/ (6 untracked files skipped)"}},
		{"parent over the limit without it",
			join(files("d/big", 6), files("d/a", 3), files("d/b", 3)), nil, []string{"d/ (12 untracked files skipped)"}},
		{"many small ones add up to their parent",
			join(files("d/a", 3), files("d/b", 3)), nil, []string{"d/ (6 untracked files skipped)"}},
		{"a tracked file below keeps it", files("d", 6), []string{"d/sub/t"}, nil},
		{"only the untracked part collapses", files("d/new", 6), []string{"d/t"}, []string{"d/new/ (6 untracked files skipped)"}},
		{"the root never does", []string{"1", "2", "3", "4", "5", "6"}, nil, nil},
		{"inside a skipped name doesn't count", join(files("d/venv", 6), files("d", 2)), nil,
			[]string{"d/venv/ (6 untracked files skipped)"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.notices, notices(apply(t, policy(t, 5), tt.paths, tt.tracked)))
		})
	}
}

func TestApply_Bytes(t *testing.T) {
	size := func(f string) int64 {
		if f == "dump/f0" {
			return 2 << 20
		}
		return 1
	}
	l, err := policy(t, 0).Apply(join(files("dump", 2), files("many", 900)), Repo{
		Size: size, Tracked: func() ([]string, error) { return nil, nil },
	})
	require.NoError(t, err)
	assert.Equal(t, []string{"dump/ (2 untracked files skipped, 2 MB)"}, notices(l))
	assert.Len(t, l.Files, 900)
}

// The base ref's files count as tracked.
func TestApply_Base(t *testing.T) {
	repo := Repo{
		Size:    func(string) int64 { return 1 },
		Tracked: func() ([]string, error) { return nil, nil },
		Base:    func() ([]string, error) { return []string{"node_modules/f1", "d/f1"}, nil },
	}
	l, err := policy(t, 5).Apply(join(files("node_modules", 3), files("d", 6)), repo)
	require.NoError(t, err)
	assert.Equal(t, append([]string{"node_modules/f1"}, files("d", 6)...), l.Files)
	assert.Equal(t, []string{"node_modules/ (2 untracked files skipped)"}, notices(l))
}

// Deciding is cheap: files skipped by name or by count are not sized, and the
// tracked files are listed only when a directory is over a limit.
func TestApply_OnlyLooksWhenNeeded(t *testing.T) {
	sized, listed := 0, 0
	repo := Repo{
		Size:    func(string) int64 { sized++; return 1 },
		Tracked: func() ([]string, error) { listed++; return nil, nil },
	}
	_, err := policy(t, 5).Apply(files("node_modules/x", 100), repo)
	require.NoError(t, err)
	assert.Zero(t, sized)
	assert.Zero(t, listed)

	_, err = policy(t, 5).Apply(files("d", 6), repo)
	require.NoError(t, err)
	assert.Zero(t, sized)
	assert.Equal(t, 1, listed)
}

func TestApply_ZeroPolicyKeepsAll(t *testing.T) {
	paths := join(files("node_modules", 3), files("d", 900))
	l, err := Policy{}.Apply(paths, Repo{})
	require.NoError(t, err)
	assert.Equal(t, paths, l.Files)
	assert.Empty(t, l.Skipped)
}

func TestNotice(t *testing.T) {
	assert.Equal(t, "node_modules/ (6,000 untracked files skipped)", Skipped{Dir: "node_modules", Files: 6000}.Notice())
	assert.Equal(t, "d/ (1,234,567 untracked files skipped)", Skipped{Dir: "d", Files: 1234567}.Notice())
	assert.Equal(t, `"a\x1b/" (1 untracked file skipped)`, Skipped{Dir: "a\x1b", Files: 1}.Notice())
}
