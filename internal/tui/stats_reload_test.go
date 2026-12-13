package tui

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mattduck/diffyduck/pkg/git"
	"github.com/mattduck/diffyduck/pkg/sidebyside"
)

// The stats read names the listed commits: a commit made after the list was
// read (B, now at HEAD) can't take the listed commit's place, which used to
// leave its row on +?/-? (RVW 1797067734030).
func TestCommitStatsPinnedToListedSHAs(t *testing.T) {
	commits, mock := statsTestCommits(1)
	listed := commits[0].Info.SHA
	moved := fmt.Sprintf("%040d", 999)
	mock.LogStats = append([]git.CommitWithStats{{
		Meta:  &git.CommitMeta{SHA: moved},
		Files: []git.FileStats{{Path: "new.go", Added: 50}},
	}}, mock.LogStats...)
	m := NewWithCommits(commits, WithGit(mock), WithLogPathspec([]string{"--", "f.go"}))

	m = applyStatsCmds(t, m, m.fetchInitialCommitStats())

	require.Len(t, mock.LogStatsCalls, 1)
	assert.Equal(t, []string{listed}, mock.LogStatsCalls[0].SHAs)
	assert.Equal(t, []string{"--", "f.go"}, mock.LogStatsCalls[0].Pathspec)
	assert.True(t, m.commits[0].StatsLoaded)
	assert.Equal(t, 1, m.commits[0].TotalAdded)
	assert.False(t, m.needsStatsLoad())
}

// The first-page and rest reads cover each listed commit exactly once.
func TestCommitStatsSplitReadsAreDisjoint(t *testing.T) {
	commits, mock := statsTestCommits(statsFirstPageSize + 5)
	m := NewWithCommits(commits, WithGit(mock))
	applyStatsCmds(t, m, m.fetchInitialCommitStats())

	require.Len(t, mock.LogStatsCalls, 2)
	var got []string
	for _, c := range mock.LogStatsCalls {
		got = append(got, c.SHAs...)
	}
	var want []string
	for _, c := range commits {
		want = append(want, c.Info.SHA)
	}
	assert.Equal(t, want, got)
}

// A dfd show commit is built from its parsed (pathspec-limited) diff. Its
// counts come from those files, and neither startup nor R reads unfiltered
// numstat over them (RVW 1797067733718).
func TestShowCommitKeepsDiffCounts(t *testing.T) {
	sha := fmt.Sprintf("%040d", 1)
	showCommit := func() []sidebyside.CommitSet {
		return []sidebyside.CommitSet{{
			Info: sidebyside.CommitInfo{SHA: sha, Subject: "show"},
			Files: []sidebyside.FilePair{{
				OldPath: "a/z.go", NewPath: "b/z.go", TotalAdded: 1,
				Pairs: []sidebyside.LinePair{{New: sidebyside.Line{Num: 1, Content: "z", Type: sidebyside.Added}}},
			}},
			FoldLevel:   sidebyside.CommitFolded,
			FilesLoaded: true,
		}}
	}
	mock := &git.MockGit{LogStats: []git.CommitWithStats{{
		Meta:  &git.CommitMeta{SHA: sha},
		Files: []git.FileStats{{Path: "a.go", Added: 10}, {Path: "z.go", Added: 1}},
	}}}
	m := NewWithCommits(showCommit(), WithGit(mock))
	m.width, m.height = 80, 40
	assert.False(t, m.needsStatsLoad())
	assert.Empty(t, m.fetchInitialCommitStats())

	m.reloadFn = func() ([]sidebyside.CommitSet, []Option, error) { return showCommit(), nil, nil }
	for _, msg := range collectMsgs(m.handleHardReset()) {
		if stats, ok := msg.(CommitStatsLoadedMsg); ok {
			newM, _ := m.Update(stats)
			m = newM.(Model)
		}
	}
	assert.Empty(t, mock.LogStatsCalls, "no numstat read for a loaded commit")

	// A stats result that arrives anyway (one queued before the commit
	// loaded) leaves the diff's counts.
	newM, _ := m.Update(CommitStatsLoadedMsg{Stats: map[string]CommitStats{
		sha: {TotalAdded: 11, FileStats: []FileStats{{Added: 10}, {Added: 1}}},
	}})
	m = newM.(Model)
	assert.Equal(t, 1, m.files[0].TotalAdded)
	assert.NotEqual(t, 11, m.commits[0].TotalAdded)
}

const reloadTestPatch = `diff --git a/file.go b/file.go
index 1111111..2222222 100644
--- a/file.go
+++ b/file.go
@@ -1,2 +1,3 @@
 package main
+// added
 func main() {}
`

// R in log mode keeps an expanded commit's hunks: the reloaded skeleton is
// loaded again for the fold level restored on it (RVW 1797098794314).
func TestHardReset_LogModeKeepsExpandedHunks(t *testing.T) {
	skeleton := func() []sidebyside.CommitSet {
		return []sidebyside.CommitSet{{
			Info:      sidebyside.CommitInfo{SHA: "abc123", Subject: "commit"},
			Files:     []sidebyside.FilePair{sidebyside.SkeletonFilePairNoStats("file.go")},
			FoldLevel: sidebyside.CommitFolded,
		}}
	}
	mock := &git.MockGit{ShowOutput: reloadTestPatch}
	m := NewWithCommits(skeleton(), WithPagination(1, 100), WithGit(mock))
	m.width, m.height = 80, 40
	m.loadCommitDiff(0)
	m.setCommitsToLevel(0, 1, sidebyside.CommitFileHunks)
	m.calculateTotalLines()
	require.NotEmpty(t, m.files[0].Pairs)

	m.reloadFn = func() ([]sidebyside.CommitSet, []Option, error) {
		return skeleton(), []Option{WithPagination(1, 100)}, nil
	}
	m.handleHardReset()

	require.Len(t, m.commits, 1)
	assert.True(t, m.commits[0].FilesLoaded)
	assert.Equal(t, sidebyside.CommitFileHunks, m.commitFoldLevel(0))
	require.Len(t, m.files, 1)
	assert.NotEmpty(t, m.files[0].Pairs, "the hunks are loaded again")
	assert.Equal(t, sidebyside.FoldHunks, m.fileFoldLevel(0))
	assert.Equal(t, 1, m.commits[0].TotalAdded)
}

// A commit left folded, or at file headers, stays a skeleton across R: only
// what the fold state shows is loaded.
func TestHardReset_LogModeLeavesFoldedSkeletons(t *testing.T) {
	skeleton := func() []sidebyside.CommitSet {
		return []sidebyside.CommitSet{{
			Info:      sidebyside.CommitInfo{SHA: "abc123", Subject: "commit"},
			Files:     []sidebyside.FilePair{sidebyside.SkeletonFilePairNoStats("file.go")},
			FoldLevel: sidebyside.CommitFolded,
		}}
	}
	mock := &git.MockGit{ShowOutput: reloadTestPatch}
	m := NewWithCommits(skeleton(), WithPagination(1, 100), WithGit(mock))
	m.width, m.height = 80, 40
	m.setCommitsToLevel(0, 1, sidebyside.CommitFileHeaders)
	m.reloadFn = func() ([]sidebyside.CommitSet, []Option, error) {
		return skeleton(), nil, nil
	}
	m.handleHardReset()
	assert.False(t, m.commits[0].FilesLoaded)
}

// A dfd show commit whose only change is a mode change counts zero lines:
// its counts are known, not the +?/-? placeholder (RVW 1797151819058).
func TestShowModeOnlyCommitCountsZero(t *testing.T) {
	m := NewWithCommits([]sidebyside.CommitSet{{
		Info:        sidebyside.CommitInfo{SHA: fmt.Sprintf("%040d", 1), Subject: "chmod"},
		Files:       []sidebyside.FilePair{{OldPath: "a/run.sh", NewPath: "b/run.sh"}},
		FoldLevel:   sidebyside.CommitFolded,
		FilesLoaded: true,
	}})
	m.width, m.height = 100, 20
	view := m.View()
	assert.Contains(t, view, "chmod")
	assert.NotContains(t, view, "+?")
}

// A header shows a control character in a raw (-z) path escaped, so the
// file keeps one row (RVW 1797151824971).
func TestFormatFileHeader_EscapesControlChars(t *testing.T) {
	assert.Equal(t, `new\nline.go`, formatFileHeader(sidebyside.SkeletonFilePairNoStats("new\nline.go")))
	assert.Equal(t, "café.go", formatFileHeader(sidebyside.SkeletonFilePairNoStats("café.go")))
}

const reloadDeletePatch = `diff --git a/gone.go b/gone.go
deleted file mode 100644
index 1111111..0000000
--- a/gone.go
+++ /dev/null
@@ -1,2 +0,0 @@
-package main
-func main() {}
`

// R keeps the hunks of a deleted file opened on its own: its fold is saved
// under its old path, the one the reloaded skeleton has (RVW 1797151836502).
func TestHardReset_LogModeKeepsOpenedDeletion(t *testing.T) {
	skeleton := func() []sidebyside.CommitSet {
		return []sidebyside.CommitSet{{
			Info:      sidebyside.CommitInfo{SHA: "abc123", Subject: "commit"},
			Files:     []sidebyside.FilePair{sidebyside.SkeletonFilePairNoStats("gone.go")},
			FoldLevel: sidebyside.CommitFolded,
		}}
	}
	mock := &git.MockGit{ShowOutput: reloadDeletePatch}
	m := NewWithCommits(skeleton(), WithPagination(1, 100), WithGit(mock))
	m.width, m.height = 80, 40
	m.loadCommitDiff(0)
	m.setCommitsToLevel(0, 1, sidebyside.CommitFileHeaders)
	m.setFileFoldLevel(0, sidebyside.FoldHunks)
	require.Equal(t, "/dev/null", m.files[0].NewPath)

	m.reloadFn = func() ([]sidebyside.CommitSet, []Option, error) {
		return skeleton(), []Option{WithPagination(1, 100)}, nil
	}
	m.handleHardReset()

	assert.True(t, m.commits[0].FilesLoaded)
	assert.NotEmpty(t, m.files[0].Pairs)
	assert.Equal(t, sidebyside.FoldHunks, m.fileFoldLevel(0))
}

// R keeps each commit's own fold level for a path two commits touch: the
// older commit's folded file.go doesn't close the newer one's (RVW
// 1797151841996).
func TestHardReset_LogModeFoldsPerCommitPath(t *testing.T) {
	skeleton := func() []sidebyside.CommitSet {
		var cs []sidebyside.CommitSet
		for _, sha := range []string{"new111", "old222"} {
			cs = append(cs, sidebyside.CommitSet{
				Info:      sidebyside.CommitInfo{SHA: sha, Subject: sha},
				Files:     []sidebyside.FilePair{sidebyside.SkeletonFilePairNoStats("file.go")},
				FoldLevel: sidebyside.CommitFolded,
			})
		}
		return cs
	}
	mock := &git.MockGit{ShowOutput: reloadTestPatch}
	m := NewWithCommits(skeleton(), WithPagination(2, 100), WithGit(mock))
	m.width, m.height = 80, 40
	m.loadCommitDiff(0)
	m.setCommitsToLevel(0, 2, sidebyside.CommitFileHeaders)
	m.setFileFoldLevel(0, sidebyside.FoldHunks)

	m.reloadFn = func() ([]sidebyside.CommitSet, []Option, error) {
		return skeleton(), []Option{WithPagination(2, 100)}, nil
	}
	m.handleHardReset()

	require.Len(t, m.commits, 2)
	assert.True(t, m.commits[0].FilesLoaded)
	assert.NotEmpty(t, m.files[0].Pairs)
	assert.Equal(t, sidebyside.FoldHunks, m.fileFoldLevel(0))
	assert.False(t, m.commits[1].FilesLoaded)
	assert.Equal(t, sidebyside.FoldHeader, m.fileFoldLevel(m.commitFileStarts[1]))
}
