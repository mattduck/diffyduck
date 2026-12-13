package git

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// record builds one commit record as git writes it with metaFormat and -z,
// followed by the fields git writes after it (paths, numstat rows or a patch).
func record(m CommitMeta, after ...string) string {
	s := "\x00\x00" + recordMarker + "\x00" + strings.Join([]string{
		m.SHA, m.Author, m.Email, m.Date, m.Subject, m.Body, m.Refs, m.Parents,
	}, "\x00") + "\x00"
	if len(after) == 0 {
		return s
	}
	// git ends the format with a NUL under -z, then a newline before the
	// file list or patch.
	return s + "\x00\n" + strings.Join(after, "\x00")
}

// nameOnly is how --name-only -z lists paths: each ends in a NUL.
func nameOnly(paths ...string) string { return strings.Join(paths, "\x00") + "\x00" }

func TestParseShowOutput(t *testing.T) {
	patch := "diff --git a/foo.go b/foo.go\nindex 123..456 100644\n--- a/foo.go\n+++ b/foo.go\n@@ -1,3 +1,4 @@\n package foo\n+// new line\n"
	input := record(CommitMeta{
		SHA: "abc123def4567890", Author: "John Doe", Email: "john@example.com",
		Date: "2024-01-15T10:30:00+00:00", Subject: "Fix bug in parser",
		Body:    "This commit fixes a critical bug.\n\nThe bug was causing crashes.\n",
		Refs:    "HEAD -> main, origin/main",
		Parents: "aaa111",
	}, patch)

	meta, diff := parseShowOutput(input)
	assert.Equal(t, "abc123def4567890", meta.SHA)
	assert.Equal(t, "John Doe", meta.Author)
	assert.Equal(t, "john@example.com", meta.Email)
	assert.Equal(t, "2024-01-15T10:30:00+00:00", meta.Date)
	assert.Equal(t, "Fix bug in parser", meta.Subject)
	assert.Equal(t, "This commit fixes a critical bug.\n\nThe bug was causing crashes.", meta.Body)
	assert.Equal(t, "HEAD -> main, origin/main", meta.Refs)
	assert.Equal(t, []string{"aaa111"}, meta.ParentSHAs())
	assert.Equal(t, patch, diff)
}

func TestParseShowOutput_Parents(t *testing.T) {
	for _, tc := range []struct {
		parents string
		count   int
	}{{"", 0}, {"aaa111", 1}, {"aaa111 bbb222", 2}, {"aaa111 bbb222 ccc333", 3}} {
		meta, diff := parseShowOutput(record(CommitMeta{SHA: "abc123", Parents: tc.parents}))
		assert.Equal(t, tc.count, meta.ParentCount(), tc.parents)
		assert.Equal(t, "", diff)
	}
}

// A combined merge diff (diff --cc) is not a patch the caller can parse.
func TestParseShowOutput_CombinedDiff(t *testing.T) {
	_, diff := parseShowOutput(record(CommitMeta{SHA: "abc", Parents: "a b"}, "diff --cc f.go\n"))
	assert.Equal(t, "", diff)
}

// An annotated tag's header precedes the commit record and is skipped.
func TestParseShowOutput_TagHeader(t *testing.T) {
	input := "tag v1\nTagger: T <t@x>\n\nDIFFYDUCK_COMMIT\n" +
		record(CommitMeta{SHA: "abc", Subject: "s"}, "diff --git a/f b/f\n")
	meta, diff := parseShowOutput(input)
	assert.Equal(t, "abc", meta.SHA)
	assert.Equal(t, "diff --git a/f b/f\n", diff)
}

func TestParseShowOutput_NoRecord(t *testing.T) {
	meta, diff := parseShowOutput("plain blob content\n")
	assert.Equal(t, "", meta.SHA)
	assert.Equal(t, "", diff)
}

// Marker text in the message or a field is data: fields are read by
// position, so none can split the record or replace another field.
func TestParseRecords_MarkerTextIsData(t *testing.T) {
	body := "DIFFYDUCK_COMMIT\nDIFFYDUCK_SHA:other\nDIFFYDUCK_BODY_END\ndiff --git a/q b/q\n"
	input := record(CommitMeta{SHA: "aaa", Subject: recordMarker, Body: body, Parents: "p1"},
		"diff --git a/f b/f\n") +
		record(CommitMeta{SHA: "bbb"}, nameOnly(recordMarker))
	commits := parseLogOutput(input)
	require.Len(t, commits, 2)
	assert.Equal(t, "aaa", commits[0].Meta.SHA)
	assert.Equal(t, recordMarker, commits[0].Meta.Subject)
	assert.Equal(t, strings.TrimSpace(body), commits[0].Meta.Body)
	assert.Equal(t, "diff --git a/f b/f\n", commits[0].Diff)
	assert.Equal(t, "bbb", commits[1].Meta.SHA)
}

func TestParseLogOutput_MultipleCommits(t *testing.T) {
	input := record(CommitMeta{SHA: "aaa1", Author: "Alice", Subject: "First commit", Body: "First body\n"},
		"diff --git a/file1.go b/file1.go\n+package main\n") +
		record(CommitMeta{SHA: "bbb2", Author: "Bob", Subject: "Second commit"},
			"diff --git a/file2.go b/file2.go\n+package other\ndiff --git a/file3.go b/file3.go\nBinary files differ\n") +
		record(CommitMeta{SHA: "empty3", Subject: "Empty commit"})

	commits := parseLogOutput(input)
	require.Len(t, commits, 3)
	assert.Equal(t, "Alice", commits[0].Meta.Author)
	assert.Equal(t, "First body", commits[0].Meta.Body)
	assert.Contains(t, commits[0].Diff, "file1.go")
	assert.NotContains(t, commits[0].Diff, "file2.go")
	assert.Contains(t, commits[1].Diff, "file3.go")
	assert.Contains(t, commits[1].Diff, "Binary files differ")
	assert.Equal(t, "", commits[2].Diff)

	assert.Empty(t, parseLogOutput(""))
}

func TestParseLogOutput_ManyCommits(t *testing.T) {
	var input string
	for i := 0; i < 10; i++ {
		input += record(CommitMeta{SHA: fmt.Sprintf("%040d", i)}, fmt.Sprintf("diff --git a/f%d b/f%d\n", i, i))
	}
	commits := parseLogOutput(input)
	require.Len(t, commits, 10)
	for i, c := range commits {
		assert.Equal(t, fmt.Sprintf("%040d", i), c.Meta.SHA)
	}
}

func TestParseLogPathsOnly(t *testing.T) {
	input := record(CommitMeta{SHA: "merge1", Parents: "aaa111 bbb222", Refs: "HEAD -> main"}) +
		record(CommitMeta{SHA: "aaa111", Subject: "First", Parents: "ccc"}, nameOnly("src/main.go", "\nodd name", "DIFFYDUCK_PARENTS:x y")) +
		record(CommitMeta{SHA: "empty"})

	commits := parseLogPathsOnly(input)
	require.Len(t, commits, 3)
	assert.Equal(t, 2, commits[0].Meta.ParentCount())
	assert.Empty(t, commits[0].Files)
	assert.Equal(t, "ccc", commits[1].Meta.Parents)
	assert.Equal(t, []FilePath{{"src/main.go"}, {"\nodd name"}, {"DIFFYDUCK_PARENTS:x y"}}, commits[1].Files)
	assert.Empty(t, commits[2].Files)
}

func TestParseLogMetaOnly(t *testing.T) {
	// numstat -z ends each row with a NUL; a rename row ends in a tab and
	// is followed by the old and new paths.
	commits := parseLogMetaOnly(record(CommitMeta{SHA: "aaa"},
		"10\t2\ta.go", "-\t-\timg.png", "1\t1\t", "old name.go", "new name.go", "0\t3\tz.go", "") +
		record(CommitMeta{SHA: "bbb"}, "1\t0\tb.go", ""))
	require.Len(t, commits, 2)
	assert.Equal(t, []FileStats{
		{Path: "a.go", Added: 10, Removed: 2},
		{Path: "img.png", Added: -1, Removed: -1},
		{Path: "new name.go", Added: 1, Removed: 1},
		{Path: "z.go", Added: 0, Removed: 3},
	}, commits[0].Files)
	assert.Equal(t, []FileStats{{Path: "b.go", Added: 1}}, commits[1].Files)
}

// A path that is exactly the record marker, after the first path, is a
// file: a record starts only at an empty field, which no path is.
func TestParseLogPathsOnly_ExactMarkerName(t *testing.T) {
	commits := parseLogPathsOnly(record(CommitMeta{SHA: "aaa"}, nameOnly("A.go", recordMarker, "z.go")) +
		record(CommitMeta{SHA: "bbb"}, nameOnly("b.go")))
	require.Len(t, commits, 2)
	assert.Equal(t, []FilePath{{"A.go"}, {recordMarker}, {"z.go"}}, commits[0].Files)
	assert.Equal(t, []FilePath{{"b.go"}}, commits[1].Files)
}

// A patch of a file git diffs as text by attribute can hold NULs, adjacent
// ones included; the diff keeps them all.
func TestParseLogOutput_PatchWithNULs(t *testing.T) {
	patch := "diff --git a/f b/f\n--- a/f\n+++ b/f\n@@ -1 +1 @@\n-a\x00b\n+a\x00\x00b\n"
	commits := parseLogOutput(record(CommitMeta{SHA: "aaa"}, patch) +
		record(CommitMeta{SHA: "bbb"}, "diff --git a/g b/g\n"))
	require.Len(t, commits, 2)
	assert.Equal(t, patch, commits[0].Diff)
	assert.Equal(t, "diff --git a/g b/g\n", commits[1].Diff)
	_, diff := parseShowOutput(record(CommitMeta{SHA: "aaa"}, patch))
	assert.Equal(t, patch, diff)
}
