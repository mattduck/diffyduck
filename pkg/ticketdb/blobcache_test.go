package ticketdb

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// commentCachePath returns the comment cache file for the repo at dir.
func commentCachePath(t *testing.T, dir string) string {
	t.Helper()
	return filepath.Join(dir, ".git", commentCacheFile)
}

// readAll runs AllComments' read and returns the comments' texts by ID plus
// the read's cache counters.
func readAll(t *testing.T, s *Store) (map[string]string, readStats) {
	t.Helper()
	cs, st, err := s.readComments(nil, true)
	if err != nil {
		t.Fatalf("readComments: %v", err)
	}
	texts := map[string]string{}
	for _, c := range cs {
		texts[c.ID] = c.Text
	}
	return texts, st
}

func writeTestComments(t *testing.T, s *Store, n int) []string {
	t.Helper()
	var ids []string
	for i := 0; i < n; i++ {
		id, err := s.WriteComment(&Comment{ID: fmt.Sprintf("id-%d", i), Text: fmt.Sprintf("c%d", i), File: "foo.go", Line: i + 1})
		if err != nil {
			t.Fatalf("WriteComment %d: %v", i, err)
		}
		ids = append(ids, id)
	}
	return ids
}

func TestCommentCacheHit(t *testing.T) {
	dir := setupTestRepo(t)
	s := NewStore(dir)
	writeTestComments(t, s, 3)

	first, st := readAll(t, s)
	if st.hits != 0 || st.reads != 3 {
		t.Fatalf("cold read: hits=%d reads=%d, want 0/3", st.hits, st.reads)
	}
	if _, err := os.Stat(commentCachePath(t, dir)); err != nil {
		t.Fatalf("cache file not written: %v", err)
	}
	second, st := readAll(t, s)
	if st.hits != 3 || st.reads != 0 {
		t.Fatalf("warm read: hits=%d reads=%d, want 3/0", st.hits, st.reads)
	}
	if fmt.Sprint(first) != fmt.Sprint(second) {
		t.Fatalf("warm read differs: %v vs %v", first, second)
	}

	// ReadCommentsBatch shares the cache.
	cs, st, err := s.readComments([]string{"id-1", "missing"}, false)
	if err != nil || len(cs) != 1 || cs[0].Text != "c1" || st.hits != 1 || st.reads != 0 {
		t.Fatalf("batch read: %v %+v %v", cs, st, err)
	}
}

func TestCommentCacheChangedCommentReread(t *testing.T) {
	dir := setupTestRepo(t)
	s := NewStore(dir)
	writeTestComments(t, s, 2)
	readAll(t, s)

	if _, err := s.WriteComment(&Comment{ID: "id-1", Text: "edited", File: "foo.go", Line: 2}); err != nil {
		t.Fatalf("WriteComment: %v", err)
	}
	texts, st := readAll(t, s)
	if texts["id-1"] != "edited" || texts["id-0"] != "c0" {
		t.Fatalf("got %v", texts)
	}
	if st.hits != 1 || st.reads != 1 {
		t.Fatalf("hits=%d reads=%d, want 1/1", st.hits, st.reads)
	}
}

func TestCommentCacheDeletedCommentNotResurrected(t *testing.T) {
	dir := setupTestRepo(t)
	s := NewStore(dir)
	writeTestComments(t, s, 2)
	readAll(t, s)

	if err := s.DeleteComment("id-0"); err != nil {
		t.Fatalf("DeleteComment: %v", err)
	}
	texts, _ := readAll(t, s)
	if _, ok := texts["id-0"]; ok || len(texts) != 1 {
		t.Fatalf("deleted comment came back: %v", texts)
	}
	cs, err := s.ReadCommentsBatch([]string{"id-0"})
	if err != nil || cs != nil {
		t.Fatalf("ReadCommentsBatch of a deleted id: %v %v", cs, err)
	}
}

func TestCommentCacheVersionBumpInvalidates(t *testing.T) {
	dir := setupTestRepo(t)
	s := NewStore(dir)
	writeTestComments(t, s, 2)
	readAll(t, s)

	path := commentCachePath(t, dir)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	old := strings.Replace(string(raw), commentCacheHeader(), "diffyduck-comment-cache 0\n", 1)
	if old == string(raw) {
		t.Fatal("header not found")
	}
	if err := os.WriteFile(path, []byte(old), 0o644); err != nil {
		t.Fatal(err)
	}
	texts, st := readAll(t, s)
	if st.hits != 0 || st.reads != 2 || len(texts) != 2 {
		t.Fatalf("after version change: hits=%d reads=%d texts=%v", st.hits, st.reads, texts)
	}
	raw, _ = os.ReadFile(path)
	if !strings.HasPrefix(string(raw), commentCacheHeader()) {
		t.Fatalf("file not rewritten at the current version: %q", raw[:30])
	}
}

func TestCommentCacheCorruptFileFallsBack(t *testing.T) {
	dir := setupTestRepo(t)
	s := NewStore(dir)
	writeTestComments(t, s, 2)
	readAll(t, s)
	path := commentCachePath(t, dir)
	raw, _ := os.ReadFile(path)

	for name, content := range map[string]string{
		"garbage":    "not a cache at all",
		"truncated":  string(raw[:len(raw)-5]),
		"bad record": strings.Replace(string(raw), commentCacheHeader(), commentCacheHeader()+"zz\n", 1),
		"huge size":  commentCacheHeader() + "abc 1 " + strconv.Itoa(math.MaxInt) + "\nxyz\n",
	} {
		t.Run(name, func(t *testing.T) {
			if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
			texts, st := readAll(t, s)
			if len(texts) != 2 || texts["id-0"] != "c0" || st.reads != 2 {
				t.Fatalf("texts=%v stats=%+v", texts, st)
			}
		})
	}

	// A record whose bytes don't match its SHA is a miss, not wrong data.
	readAll(t, s)
	raw, _ = os.ReadFile(path)
	tampered := strings.Replace(string(raw), "c0\n", "XX\n", 1)
	if tampered == string(raw) {
		t.Fatal("comment text not found in cache file")
	}
	if err := os.WriteFile(path, []byte(tampered), 0o644); err != nil {
		t.Fatal(err)
	}
	texts, st := readAll(t, s)
	if texts["id-0"] != "c0" || st.hits != 1 || st.reads != 1 {
		t.Fatalf("tampered entry: texts=%v stats=%+v", texts, st)
	}
}

// An unwritable cache dir must not fail the read.
func TestCommentCacheUnwritableDir(t *testing.T) {
	dir := setupTestRepo(t)
	s := NewStore(dir)
	writeTestComments(t, s, 1)
	if err := os.WriteFile(filepath.Join(dir, ".git", "diffyduck"), []byte("file, not dir"), 0o644); err != nil {
		t.Fatal(err)
	}
	texts, _ := readAll(t, s)
	if texts["id-0"] != "c0" {
		t.Fatalf("got %v", texts)
	}
}

// The cache lives in the common git dir, so a linked worktree shares it.
func TestCommentCacheSharedByWorktrees(t *testing.T) {
	dir := setupTestRepo(t)
	s := NewStore(dir)
	writeTestComments(t, s, 2)
	readAll(t, s)

	wt := filepath.Join(t.TempDir(), "wt")
	runGit(t, dir, nil, "worktree", "add", "-q", "--detach", wt)
	texts, st := readAll(t, NewStore(wt))
	if len(texts) != 2 || st.hits != 2 || st.reads != 0 {
		t.Fatalf("worktree read: texts=%v stats=%+v", texts, st)
	}
}

func TestBlobCachePrunesOldEntries(t *testing.T) {
	path := filepath.Join(t.TempDir(), "common")
	c := loadBlobCache(path)
	c.put(blobSHA(strings.Repeat("0", 40), []byte("a")), []byte("a"))
	c.put(blobSHA(strings.Repeat("0", 40), []byte("b")), []byte("b"))
	for _, e := range c.entries {
		if string(e.data) == "a" {
			e.seen = c.today - commentCacheTTLDays - 1
		}
	}
	if err := c.save(); err != nil {
		t.Fatal(err)
	}
	c2 := loadBlobCache(path)
	var kept []string
	for _, e := range c2.entries {
		kept = append(kept, string(e.data))
	}
	sort.Strings(kept)
	if fmt.Sprint(kept) != "[b]" {
		t.Fatalf("kept %v, want [b]", kept)
	}
}

func TestParseTreeMatchesLsTree(t *testing.T) {
	dir := setupTestRepo(t)
	s := NewStore(dir)
	if _, err := s.WriteComment(&Comment{ID: "review one", Text: "spaced", File: "foo.go", Line: 1}); err != nil {
		t.Fatal(err)
	}
	writeTestComments(t, s, 3)
	tree, err := s.resolveRef()
	if err != nil {
		t.Fatal(err)
	}
	want, err := s.listDataEntriesFromTree(tree)
	if err != nil {
		t.Fatal(err)
	}
	cf, err := s.startCatFile()
	if err != nil {
		t.Fatal(err)
	}
	defer cf.close()
	objs, err := cf.get([]string{tree + ":data"})
	if err != nil {
		t.Fatal(err)
	}
	got, err := parseTree(objs[0].data, len(objs[0].sha)/2)
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("parseTree %v, ls-tree %v", got, want)
	}
}

func TestCommentCacheFileIsPrivate(t *testing.T) {
	dir := setupTestRepo(t)
	s := NewStore(dir)
	writeTestComments(t, s, 1)
	readAll(t, s)
	info, err := os.Stat(commentCachePath(t, dir))
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("cache mode %o, want 600", perm)
	}
}
