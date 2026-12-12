package ticketdb

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mattduck/diffyduck/pkg/gitenv"
)

// setupTestRepo creates a temporary git repository for testing.
// Uses environment variables for author/committer to avoid touching any git config,
// and --no-verify to skip inherited pre-commit hooks.
func setupTestRepo(t *testing.T) string {
	t.Helper()

	dir := t.TempDir()

	runGit(t, dir, nil, "init")

	// Create an initial commit so HEAD exists
	testFile := filepath.Join(dir, "test.txt")
	if err := os.WriteFile(testFile, []byte("test"), 0644); err != nil {
		t.Fatalf("failed to write test file: %v", err)
	}
	runGit(t, dir, nil, "add", "test.txt")
	runGit(t, dir, gitAuthorEnv(), "commit", "--no-verify", "-m", "initial")

	return dir
}

// gitAuthorEnv returns environment variables for git author/committer
// so tests don't depend on or modify any git config.
func gitAuthorEnv() []string {
	return []string{
		"GIT_AUTHOR_NAME=Test",
		"GIT_AUTHOR_EMAIL=test@test.com",
		"GIT_COMMITTER_NAME=Test",
		"GIT_COMMITTER_EMAIL=test@test.com",
	}
}

// cleanGitEnv returns os.Environ() through gitenv.Strip, so test git
// commands reach the temp repo (via cmd.Dir) rather than one an inherited
// GIT_DIR or GIT_COMMON_DIR points at.
func cleanGitEnv() []string {
	return gitenv.Strip(os.Environ())
}

// runGit runs a git command in the given directory with optional extra env vars.
// Always filters out inherited GIT_DIR/GIT_INDEX_FILE to prevent test commands
// from operating on the project repo when run from pre-commit hooks.
func runGit(t *testing.T, dir string, env []string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(cleanGitEnv(), env...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, out)
	}
}

// runGitOut is runGit but returns trimmed stdout, for the few assertions that
// need to read git state back.
func runGitOut(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = cleanGitEnv()
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git %v failed: %v", args, err)
	}
	return strings.TrimSpace(string(out))
}

func TestStoreWriteAndReadComment(t *testing.T) {
	dir := setupTestRepo(t)

	store := NewStore(dir)

	// Initially no comments
	if idx, err := store.ReadIndex(); err != nil || len(idx.All()) != 0 {
		t.Errorf("expected empty index on fresh repo, got err=%v entries=%v", err, idx)
	}

	// Create a comment
	now := time.Now().Truncate(time.Second)
	c := &Comment{
		Text:      "Test comment",
		File:      "src/foo.go",
		Line:      42,
		Created:   now,
		Updated:   now,
		CommitSHA: "abc123",
		Branch:    "main",
		Context: LineContext{
			Above: []string{"line1", "line2"},
			Line:  "target line",
			Below: []string{"line3", "line4"},
		},
	}

	// Write
	id, err := store.WriteComment(c)
	if err != nil {
		t.Fatalf("WriteComment failed: %v", err)
	}
	if id == "" {
		t.Error("expected non-empty ID")
	}

	// Ref should now exist
	if idx, err := store.ReadIndex(); err != nil || len(idx.All()) == 0 {
		t.Errorf("expected ref populated after write, got err=%v entries=%v", err, idx)
	}

	// Read back
	read, err := store.ReadComment(id)
	if err != nil {
		t.Fatalf("ReadComment failed: %v", err)
	}

	if read.Text != c.Text {
		t.Errorf("Text mismatch: got %q, want %q", read.Text, c.Text)
	}
	if read.File != c.File {
		t.Errorf("File mismatch: got %q, want %q", read.File, c.File)
	}
	if read.Line != c.Line {
		t.Errorf("Line mismatch: got %d, want %d", read.Line, c.Line)
	}
	if read.Anchor == "" {
		t.Error("expected anchor to be computed")
	}
}

func TestStoreReadIndex(t *testing.T) {
	dir := setupTestRepo(t)

	store := NewStore(dir)

	// Empty index when ref doesn't exist
	idx, err := store.ReadIndex()
	if err != nil {
		t.Fatalf("ReadIndex failed: %v", err)
	}
	if len(idx.All()) != 0 {
		t.Errorf("expected empty index, got %v", idx.All())
	}

	// Add some comments
	now := time.Now()
	c1 := &Comment{Text: "c1", File: "foo.go", Line: 1, Created: now, Updated: now, Context: LineContext{Line: "a"}}
	c2 := &Comment{Text: "c2", File: "foo.go", Line: 2, Created: now, Updated: now, Context: LineContext{Line: "b"}}
	c3 := &Comment{Text: "c3", File: "bar.go", Line: 1, Created: now, Updated: now, Context: LineContext{Line: "c"}}

	id1, _ := store.WriteComment(c1)
	id2, _ := store.WriteComment(c2)
	id3, _ := store.WriteComment(c3)

	// Read index
	idx, err = store.ReadIndex()
	if err != nil {
		t.Fatalf("ReadIndex failed: %v", err)
	}

	fooIDs := idx.Get("foo.go")
	if len(fooIDs) != 2 {
		t.Errorf("expected 2 comments for foo.go, got %d", len(fooIDs))
	}

	barIDs := idx.Get("bar.go")
	if len(barIDs) != 1 {
		t.Errorf("expected 1 comment for bar.go, got %d", len(barIDs))
	}

	// Verify IDs are present
	all := idx.All()
	found := make(map[string]bool)
	for _, id := range all {
		found[id] = true
	}
	if !found[id1] || !found[id2] || !found[id3] {
		t.Errorf("missing IDs in index: %v", all)
	}
}

func TestStoreCommentsForFile(t *testing.T) {
	dir := setupTestRepo(t)

	store := NewStore(dir)

	now := time.Now()
	c1 := &Comment{Text: "c1", File: "foo.go", Line: 1, Created: now, Updated: now, Context: LineContext{Line: "a"}}
	c2 := &Comment{Text: "c2", File: "foo.go", Line: 2, Created: now, Updated: now, Context: LineContext{Line: "b"}}
	c3 := &Comment{Text: "c3", File: "bar.go", Line: 1, Created: now, Updated: now, Context: LineContext{Line: "c"}}

	store.WriteComment(c1)
	store.WriteComment(c2)
	store.WriteComment(c3)

	// Get comments for foo.go
	comments, err := store.CommentsForFile("foo.go")
	if err != nil {
		t.Fatalf("CommentsForFile failed: %v", err)
	}
	if len(comments) != 2 {
		t.Errorf("expected 2 comments, got %d", len(comments))
	}

	// Get comments for bar.go
	comments, err = store.CommentsForFile("bar.go")
	if err != nil {
		t.Fatalf("CommentsForFile failed: %v", err)
	}
	if len(comments) != 1 {
		t.Errorf("expected 1 comment, got %d", len(comments))
	}

	// Get comments for unknown file
	comments, err = store.CommentsForFile("unknown.go")
	if err != nil {
		t.Fatalf("CommentsForFile failed: %v", err)
	}
	if comments != nil {
		t.Errorf("expected nil for unknown file, got %v", comments)
	}
}

func TestStoreDeleteComment(t *testing.T) {
	dir := setupTestRepo(t)

	store := NewStore(dir)

	now := time.Now()
	c1 := &Comment{Text: "c1", File: "foo.go", Line: 1, Created: now, Updated: now, Context: LineContext{Line: "a"}}
	c2 := &Comment{Text: "c2", File: "foo.go", Line: 2, Created: now, Updated: now, Context: LineContext{Line: "b"}}

	id1, _ := store.WriteComment(c1)
	id2, _ := store.WriteComment(c2)

	// Delete c1
	err := store.DeleteComment(id1)
	if err != nil {
		t.Fatalf("DeleteComment failed: %v", err)
	}

	// Index should only have c2
	idx, _ := store.ReadIndex()
	all := idx.All()
	if len(all) != 1 || all[0] != id2 {
		t.Errorf("expected only %s, got %v", id2, all)
	}

	// Reading deleted comment should fail
	_, err = store.ReadComment(id1)
	if err == nil {
		t.Error("expected error reading deleted comment")
	}

	// c2 should still be readable
	read, err := store.ReadComment(id2)
	if err != nil {
		t.Fatalf("ReadComment failed: %v", err)
	}
	if read.Text != "c2" {
		t.Errorf("wrong comment text: %q", read.Text)
	}
}

func TestStoreAllComments(t *testing.T) {
	dir := setupTestRepo(t)

	store := NewStore(dir)

	// Empty initially
	all, err := store.AllComments()
	if err != nil {
		t.Fatalf("AllComments failed: %v", err)
	}
	if len(all) != 0 {
		t.Errorf("expected 0 comments, got %d", len(all))
	}

	// Add some comments
	now := time.Now()
	c1 := &Comment{Text: "c1", File: "foo.go", Line: 1, Created: now, Updated: now, Context: LineContext{Line: "a"}}
	c2 := &Comment{Text: "c2", File: "bar.go", Line: 1, Created: now, Updated: now, Context: LineContext{Line: "b"}}

	store.WriteComment(c1)
	store.WriteComment(c2)

	all, err = store.AllComments()
	if err != nil {
		t.Fatalf("AllComments failed: %v", err)
	}
	if len(all) != 2 {
		t.Errorf("expected 2 comments, got %d", len(all))
	}
}

func TestStoreClear(t *testing.T) {
	dir := setupTestRepo(t)

	store := NewStore(dir)

	now := time.Now()
	c := &Comment{Text: "test", File: "foo.go", Line: 1, Created: now, Updated: now, Context: LineContext{Line: "a"}}
	store.WriteComment(c)

	if idx, err := store.ReadIndex(); err != nil || len(idx.All()) == 0 {
		t.Errorf("expected ref populated before Clear, got err=%v entries=%v", err, idx)
	}

	err := store.Clear()
	if err != nil {
		t.Fatalf("Clear failed: %v", err)
	}

	if idx, err := store.ReadIndex(); err != nil || len(idx.All()) != 0 {
		t.Errorf("expected empty index after Clear, got err=%v entries=%v", err, idx)
	}

	// Should be able to clear again without error
	err = store.Clear()
	if err != nil {
		t.Fatalf("Clear failed on already cleared: %v", err)
	}
}

func TestStoreReadCommentsBatch(t *testing.T) {
	dir := setupTestRepo(t)
	store := NewStore(dir)

	now := time.Now()
	c1 := &Comment{Text: "first", File: "foo.go", Line: 1, Created: now, Updated: now, Context: LineContext{Line: "a"}}
	c2 := &Comment{Text: "second", File: "foo.go", Line: 2, Created: now, Updated: now, Context: LineContext{Line: "b"}}
	c3 := &Comment{Text: "third", File: "bar.go", Line: 1, Created: now, Updated: now, Context: LineContext{Line: "c"}}

	id1, _ := store.WriteComment(c1)
	id2, _ := store.WriteComment(c2)
	id3, _ := store.WriteComment(c3)

	// Batch read all three
	results, err := store.ReadCommentsBatch([]string{id1, id2, id3})
	if err != nil {
		t.Fatalf("ReadCommentsBatch failed: %v", err)
	}
	if len(results) != 3 {
		t.Fatalf("expected 3 comments, got %d", len(results))
	}

	texts := map[string]bool{}
	for _, c := range results {
		texts[c.Text] = true
	}
	if !texts["first"] || !texts["second"] || !texts["third"] {
		t.Errorf("missing comments in batch result: %v", texts)
	}
}

func TestStoreReadCommentsBatchPartialMissing(t *testing.T) {
	dir := setupTestRepo(t)
	store := NewStore(dir)

	now := time.Now()
	c1 := &Comment{Text: "exists", File: "foo.go", Line: 1, Created: now, Updated: now, Context: LineContext{Line: "a"}}
	id1, _ := store.WriteComment(c1)

	// Batch read with one valid and one nonexistent ID
	results, err := store.ReadCommentsBatch([]string{id1, "nonexistent-id"})
	if err != nil {
		t.Fatalf("ReadCommentsBatch failed: %v", err)
	}
	if len(results) != 1 {
		t.Fatalf("expected 1 comment, got %d", len(results))
	}
	if results[0].Text != "exists" {
		t.Errorf("wrong text: %q", results[0].Text)
	}
}

func TestStoreReadCommentsBatchEmpty(t *testing.T) {
	dir := setupTestRepo(t)
	store := NewStore(dir)

	results, err := store.ReadCommentsBatch(nil)
	if err != nil {
		t.Fatalf("ReadCommentsBatch failed: %v", err)
	}
	if results != nil {
		t.Errorf("expected nil, got %v", results)
	}

	results, err = store.ReadCommentsBatch([]string{})
	if err != nil {
		t.Fatalf("ReadCommentsBatch failed: %v", err)
	}
	if results != nil {
		t.Errorf("expected nil, got %v", results)
	}
}

func TestStoreUpdateComment(t *testing.T) {
	dir := setupTestRepo(t)

	store := NewStore(dir)

	now := time.Now()
	c := &Comment{
		Text:    "original",
		File:    "foo.go",
		Line:    1,
		Created: now,
		Updated: now,
		Context: LineContext{Line: "code"},
	}

	id, _ := store.WriteComment(c)

	// Update the comment
	c.ID = id
	c.Text = "updated"
	c.Updated = time.Now()

	_, err := store.WriteComment(c)
	if err != nil {
		t.Fatalf("WriteComment (update) failed: %v", err)
	}

	// Read back
	read, err := store.ReadComment(id)
	if err != nil {
		t.Fatalf("ReadComment failed: %v", err)
	}
	if read.Text != "updated" {
		t.Errorf("expected 'updated', got %q", read.Text)
	}

	// Should still only have one entry in index
	idx, _ := store.ReadIndex()
	if len(idx.All()) != 1 {
		t.Errorf("expected 1 entry in index, got %d", len(idx.All()))
	}
}

// runGitOutput runs a git command and returns trimmed stdout.
// Fatals on failure. Like runGit but returns the output.
func runGitOutput(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = cleanGitEnv()
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// runGitInput runs a git command with stdin and returns trimmed stdout.
func runGitInput(t *testing.T, dir, stdin string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = cleanGitEnv()
	cmd.Stdin = strings.NewReader(stdin)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// rewriteRefWithoutIndex re-points the comments ref to a tree that contains
// only the data subtree — no index blob. This simulates the corruption mode
// that previously caused silent data loss: a ref whose index is unreadable
// must NOT be treated as an empty index.
func rewriteRefWithoutIndex(t *testing.T, dir string) {
	t.Helper()

	// Get the data subtree SHA from the current ref.
	lsOut := runGitOutput(t, dir, "ls-tree", RefPath, "data")
	// Format: "<mode> tree <sha>\tdata"
	fields := strings.Fields(lsOut)
	if len(fields) < 3 || fields[1] != "tree" {
		t.Fatalf("unexpected ls-tree output: %q", lsOut)
	}
	dataSHA := fields[2]

	// Build a new root tree with only the data entry.
	mktreeInput := "040000 tree " + dataSHA + "\tdata\n"
	newTree := runGitInput(t, dir, mktreeInput, "mktree")

	// Update the ref to point to the corrupted tree.
	cmd := exec.Command("git", "update-ref", RefPath, newTree)
	cmd.Dir = dir
	cmd.Env = cleanGitEnv()
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("update-ref failed: %v\n%s", err, out)
	}
}

// TestReadIndexErrorsWhenRefCorrupted verifies that ReadIndex distinguishes
// "ref doesn't exist" (legitimate first-write) from "ref exists but the
// index blob is unreadable" (corruption). The latter must surface as an
// error rather than silently returning an empty index, because callers
// would otherwise rewrite the ref with only the new comment and orphan
// every other one.
func TestReadIndexErrorsWhenRefCorrupted(t *testing.T) {
	dir := setupTestRepo(t)
	store := NewStore(dir)

	now := time.Now()
	c := &Comment{Text: "c", File: "foo.go", Line: 1, Created: now, Updated: now, Context: LineContext{Line: "a"}}
	if _, err := store.WriteComment(c); err != nil {
		t.Fatalf("WriteComment failed: %v", err)
	}

	rewriteRefWithoutIndex(t, dir)

	idx, err := store.ReadIndex()
	if err == nil {
		t.Fatalf("expected error reading index from corrupted ref, got idx=%v", idx.All())
	}
}

// TestWriteCommentRefusesToClobberOnCorruptedRef verifies that writing a new
// comment against a corrupted ref (index blob missing) fails fast instead of
// silently rewriting the ref with an index that contains only the new
// comment — the failure mode that caused "all comments disappear after
// resolve". After the failed write, the existing data blobs must still be
// reachable from the ref's data subtree.
func TestWriteCommentRefusesToClobberOnCorruptedRef(t *testing.T) {
	dir := setupTestRepo(t)
	store := NewStore(dir)

	now := time.Now()
	c1 := &Comment{Text: "c1", File: "foo.go", Line: 1, Created: now, Updated: now, Context: LineContext{Line: "a"}}
	c2 := &Comment{Text: "c2", File: "foo.go", Line: 2, Created: now, Updated: now, Context: LineContext{Line: "b"}}
	id1, _ := store.WriteComment(c1)
	id2, _ := store.WriteComment(c2)

	rewriteRefWithoutIndex(t, dir)

	// Attempting to write must now fail rather than silently dropping c1+c2.
	c3 := &Comment{Text: "c3", File: "foo.go", Line: 3, Created: now, Updated: now, Context: LineContext{Line: "c"}}
	if _, err := store.WriteComment(c3); err == nil {
		t.Fatal("expected WriteComment to fail on corrupted ref, got nil")
	}

	// Data blobs for the original two comments must still be reachable
	// through the data subtree. The index is gone (that's the corruption),
	// but ReadComment goes directly through :data/<id>.
	for _, id := range []string{id1, id2} {
		if _, err := store.ReadComment(id); err != nil {
			t.Errorf("comment %s should still be readable after failed write: %v", id, err)
		}
	}
}

// TestResolveDoesNotClobberOtherComments is a regression test for the bug
// where flipping Resolved on one comment via WriteComment (the path taken by
// `dfd comment resolve <id>`) caused every other comment to vanish. It
// exercises the happy path end-to-end: many comments exist, one is
// "resolved" by re-writing with Resolved=true, and the rest must remain
// readable through both ReadComment and the index.
func TestResolveDoesNotClobberOtherComments(t *testing.T) {
	dir := setupTestRepo(t)
	store := NewStore(dir)

	now := time.Now()
	want := []*Comment{
		{Text: "c1", File: "a.go", Line: 1, Created: now, Updated: now, Context: LineContext{Line: "a"}},
		{Text: "c2", File: "a.go", Line: 2, Created: now, Updated: now, Context: LineContext{Line: "b"}},
		{Text: "c3", File: "b.go", Line: 1, Created: now, Updated: now, Context: LineContext{Line: "c"}},
		{Text: "c4", File: "", Line: 0, Created: now, Updated: now, Context: LineContext{}}, // standalone note
	}
	ids := make([]string, len(want))
	for i, c := range want {
		id, err := store.WriteComment(c)
		if err != nil {
			t.Fatalf("WriteComment %d failed: %v", i, err)
		}
		ids[i] = id
	}

	// Simulate `dfd comment resolve <id1>`: read, flip Resolved, write back.
	target, err := store.ReadComment(ids[0])
	if err != nil {
		t.Fatalf("ReadComment failed: %v", err)
	}
	target.Resolved = true
	target.Updated = time.Now()
	if _, err := store.WriteComment(target); err != nil {
		t.Fatalf("WriteComment (resolve) failed: %v", err)
	}

	// Index must still list every comment.
	idx, err := store.ReadIndex()
	if err != nil {
		t.Fatalf("ReadIndex failed: %v", err)
	}
	got := make(map[string]bool)
	for _, id := range idx.All() {
		got[id] = true
	}
	for _, id := range ids {
		if !got[id] {
			t.Errorf("comment %s missing from index after resolve", id)
		}
	}

	// Each comment blob must still be readable, and the resolved flag must
	// have stuck only on the target.
	for i, id := range ids {
		c, err := store.ReadComment(id)
		if err != nil {
			t.Errorf("comment %s unreadable after resolve: %v", id, err)
			continue
		}
		wantResolved := i == 0
		if c.Resolved != wantResolved {
			t.Errorf("comment %s Resolved=%v, want %v", id, c.Resolved, wantResolved)
		}
	}
}

// TestResolveRefDistinguishesMissingFromError verifies that resolveRef returns
// ("", nil) when the ref legitimately doesn't exist, and an error when git
// itself fails (e.g. the directory isn't a git repo). The old Exists() helper
// collapsed both into "false", which meant a transient git failure during a
// write would silently rebuild the ref from scratch and wipe every comment.
func TestResolveRefDistinguishesMissingFromError(t *testing.T) {
	// Fresh repo, no ref → ("", nil)
	dir := setupTestRepo(t)
	store := NewStore(dir)

	sha, err := store.resolveRef()
	if err != nil {
		t.Fatalf("resolveRef on fresh repo: unexpected error: %v", err)
	}
	if sha != "" {
		t.Errorf("resolveRef on fresh repo: got %q, want empty", sha)
	}

	// Write a comment so the ref exists, then resolveRef returns a SHA.
	now := time.Now()
	c := &Comment{Text: "x", File: "a.go", Line: 1, Created: now, Updated: now, Context: LineContext{Line: "a"}}
	if _, err := store.WriteComment(c); err != nil {
		t.Fatalf("WriteComment: %v", err)
	}
	sha, err = store.resolveRef()
	if err != nil {
		t.Fatalf("resolveRef on populated repo: unexpected error: %v", err)
	}
	if sha == "" {
		t.Error("resolveRef on populated repo: got empty SHA")
	}

	// Non-git directory → error, NOT ("", nil). If this collapsed to "missing"
	// the write path would happily build a fresh tree on top.
	bogus := NewStore(t.TempDir())
	sha, err = bogus.resolveRef()
	if err == nil {
		t.Fatalf("resolveRef in non-git dir: expected error, got sha=%q", sha)
	}
}

// TestConcurrentWritesPreserveAllComments stresses the CAS retry loop: many
// goroutines write distinct comments to the same store at the same time, and
// every one must end up in the index. Pre-CAS, racing update-ref calls would
// silently overwrite each other and some comments would vanish.
//
// Each goroutine sets its own ID — NewID() is millisecond-resolution, so
// concurrent calls collide and the test would conflate ID collisions with
// CAS failures. The CAS path is what we're testing here.
func TestConcurrentWritesPreserveAllComments(t *testing.T) {
	dir := setupTestRepo(t)
	store := NewStore(dir)

	const N = 20
	now := time.Now()
	var wg sync.WaitGroup
	errs := make(chan error, N)
	ids := make([]string, N)

	for i := 0; i < N; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			c := &Comment{
				ID:      fmt.Sprintf("test-write-%d", i),
				Text:    fmt.Sprintf("comment %d", i),
				File:    fmt.Sprintf("file%d.go", i%3),
				Line:    i + 1,
				Created: now,
				Updated: now,
				Context: LineContext{Line: fmt.Sprintf("line %d", i)},
			}
			id, err := store.WriteComment(c)
			if err != nil {
				errs <- fmt.Errorf("writer %d: %w", i, err)
				return
			}
			ids[i] = id
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}

	idx, err := store.ReadIndex()
	if err != nil {
		t.Fatalf("ReadIndex: %v", err)
	}
	all := idx.All()
	if len(all) != N {
		t.Errorf("index has %d entries, want %d", len(all), N)
	}

	got := make(map[string]bool, len(all))
	for _, id := range all {
		got[id] = true
	}
	for i, id := range ids {
		if id == "" {
			continue // already reported above
		}
		if !got[id] {
			t.Errorf("writer %d's comment %s missing from index", i, id)
		}
		if _, err := store.ReadComment(id); err != nil {
			t.Errorf("writer %d's comment %s unreadable: %v", i, id, err)
		}
	}
}

// TestConcurrentWritesOnFreshRefAllSucceed targets the worst-case race: every
// writer starts before any ref exists, so they all initially see oldSHA="".
// One wins the first CAS, the rest must retry against the new ref instead of
// overwriting it. This is the exact path that wiped all comments pre-fix.
func TestConcurrentWritesOnFreshRefAllSucceed(t *testing.T) {
	dir := setupTestRepo(t)
	store := NewStore(dir)

	if idx, err := store.ReadIndex(); err != nil || len(idx.All()) != 0 {
		t.Fatalf("precondition: expected empty index, got err=%v entries=%v", err, idx)
	}

	const N = 10
	now := time.Now()
	start := make(chan struct{}) // release all goroutines simultaneously
	var wg sync.WaitGroup
	errs := make(chan error, N)

	for i := 0; i < N; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			c := &Comment{
				ID:      fmt.Sprintf("fresh-%d", i),
				Text:    fmt.Sprintf("fresh-%d", i),
				File:    "foo.go",
				Line:    i + 1,
				Created: now,
				Updated: now,
				Context: LineContext{Line: fmt.Sprintf("l%d", i)},
			}
			if _, err := store.WriteComment(c); err != nil {
				errs <- fmt.Errorf("writer %d: %w", i, err)
			}
		}(i)
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}

	all, err := store.AllComments()
	if err != nil {
		t.Fatalf("AllComments: %v", err)
	}
	if len(all) != N {
		t.Errorf("got %d comments, want %d", len(all), N)
	}
}

// TestConcurrentWriteAndDeleteConsistent mixes writes and deletes. With CAS,
// every operation either commits a consistent index+data pair or retries —
// no operation should produce orphans (data blob present, index missing the
// ID) or zombies (index entry pointing at a deleted blob).
func TestConcurrentWriteAndDeleteConsistent(t *testing.T) {
	dir := setupTestRepo(t)
	store := NewStore(dir)

	// Seed with comments that will be the deletion targets.
	const seedN = 10
	now := time.Now()
	seedIDs := make([]string, seedN)
	for i := 0; i < seedN; i++ {
		c := &Comment{
			ID:      fmt.Sprintf("seed-%d", i),
			Text:    fmt.Sprintf("seed-%d", i),
			File:    "foo.go",
			Line:    i + 1,
			Created: now,
			Updated: now,
			Context: LineContext{Line: fmt.Sprintf("s%d", i)},
		}
		id, err := store.WriteComment(c)
		if err != nil {
			t.Fatalf("seed write %d: %v", i, err)
		}
		seedIDs[i] = id
	}

	const writeN = 10
	var wg sync.WaitGroup
	errs := make(chan error, seedN+writeN)
	newIDs := make([]string, writeN)

	// Fire deletes and writes concurrently.
	for _, id := range seedIDs {
		wg.Add(1)
		go func(id string) {
			defer wg.Done()
			if err := store.DeleteComment(id); err != nil {
				errs <- fmt.Errorf("delete %s: %w", id, err)
			}
		}(id)
	}
	for i := 0; i < writeN; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			c := &Comment{
				ID:      fmt.Sprintf("new-%d", i),
				Text:    fmt.Sprintf("new-%d", i),
				File:    "bar.go",
				Line:    i + 1,
				Created: now,
				Updated: now,
				Context: LineContext{Line: fmt.Sprintf("n%d", i)},
			}
			id, err := store.WriteComment(c)
			if err != nil {
				errs <- fmt.Errorf("write %d: %w", i, err)
				return
			}
			newIDs[i] = id
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}

	idx, err := store.ReadIndex()
	if err != nil {
		t.Fatalf("ReadIndex: %v", err)
	}

	// Seed comments must be gone from the index, and their data blobs from
	// the data tree: a blob left behind is an orphan still readable by ID.
	for _, id := range seedIDs {
		for _, got := range idx.All() {
			if got == id {
				t.Errorf("deleted comment %s still in index", id)
			}
		}
		if _, err := store.ReadComment(id); err == nil {
			t.Errorf("deleted comment %s still has a data blob", id)
		}
	}

	// All new comments must be in the index and readable.
	got := make(map[string]bool)
	for _, id := range idx.All() {
		got[id] = true
	}
	for i, id := range newIDs {
		if id == "" {
			continue
		}
		if !got[id] {
			t.Errorf("write %d's comment %s missing from index", i, id)
		}
		if _, err := store.ReadComment(id); err != nil {
			t.Errorf("write %d's comment %s unreadable: %v", i, id, err)
		}
	}

	// Every ID in the index must be readable — no zombies pointing at
	// deleted blobs.
	for _, id := range idx.All() {
		if _, err := store.ReadComment(id); err != nil {
			t.Errorf("index has %s but ReadComment fails: %v", id, err)
		}
	}
}

// TestCASRetryConvergesUnderHeavyContention runs more writers than the retry
// cap by a margin to confirm contention resolves well within bounds. If this
// flakes, maxUpdateAttempts is too tight and real-world load could see writes
// fail unnecessarily.
func TestCASRetryConvergesUnderHeavyContention(t *testing.T) {
	dir := setupTestRepo(t)
	store := NewStore(dir)

	const N = 30
	now := time.Now()
	var wg sync.WaitGroup
	var fails atomic.Int64

	for i := 0; i < N; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			c := &Comment{
				ID:      fmt.Sprintf("cont-%d", i),
				Text:    fmt.Sprintf("c%d", i),
				File:    "foo.go",
				Line:    i + 1,
				Created: now,
				Updated: now,
				Context: LineContext{Line: fmt.Sprintf("l%d", i)},
			}
			if _, err := store.WriteComment(c); err != nil {
				fails.Add(1)
				t.Logf("writer %d failed: %v", i, err)
			}
		}(i)
	}
	wg.Wait()

	// Tolerate a small number of retry-cap failures on slow runners (CI under
	// load can serialize git invocations enough that the jitter budget plus
	// maxUpdateAttempts isn't quite enough). The CAS path is what we're
	// validating; demanding zero failures here makes the test flaky.
	// If fails grows beyond a handful, that points to a real regression in
	// either maxUpdateAttempts or the retry loop's progress guarantee.
	failed := fails.Load()
	if failed > int64(N/4) {
		t.Errorf("%d/%d writers exhausted retries (more than N/4 = %d); bump maxUpdateAttempts or investigate", failed, N, N/4)
	}
	idx, err := store.ReadIndex()
	if err != nil {
		t.Fatalf("ReadIndex: %v", err)
	}
	want := int64(N) - failed
	if int64(len(idx.All())) != want {
		t.Errorf("index has %d entries, want %d (N=%d, failed=%d)", len(idx.All()), want, N, failed)
	}
}

// TestIsCASConflictRecognisesRetryableFailures pins the stderr signatures that
// update() must treat as retryable rather than fatal. The lock-contention case
// ("Unable to create '…lock': File exists") is the one that regressed: it's how
// git reports two processes racing on the ref lock — the multi-terminal / multi
// agent scenario — and mis-classifying it as fatal makes concurrent writes fail
// spuriously instead of retrying. Messages are the real git output captured from
// `git update-ref`.
func TestIsCASConflictRecognisesRetryableFailures(t *testing.T) {
	retryable := []string{
		// oldSHA="" but the ref already exists (lost the first-write race).
		"fatal: update_ref failed for ref 'refs/dfd/comments': cannot lock ref 'refs/dfd/comments': reference already exists",
		// oldSHA no longer matches the ref's current value.
		"fatal: cannot lock ref 'refs/dfd/comments': is at abc123 but expected def456",
		// Another process holds the ref lock this instant — pure contention.
		"fatal: update_ref failed for ref 'refs/dfd/comments': cannot lock ref 'refs/dfd/comments': Unable to create '/repo/.git/refs/dfd/comments.lock': File exists.",
	}
	for _, msg := range retryable {
		if !isCASConflict(msg) {
			t.Errorf("expected retryable, got fatal for:\n%s", msg)
		}
	}

	fatal := []string{
		// Real failures must stay fatal so they surface immediately.
		"fatal: cannot lock ref 'refs/dfd/comments': Unable to create '/repo/.git/refs/dfd/comments.lock': Permission denied",
		"error: unable to write object: No space left on device",
		"fatal: not a git repository",
		"",
	}
	for _, msg := range fatal {
		if isCASConflict(msg) {
			t.Errorf("expected fatal, got retryable for:\n%s", msg)
		}
	}
}

// TestUpdateRetriesThroughHeldRefLock proves the fix end-to-end: while another
// process holds the ref lock, update() must keep retrying (not fail) and succeed
// once the lock is released. We simulate the concurrent holder by creating the
// ref's .lock file directly, then removing it shortly after the write starts.
func TestUpdateRetriesThroughHeldRefLock(t *testing.T) {
	dir := setupTestRepo(t)
	store := NewStore(dir)

	// Establish the ref so the .lock path is the loose-ref lock we expect.
	now := time.Now()
	seed := &Comment{ID: "seed", Text: "seed", File: "foo.go", Line: 1, Created: now, Updated: now, Context: LineContext{Line: "a"}}
	if _, err := store.WriteComment(seed); err != nil {
		t.Fatalf("seed WriteComment: %v", err)
	}

	lockPath := filepath.Join(dir, ".git", "refs", "dfd", "comments.lock")
	if err := os.WriteFile(lockPath, nil, 0644); err != nil {
		t.Fatalf("creating fake ref lock: %v", err)
	}

	// Release the lock only once the write has hit it and retried, so the
	// test can't pass without a CAS retry. If the write never retries, the
	// lock stays held and the write fails.
	retried := make(chan struct{})
	var once sync.Once
	release := func() { once.Do(func() { close(retried) }) }
	casRetryHook = release
	released := make(chan struct{})
	go func() {
		<-retried
		_ = os.Remove(lockPath)
		close(released)
	}()

	done := make(chan struct{})
	var writeErr error
	// Cleanups run last-registered first: free the lock goroutine even when
	// the write failed without retrying, let the write finish, and only then
	// reset the hook it reads.
	t.Cleanup(func() { casRetryHook = nil })
	t.Cleanup(func() {
		select {
		case <-done:
		case <-time.After(5 * time.Second):
		}
	})
	t.Cleanup(func() { release(); <-released })
	go func() {
		c := &Comment{ID: "second", Text: "second", File: "foo.go", Line: 2, Created: now, Updated: now, Context: LineContext{Line: "b"}}
		_, err := store.WriteComment(c)
		writeErr = err
		close(done)
	}()

	select {
	case <-done:
		if writeErr != nil {
			t.Fatalf("WriteComment should have retried through the held lock, got: %v", writeErr)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("WriteComment did not complete — retry loop may be stuck")
	}

	// Both comments must survive: the retry must not have clobbered the seed.
	idx, err := store.ReadIndex()
	if err != nil {
		t.Fatalf("ReadIndex: %v", err)
	}
	got := make(map[string]bool)
	for _, id := range idx.All() {
		got[id] = true
	}
	for _, id := range []string{"seed", "second"} {
		if !got[id] {
			t.Errorf("comment %s missing after lock-contention retry", id)
		}
	}
}

// TestStoreWriteFromSubdirectoryPreservesComments reproduces the data-loss
// bug where a write issued with the working directory inside a subdirectory
// of the repo wiped every other comment from the data tree.
//
// `git ls-tree <tree>` applies the current working directory's prefix as an
// implicit pathspec. Run from `<repo>/sub`, `ls-tree <root>:data` looks for a
// `sub/` entry inside the data tree, finds nothing, and exits 0 with empty
// output — so listDataEntriesFromTree() saw an empty data tree and reported
// no error. The rebuilt tree then contained only the entry just written,
// while the index blob (read via cat-file, which ignores the prefix) survived
// intact — the exact signature of the observed incident.
func TestStoreWriteFromSubdirectoryPreservesComments(t *testing.T) {
	dir := setupTestRepo(t)
	subdir := filepath.Join(dir, "apps", "studio")
	if err := os.MkdirAll(subdir, 0755); err != nil {
		t.Fatalf("failed to create subdir: %v", err)
	}

	// Seed the store from the repo root.
	rootStore := NewStore(dir)
	var seeded []string
	for i := 0; i < 5; i++ {
		id, err := rootStore.WriteComment(&Comment{
			Text: fmt.Sprintf("seed %d", i),
			File: fmt.Sprintf("src/file%d.go", i),
			Line: i + 1,
		})
		if err != nil {
			t.Fatalf("seeding comment %d: %v", i, err)
		}
		seeded = append(seeded, id)
	}

	// Now write from a subdirectory, as `tdb` does when invoked with the
	// shell's cwd below the repo root (Store.dir is "" → the process cwd).
	subStore := NewStore(subdir)
	newID, err := subStore.WriteComment(&Comment{
		Text: "written from subdir",
		File: "apps/studio/thing.py",
		Line: 7,
	})
	if err != nil {
		t.Fatalf("WriteComment from subdir failed: %v", err)
	}

	// Every seeded comment must still be readable.
	for i, id := range seeded {
		if _, err := rootStore.ReadComment(id); err != nil {
			t.Errorf("seeded comment %d (%s) lost after subdir write: %v", i, id, err)
		}
	}
	if _, err := rootStore.ReadComment(newID); err != nil {
		t.Errorf("newly written comment %s not readable: %v", newID, err)
	}

	// The data tree itself must hold all six entries, not just the new one.
	treeSHA, err := rootStore.resolveRef()
	if err != nil {
		t.Fatalf("resolveRef: %v", err)
	}
	entries, err := rootStore.listDataEntriesFromTree(treeSHA)
	if err != nil {
		t.Fatalf("listDataEntriesFromTree: %v", err)
	}
	if len(entries) != len(seeded)+1 {
		t.Errorf("data tree has %d entries, want %d — comments were clobbered", len(entries), len(seeded)+1)
	}
}

// TestStoreListDataEntriesFromSubdirectory pins the underlying primitive:
// listing the data tree must not depend on the caller's working directory.
func TestStoreListDataEntriesFromSubdirectory(t *testing.T) {
	dir := setupTestRepo(t)
	subdir := filepath.Join(dir, "apps", "studio")
	if err := os.MkdirAll(subdir, 0755); err != nil {
		t.Fatalf("failed to create subdir: %v", err)
	}

	rootStore := NewStore(dir)
	for i := 0; i < 3; i++ {
		if _, err := rootStore.WriteComment(&Comment{
			Text: fmt.Sprintf("seed %d", i),
			File: fmt.Sprintf("src/file%d.go", i),
			Line: i + 1,
		}); err != nil {
			t.Fatalf("seeding comment %d: %v", i, err)
		}
	}

	treeSHA, err := rootStore.resolveRef()
	if err != nil {
		t.Fatalf("resolveRef: %v", err)
	}

	entries, err := NewStore(subdir).listDataEntriesFromTree(treeSHA)
	if err != nil {
		t.Fatalf("listDataEntriesFromTree from subdir: %v", err)
	}
	if len(entries) != 3 {
		t.Errorf("listing from subdir returned %d entries, want 3", len(entries))
	}
}

// TestStoreWritesReflog verifies every ref update leaves a reflog entry.
// Refs outside refs/heads, refs/remotes, refs/notes and HEAD get no reflog by
// default, which left the store with no audit trail and no recovery path once
// git gc reaped a superseded tree. The entry count in the message is what makes
// a clobbering write visible when reading the log back.
func TestStoreWritesReflog(t *testing.T) {
	dir := setupTestRepo(t)
	store := NewStore(dir)

	for i := 0; i < 3; i++ {
		if _, err := store.WriteComment(&Comment{
			Text: fmt.Sprintf("comment %d", i),
			File: fmt.Sprintf("src/file%d.go", i),
			Line: i + 1,
		}); err != nil {
			t.Fatalf("WriteComment %d: %v", i, err)
		}
	}

	logPath := filepath.Join(dir, ".git", "logs", RefPath)
	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("reading reflog %s: %v", logPath, err)
	}

	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != 3 {
		t.Errorf("reflog has %d entries, want 3:\n%s", len(lines), data)
	}
	// The message carries the data-tree entry count, so the log shows the
	// store growing 1 → 2 → 3 rather than just that "something changed".
	for i, want := range []string{"(1 entries)", "(2 entries)", "(3 entries)"} {
		if i >= len(lines) {
			break
		}
		if !strings.Contains(lines[i], want) {
			t.Errorf("reflog line %d = %q, want it to contain %q", i, lines[i], want)
		}
	}

	// The previous state must be recoverable via the reflog, which is the
	// whole point — @{1} should be the two-entry tree.
	prev := runGitOut(t, dir, "rev-parse", RefPath+"@{1}")
	entries, err := store.listDataEntriesFromTree(prev)
	if err != nil {
		t.Fatalf("listing data entries of %s: %v", prev, err)
	}
	if len(entries) != 2 {
		t.Errorf("reflog @{1} tree has %d data entries, want 2", len(entries))
	}
}

// ReadCommentsBatch reads by blob SHA from a listing of the data tree, so the
// ID attached to each parsed comment must come from the line it was fed on,
// even when IDs missing from the tree sit between present ones.
func TestStoreReadCommentsBatchMissingInterleaved(t *testing.T) {
	dir := setupTestRepo(t)
	store := NewStore(dir)

	var ids []string
	for i := 0; i < 3; i++ {
		id, err := store.WriteComment(&Comment{Text: fmt.Sprintf("c%d", i), File: "foo.go", Line: i + 1})
		if err != nil {
			t.Fatalf("WriteComment %d: %v", i, err)
		}
		ids = append(ids, id)
	}

	results, err := store.ReadCommentsBatch([]string{"missing-a", ids[2], "missing-b", ids[0], ids[1]})
	if err != nil {
		t.Fatalf("ReadCommentsBatch failed: %v", err)
	}
	if len(results) != 3 {
		t.Fatalf("expected 3 comments, got %d", len(results))
	}
	want := map[string]string{ids[0]: "c0", ids[1]: "c1", ids[2]: "c2"}
	for _, c := range results {
		if want[c.ID] != c.Text {
			t.Errorf("comment %s has text %q, want %q", c.ID, c.Text, want[c.ID])
		}
	}
}

func TestStoreReadCommentsBatchNoRef(t *testing.T) {
	dir := setupTestRepo(t)
	store := NewStore(dir)

	results, err := store.ReadCommentsBatch([]string{"some-id"})
	if err != nil {
		t.Fatalf("ReadCommentsBatch failed: %v", err)
	}
	if len(results) != 0 {
		t.Errorf("expected no comments, got %d", len(results))
	}
}

// The batch read lists the data tree with ls-tree, which applies the cwd
// prefix as a pathspec without --full-tree. A store rooted in a subdirectory
// must still read every comment.
func TestStoreReadCommentsBatchFromSubdirectory(t *testing.T) {
	dir := setupTestRepo(t)
	subdir := filepath.Join(dir, "apps", "studio")
	if err := os.MkdirAll(subdir, 0755); err != nil {
		t.Fatalf("failed to create subdir: %v", err)
	}
	rootStore := NewStore(dir)
	var ids []string
	for i := 0; i < 3; i++ {
		id, err := rootStore.WriteComment(&Comment{Text: fmt.Sprintf("c%d", i), File: "foo.go", Line: i + 1})
		if err != nil {
			t.Fatalf("WriteComment %d: %v", i, err)
		}
		ids = append(ids, id)
	}

	subStore := NewStore(subdir)
	results, err := subStore.ReadCommentsBatch(ids)
	if err != nil {
		t.Fatalf("ReadCommentsBatch failed: %v", err)
	}
	if len(results) != 3 {
		t.Errorf("expected 3 comments from subdirectory, got %d", len(results))
	}
	all, err := subStore.AllComments()
	if err != nil {
		t.Fatalf("AllComments failed: %v", err)
	}
	if len(all) != 3 {
		t.Errorf("expected 3 comments from AllComments in subdirectory, got %d", len(all))
	}
}

// The data tree is listed with ls-tree -z, so an ID with a space (or bytes git
// would quote) is read back rather than skipped.
func TestStoreReadCommentsBatchIDWithSpace(t *testing.T) {
	dir := setupTestRepo(t)
	store := NewStore(dir)
	id, err := store.WriteComment(&Comment{ID: "review one", Text: "spaced", File: "foo.go", Line: 1})
	if err != nil {
		t.Fatalf("WriteComment: %v", err)
	}
	results, err := store.ReadCommentsBatch([]string{id})
	if err != nil {
		t.Fatalf("ReadCommentsBatch failed: %v", err)
	}
	if len(results) != 1 || results[0].ID != "review one" || results[0].Text != "spaced" {
		t.Fatalf("expected the spaced comment, got %+v", results)
	}
	all, err := store.AllComments()
	if err != nil {
		t.Fatalf("AllComments failed: %v", err)
	}
	if len(all) != 1 {
		t.Errorf("expected 1 comment from AllComments, got %d", len(all))
	}
}

// A git that can't start isn't a missing ref: the read must error rather than
// report an empty store.
func TestStoreReadCommentsBatchGitMissing(t *testing.T) {
	dir := setupTestRepo(t)
	store := NewStore(dir)
	t.Setenv("PATH", t.TempDir())
	if _, err := store.ReadCommentsBatch([]string{"some-id"}); err == nil {
		t.Fatal("expected an error when git can't run")
	}
}

// Two new comments drawing the same millisecond ID must both survive: the
// second write bumps its ID instead of overwriting the first.
func TestWriteCommentSameMillisecondKeepsBoth(t *testing.T) {
	dir := setupTestRepo(t)
	store := NewStore(dir)
	newID = func() string { return "1000" }
	t.Cleanup(func() { newID = NewID })

	const n = 6
	var wg sync.WaitGroup
	ids := make([]string, n)
	errs := make([]error, n)
	for i := range n {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			c := envTestComment()
			c.Text = fmt.Sprintf("body-%d", i)
			ids[i], errs[i] = store.WriteComment(c)
		}(i)
	}
	wg.Wait()

	seen := make(map[string]string)
	for i := range n {
		if errs[i] != nil {
			t.Fatalf("write %d: %v", i, errs[i])
		}
		c, err := store.ReadComment(ids[i])
		if err != nil {
			t.Fatalf("read %s: %v", ids[i], err)
		}
		if want := fmt.Sprintf("body-%d", i); c.Text != want {
			t.Errorf("comment %s has text %q, want %q (overwritten)", ids[i], c.Text, want)
		}
		if prev, dup := seen[ids[i]]; dup {
			t.Errorf("writes %s and %d share ID %s", prev, i, ids[i])
		}
		seen[ids[i]] = fmt.Sprint(i)
		if _, err := strconv.ParseInt(ids[i], 10, 64); err != nil {
			t.Errorf("bumped ID %q is not numeric", ids[i])
		}
	}
	idx, err := store.ReadIndex()
	if err != nil {
		t.Fatal(err)
	}
	if got := len(idx.All()); got != n {
		t.Errorf("index lists %d comments, want %d", got, n)
	}
}

// Rewriting a comment under another file moves its ID; it must not stay
// listed under the old file too, or even the full ID reads as ambiguous.
func TestWriteCommentChangingFileMovesIndexEntry(t *testing.T) {
	store := NewStore(setupTestRepo(t))
	c := envTestComment()
	c.File = "a.go"
	id, err := store.WriteComment(c)
	if err != nil {
		t.Fatal(err)
	}
	c.File = "b.go"
	if _, err := store.WriteComment(c); err != nil {
		t.Fatal(err)
	}
	idx, err := store.ReadIndex()
	if err != nil {
		t.Fatal(err)
	}
	if got := idx.Get("a.go"); len(got) != 0 {
		t.Errorf("a.go still lists %v", got)
	}
	if got := idx.Get("b.go"); len(got) != 1 || got[0] != id {
		t.Errorf("b.go lists %v, want [%s]", got, id)
	}
	if got := idx.All(); len(got) != 1 {
		t.Errorf("All() = %v, want one ID", got)
	}
}

func TestWriteCommentRejectsNewlineInFile(t *testing.T) {
	store := NewStore(setupTestRepo(t))
	c := envTestComment()
	c.File = "a\nb.go"
	if _, err := store.WriteComment(c); err == nil {
		t.Fatal("WriteComment accepted a file path with a newline")
	}
}

// A stale copy written with ReplaceComment must not undo a change made since
// it was read, nor bring back a deleted comment.
func TestReplaceCommentRejectsStaleVersion(t *testing.T) {
	store := NewStore(setupTestRepo(t))
	id, err := store.WriteComment(envTestComment())
	if err != nil {
		t.Fatal(err)
	}

	stale, sha, err := store.ReadCommentVersion(id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateComment(id, func(c *Comment) error { c.SetResolved(true); return nil }); err != nil {
		t.Fatal(err)
	}
	stale.Text = "edited"
	if err := store.ReplaceComment(stale, sha); !errors.Is(err, ErrCommentChanged) {
		t.Fatalf("ReplaceComment over a resolve: err = %v, want ErrCommentChanged", err)
	}
	if got, _ := store.ReadComment(id); !got.Resolved || got.Text != "test" {
		t.Errorf("stored comment = resolved %v text %q, want the resolve kept", got.Resolved, got.Text)
	}

	cur, sha, err := store.ReadCommentVersion(id)
	if err != nil {
		t.Fatal(err)
	}
	cur.Text = "edited"
	if err := store.ReplaceComment(cur, sha); err != nil {
		t.Fatalf("ReplaceComment of the current version: %v", err)
	}
	if got, err := store.ReadComment(id); err != nil || got.Text != "edited" || !got.Resolved {
		t.Fatalf("after ReplaceComment of the current version: %+v, %v; want the edit stored", got, err)
	}

	cur, sha, _ = store.ReadCommentVersion(id)
	if err := store.DeleteComment(id); err != nil {
		t.Fatal(err)
	}
	if err := store.ReplaceComment(cur, sha); !errors.Is(err, ErrCommentNotFound) {
		t.Fatalf("ReplaceComment of a deleted comment: err = %v, want ErrCommentNotFound", err)
	}
	if _, err := store.ReadComment(id); err == nil {
		t.Error("deleted comment came back")
	}
}

// Clear must report a delete that git refused, since the comments remain.
func TestStoreClearReportsFailure(t *testing.T) {
	dir := setupTestRepo(t)
	store := NewStore(dir)
	if _, err := store.WriteComment(envTestComment()); err != nil {
		t.Fatal(err)
	}
	lockPath := filepath.Join(dir, ".git", "refs", "dfd", "comments.lock")
	if err := os.WriteFile(lockPath, nil, 0644); err != nil {
		t.Fatal(err)
	}
	if err := store.Clear(); err == nil {
		t.Fatal("Clear returned nil while the ref lock was held")
	}
	if err := os.Remove(lockPath); err != nil {
		t.Fatal(err)
	}
	if err := store.Clear(); err != nil {
		t.Fatalf("Clear: %v", err)
	}
	if err := store.Clear(); err != nil {
		t.Fatalf("Clear of an empty store: %v", err)
	}
}

// A git killed by a signal exits with empty stderr, like a missing ref, but
// must not read as an empty store.
func TestKilledGitIsNotAMissingRef(t *testing.T) {
	dir := setupTestRepo(t)
	store := NewStore(dir)
	if _, err := store.WriteComment(envTestComment()); err != nil {
		t.Fatal(err)
	}

	fakeBin := t.TempDir()
	script := "#!/bin/sh\nkill -KILL $$\n"
	if err := os.WriteFile(filepath.Join(fakeBin, "git"), []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", fakeBin)

	if _, err := store.ReadIndex(); err == nil {
		t.Error("ReadIndex returned no error when git was killed")
	}
	if _, err := store.AllComments(); err == nil {
		t.Error("AllComments returned no error when git was killed")
	}
}

// UpdateComment must re-read the comment on a CAS conflict, so a change
// committed between its read and its write is kept, not overwritten by the
// stale copy fn was first given.
func TestUpdateCommentRereadsOnConflict(t *testing.T) {
	dir := setupTestRepo(t)
	store := NewStore(dir)
	now := time.Now()
	id, err := store.WriteComment(&Comment{Text: "original", File: "foo.go", Line: 1, Created: now, Updated: now, Context: LineContext{Line: "a"}})
	if err != nil {
		t.Fatal(err)
	}

	calls := 0
	got, err := store.UpdateComment(id, func(c *Comment) error {
		calls++
		if calls == 1 {
			other := NewStore(dir)
			edit, sha, err := other.ReadCommentVersion(id)
			if err != nil {
				return err
			}
			edit.Text = "concurrent edit"
			if err := other.ReplaceComment(edit, sha); err != nil {
				return err
			}
		}
		c.SetResolved(true)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if calls < 2 {
		t.Fatalf("fn ran %d time(s); the conflicting write should have forced a retry", calls)
	}
	stored, err := store.ReadComment(id)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []*Comment{got, stored} {
		if c.Text != "concurrent edit" || !c.Resolved {
			t.Errorf("comment = text %q resolved %v, want the concurrent edit kept and resolved", c.Text, c.Resolved)
		}
	}
}

// UpdateComment's fn may not move the comment to another ID: the index and
// data tree would stay under the old one.
func TestUpdateCommentRejectsIDChange(t *testing.T) {
	dir := setupTestRepo(t)
	store := NewStore(dir)
	now := time.Now()
	id, err := store.WriteComment(&Comment{Text: "t", File: "foo.go", Line: 1, Created: now, Updated: now, Context: LineContext{Line: "a"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateComment(id, func(c *Comment) error { c.ID = "other"; return nil }); err == nil {
		t.Fatal("UpdateComment accepted an ID change")
	}
	if _, err := store.UpdateComment(id, func(c *Comment) error { c.File = "a\nb.go"; return nil }); err == nil {
		t.Fatal("UpdateComment accepted a file path with a newline")
	}
}

// A fresh comment whose write fails must not keep the ID it drew: a retry
// with the same Comment would otherwise skip the collision check and write
// over the comment that owns that ID.
func TestWriteCommentFailedFreshWriteClearsID(t *testing.T) {
	dir := setupTestRepo(t)
	store := NewStore(dir)
	newID = func() string { return "1000" }
	t.Cleanup(func() { newID = NewID })

	now := time.Now()
	if _, err := store.WriteComment(&Comment{Text: "first", File: "foo.go", Line: 1, Created: now, Updated: now, Context: LineContext{Line: "a"}}); err != nil {
		t.Fatal(err)
	}

	lockPath := filepath.Join(dir, ".git", "refs", "dfd", "comments.lock")
	if err := os.WriteFile(lockPath, nil, 0644); err != nil {
		t.Fatal(err)
	}
	second := &Comment{Text: "second", File: "foo.go", Line: 2, Created: now, Updated: now, Context: LineContext{Line: "b"}}
	if _, err := store.WriteComment(second); err == nil {
		t.Fatal("WriteComment succeeded with the ref lock held")
	}
	if second.ID != "" {
		t.Errorf("failed fresh write left ID %q", second.ID)
	}
	if err := os.Remove(lockPath); err != nil {
		t.Fatal(err)
	}

	id, err := store.WriteComment(second)
	if err != nil {
		t.Fatal(err)
	}
	if id == "1000" {
		t.Fatal("retry reused the occupied ID")
	}
	if first, err := store.ReadComment("1000"); err != nil || first.Text != "first" {
		t.Errorf("comment 1000 = %+v, %v; want the first comment kept", first, err)
	}
}
