package git

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// commitAll stages everything in dir and commits it with msg.
func commitAll(t *testing.T, dir, msg string) string {
	t.Helper()
	runGit(t, dir, "add", "-A")
	runGit(t, dir, "commit", "-q", "-m", msg)
	return strings.TrimSpace(runGit(t, dir, "rev-parse", "HEAD"))
}

// markerMessage is a commit message whose body holds every marker the log
// formats have used, a record separator and a quoted patch.
const markerMessage = "subject\n\n" +
	"DIFFYDUCK_COMMIT_START\n" +
	"DIFFYDUCK_COMMIT\n" +
	"DIFFYDUCK_SHA:0000000000000000000000000000000000000000\n" +
	"DIFFYDUCK_BODY_END\n" +
	"DIFFYDUCK_PARENTS:a b c\n" +
	"diff --git a/quoted.go b/quoted.go\n" +
	"--- a/quoted.go\n" +
	"+++ b/quoted.go\n" +
	"@@ -0,0 +1 @@\n" +
	"+quoted\n"

// A marker in a commit message neither splits the entry nor replaces a field,
// in each log format (RVW 7764065).
func TestRealGit_Log_MarkerInMessage(t *testing.T) {
	dir := initRepo(t)
	writeFile(t, dir, "a.go", "a\n")
	first := commitAll(t, dir, "first")
	writeFile(t, dir, "b.go", "b\n")
	second := commitAll(t, dir, markerMessage)
	g := NewWithDir(dir)

	paths, err := g.LogPathsOnly(10)
	require.NoError(t, err)
	require.Len(t, paths, 2)
	assert.Equal(t, second, paths[0].Meta.SHA)
	assert.Equal(t, first, paths[0].Meta.Parents)
	assert.Equal(t, []FilePath{{Path: "b.go"}}, paths[0].Files)
	assert.Contains(t, paths[0].Meta.Body, "DIFFYDUCK_COMMIT_START")
	assert.Equal(t, first, paths[1].Meta.SHA)

	stats, err := g.LogMetaOnly(10)
	require.NoError(t, err)
	require.Len(t, stats, 2)
	assert.Equal(t, second, stats[0].Meta.SHA)
	assert.Equal(t, []FileStats{{Path: "b.go", Added: 1, Removed: 0}}, stats[0].Files)

	logs, err := g.LogWithMeta(10)
	require.NoError(t, err)
	require.Len(t, logs, 2)
	assert.Equal(t, second, logs[0].Meta.SHA)
	assert.Contains(t, logs[0].Diff, "b/b.go")
	assert.NotContains(t, logs[0].Diff, "quoted.go")
	assert.Contains(t, logs[1].Diff, "b/a.go")
}

// A body-end marker in a message does not make a quoted patch the commit's
// diff (RVW 7815203).
func TestRealGit_ShowWithMeta_QuotedPatchStaysInBody(t *testing.T) {
	dir := initRepo(t)
	writeFile(t, dir, "a.go", "a\n")
	commitAll(t, dir, "first")
	writeFile(t, dir, "b.go", "b\n")
	sha := commitAll(t, dir, markerMessage)

	meta, diff, err := NewWithDir(dir).ShowWithMeta("HEAD")
	require.NoError(t, err)
	assert.Equal(t, sha, meta.SHA)
	assert.Equal(t, "subject", meta.Subject)
	assert.Contains(t, meta.Body, "diff --git a/quoted.go b/quoted.go")
	assert.True(t, strings.HasPrefix(diff, "diff --git a/b.go b/b.go"), diff)
	assert.NotContains(t, diff, "quoted.go")
}

// A file named like a marker is a file, not a field: it can't replace the
// parent list (RVW 8442518) or move numstat counts onto another file
// (RVW 7734337).
func TestRealGit_Log_MarkerFilenames(t *testing.T) {
	dir := initRepo(t)
	writeFile(t, dir, "base.go", "base\n")
	parent := commitAll(t, dir, "base")
	writeFile(t, dir, "DIFFYDUCK_AUTHOR:x", strings.Repeat("line\n", 10))
	writeFile(t, dir, "DIFFYDUCK_PARENTS:x y z", "p\n")
	writeFile(t, dir, "z.go", "z\n")
	writeFile(t, dir, "new\nline.go", "n\n")
	commitAll(t, dir, "markers as filenames")
	g := NewWithDir(dir)

	want := []string{"DIFFYDUCK_AUTHOR:x", "DIFFYDUCK_PARENTS:x y z", "new\nline.go", "z.go"}

	paths, err := g.LogPathsOnly(1)
	require.NoError(t, err)
	require.Len(t, paths, 1)
	assert.Equal(t, parent, paths[0].Meta.Parents)
	assert.Equal(t, 1, paths[0].Meta.ParentCount())
	var got []string
	for _, f := range paths[0].Files {
		got = append(got, f.Path)
	}
	assert.Equal(t, want, got)

	stats, err := g.LogMetaOnly(1)
	require.NoError(t, err)
	require.Len(t, stats, 1)
	assert.Equal(t, parent, stats[0].Meta.Parents)
	assert.Equal(t, []FileStats{
		{Path: "DIFFYDUCK_AUTHOR:x", Added: 10},
		{Path: "DIFFYDUCK_PARENTS:x y z", Added: 1},
		{Path: "new\nline.go", Added: 1},
		{Path: "z.go", Added: 1},
	}, stats[0].Files)
}

// LogStatsForCommits reads the named commits, in order, without walking
// from HEAD: a commit made since doesn't displace them.
func TestRealGit_LogStatsForCommits(t *testing.T) {
	dir := initRepo(t)
	writeFile(t, dir, "a.go", "a\n")
	writeFile(t, dir, "z.go", "z\n")
	first := commitAll(t, dir, "first")
	writeFile(t, dir, "a.go", strings.Repeat("a\n", 10))
	writeFile(t, dir, "z.go", "z\nz\n")
	second := commitAll(t, dir, "second")
	writeFile(t, dir, "later.go", "l\n")
	commitAll(t, dir, "later")
	g := NewWithDir(dir)

	stats, err := g.LogStatsForCommits([]string{first, second})
	require.NoError(t, err)
	require.Len(t, stats, 2)
	assert.Equal(t, first, stats[0].Meta.SHA)
	assert.Equal(t, second, stats[1].Meta.SHA)
	assert.Equal(t, []FileStats{{Path: "a.go", Added: 9}, {Path: "z.go", Added: 1}}, stats[1].Files)

	stats, err = g.LogStatsForCommits([]string{second}, "--", "z.go")
	require.NoError(t, err)
	require.Len(t, stats, 1)
	assert.Equal(t, []FileStats{{Path: "z.go", Added: 1}}, stats[0].Files, "the pathspec limits the counts")

	stats, err = g.LogStatsForCommits(nil)
	require.NoError(t, err)
	assert.Empty(t, stats)
}
