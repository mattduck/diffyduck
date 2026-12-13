package git

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mattduck/diffyduck/pkg/gitenv"
)

func TestMockGit_Show(t *testing.T) {
	mock := &MockGit{
		ShowOutput: "diff --git a/foo.go b/foo.go\n",
	}

	out, err := mock.Show("HEAD")
	require.NoError(t, err)
	assert.Equal(t, "diff --git a/foo.go b/foo.go\n", out)
}

func TestMockGit_ShowError(t *testing.T) {
	mock := &MockGit{
		ShowError: errors.New("not a git repo"),
	}

	_, err := mock.Show("HEAD")
	require.Error(t, err)
	assert.Equal(t, "not a git repo", err.Error())
}

func TestMockGit_Diff(t *testing.T) {
	mock := &MockGit{
		DiffOutput: "diff --git a/bar.go b/bar.go\n",
	}

	out, err := mock.Diff()
	require.NoError(t, err)
	assert.Equal(t, "diff --git a/bar.go b/bar.go\n", out)
}

func TestMockGit_DiffWithArgs(t *testing.T) {
	mock := &MockGit{
		DiffOutput: "cached diff output",
	}

	out, err := mock.Diff("--cached")
	require.NoError(t, err)
	assert.Equal(t, "cached diff output", out)
}

func TestMockGit_DiffError(t *testing.T) {
	mock := &MockGit{
		DiffError: errors.New("not a git repo"),
	}

	_, err := mock.Diff()
	require.Error(t, err)
	assert.Equal(t, "not a git repo", err.Error())
}

func TestGitInterface(t *testing.T) {
	// Verify both implementations satisfy the interface
	var _ Git = &RealGit{}
	var _ Git = &MockGit{}
}

func TestMockGit_GetFileContent(t *testing.T) {
	mock := &MockGit{
		FileContents: map[string]string{
			"HEAD:foo.go":   "package foo\n",
			"HEAD^:foo.go":  "package old\n",
			"abc123:bar.go": "package bar\n",
		},
	}

	// Get file at HEAD
	content, err := mock.GetFileContent("HEAD", "foo.go")
	require.NoError(t, err)
	assert.Equal(t, "package foo\n", content)

	// Get file at parent
	content, err = mock.GetFileContent("HEAD^", "foo.go")
	require.NoError(t, err)
	assert.Equal(t, "package old\n", content)

	// Get file at specific commit
	content, err = mock.GetFileContent("abc123", "bar.go")
	require.NoError(t, err)
	assert.Equal(t, "package bar\n", content)
}

func TestMockGit_GetFileContent_NotFound(t *testing.T) {
	mock := &MockGit{
		FileContents: map[string]string{},
	}

	_, err := mock.GetFileContent("HEAD", "nonexistent.go")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "nonexistent.go")
}

func TestMockGit_GetFileContent_Index(t *testing.T) {
	// Empty ref means index (staged content)
	mock := &MockGit{
		FileContents: map[string]string{
			":foo.go": "staged content\n",
		},
	}

	content, err := mock.GetFileContent("", "foo.go")
	require.NoError(t, err)
	assert.Equal(t, "staged content\n", content)
}

func TestMockGit_ShowWithMeta(t *testing.T) {
	mock := &MockGit{
		ShowOutput: "diff --git a/foo.go b/foo.go\n",
		ShowMeta: &CommitMeta{
			SHA:     "abc123def456",
			Author:  "Test Author",
			Email:   "test@example.com",
			Date:    "2024-01-15T10:30:00Z",
			Subject: "Add new feature",
			Body:    "Detailed description",
		},
	}

	meta, diff, err := mock.ShowWithMeta("HEAD")
	require.NoError(t, err)
	assert.Equal(t, "abc123def456", meta.SHA)
	assert.Equal(t, "Test Author", meta.Author)
	assert.Equal(t, "Add new feature", meta.Subject)
	assert.Equal(t, "diff --git a/foo.go b/foo.go\n", diff)
}

func TestMockGit_ShowWithMeta_NoMeta(t *testing.T) {
	// When ShowMeta is nil, should return empty metadata
	mock := &MockGit{
		ShowOutput: "diff --git a/foo.go b/foo.go\n",
	}

	meta, diff, err := mock.ShowWithMeta("HEAD")
	require.NoError(t, err)
	assert.NotNil(t, meta)
	assert.Equal(t, "", meta.SHA)
	assert.Equal(t, "diff --git a/foo.go b/foo.go\n", diff)
}

func TestCommitMeta_ParentCount_NilMeta(t *testing.T) {
	var meta *CommitMeta
	assert.Equal(t, 0, meta.ParentCount())
	assert.Nil(t, meta.ParentSHAs())
}

func TestMockGit_LogWithMeta(t *testing.T) {
	mock := &MockGit{
		LogOutput: []CommitWithDiff{
			{
				Meta: &CommitMeta{
					SHA:     "aaa111",
					Author:  "Alice",
					Subject: "First",
				},
				Diff: "diff --git a/f1.go b/f1.go\n",
			},
			{
				Meta: &CommitMeta{
					SHA:     "bbb222",
					Author:  "Bob",
					Subject: "Second",
				},
				Diff: "diff --git a/f2.go b/f2.go\n",
			},
		},
	}

	commits, err := mock.LogWithMeta(10)
	require.NoError(t, err)
	assert.Equal(t, 2, len(commits))
	assert.Equal(t, "aaa111", commits[0].Meta.SHA)
	assert.Equal(t, "bbb222", commits[1].Meta.SHA)
}

func TestMockGit_LogWithMeta_Empty(t *testing.T) {
	mock := &MockGit{
		LogOutput: []CommitWithDiff{},
	}

	commits, err := mock.LogWithMeta(10)
	require.NoError(t, err)
	assert.Equal(t, 0, len(commits))
}

func TestMockGit_LogWithMeta_Error(t *testing.T) {
	mock := &MockGit{
		LogError: errors.New("git log failed"),
	}

	_, err := mock.LogWithMeta(10)
	require.Error(t, err)
	assert.Equal(t, "git log failed", err.Error())
}

func TestMockGit_ListUntrackedFiles(t *testing.T) {
	mock := &MockGit{}
	files, err := mock.ListUntrackedFiles()
	require.NoError(t, err)
	assert.Nil(t, files)
}

func TestMockGit_DiffNewFile(t *testing.T) {
	mock := &MockGit{}
	diff, err := mock.DiffNewFile("test.txt")
	require.NoError(t, err)
	assert.Equal(t, "", diff)
}

// TestRealGit_ListFiles_Integration verifies ListFiles returns tracked and
// untracked files while excluding gitignored paths.
func TestRealGit_ListFiles_Integration(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	tmpDir := t.TempDir()
	runGit(t, tmpDir, "init")

	writeFile(t, tmpDir, "tracked.go", "package main\n")
	writeFile(t, tmpDir, ".gitignore", ".docs-venv/\n")
	if err := os.MkdirAll(filepath.Join(tmpDir, ".docs-venv"), 0755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, tmpDir, filepath.Join(".docs-venv", "ignored.go"), "package venv\n")
	runGit(t, tmpDir, "add", "tracked.go", ".gitignore")
	runGitWithEnv(t, tmpDir, []string{
		"GIT_AUTHOR_NAME=Test",
		"GIT_AUTHOR_EMAIL=test@test.com",
		"GIT_COMMITTER_NAME=Test",
		"GIT_COMMITTER_EMAIL=test@test.com",
	}, "commit", "--no-verify", "-m", "initial")
	// An untracked-but-not-ignored file should still be listed.
	writeFile(t, tmpDir, "untracked.go", "package main\n")

	g := NewWithDir(tmpDir)
	files, err := g.ListFiles()
	require.NoError(t, err)

	got := make(map[string]bool)
	for _, f := range files {
		got[f] = true
	}
	assert.True(t, got["tracked.go"], "tracked file should be listed")
	assert.True(t, got["untracked.go"], "untracked non-ignored file should be listed")
	assert.False(t, got[filepath.Join(".docs-venv", "ignored.go")], "gitignored file should be excluded")
}

// TestRealGit_ListFiles_QuotedAndConflictedPaths: a path git would quote under
// core.quotePath comes back as its real name, and a path in a merge conflict is
// listed once, not once per index stage (RVW 211, 149).
func TestRealGit_ListFiles_QuotedAndConflictedPaths(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	tmpDir := t.TempDir()
	runGit(t, tmpDir, "init", "-q", "-b", "main")
	runGit(t, tmpDir, "config", "core.quotePath", "true")
	env := []string{
		"GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@test.com",
		"GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@test.com",
	}
	commit := func(msg string) {
		runGit(t, tmpDir, "add", "-A")
		runGitWithEnv(t, tmpDir, env, "commit", "--no-verify", "-q", "-m", msg)
	}
	writeFile(t, tmpDir, "café.go", "package main\n")
	writeFile(t, tmpDir, "conflict.go", "base\n")
	commit("base")
	runGit(t, tmpDir, "checkout", "-q", "-b", "other")
	writeFile(t, tmpDir, "conflict.go", "other\n")
	commit("other")
	runGit(t, tmpDir, "checkout", "-q", "main")
	writeFile(t, tmpDir, "conflict.go", "main\n")
	commit("main")
	// --no-ff overrides a merge.ff=only in the user's git config, which would
	// refuse the merge before it wrote any conflict stages.
	cmd := exec.Command("git", "merge", "--no-ff", "other")
	cmd.Dir = tmpDir
	cmd.Env = append(gitenv.Strip(os.Environ()), env...)
	_ = cmd.Run() // conflicts, by design
	unmerged := exec.Command("git", "ls-files", "-u")
	unmerged.Dir = tmpDir
	unmerged.Env = gitenv.Strip(os.Environ())
	out, err := unmerged.Output()
	require.NoError(t, err)
	require.NotEmpty(t, out, "merge left no conflict stages")
	writeFile(t, tmpDir, "naïve.go", "package main\n")

	files, err := NewWithDir(tmpDir).ListFiles()
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"café.go", "conflict.go", "naïve.go"}, files)

	untracked, err := NewWithDir(tmpDir).ListUntrackedFiles()
	require.NoError(t, err)
	assert.Equal(t, []string{"naïve.go"}, untracked)
}

// TestRealGit_ListFiles_FromSubdirectory verifies the listing covers the whole
// repo with repo-relative paths even when RealGit.Dir is a subdirectory.
// Bare `git ls-files` restricts output to the cwd's subtree and prints
// cwd-relative paths, which would silently hide everything outside it.
func TestRealGit_ListFiles_FromSubdirectory(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	tmpDir := t.TempDir()
	runGit(t, tmpDir, "init")

	subdir := filepath.Join(tmpDir, "apps", "studio")
	if err := os.MkdirAll(subdir, 0755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, tmpDir, "top.go", "package main\n")
	writeFile(t, tmpDir, filepath.Join("apps", "studio", "deep.go"), "package studio\n")
	runGit(t, tmpDir, "add", "top.go", filepath.Join("apps", "studio", "deep.go"))
	runGitWithEnv(t, tmpDir, []string{
		"GIT_AUTHOR_NAME=Test",
		"GIT_AUTHOR_EMAIL=test@test.com",
		"GIT_COMMITTER_NAME=Test",
		"GIT_COMMITTER_EMAIL=test@test.com",
	}, "commit", "--no-verify", "-m", "initial")
	writeFile(t, tmpDir, "untracked-top.go", "package main\n")
	writeFile(t, tmpDir, filepath.Join("apps", "studio", "untracked-deep.go"), "package studio\n")

	g := NewWithDir(subdir)

	files, err := g.ListFiles()
	require.NoError(t, err)
	got := make(map[string]bool)
	for _, f := range files {
		got[f] = true
	}
	assert.True(t, got["top.go"], "tracked file outside the cwd subtree should be listed")
	assert.True(t, got["untracked-top.go"], "untracked file outside the cwd subtree should be listed")
	assert.True(t, got[filepath.Join("apps", "studio", "deep.go")], "paths should be repo-relative, not cwd-relative")

	untracked, err := g.ListUntrackedFiles()
	require.NoError(t, err)
	gotUntracked := make(map[string]bool)
	for _, f := range untracked {
		gotUntracked[f] = true
	}
	assert.True(t, gotUntracked["untracked-top.go"], "untracked file outside the cwd subtree should be listed")
	assert.True(t, gotUntracked[filepath.Join("apps", "studio", "untracked-deep.go")], "untracked paths should be repo-relative")
}

func TestMockGit_LogPathsOnly(t *testing.T) {
	mock := &MockGit{
		LogPaths: []CommitWithPaths{
			{
				Meta: &CommitMeta{
					SHA:     "aaa111",
					Author:  "Alice",
					Subject: "First",
				},
				Files: []FilePath{{Path: "file1.go"}, {Path: "file2.go"}},
			},
			{
				Meta: &CommitMeta{
					SHA:     "bbb222",
					Author:  "Bob",
					Subject: "Second",
				},
				Files: []FilePath{{Path: "file3.go"}},
			},
		},
	}

	commits, err := mock.LogPathsOnly(10)
	require.NoError(t, err)
	assert.Equal(t, 2, len(commits))
	assert.Equal(t, "aaa111", commits[0].Meta.SHA)
	assert.Equal(t, 2, len(commits[0].Files))
	assert.Equal(t, "bbb222", commits[1].Meta.SHA)
	assert.Equal(t, 1, len(commits[1].Files))
}

// =============================================================================
// Snapshot Ref Tests
// =============================================================================

func TestMockGit_SnapshotRefs(t *testing.T) {
	mock := &MockGit{}

	// CurrentBranch returns "main"
	branch, err := mock.CurrentBranch()
	require.NoError(t, err)
	assert.Equal(t, "main", branch)

	// UpdateSnapshotRef is a no-op
	err = mock.UpdateSnapshotRef("main", "base-sha", "abc123", "")
	require.NoError(t, err)

	// ListSnapshotRefs returns empty
	refs, err := mock.ListSnapshotRefs("main", "base-sha")
	require.NoError(t, err)
	assert.Nil(t, refs)

	// DeleteSnapshotRefs is a no-op
	err = mock.DeleteSnapshotRefs("main", "base-sha")
	require.NoError(t, err)

	// ExpireOldSnapshotRefs is a no-op
	deleted, err := mock.ExpireOldSnapshotRefs(14)
	require.NoError(t, err)
	assert.Equal(t, 0, deleted)
}

func TestPrependContextFlag(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want []string
	}{
		{
			name: "empty args",
			args: []string{},
			want: []string{"-U8"},
		},
		{
			name: "no context flag",
			args: []string{"HEAD", "--", "file.go"},
			want: []string{"-U8", "HEAD", "--", "file.go"},
		},
		{
			name: "user specified -U3",
			args: []string{"-U3", "HEAD"},
			want: []string{"-U3", "HEAD"},
		},
		{
			name: "user specified -U20",
			args: []string{"HEAD", "-U20"},
			want: []string{"HEAD", "-U20"},
		},
		{
			name: "user specified --unified=5",
			args: []string{"--unified=5", "HEAD"},
			want: []string{"--unified=5", "HEAD"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := prependContextFlag(tt.args)
			assert.Equal(t, tt.want, got)
		})
	}
}

// =============================================================================
// Integration Tests for Snapshot Refs (requires real git repo)
// =============================================================================

func TestRealGit_SnapshotRefs_Integration(t *testing.T) {
	// Skip if no git available
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}

	// Create a temp directory with a git repo
	tmpDir := t.TempDir()

	// Initialize git repo
	runGit(t, tmpDir, "init")

	// Create initial commit (this is our base)
	// Use --no-verify to skip inherited pre-commit hooks
	// Use environment variables for author/committer to avoid touching any git config
	writeFile(t, tmpDir, "test.txt", "hello")
	runGit(t, tmpDir, "add", "test.txt")
	runGitWithEnv(t, tmpDir, []string{
		"GIT_AUTHOR_NAME=Test",
		"GIT_AUTHOR_EMAIL=test@test.com",
		"GIT_COMMITTER_NAME=Test",
		"GIT_COMMITTER_EMAIL=test@test.com",
	}, "commit", "--no-verify", "-m", "initial")
	baseSHA := strings.TrimSpace(runGit(t, tmpDir, "rev-parse", "HEAD"))

	g := NewWithDir(tmpDir)

	branch := "test-branch"

	// Test ListSnapshotRefs when no ref exists
	refs, err := g.ListSnapshotRefs(branch, baseSHA)
	require.NoError(t, err)
	assert.Nil(t, refs, "should have no refs initially")

	// Create a snapshot commit with baseSHA as parent
	snapshot1, err := g.CreateSnapshot(baseSHA, "dfd: test @ now")
	require.NoError(t, err)

	// Update the snapshot ref to point to snapshot1
	err = g.UpdateSnapshotRef(branch, baseSHA, snapshot1, "")
	require.NoError(t, err)

	// Verify ref was created and lists the snapshot
	refs, err = g.ListSnapshotRefs(branch, baseSHA)
	require.NoError(t, err)
	require.Equal(t, 1, len(refs), "should have 1 snapshot")
	assert.Equal(t, snapshot1, refs[0].SHA)
	assert.Equal(t, "dfd: test @ now", refs[0].Subject)

	// Create another snapshot with snapshot1 as parent
	snapshot2, err := g.CreateSnapshot(snapshot1, "dfd: test @ now")
	require.NoError(t, err)

	// Update ref to point to latest
	err = g.UpdateSnapshotRef(branch, baseSHA, snapshot2, snapshot1)
	require.NoError(t, err)

	// Should now list both snapshots (oldest first)
	refs, err = g.ListSnapshotRefs(branch, baseSHA)
	require.NoError(t, err)
	require.Equal(t, 2, len(refs), "should have 2 snapshots")
	assert.Equal(t, snapshot1, refs[0].SHA, "first should be oldest")
	assert.Equal(t, snapshot2, refs[1].SHA, "second should be newest")

	// Test DeleteSnapshotRefs
	err = g.DeleteSnapshotRefs(branch, baseSHA)
	require.NoError(t, err)

	// Verify ref deleted (ListSnapshotRefs returns nil when ref doesn't exist)
	refs, err = g.ListSnapshotRefs(branch, baseSHA)
	require.NoError(t, err)
	assert.Nil(t, refs, "should have no refs after delete")
}

func TestRealGit_ListSnapshotRefs_SubjectAndDate(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}

	tmpDir := t.TempDir()
	runGit(t, tmpDir, "init")

	// Create initial commit (base)
	writeFile(t, tmpDir, "test.txt", "hello")
	runGit(t, tmpDir, "add", "test.txt")
	runGitWithEnv(t, tmpDir, []string{
		"GIT_AUTHOR_NAME=Test",
		"GIT_AUTHOR_EMAIL=test@test.com",
		"GIT_COMMITTER_NAME=Test",
		"GIT_COMMITTER_EMAIL=test@test.com",
	}, "commit", "--no-verify", "-m", "initial")
	baseSHA := strings.TrimSpace(runGit(t, tmpDir, "rev-parse", "HEAD"))

	g := NewWithDir(tmpDir)

	// Create snapshot with a known message
	msg := "dfd: abc1234 @ Feb 5 09:15"
	sha, err := g.CreateSnapshot(baseSHA, msg)
	require.NoError(t, err)
	require.NotEmpty(t, sha)

	err = g.UpdateSnapshotRef("test-branch", baseSHA, sha, "")
	require.NoError(t, err)

	refs, err := g.ListSnapshotRefs("test-branch", baseSHA)
	require.NoError(t, err)
	require.Len(t, refs, 1)

	// Subject should match the commit message exactly
	assert.Equal(t, msg, refs[0].Subject)
	// SHA should be the full commit SHA
	assert.Equal(t, sha, refs[0].SHA)
	// Date should be reformatted to "Jan 2 15:04" (from git's ci format)
	assert.NotEmpty(t, refs[0].Date)
	// Verify the date parses back (it's in "Jan 2 15:04" format)
	_, parseErr := time.Parse("Jan 2 15:04", refs[0].Date)
	assert.NoError(t, parseErr, "Date %q should be in 'Jan 2 15:04' format", refs[0].Date)
}

func TestRealGit_ListSnapshotRefs_EmptyMessage(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}

	tmpDir := t.TempDir()
	runGit(t, tmpDir, "init")

	writeFile(t, tmpDir, "test.txt", "hello")
	runGit(t, tmpDir, "add", "test.txt")
	runGitWithEnv(t, tmpDir, []string{
		"GIT_AUTHOR_NAME=Test",
		"GIT_AUTHOR_EMAIL=test@test.com",
		"GIT_COMMITTER_NAME=Test",
		"GIT_COMMITTER_EMAIL=test@test.com",
	}, "commit", "--no-verify", "-m", "initial")
	baseSHA := strings.TrimSpace(runGit(t, tmpDir, "rev-parse", "HEAD"))

	g := NewWithDir(tmpDir)

	// Create snapshot with empty message
	sha, err := g.CreateSnapshot(baseSHA, "")
	require.NoError(t, err)
	require.NotEmpty(t, sha)

	err = g.UpdateSnapshotRef("test-branch", baseSHA, sha, "")
	require.NoError(t, err)

	refs, err := g.ListSnapshotRefs("test-branch", baseSHA)
	require.NoError(t, err)
	require.Len(t, refs, 1)

	assert.Equal(t, sha, refs[0].SHA)
	assert.Empty(t, refs[0].Subject)
	assert.NotEmpty(t, refs[0].Date)
}

func TestRealGit_ListSnapshotRefs_MultipleWithDistinctSubjects(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}

	tmpDir := t.TempDir()
	runGit(t, tmpDir, "init")

	writeFile(t, tmpDir, "test.txt", "hello")
	runGit(t, tmpDir, "add", "test.txt")
	runGitWithEnv(t, tmpDir, []string{
		"GIT_AUTHOR_NAME=Test",
		"GIT_AUTHOR_EMAIL=test@test.com",
		"GIT_COMMITTER_NAME=Test",
		"GIT_COMMITTER_EMAIL=test@test.com",
	}, "commit", "--no-verify", "-m", "initial")
	baseSHA := strings.TrimSpace(runGit(t, tmpDir, "rev-parse", "HEAD"))

	g := NewWithDir(tmpDir)

	// Create 3 snapshots with distinct messages to verify ordering and parsing
	messages := []string{
		"dfd: abc1234 @ Feb 3 08:00",
		"dfd: abc1234 @ Feb 4 09:30",
		"dfd: abc1234 @ Feb 5 11:45",
	}

	parentSHA := baseSHA
	for _, msg := range messages {
		sha, err := g.CreateSnapshot(parentSHA, msg)
		require.NoError(t, err)
		prev := ""
		if parentSHA != baseSHA {
			prev = parentSHA
		}
		err = g.UpdateSnapshotRef("test-branch", baseSHA, sha, prev)
		require.NoError(t, err)
		parentSHA = sha
	}

	refs, err := g.ListSnapshotRefs("test-branch", baseSHA)
	require.NoError(t, err)
	require.Len(t, refs, 3)

	// Should be oldest first
	assert.Equal(t, messages[0], refs[0].Subject)
	assert.Equal(t, messages[1], refs[1].Subject)
	assert.Equal(t, messages[2], refs[2].Subject)

	// Each should have a distinct SHA
	assert.NotEqual(t, refs[0].SHA, refs[1].SHA)
	assert.NotEqual(t, refs[1].SHA, refs[2].SHA)

	// All dates should be valid "Jan 2 15:04" format
	for i, ref := range refs {
		_, parseErr := time.Parse("Jan 2 15:04", ref.Date)
		assert.NoError(t, parseErr, "refs[%d].Date %q should parse", i, ref.Date)
	}
}

func TestRealGit_DeleteSnapshotRefs_WhenEmpty(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}

	tmpDir := t.TempDir()
	runGit(t, tmpDir, "init")

	g := NewWithDir(tmpDir)

	// Should not error when there are no refs to delete
	// Empty strings means delete all refs across all branches/bases
	err := g.DeleteSnapshotRefs("", "")
	require.NoError(t, err)
}

// =============================================================================
// Integration Tests for Branch Methods
// =============================================================================

func TestRealGit_LocalBranches_Integration(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}

	tmpDir := t.TempDir()
	runGit(t, tmpDir, "init")

	env := []string{
		"GIT_AUTHOR_NAME=Test",
		"GIT_AUTHOR_EMAIL=test@test.com",
		"GIT_COMMITTER_NAME=Test",
		"GIT_COMMITTER_EMAIL=test@test.com",
	}

	// Create initial commit on main
	writeFile(t, tmpDir, "test.txt", "hello")
	runGit(t, tmpDir, "add", "test.txt")
	runGitWithEnv(t, tmpDir, env, "commit", "--no-verify", "-m", "initial")

	// Rename default branch to "main" for consistency
	runGit(t, tmpDir, "branch", "-M", "main")

	// Create a second branch with a commit
	runGit(t, tmpDir, "checkout", "-b", "feature")
	writeFile(t, tmpDir, "feature.txt", "feature work")
	runGit(t, tmpDir, "add", "feature.txt")
	runGitWithEnv(t, tmpDir, env, "commit", "--no-verify", "-m", "add feature")

	g := NewWithDir(tmpDir)
	branches, err := g.LocalBranches()
	require.NoError(t, err)
	require.Len(t, branches, 2)

	// Check that we got both branches
	names := map[string]bool{}
	for _, b := range branches {
		names[b.Name] = true
		assert.NotEmpty(t, b.SHA)
		assert.NotEmpty(t, b.Subject)
		assert.NotEmpty(t, b.Date)
	}
	assert.True(t, names["main"])
	assert.True(t, names["feature"])

	// Current branch (feature) should be marked as HEAD
	var headCount int
	for _, b := range branches {
		if b.IsHead {
			headCount++
			assert.Equal(t, "feature", b.Name)
		}
	}
	assert.Equal(t, 1, headCount)
}

func TestParseUpstreamTrack(t *testing.T) {
	tests := []struct {
		name   string
		input  string
		ahead  int
		behind int
		gone   bool
	}{
		{"empty", "", 0, 0, false},
		{"ahead", "[ahead 3]", 3, 0, false},
		{"behind", "[behind 5]", 0, 5, false},
		{"ahead and behind", "[ahead 2, behind 7]", 2, 7, false},
		{"gone", "[gone]", 0, 0, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ahead, behind, gone := parseUpstreamTrack(tt.input)
			assert.Equal(t, tt.ahead, ahead)
			assert.Equal(t, tt.behind, behind)
			assert.Equal(t, tt.gone, gone)
		})
	}
}

func TestRealGit_MergeBase_Integration(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}

	tmpDir := t.TempDir()
	runGit(t, tmpDir, "init")

	env := []string{
		"GIT_AUTHOR_NAME=Test",
		"GIT_AUTHOR_EMAIL=test@test.com",
		"GIT_COMMITTER_NAME=Test",
		"GIT_COMMITTER_EMAIL=test@test.com",
	}

	// Create initial commit
	writeFile(t, tmpDir, "test.txt", "hello")
	runGit(t, tmpDir, "add", "test.txt")
	runGitWithEnv(t, tmpDir, env, "commit", "--no-verify", "-m", "initial")
	runGit(t, tmpDir, "branch", "-M", "main")
	baseSHA := strings.TrimSpace(runGit(t, tmpDir, "rev-parse", "HEAD"))

	// Create feature branch with a commit
	runGit(t, tmpDir, "checkout", "-b", "feature")
	writeFile(t, tmpDir, "feature.txt", "feature")
	runGit(t, tmpDir, "add", "feature.txt")
	runGitWithEnv(t, tmpDir, env, "commit", "--no-verify", "-m", "add feature")

	g := NewWithDir(tmpDir)

	// merge-base of main and feature should be the initial commit
	mb, err := g.MergeBase("main", "feature")
	require.NoError(t, err)
	assert.Equal(t, baseSHA, mb)
}

func TestRealGit_MergeBase_NoCommonAncestor(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}

	tmpDir := t.TempDir()
	runGit(t, tmpDir, "init")

	env := []string{
		"GIT_AUTHOR_NAME=Test",
		"GIT_AUTHOR_EMAIL=test@test.com",
		"GIT_COMMITTER_NAME=Test",
		"GIT_COMMITTER_EMAIL=test@test.com",
	}

	// Create initial commit on main
	writeFile(t, tmpDir, "test.txt", "hello")
	runGit(t, tmpDir, "add", "test.txt")
	runGitWithEnv(t, tmpDir, env, "commit", "--no-verify", "-m", "initial")
	runGit(t, tmpDir, "branch", "-M", "main")

	// Create orphan branch
	runGit(t, tmpDir, "checkout", "--orphan", "orphan")
	runGit(t, tmpDir, "rm", "-rf", ".")
	writeFile(t, tmpDir, "orphan.txt", "orphan")
	runGit(t, tmpDir, "add", "orphan.txt")
	runGitWithEnv(t, tmpDir, env, "commit", "--no-verify", "-m", "orphan initial")

	g := NewWithDir(tmpDir)

	mb, err := g.MergeBase("main", "orphan")
	require.NoError(t, err)
	assert.Equal(t, "", mb)
}

func TestRealGit_AheadBehind_Integration(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}

	tmpDir := t.TempDir()
	runGit(t, tmpDir, "init")

	env := []string{
		"GIT_AUTHOR_NAME=Test",
		"GIT_AUTHOR_EMAIL=test@test.com",
		"GIT_COMMITTER_NAME=Test",
		"GIT_COMMITTER_EMAIL=test@test.com",
	}

	// Create initial commit on main
	writeFile(t, tmpDir, "test.txt", "hello")
	runGit(t, tmpDir, "add", "test.txt")
	runGitWithEnv(t, tmpDir, env, "commit", "--no-verify", "-m", "initial")
	runGit(t, tmpDir, "branch", "-M", "main")

	// Create feature branch with 2 commits
	runGit(t, tmpDir, "checkout", "-b", "feature")
	writeFile(t, tmpDir, "f1.txt", "f1")
	runGit(t, tmpDir, "add", "f1.txt")
	runGitWithEnv(t, tmpDir, env, "commit", "--no-verify", "-m", "feat 1")
	writeFile(t, tmpDir, "f2.txt", "f2")
	runGit(t, tmpDir, "add", "f2.txt")
	runGitWithEnv(t, tmpDir, env, "commit", "--no-verify", "-m", "feat 2")

	g := NewWithDir(tmpDir)

	// feature is 2 ahead of main, 0 behind
	ahead, behind, err := g.AheadBehind("feature", "main")
	require.NoError(t, err)
	assert.Equal(t, 2, ahead)
	assert.Equal(t, 0, behind)

	// main is 0 ahead of feature, 2 behind
	ahead, behind, err = g.AheadBehind("main", "feature")
	require.NoError(t, err)
	assert.Equal(t, 0, ahead)
	assert.Equal(t, 2, behind)
}

func TestRealGit_CurrentBranch(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}

	tmpDir := t.TempDir()
	runGit(t, tmpDir, "init")
	writeFile(t, tmpDir, "test.txt", "hello")
	runGit(t, tmpDir, "add", "test.txt")
	runGitWithEnv(t, tmpDir, []string{
		"GIT_AUTHOR_NAME=Test",
		"GIT_AUTHOR_EMAIL=test@test.com",
		"GIT_COMMITTER_NAME=Test",
		"GIT_COMMITTER_EMAIL=test@test.com",
	}, "commit", "--no-verify", "-m", "initial")

	g := NewWithDir(tmpDir)

	// Should return the default branch name
	branch, err := g.CurrentBranch()
	require.NoError(t, err)
	assert.NotEmpty(t, branch)

	// Create and switch to a new branch
	runGit(t, tmpDir, "checkout", "-b", "feature/test")
	branch, err = g.CurrentBranch()
	require.NoError(t, err)
	assert.Equal(t, "feature/test", branch)

	// Detached HEAD should return "HEAD"
	sha := strings.TrimSpace(runGit(t, tmpDir, "rev-parse", "HEAD"))
	runGit(t, tmpDir, "checkout", sha)
	branch, err = g.CurrentBranch()
	require.NoError(t, err)
	assert.Equal(t, "HEAD", branch)
}

func TestRealGit_SnapshotRefs_BranchIsolation(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}

	tmpDir := t.TempDir()
	runGit(t, tmpDir, "init")
	writeFile(t, tmpDir, "test.txt", "hello")
	runGit(t, tmpDir, "add", "test.txt")
	runGitWithEnv(t, tmpDir, []string{
		"GIT_AUTHOR_NAME=Test",
		"GIT_AUTHOR_EMAIL=test@test.com",
		"GIT_COMMITTER_NAME=Test",
		"GIT_COMMITTER_EMAIL=test@test.com",
	}, "commit", "--no-verify", "-m", "initial")
	baseSHA := strings.TrimSpace(runGit(t, tmpDir, "rev-parse", "HEAD"))

	g := NewWithDir(tmpDir)

	// Create snapshot on branch-a
	snap1, err := g.CreateSnapshot(baseSHA, "snapshot on branch-a")
	require.NoError(t, err)
	err = g.UpdateSnapshotRef("branch-a", baseSHA, snap1, "")
	require.NoError(t, err)

	// Create snapshot on branch-b (same baseSHA)
	snap2, err := g.CreateSnapshot(baseSHA, "snapshot on branch-b")
	require.NoError(t, err)
	err = g.UpdateSnapshotRef("branch-b", baseSHA, snap2, "")
	require.NoError(t, err)

	// branch-a should only see its snapshot
	refsA, err := g.ListSnapshotRefs("branch-a", baseSHA)
	require.NoError(t, err)
	require.Len(t, refsA, 1)
	assert.Equal(t, snap1, refsA[0].SHA)
	assert.Equal(t, "snapshot on branch-a", refsA[0].Subject)

	// branch-b should only see its snapshot
	refsB, err := g.ListSnapshotRefs("branch-b", baseSHA)
	require.NoError(t, err)
	require.Len(t, refsB, 1)
	assert.Equal(t, snap2, refsB[0].SHA)
	assert.Equal(t, "snapshot on branch-b", refsB[0].Subject)

	// Deleting branch-a's ref should not affect branch-b
	err = g.DeleteSnapshotRefs("branch-a", baseSHA)
	require.NoError(t, err)

	refsA, err = g.ListSnapshotRefs("branch-a", baseSHA)
	require.NoError(t, err)
	assert.Nil(t, refsA)

	refsB, err = g.ListSnapshotRefs("branch-b", baseSHA)
	require.NoError(t, err)
	require.Len(t, refsB, 1)
	assert.Equal(t, snap2, refsB[0].SHA)
}

// Helper functions for integration tests

func runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = gitenv.Strip(os.Environ())
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, out)
	}
	return string(out)
}

func runGitWithEnv(t *testing.T, dir string, env []string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(gitenv.Strip(os.Environ()), env...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, out)
	}
	return string(out)
}

func writeFile(t *testing.T, dir, name, content string) {
	t.Helper()
	path := dir + "/" + name
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatalf("write file %s: %v", path, err)
	}
}

func TestHasConflicts_CleanRepo(t *testing.T) {
	dir := t.TempDir()
	runGit(t, dir, "init", "-b", "master")
	runGit(t, dir, "config", "user.email", "test@test.com")
	runGit(t, dir, "config", "user.name", "Test")
	writeFile(t, dir, "file.txt", "hello\n")
	runGit(t, dir, "add", "file.txt")
	runGit(t, dir, "commit", "-m", "initial")

	g := NewWithDir(dir)
	assert.False(t, g.HasConflicts())
}

func TestHasConflicts_MergeConflict(t *testing.T) {
	dir := t.TempDir()
	runGit(t, dir, "init", "-b", "master")
	runGit(t, dir, "config", "user.email", "test@test.com")
	runGit(t, dir, "config", "user.name", "Test")

	// Create a base commit
	writeFile(t, dir, "file.txt", "base\n")
	runGit(t, dir, "add", "file.txt")
	runGit(t, dir, "commit", "-m", "base")

	// Create a branch with a conflicting change
	runGit(t, dir, "checkout", "-b", "feature")
	writeFile(t, dir, "file.txt", "feature change\n")
	runGit(t, dir, "add", "file.txt")
	runGit(t, dir, "commit", "-m", "feature")

	// Go back to main and make a conflicting change
	runGit(t, dir, "checkout", "master")
	writeFile(t, dir, "file.txt", "master change\n")
	runGit(t, dir, "add", "file.txt")
	runGit(t, dir, "commit", "-m", "master")

	// Attempt merge — should conflict
	cmd := exec.Command("git", "merge", "feature")
	cmd.Dir = dir
	cmd.Env = gitenv.Strip(os.Environ())
	_ = cmd.Run() // ignore error (expected: merge conflict)

	g := NewWithDir(dir)
	assert.True(t, g.HasConflicts())
}

func TestHasConflicts_RebaseConflict(t *testing.T) {
	dir := t.TempDir()
	runGit(t, dir, "init", "-b", "master")
	runGit(t, dir, "config", "user.email", "test@test.com")
	runGit(t, dir, "config", "user.name", "Test")

	// Create a base commit
	writeFile(t, dir, "file.txt", "base\n")
	runGit(t, dir, "add", "file.txt")
	runGit(t, dir, "commit", "-m", "base")

	// Create a branch with a conflicting change
	runGit(t, dir, "checkout", "-b", "feature")
	writeFile(t, dir, "file.txt", "feature change\n")
	runGit(t, dir, "add", "file.txt")
	runGit(t, dir, "commit", "-m", "feature")

	// Go back to main and make a conflicting change
	runGit(t, dir, "checkout", "master")
	writeFile(t, dir, "file.txt", "master change\n")
	runGit(t, dir, "add", "file.txt")
	runGit(t, dir, "commit", "-m", "master")

	// Attempt rebase — should conflict
	cmd := exec.Command("git", "rebase", "feature")
	cmd.Dir = dir
	cmd.Env = gitenv.Strip(os.Environ())
	_ = cmd.Run() // ignore error (expected: rebase conflict)

	g := NewWithDir(dir)
	assert.True(t, g.HasConflicts())
}

func TestMockGit_HasConflicts(t *testing.T) {
	mock := &MockGit{}
	assert.False(t, mock.HasConflicts())

	mock.HasConflictsVal = true
	assert.True(t, mock.HasConflicts())
}

func TestRemoteURLsUpstreamFetch(t *testing.T) {
	root := t.TempDir()
	remote := root + "/remote.git"
	work := root + "/work"
	runGit(t, root, "init", "-q", "--bare", "-b", "main", remote)
	runGit(t, root, "init", "-q", "-b", "main", work)
	runGit(t, work, "config", "user.email", "test@test.com")
	runGit(t, work, "config", "user.name", "Test")
	writeFile(t, work, "a.txt", "a\n")
	runGit(t, work, "add", "a.txt")
	runGit(t, work, "-c", "commit.gpgsign=false", "commit", "-q", "-m", "a")
	runGit(t, work, "push", "-q", remote, "main:refs/pull/3/head")
	sha := strings.TrimSpace(runGit(t, work, "rev-parse", "HEAD"))

	clone := root + "/clone"
	runGit(t, root, "init", "-q", "-b", "main", clone)
	runGit(t, clone, "remote", "add", "origin", remote)
	runGit(t, clone, "remote", "add", "gh", "https://example.com/o/r.git")
	runGit(t, clone, "config", "branch.main.remote", "origin")
	runGit(t, clone, "config", "branch.main.merge", "refs/heads/feature")

	g := NewWithDir(clone)
	urls, err := g.RemoteURLs()
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"origin": remote, "gh": "https://example.com/o/r.git"}, urls)

	r, m, err := g.BranchUpstream("main")
	require.NoError(t, err)
	assert.Equal(t, "origin", r)
	assert.Equal(t, "refs/heads/feature", m)
	r, m, err = g.BranchUpstream("nope")
	require.NoError(t, err)
	assert.Empty(t, r)
	assert.Empty(t, m)

	assert.False(t, g.HasCommit(sha))
	require.NoError(t, g.Fetch(context.Background(), "origin", "+refs/pull/3/head:refs/dfd/remotes/origin/pull/3/head"))
	assert.True(t, g.HasCommit(sha))
	got, err := g.RevParse("refs/dfd/remotes/origin/pull/3/head")
	require.NoError(t, err)
	assert.Equal(t, sha, got)

	err = g.Fetch(context.Background(), "origin", "refs/pull/999/head")
	assert.Error(t, err)
}

func TestRefBlobAndCompareAndSwap(t *testing.T) {
	dir := t.TempDir()
	runGit(t, dir, "init", "-q", "-b", "main")
	g := NewWithDir(dir)
	const ref = "refs/dfd/test"

	oid, data, err := g.ReadRefBlob(ref)
	require.NoError(t, err)
	assert.Equal(t, "", oid, "missing ref")
	assert.Nil(t, data)

	a, err := g.WriteBlob([]byte("one\n"))
	require.NoError(t, err)
	b, err := g.WriteBlob([]byte("two"))
	require.NoError(t, err)

	swapped, err := g.CompareAndSwapRef(ref, a, "", "create")
	require.NoError(t, err)
	assert.True(t, swapped)
	oid, data, err = g.ReadRefBlob(ref)
	require.NoError(t, err)
	assert.Equal(t, a, oid)
	assert.Equal(t, "one\n", string(data), "a trailing newline in the blob is kept")

	swapped, err = g.CompareAndSwapRef(ref, b, "", "create again")
	require.NoError(t, err)
	assert.False(t, swapped, "ref exists: a conflict, not an error")
	swapped, err = g.CompareAndSwapRef(ref, b, b, "wrong old value")
	require.NoError(t, err)
	assert.False(t, swapped)
	swapped, err = g.CompareAndSwapRef(ref, b, a, "update")
	require.NoError(t, err)
	assert.True(t, swapped)

	_, err = g.CompareAndSwapRef("refs/dfd/bad..name", b, "", "bad")
	assert.Error(t, err, "a real failure is an error")

	// A ref at a non-blob returns its oid and no data.
	writeFile(t, dir, "a.txt", "a\n")
	runGit(t, dir, "add", "a.txt")
	runGit(t, dir, "-c", "user.name=T", "-c", "user.email=t@t", "-c", "commit.gpgsign=false", "commit", "-q", "-m", "a")
	head := strings.TrimSpace(runGit(t, dir, "rev-parse", "HEAD"))
	require.NoError(t, g.UpdateRef(ref, head))
	oid, data, err = g.ReadRefBlob(ref)
	require.NoError(t, err)
	assert.Equal(t, head, oid)
	assert.Nil(t, data)
}
