package tui

import (
	"errors"
	"testing"

	"github.com/mattduck/diffyduck/pkg/git"
	"github.com/mattduck/diffyduck/pkg/sidebyside"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const r7Diff = "diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n@@ -1 +1 @@\n-x\n+y\n"

func r7Commit(parents int) sidebyside.CommitSet {
	return sidebyside.CommitSet{
		Info:      sidebyside.CommitInfo{SHA: "abcdef123456", Subject: "s", ParentCount: parents},
		FoldLevel: sidebyside.CommitFolded,
	}
}

// A failed git show reports the error and leaves the commit unloaded, so the
// next unfold retries.
func TestLoadCommitDiff_ShowErrorRetries(t *testing.T) {
	mock := &git.MockGit{ShowError: errors.New("boom")}
	m := NewWithCommits([]sidebyside.CommitSet{r7Commit(1)}, WithGit(mock))

	m.loadCommitDiff(0)
	assert.False(t, m.commits[0].FilesLoaded)
	assert.Contains(t, m.statusError, "boom")

	mock.ShowError = nil
	mock.ShowOutput = r7Diff
	m.loadCommitDiff(0)
	assert.True(t, m.commits[0].FilesLoaded)
	require.Len(t, m.files, 1)
}

// A failed merge-file query is not a clean merge.
func TestLoadCommitDiff_MergeQueryErrorNotClean(t *testing.T) {
	mock := &git.MockGit{MergeConflictFilesErr: errors.New("boom"), DiffOutput: r7Diff}
	m := NewWithCommits([]sidebyside.CommitSet{r7Commit(2)}, WithGit(mock))

	m.loadCommitDiff(0)
	assert.False(t, m.commits[0].FilesLoaded)
	assert.Contains(t, m.statusError, "boom")

	mock.MergeConflictFilesErr = nil
	mock.MergeConflictFilesVal = []string{"a.go"}
	m.loadCommitDiff(0)
	assert.True(t, m.commits[0].FilesLoaded)
	require.Len(t, m.files, 1)
}

// The log's pathspec goes to the conflict-file query, which limits the files.
func TestLoadCommitDiff_MergePathspecLimitsConflictFiles(t *testing.T) {
	mock := &git.MockGit{MergeConflictFilesVal: []string{"a.go"}, DiffOutput: r7Diff}
	m := NewWithCommits([]sidebyside.CommitSet{r7Commit(2)}, WithGit(mock), WithLogPathspec([]string{"--", "a.go"}))

	m.loadCommitDiff(0)
	require.Len(t, mock.MergeConflictCalls, 1)
	assert.Equal(t, []string{"--", "a.go"}, mock.MergeConflictCalls[0])
}

// diffRecorder records the args of each Diff call.
type diffRecorder struct {
	*git.MockGit
	diffCalls [][]string
}

func (d *diffRecorder) Diff(args ...string) (string, error) {
	d.diffCalls = append(d.diffCalls, args)
	return d.MockGit.Diff(args...)
}

// The merge's patch is limited to the conflict files the query returned.
func TestLoadCommitDiff_MergeDiffUsesConflictFiles(t *testing.T) {
	rec := &diffRecorder{MockGit: &git.MockGit{MergeConflictFilesVal: []string{"a.go"}, DiffOutput: r7Diff}}
	m := NewWithCommits([]sidebyside.CommitSet{r7Commit(2)}, WithGit(rec), WithLogPathspec([]string{"--", "a.go", "b.go"}))

	m.loadCommitDiff(0)
	require.Len(t, rec.diffCalls, 1)
	assert.Equal(t, []string{"--no-relative", "abcdef123456^", "abcdef123456", "--", ":(top,literal)a.go"}, rec.diffCalls[0])
}

// Move detection on a commit that fails to load keeps the load error and
// stays off, rather than reporting no moved blocks.
func TestMoveDetect_LoadFailureStaysOff(t *testing.T) {
	mock := &git.MockGit{ShowError: errors.New("boom")}
	m := NewWithCommits([]sidebyside.CommitSet{r7Commit(1)}, WithGit(mock))

	out, _ := m.dispatchAction(ActionMoveDetect)
	m = out.(Model)
	assert.False(t, m.moveDetectCommits[0])
	assert.Contains(t, m.statusError, "boom")
	assert.NotContains(t, m.statusMessage, "no moved blocks")
}
