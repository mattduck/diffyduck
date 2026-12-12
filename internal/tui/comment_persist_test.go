package tui

import (
	"fmt"
	"os"
	"os/exec"
	"testing"

	"github.com/mattduck/diffyduck/pkg/git"
	"github.com/mattduck/diffyduck/pkg/sidebyside"
	"github.com/mattduck/diffyduck/pkg/ticketdb"

	"github.com/mattduck/diffyduck/pkg/gitenv"
)

// cleanGitEnv returns os.Environ() through gitenv.Strip, so test git
// commands reach the temp repo (via cmd.Dir) rather than one an inherited
// GIT_DIR or GIT_COMMON_DIR points at.
func cleanGitEnv() []string {
	return gitenv.Strip(os.Environ())
}

// setupTestRepo creates a temporary git repository for testing.
// Uses t.TempDir() for auto-cleanup and avoids touching git config.
func setupTestRepo(t *testing.T) string {
	t.Helper()

	dir := t.TempDir()

	cmd := exec.Command("git", "init")
	cmd.Dir = dir
	cmd.Env = cleanGitEnv()
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git init failed: %v\n%s", err, out)
	}

	return dir
}

func TestCommentPersistenceRoundTrip(t *testing.T) {
	dir := setupTestRepo(t)

	store := ticketdb.NewStore(dir)

	// Create a model with some file content
	pairs := []sidebyside.LinePair{
		{
			Old: sidebyside.Line{Num: 1, Content: "line 1", Type: sidebyside.Context},
			New: sidebyside.Line{Num: 1, Content: "line 1", Type: sidebyside.Context},
		},
		{
			Old: sidebyside.Line{Num: 2, Content: "line 2", Type: sidebyside.Context},
			New: sidebyside.Line{Num: 2, Content: "line 2", Type: sidebyside.Context},
		},
		{
			Old: sidebyside.Line{Num: 0, Content: "", Type: sidebyside.Empty},
			New: sidebyside.Line{Num: 3, Content: "added line", Type: sidebyside.Added},
		},
		{
			Old: sidebyside.Line{Num: 3, Content: "line 4", Type: sidebyside.Context},
			New: sidebyside.Line{Num: 4, Content: "line 4", Type: sidebyside.Context},
		},
		{
			Old: sidebyside.Line{Num: 4, Content: "line 5", Type: sidebyside.Context},
			New: sidebyside.Line{Num: 5, Content: "line 5", Type: sidebyside.Context},
		},
	}

	m := New([]sidebyside.FilePair{
		{OldPath: "a/test.go", NewPath: "b/test.go", FoldLevel: sidebyside.FoldHunks, Pairs: pairs},
	}, WithCommentStore(store))
	m.width = 80
	m.height = 30

	// Add a comment via the persistence layer
	key := commentKey{fileIndex: 0, newLineNum: 3}
	m.appendCommentToThread(key, &ticketdb.Comment{Text: "Test comment on added line"})

	c, _ := m.persistComment(key, "Test comment on added line")
	if c == nil {
		t.Fatal("persistComment returned nil")
	}

	// Verify it was stored
	if idx, err := store.ReadIndex(); err != nil || len(idx.All()) == 0 {
		t.Fatalf("comment store should have entries after write, got err=%v entries=%v", err, idx)
	}

	// Create a new model and load the comments
	m2 := New([]sidebyside.FilePair{
		{OldPath: "a/test.go", NewPath: "b/test.go", FoldLevel: sidebyside.FoldHunks, Pairs: pairs},
	}, WithCommentStore(store))
	m2.width = 80
	m2.height = 30

	loaded := m2.loadPersistedComments()
	if loaded != 1 {
		t.Errorf("expected 1 comment loaded, got %d", loaded)
	}

	// Verify the comment was loaded at the correct position
	thread, ok := m2.comments[key]
	if !ok || len(thread) == 0 {
		t.Fatal("comment not found in loaded model")
	}
	if thread[0].Text != "Test comment on added line" {
		t.Errorf("comment text mismatch: got %q", thread[0].Text)
	}
}

func TestCommentPersistenceWithLineMoved(t *testing.T) {
	dir := setupTestRepo(t)

	store := ticketdb.NewStore(dir)

	// Original file content
	originalPairs := []sidebyside.LinePair{
		{
			Old: sidebyside.Line{Num: 1, Content: "context above 1", Type: sidebyside.Context},
			New: sidebyside.Line{Num: 1, Content: "context above 1", Type: sidebyside.Context},
		},
		{
			Old: sidebyside.Line{Num: 2, Content: "context above 2", Type: sidebyside.Context},
			New: sidebyside.Line{Num: 2, Content: "context above 2", Type: sidebyside.Context},
		},
		{
			Old: sidebyside.Line{Num: 3, Content: "target line", Type: sidebyside.Context},
			New: sidebyside.Line{Num: 3, Content: "target line", Type: sidebyside.Context},
		},
		{
			Old: sidebyside.Line{Num: 4, Content: "context below 1", Type: sidebyside.Context},
			New: sidebyside.Line{Num: 4, Content: "context below 1", Type: sidebyside.Context},
		},
		{
			Old: sidebyside.Line{Num: 5, Content: "context below 2", Type: sidebyside.Context},
			New: sidebyside.Line{Num: 5, Content: "context below 2", Type: sidebyside.Context},
		},
	}

	m := New([]sidebyside.FilePair{
		{OldPath: "a/test.go", NewPath: "b/test.go", FoldLevel: sidebyside.FoldHunks, Pairs: originalPairs},
	}, WithCommentStore(store))
	m.width = 80
	m.height = 30

	// Add comment on line 3 ("target line")
	key := commentKey{fileIndex: 0, newLineNum: 3}
	m.appendCommentToThread(key, &ticketdb.Comment{Text: "Comment on target"})
	_, _ = m.persistComment(key, "Comment on target")

	// New file content - line moved down by 2 (new lines inserted at top)
	newPairs := []sidebyside.LinePair{
		{
			Old: sidebyside.Line{Num: 0, Content: "", Type: sidebyside.Empty},
			New: sidebyside.Line{Num: 1, Content: "new line A", Type: sidebyside.Added},
		},
		{
			Old: sidebyside.Line{Num: 0, Content: "", Type: sidebyside.Empty},
			New: sidebyside.Line{Num: 2, Content: "new line B", Type: sidebyside.Added},
		},
		{
			Old: sidebyside.Line{Num: 1, Content: "context above 1", Type: sidebyside.Context},
			New: sidebyside.Line{Num: 3, Content: "context above 1", Type: sidebyside.Context},
		},
		{
			Old: sidebyside.Line{Num: 2, Content: "context above 2", Type: sidebyside.Context},
			New: sidebyside.Line{Num: 4, Content: "context above 2", Type: sidebyside.Context},
		},
		{
			Old: sidebyside.Line{Num: 3, Content: "target line", Type: sidebyside.Context},
			New: sidebyside.Line{Num: 5, Content: "target line", Type: sidebyside.Context}, // Now at line 5
		},
		{
			Old: sidebyside.Line{Num: 4, Content: "context below 1", Type: sidebyside.Context},
			New: sidebyside.Line{Num: 6, Content: "context below 1", Type: sidebyside.Context},
		},
		{
			Old: sidebyside.Line{Num: 5, Content: "context below 2", Type: sidebyside.Context},
			New: sidebyside.Line{Num: 7, Content: "context below 2", Type: sidebyside.Context},
		},
	}

	// Create new model with moved content
	m2 := New([]sidebyside.FilePair{
		{OldPath: "a/test.go", NewPath: "b/test.go", FoldLevel: sidebyside.FoldHunks, Pairs: newPairs},
	}, WithCommentStore(store))
	m2.width = 80
	m2.height = 30

	loaded := m2.loadPersistedComments()
	if loaded != 1 {
		t.Errorf("expected 1 comment loaded, got %d", loaded)
	}

	// Comment should now be at line 5 (moved with content).
	newKey := commentKey{fileIndex: 0, newLineNum: 5}
	thread, ok := m2.comments[newKey]
	if !ok || len(thread) == 0 {
		// Check if it's still at old position (shouldn't be)
		if _, foundAtOld := m2.comments[key]; foundAtOld {
			t.Error("comment found at old position instead of new")
		} else {
			t.Fatal("comment not found at new position")
		}
	}
	if thread[0].Text != "Comment on target" {
		t.Errorf("comment text mismatch: got %q", thread[0].Text)
	}
}

func TestCommentPersistenceDelete(t *testing.T) {
	dir := setupTestRepo(t)

	store := ticketdb.NewStore(dir)

	pairs := []sidebyside.LinePair{
		{
			Old: sidebyside.Line{Num: 1, Content: "line 1", Type: sidebyside.Context},
			New: sidebyside.Line{Num: 1, Content: "line 1", Type: sidebyside.Context},
		},
	}

	m := New([]sidebyside.FilePair{
		{OldPath: "a/test.go", NewPath: "b/test.go", FoldLevel: sidebyside.FoldHunks, Pairs: pairs},
	}, WithCommentStore(store))
	m.width = 80
	m.height = 30

	// Persist a comment
	key := commentKey{fileIndex: 0, newLineNum: 1}
	c, _ := m.persistComment(key, "To be deleted")
	if c == nil {
		t.Fatal("persistComment returned nil")
	}
	m.appendCommentToThread(key, c)

	// Delete it
	commentID := c.ID
	_ = m.deletePersistedComment(commentID)
	m.removeCommentFromThread(key, commentID)

	// Verify deletion
	if len(m.comments[key]) != 0 {
		t.Error("comment thread should be empty after delete")
	}

	// Create new model and verify comment is gone
	m2 := New([]sidebyside.FilePair{
		{OldPath: "a/test.go", NewPath: "b/test.go", FoldLevel: sidebyside.FoldHunks, Pairs: pairs},
	}, WithCommentStore(store))
	m2.width = 80
	m2.height = 30

	loaded := m2.loadPersistedComments()
	if loaded != 0 {
		t.Errorf("expected 0 comments after delete, got %d", loaded)
	}
}

func TestCommentPersistenceOrphaned(t *testing.T) {
	dir := setupTestRepo(t)

	store := ticketdb.NewStore(dir)

	// Original file content
	originalPairs := []sidebyside.LinePair{
		{
			Old: sidebyside.Line{Num: 1, Content: "unique line that will be removed", Type: sidebyside.Context},
			New: sidebyside.Line{Num: 1, Content: "unique line that will be removed", Type: sidebyside.Context},
		},
	}

	m := New([]sidebyside.FilePair{
		{OldPath: "a/test.go", NewPath: "b/test.go", FoldLevel: sidebyside.FoldHunks, Pairs: originalPairs},
	}, WithCommentStore(store))
	m.width = 80
	m.height = 30

	// Add comment
	key := commentKey{fileIndex: 0, newLineNum: 1}
	m.appendCommentToThread(key, &ticketdb.Comment{Text: "Orphaned comment"})
	_, _ = m.persistComment(key, "Orphaned comment")

	// New file with completely different content
	newPairs := []sidebyside.LinePair{
		{
			Old: sidebyside.Line{Num: 1, Content: "completely different content", Type: sidebyside.Context},
			New: sidebyside.Line{Num: 1, Content: "completely different content", Type: sidebyside.Context},
		},
	}

	m2 := New([]sidebyside.FilePair{
		{OldPath: "a/test.go", NewPath: "b/test.go", FoldLevel: sidebyside.FoldHunks, Pairs: newPairs},
	}, WithCommentStore(store))
	m2.width = 80
	m2.height = 30

	// Comment should be orphaned (not loaded) because content changed
	loaded := m2.loadPersistedComments()
	if loaded != 0 {
		t.Errorf("expected 0 comments (orphaned), got %d", loaded)
	}

	// Comment should still exist in store (not deleted)
	allComments, _ := store.AllComments()
	if len(allComments) != 1 {
		t.Errorf("expected 1 comment in store (orphaned but kept), got %d", len(allComments))
	}
}

func TestCleanFilePath(t *testing.T) {
	tests := []struct {
		input    string
		expected string
	}{
		{"b/cmd/dfd/main.go", "cmd/dfd/main.go"},
		{"a/cmd/dfd/main.go", "cmd/dfd/main.go"},
		{"cmd/dfd/main.go", "cmd/dfd/main.go"},
		{"b/file.go", "file.go"},
		{"a/file.go", "file.go"},
		{"file.go", "file.go"},
		{"", ""},
		{"b/", ""},
		{"a/", ""},
	}

	for _, tt := range tests {
		result := cleanFilePath(tt.input)
		if result != tt.expected {
			t.Errorf("cleanFilePath(%q) = %q, want %q", tt.input, result, tt.expected)
		}
	}
}

func TestCommentPersistenceWithPrefixedPaths(t *testing.T) {
	dir := setupTestRepo(t)

	store := ticketdb.NewStore(dir)

	// Create model with b/ prefixed paths (as they come from diff output)
	pairs := []sidebyside.LinePair{
		{
			Old: sidebyside.Line{Num: 1, Content: "line 1", Type: sidebyside.Context},
			New: sidebyside.Line{Num: 1, Content: "line 1", Type: sidebyside.Context},
		},
	}

	m := New([]sidebyside.FilePair{
		{OldPath: "a/test.go", NewPath: "b/test.go", FoldLevel: sidebyside.FoldHunks, Pairs: pairs},
	}, WithCommentStore(store))
	m.width = 80
	m.height = 30

	// Add a comment
	key := commentKey{fileIndex: 0, newLineNum: 1}
	m.appendCommentToThread(key, &ticketdb.Comment{Text: "Test comment"})
	_, _ = m.persistComment(key, "Test comment")

	// Verify the stored path is clean (no b/ prefix)
	idx, _ := store.ReadIndex()
	files := idx.Files()
	if len(files) != 1 {
		t.Fatalf("expected 1 file in index, got %d", len(files))
	}
	if files[0] != "test.go" {
		t.Errorf("expected clean path 'test.go', got %q", files[0])
	}

	// Verify we can load it back with the same prefixed paths
	m2 := New([]sidebyside.FilePair{
		{OldPath: "a/test.go", NewPath: "b/test.go", FoldLevel: sidebyside.FoldHunks, Pairs: pairs},
	}, WithCommentStore(store))
	m2.width = 80
	m2.height = 30

	loaded := m2.loadPersistedComments()
	if loaded != 1 {
		t.Errorf("expected 1 comment loaded, got %d", loaded)
	}
}

func TestMatchCommentsSkipsSkeletonFiles(t *testing.T) {
	dir := setupTestRepo(t)
	store := ticketdb.NewStore(dir)

	// Write a comment to the store for a file
	c := &ticketdb.Comment{
		Text:    "should not match",
		File:    "test.go",
		Line:    1,
		Context: ticketdb.LineContext{Line: "line 1"},
	}
	c.Anchor = c.Context.ComputeAnchor()
	store.WriteComment(c)

	// Create model with a skeleton file (no Pairs)
	skeleton := sidebyside.SkeletonFilePairNoStats("test.go")
	m := New([]sidebyside.FilePair{skeleton}, WithCommentStore(store))
	m.width = 80
	m.height = 30

	// Load index then try to match — should skip skeleton (no Pairs)
	m.loadCommentIndex()
	loaded := m.matchCommentsForFiles(0, len(m.files))
	if loaded != 0 {
		t.Errorf("expected 0 comments matched for skeleton file, got %d", loaded)
	}
}

func TestMatchCommentsDeduplicatesIDs(t *testing.T) {
	dir := setupTestRepo(t)
	store := ticketdb.NewStore(dir)

	pairs := []sidebyside.LinePair{
		{
			Old: sidebyside.Line{Num: 1, Content: "line 1", Type: sidebyside.Context},
			New: sidebyside.Line{Num: 1, Content: "line 1", Type: sidebyside.Context},
		},
	}

	m := New([]sidebyside.FilePair{
		{OldPath: "a/test.go", NewPath: "b/test.go", FoldLevel: sidebyside.FoldHunks, Pairs: pairs},
	}, WithCommentStore(store))
	m.width = 80
	m.height = 30

	// Add and persist a comment
	key := commentKey{fileIndex: 0, newLineNum: 1}
	m.appendCommentToThread(key, &ticketdb.Comment{Text: "Test comment"})
	_, _ = m.persistComment(key, "Test comment")

	// Clear in-memory state and force-reload index (it was loaded empty at construction
	// time before the comment was persisted)
	m.comments = make(map[commentKey][]*ticketdb.Comment)
	m.commentIndex = nil
	m.loadCommentIndex()

	// First match should load the comment
	loaded := m.matchCommentsForFiles(0, len(m.files))
	if loaded != 1 {
		t.Errorf("expected 1 comment on first match, got %d", loaded)
	}

	// Clear in-memory again but keep loadedCommentIDs
	m.comments = make(map[commentKey][]*ticketdb.Comment)

	// Second match should not re-fetch (ID already in loadedCommentIDs)
	loaded = m.matchCommentsForFiles(0, len(m.files))
	if loaded != 0 {
		t.Errorf("expected 0 comments on second match (dedup), got %d", loaded)
	}
}

func TestPersistCommentUpdatesIndex(t *testing.T) {
	dir := setupTestRepo(t)
	store := ticketdb.NewStore(dir)

	pairs := []sidebyside.LinePair{
		{
			Old: sidebyside.Line{Num: 1, Content: "line 1", Type: sidebyside.Context},
			New: sidebyside.Line{Num: 1, Content: "line 1", Type: sidebyside.Context},
		},
	}

	// Two copies of the same file (simulates same file in two commits)
	m := NewWithCommits([]sidebyside.CommitSet{
		{Files: []sidebyside.FilePair{
			{OldPath: "a/test.go", NewPath: "b/test.go", FoldLevel: sidebyside.FoldHunks, Pairs: pairs},
		}, FilesLoaded: true, FoldLevel: sidebyside.CommitFileHeaders},
		{Files: []sidebyside.FilePair{
			{OldPath: "a/test.go", NewPath: "b/test.go", FoldLevel: sidebyside.FoldHunks, Pairs: pairs},
		}, FilesLoaded: true, FoldLevel: sidebyside.CommitFileHeaders},
	}, WithCommentStore(store))
	m.width = 80
	m.height = 30

	// Persist a comment on file 0 (commit A's copy)
	key := commentKey{fileIndex: 0, newLineNum: 1}
	m.appendCommentToThread(key, &ticketdb.Comment{Text: "cross-commit comment"})
	_, _ = m.persistComment(key, "cross-commit comment")

	// matchCommentsForFiles on file 1 (commit B's copy) should find it
	// via the updated in-memory index
	loaded := m.matchCommentsForFiles(1, 2)
	if loaded != 1 {
		t.Errorf("expected comment to match on second commit's file, got %d", loaded)
	}

	key2 := commentKey{fileIndex: 1, newLineNum: 1}
	if m.comments[key2][0].Text != "cross-commit comment" {
		t.Errorf("comment text mismatch on second file: %q", m.comments[key2][0].Text)
	}
}

func TestDeleteCommentUpdatesIndex(t *testing.T) {
	dir := setupTestRepo(t)
	store := ticketdb.NewStore(dir)

	pairs := []sidebyside.LinePair{
		{
			Old: sidebyside.Line{Num: 1, Content: "line 1", Type: sidebyside.Context},
			New: sidebyside.Line{Num: 1, Content: "line 1", Type: sidebyside.Context},
		},
	}

	m := NewWithCommits([]sidebyside.CommitSet{
		{Files: []sidebyside.FilePair{
			{OldPath: "a/test.go", NewPath: "b/test.go", FoldLevel: sidebyside.FoldHunks, Pairs: pairs},
		}, FilesLoaded: true, FoldLevel: sidebyside.CommitFileHeaders},
		{Files: []sidebyside.FilePair{
			{OldPath: "a/test.go", NewPath: "b/test.go", FoldLevel: sidebyside.FoldHunks, Pairs: pairs},
		}, FilesLoaded: true, FoldLevel: sidebyside.CommitFileHeaders},
	}, WithCommentStore(store))
	m.width = 80
	m.height = 30

	// Persist then delete
	key := commentKey{fileIndex: 0, newLineNum: 1}
	c, _ := m.persistComment(key, "will be deleted")
	if c == nil {
		t.Fatal("persistComment returned nil")
	}
	m.appendCommentToThread(key, c)

	_ = m.deletePersistedComment(c.ID)
	m.removeCommentFromThread(key, c.ID)

	// The in-memory index should drop it; the second file's lookup alone
	// can't tell, since the store no longer has the comment either.
	if m.commentIndex.Contains(c.ID) {
		t.Errorf("in-memory index still lists %s after delete", c.ID)
	}
	loaded := m.matchCommentsForFiles(1, 2)
	if loaded != 0 {
		t.Errorf("expected 0 after delete, got %d", loaded)
	}
}

func TestReloadCommentsPicksUpExternalChanges(t *testing.T) {
	dir := setupTestRepo(t)

	store := ticketdb.NewStore(dir)

	pairs := []sidebyside.LinePair{
		{
			Old: sidebyside.Line{Num: 1, Content: "line 1", Type: sidebyside.Context},
			New: sidebyside.Line{Num: 1, Content: "line 1", Type: sidebyside.Context},
		},
		{
			Old: sidebyside.Line{Num: 2, Content: "line 2", Type: sidebyside.Context},
			New: sidebyside.Line{Num: 2, Content: "line 2", Type: sidebyside.Context},
		},
		{
			Old: sidebyside.Line{Num: 0, Content: "", Type: sidebyside.Empty},
			New: sidebyside.Line{Num: 3, Content: "added line", Type: sidebyside.Added},
		},
	}

	m := New([]sidebyside.FilePair{
		{OldPath: "a/test.go", NewPath: "b/test.go", FoldLevel: sidebyside.FoldHunks, Pairs: pairs},
	}, WithCommentStore(store))
	m.width = 80
	m.height = 30

	// Persist a comment
	key := commentKey{fileIndex: 0, newLineNum: 3}
	m.appendCommentToThread(key, &ticketdb.Comment{Text: "original"})
	c, _ := m.persistComment(key, "original")
	if c == nil {
		t.Fatal("persistComment returned nil")
	}
	// Externally resolve the comment (simulating CLI `dfd comment resolve`)
	c.Resolved = true
	c.Text = "original (resolved externally)"
	if _, err := store.WriteComment(c); err != nil {
		t.Fatalf("external WriteComment failed: %v", err)
	}

	// Before reload: in-memory state is stale
	if m.comments[key][0].Resolved {
		t.Fatal("comment should not be resolved before reload")
	}

	// Reload
	loaded := m.reloadComments()
	if loaded != 1 {
		t.Errorf("expected 1 comment reloaded, got %d", loaded)
	}

	// After reload: in-memory state reflects external change
	thread, ok := m.comments[key]
	if !ok || len(thread) == 0 {
		t.Fatal("comment not found after reload")
	}
	reloaded := thread[0]
	if !reloaded.Resolved {
		t.Error("expected comment to be resolved after reload")
	}
	if reloaded.Text != "original (resolved externally)" {
		t.Errorf("expected updated text, got %q", reloaded.Text)
	}
}

func TestReloadCommentsNoStore(t *testing.T) {
	pairs := []sidebyside.LinePair{
		{
			Old: sidebyside.Line{Num: 1, Content: "line 1", Type: sidebyside.Context},
			New: sidebyside.Line{Num: 1, Content: "line 1", Type: sidebyside.Context},
		},
	}

	m := New([]sidebyside.FilePair{
		{OldPath: "a/test.go", NewPath: "b/test.go", FoldLevel: sidebyside.FoldHunks, Pairs: pairs},
	}) // No store
	m.width = 80
	m.height = 30

	// Should not panic and return 0
	loaded := m.reloadComments()
	if loaded != 0 {
		t.Errorf("expected 0 from reloadComments without store, got %d", loaded)
	}
}

func TestReloadCommentsPreservesCollapsedState(t *testing.T) {
	dir := setupTestRepo(t)

	store := ticketdb.NewStore(dir)

	pairs := []sidebyside.LinePair{
		{
			Old: sidebyside.Line{Num: 1, Content: "line 1", Type: sidebyside.Context},
			New: sidebyside.Line{Num: 1, Content: "line 1", Type: sidebyside.Context},
		},
		{
			Old: sidebyside.Line{Num: 2, Content: "line 2", Type: sidebyside.Context},
			New: sidebyside.Line{Num: 2, Content: "line 2", Type: sidebyside.Context},
		},
	}

	m := New([]sidebyside.FilePair{
		{OldPath: "a/test.go", NewPath: "b/test.go", FoldLevel: sidebyside.FoldHunks, Pairs: pairs},
	}, WithCommentStore(store))
	m.width = 80
	m.height = 30

	// Persist a comment and collapse it
	key := commentKey{fileIndex: 0, newLineNum: 2}
	m.appendCommentToThread(key, &ticketdb.Comment{Text: "collapsed comment"})
	c, _ := m.persistComment(key, "collapsed comment")
	if c == nil {
		t.Fatal("persistComment returned nil")
	}
	m.collapsedComments[c.ID] = true

	// Reload
	m.reloadComments()

	// Collapsed state should survive
	if !m.collapsedComments[c.ID] {
		t.Error("expected collapsedComments to be preserved after reload")
	}
}

func TestBranchFilterCurrentBranch(t *testing.T) {
	dir := setupTestRepo(t)
	store := ticketdb.NewStore(dir)

	pairs := []sidebyside.LinePair{
		{
			Old: sidebyside.Line{Num: 1, Content: "line 1", Type: sidebyside.Context},
			New: sidebyside.Line{Num: 1, Content: "line 1", Type: sidebyside.Context},
		},
		{
			Old: sidebyside.Line{Num: 2, Content: "line 2", Type: sidebyside.Context},
			New: sidebyside.Line{Num: 2, Content: "line 2", Type: sidebyside.Context},
		},
		{
			Old: sidebyside.Line{Num: 3, Content: "line 3", Type: sidebyside.Context},
			New: sidebyside.Line{Num: 3, Content: "line 3", Type: sidebyside.Context},
		},
	}

	writeComment := func(line int, branch string) {
		ctx := ticketdb.LineContext{Line: "line " + fmt.Sprintf("%d", line)}
		c := &ticketdb.Comment{
			Text:    "comment on line " + fmt.Sprintf("%d", line),
			File:    "test.go",
			Line:    line,
			Context: ctx,
			Anchor:  ctx.ComputeAnchor(),
			Branch:  branch,
		}
		store.WriteComment(c)
	}

	writeComment(1, "main")      // matching branch
	writeComment(2, "feature-x") // non-matching branch
	writeComment(3, "")          // no branch metadata

	m := New([]sidebyside.FilePair{
		{OldPath: "a/test.go", NewPath: "b/test.go", FoldLevel: sidebyside.FoldHunks, Pairs: pairs},
	}, WithCommentStore(store))
	m.width = 80
	m.height = 30
	m.currentBranch = "main"
	m.commentBranchFilter = CommentBranchCurrent

	// All comments are loaded into memory
	loaded := m.loadPersistedComments()
	if loaded != 3 {
		t.Errorf("expected 3 comments loaded, got %d", loaded)
	}

	// isCommentIncluded is the hard gate — excluded comments are invisible
	// to gutter markers, navigation, and row caching
	key1 := commentKey{fileIndex: 0, newLineNum: 1}
	key2 := commentKey{fileIndex: 0, newLineNum: 2}
	key3 := commentKey{fileIndex: 0, newLineNum: 3}

	if !m.isCommentIncluded(m.comments[key1][0]) {
		t.Error("comment with matching branch should be included")
	}
	if m.isCommentIncluded(m.comments[key2][0]) {
		t.Error("comment with non-matching branch should be excluded")
	}
	if m.isCommentIncluded(m.comments[key3][0]) {
		t.Error("comment with no branch should be excluded in current-branch mode")
	}

	// isCommentVisible inherits the included gate
	if !m.isCommentVisible(m.comments[key1][0]) {
		t.Error("comment with matching branch should be visible")
	}
	if m.isCommentVisible(m.comments[key2][0]) {
		t.Error("comment with non-matching branch should be hidden")
	}

	// Toggle to all-branches mode: all become included
	m.commentBranchFilter = CommentBranchAll
	if !m.isCommentIncluded(m.comments[key1][0]) {
		t.Error("comment with matching branch should be included in all mode")
	}
	if !m.isCommentIncluded(m.comments[key2][0]) {
		t.Error("comment with non-matching branch should be included in all mode")
	}
	if !m.isCommentIncluded(m.comments[key3][0]) {
		t.Error("comment with no branch should be included in all mode")
	}
}

func TestCommentPersistenceNoStore(t *testing.T) {
	// Model without store should work without errors
	pairs := []sidebyside.LinePair{
		{
			Old: sidebyside.Line{Num: 1, Content: "line 1", Type: sidebyside.Context},
			New: sidebyside.Line{Num: 1, Content: "line 1", Type: sidebyside.Context},
		},
	}

	m := New([]sidebyside.FilePair{
		{OldPath: "a/test.go", NewPath: "b/test.go", FoldLevel: sidebyside.FoldHunks, Pairs: pairs},
	}) // No WithCommentStore
	m.width = 80
	m.height = 30

	// These should not panic
	loaded := m.loadPersistedComments()
	if loaded != 0 {
		t.Errorf("expected 0 loaded without store, got %d", loaded)
	}

	key := commentKey{fileIndex: 0, newLineNum: 1}
	id, _ := m.persistComment(key, "test")
	if id != nil {
		t.Error("persistComment should return nil without store")
	}

	_ = m.deletePersistedComment("") // Should not panic
}

func TestPersistCommentTagsPR(t *testing.T) {
	dir := setupTestRepo(t)
	store := ticketdb.NewStore(dir)
	pairs := []sidebyside.LinePair{
		{Old: sidebyside.Line{Num: 1, Content: "a", Type: sidebyside.Context}, New: sidebyside.Line{Num: 1, Content: "a", Type: sidebyside.Context}},
		{Old: sidebyside.Line{Num: 0, Type: sidebyside.Empty}, New: sidebyside.Line{Num: 2, Content: "b", Type: sidebyside.Added}},
	}
	files := []sidebyside.FilePair{{OldPath: "a/x.go", NewPath: "b/x.go", FoldLevel: sidebyside.FoldHunks, Pairs: pairs}}
	key := commentKey{fileIndex: 0, newLineNum: 2}

	pr := PRInfo{Repo: "github.com/o/r", Number: 42, Branch: "feat", HeadOID: "headsha"}
	m := New(files, WithCommentStore(store), WithGit(&git.MockGit{}), WithPR(pr))
	c, _ := m.persistComment(key, "on the PR")
	if c == nil {
		t.Fatal("persistComment returned nil")
	}
	stored, err := store.ReadComment(c.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Branch != "feat" || stored.BranchHead != "headsha" || stored.PRRemote != "github.com/o/r" || stored.PR != 42 {
		t.Errorf("PR tagging: got branch=%q head=%q remote=%q pr=%d", stored.Branch, stored.BranchHead, stored.PRRemote, stored.PR)
	}

	// Without a PR the fields stay empty.
	m2 := New(files, WithCommentStore(store), WithGit(&git.MockGit{}))
	c2, _ := m2.persistComment(key, "not on a PR")
	if c2 == nil {
		t.Fatal("persistComment returned nil")
	}
	if c2.PR != 0 || c2.PRRemote != "" {
		t.Errorf("non-PR comment tagged: %+v", c2)
	}
}

func TestPersistCommentEditKeepsPRProvenance(t *testing.T) {
	dir := setupTestRepo(t)
	store := ticketdb.NewStore(dir)
	pairs := []sidebyside.LinePair{
		{Old: sidebyside.Line{Num: 1, Content: "a", Type: sidebyside.Context}, New: sidebyside.Line{Num: 1, Content: "a", Type: sidebyside.Context}},
	}
	files := []sidebyside.FilePair{{OldPath: "a/x.go", NewPath: "b/x.go", FoldLevel: sidebyside.FoldHunks, Pairs: pairs}}
	key := commentKey{fileIndex: 0, newLineNum: 1}

	pr := PRInfo{Repo: "github.com/o/r", Number: 42, Branch: "feat", HeadOID: "headsha"}
	m := New(files, WithCommentStore(store), WithGit(&git.MockGit{}), WithPR(pr))
	c, _ := m.persistComment(key, "on the PR")
	if c == nil {
		t.Fatal("persistComment returned nil")
	}

	// Edit it from a view with no PR.
	m2 := New(files, WithCommentStore(store), WithGit(&git.MockGit{}))
	m2.comments[key] = []*ticketdb.Comment{c}
	m2.w().commentEditID = c.ID
	edited, _ := m2.persistComment(key, "edited")
	if edited == nil {
		t.Fatal("persistComment returned nil on edit")
	}
	stored, err := store.ReadComment(c.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Text != "edited" || stored.PR != 42 || stored.PRRemote != "github.com/o/r" || stored.Branch != "feat" || stored.BranchHead != "headsha" {
		t.Errorf("edit lost PR provenance: %+v", stored)
	}
}

func TestPersistCommentRecordsCommitHoldingLine(t *testing.T) {
	dir := setupTestRepo(t)
	store := ticketdb.NewStore(dir)
	file := func(path string) sidebyside.FilePair {
		return sidebyside.FilePair{OldPath: "a/" + path, NewPath: "b/" + path, FoldLevel: sidebyside.FoldHunks,
			Pairs: []sidebyside.LinePair{{Old: sidebyside.Line{Num: 1, Content: "a", Type: sidebyside.Context}, New: sidebyside.Line{Num: 1, Content: "a", Type: sidebyside.Context}}}}
	}
	commits := []sidebyside.CommitSet{
		{Info: sidebyside.CommitInfo{SHA: "first"}, Files: []sidebyside.FilePair{file("x.go")}, FilesLoaded: true},
		{Info: sidebyside.CommitInfo{SHA: "second"}, Files: []sidebyside.FilePair{file("y.go"), file("z.go")}, FilesLoaded: true},
	}
	m := NewWithCommits(commits, WithCommentStore(store), WithGit(&git.MockGit{}))
	for i, want := range []string{"first", "second", "second"} {
		c, _ := m.persistComment(commentKey{fileIndex: i, newLineNum: 1}, "note")
		if c == nil {
			t.Fatalf("file %d: persistComment returned nil", i)
		}
		if c.CommitSHA != want {
			t.Errorf("file %d: CommitSHA = %q, want %q", i, c.CommitSHA, want)
		}
	}
}
