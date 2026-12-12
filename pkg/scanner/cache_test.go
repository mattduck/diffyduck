package scanner

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
)

// cleanGitEnv returns os.Environ() without any GIT_* variable (GIT_DIR,
// GIT_INDEX_FILE, GIT_OBJECT_DIRECTORY, ...), so test git commands cannot reach
// the project repo when run from a hook.
func cleanGitEnv() []string {
	var env []string
	for _, e := range os.Environ() {
		if strings.HasPrefix(e, "GIT_") {
			continue
		}
		env = append(env, e)
	}
	return env
}

func runGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(cleanGitEnv(),
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com",
		"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com",
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func write(t *testing.T, dir, name, content string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// newRepo makes a repo with one committed file per name in files, returning
// its root with symlinks resolved (macOS's t.TempDir is under a symlink).
func newRepo(t *testing.T, files map[string]string) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	runGit(t, dir, "init", "-q")
	for name, content := range files {
		write(t, dir, name, content)
	}
	runGit(t, dir, "add", "-A")
	runGit(t, dir, "commit", "-q", "-m", "init")
	return dir
}

// scanOnce opens the cache, scans paths (relative to root) with the default
// markers, saves, and returns the matches and the cache for its counters.
func scanOnce(t *testing.T, root string, rels ...string) ([]Match, *RepoCache) {
	t.Helper()
	c, err := OpenRepoCache(root)
	if err != nil {
		t.Fatal(err)
	}
	paths := make([]string, len(rels))
	for i, r := range rels {
		paths[i] = filepath.Join(root, r)
	}
	ms, err := c.ScanFiles(paths, DefaultMarkers())
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Save(); err != nil {
		t.Fatal(err)
	}
	want, err := ScanFilesMarkers(paths, DefaultMarkers())
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(ms, want) {
		t.Fatalf("cached scan differs from uncached:\n got %v\nwant %v", ms, want)
	}
	return ms, c
}

func messages(ms []Match) []string {
	var out []string
	for _, m := range ms {
		out = append(out, m.Message)
	}
	return out
}

func TestRepoCache_CleanFilesHit(t *testing.T) {
	root := newRepo(t, map[string]string{
		"a.go":  "// TODO: ABC-123 one\n",
		"b.py":  "x = 1\n",
		"c.txt": "TODO not scanned\n",
	})
	_, c := scanOnce(t, root, "a.go", "b.py", "c.txt")
	if c.hits != 0 || c.reads != 2 {
		t.Fatalf("first run: hits=%d reads=%d, want 0/2", c.hits, c.reads)
	}
	ms, c := scanOnce(t, root, "a.go", "b.py", "c.txt")
	if c.hits != 2 || c.reads != 0 {
		t.Fatalf("second run: hits=%d reads=%d, want 2/0", c.hits, c.reads)
	}
	if got := messages(ms); !reflect.DeepEqual(got, []string{"one"}) || ms[0].Ticket != "ABC-123" {
		t.Fatalf("messages = %v, ticket = %q", got, ms[0].Ticket)
	}
}

func TestRepoCache_ModifiedUntrackedAndStagedReRead(t *testing.T) {
	root := newRepo(t, map[string]string{"a.go": "// TODO: old\n", "b.go": "// TODO: b\n"})
	scanOnce(t, root, "a.go", "b.go")

	write(t, root, "a.go", "// TODO: new\n")        // modified, unstaged
	write(t, root, "u.go", "// FIXME: untracked\n") // untracked
	ms, c := scanOnce(t, root, "a.go", "b.go", "u.go")
	if c.hits != 1 || c.reads != 2 {
		t.Fatalf("hits=%d reads=%d, want 1/2", c.hits, c.reads)
	}
	if got := messages(ms); !reflect.DeepEqual(got, []string{"new", "b", "untracked"}) {
		t.Fatalf("messages = %v", got)
	}

	// Staged: the index SHA is the new blob and the file is clean, so the result
	// is cached under it and the next run hits.
	runGit(t, root, "add", "a.go")
	scanOnce(t, root, "a.go")
	ms, c = scanOnce(t, root, "a.go")
	if c.hits != 1 || messages(ms)[0] != "new" {
		t.Fatalf("staged: hits=%d messages=%v", c.hits, messages(ms))
	}
}

func TestRepoCache_FlaggedFilesAlwaysRead(t *testing.T) {
	root := newRepo(t, map[string]string{"au.go": "// TODO: au old\n", "sw.go": "// TODO: sw old\n"})
	scanOnce(t, root, "au.go", "sw.go")
	runGit(t, root, "update-index", "--assume-unchanged", "au.go")
	runGit(t, root, "update-index", "--skip-worktree", "sw.go")
	// git diff does not report these, so only the flags keep the cache honest.
	write(t, root, "au.go", "// TODO: au new\n")
	write(t, root, "sw.go", "// TODO: sw new\n")
	ms, c := scanOnce(t, root, "au.go", "sw.go")
	if c.hits != 0 || c.reads != 2 {
		t.Fatalf("hits=%d reads=%d, want 0/2", c.hits, c.reads)
	}
	if got := messages(ms); !reflect.DeepEqual(got, []string{"au new", "sw new"}) {
		t.Fatalf("messages = %v", got)
	}
}

func TestRepoCache_SymlinkAlwaysRead(t *testing.T) {
	root := newRepo(t, map[string]string{"target.go": "// TODO: v1\n"})
	if err := os.Symlink("target.go", filepath.Join(root, "link.go")); err != nil {
		t.Fatal(err)
	}
	runGit(t, root, "add", "link.go")
	runGit(t, root, "commit", "-q", "-m", "link")
	scanOnce(t, root, "link.go")
	// The link's blob is unchanged, but what it points at is not.
	write(t, root, "target.go", "// TODO: v2\n")
	ms, c := scanOnce(t, root, "link.go")
	if c.hits != 0 || messages(ms)[0] != "v2" {
		t.Fatalf("hits=%d messages=%v", c.hits, messages(ms))
	}
}

func TestRepoCache_SameBlobDifferentExtension(t *testing.T) {
	// Same content, so the same blob SHA; "#" is a comment in .py but not .go.
	root := newRepo(t, map[string]string{"a.py": "# TODO: hash\n"})
	scanOnce(t, root, "a.py")
	runGit(t, root, "mv", "a.py", "a.go")
	ms, c := scanOnce(t, root, "a.go")
	if c.hits != 0 || len(ms) != 0 {
		t.Fatalf("hits=%d matches=%v, want a miss and no matches", c.hits, ms)
	}
}

func TestRepoCache_MarkerSetsKeptApart(t *testing.T) {
	root := newRepo(t, map[string]string{"a.go": "// RPT feat(x): y\n// TODO: z\n"})
	scanOnce(t, root, "a.go")
	c, err := OpenRepoCache(root)
	if err != nil {
		t.Fatal(err)
	}
	vs, err := c.ScanFilesRPT([]string{filepath.Join(root, "a.go")})
	if err != nil {
		t.Fatal(err)
	}
	if c.hits != 0 || len(vs) != 1 || vs[0].Code != "x" {
		t.Fatalf("hits=%d violations=%v", c.hits, vs)
	}
}

func TestRepoCache_VersionMismatchDiscardsFile(t *testing.T) {
	root := newRepo(t, map[string]string{"a.go": "// TODO: real\n"})
	_, c := scanOnce(t, root, "a.go")

	// Rewrite the file under another version with a fake result for a.go.
	raw, err := os.ReadFile(c.path)
	if err != nil {
		t.Fatal(err)
	}
	var d cacheData
	if err := json.Unmarshal(raw, &d); err != nil {
		t.Fatal(err)
	}
	for _, set := range d.Sets {
		for _, e := range set {
			e.Matches = []cachedMatch{{Line: 1, Keyword: "TODO", Message: "fake"}}
		}
	}
	writeCache := func(version int) {
		d.Version = version
		raw, _ := json.Marshal(d)
		if err := os.WriteFile(c.path, raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// Same version: the fake is served, proving the file is read.
	writeCache(markerCacheVersion)
	c2, _ := OpenRepoCache(root)
	ms, _ := c2.ScanFiles([]string{filepath.Join(root, "a.go")}, DefaultMarkers())
	if messages(ms)[0] != "fake" {
		t.Fatalf("same version: messages=%v, want the cached fake", messages(ms))
	}

	writeCache(markerCacheVersion + 1)
	ms, c3 := scanOnce(t, root, "a.go")
	if c3.hits != 0 || messages(ms)[0] != "real" {
		t.Fatalf("other version: hits=%d messages=%v", c3.hits, messages(ms))
	}
}

func TestRepoCache_PrunesOldEntries(t *testing.T) {
	root := newRepo(t, map[string]string{"a.go": "// TODO: a\n", "b.go": "// TODO: b\n"})
	_, c := scanOnce(t, root, "a.go", "b.go")
	set := c.data.Sets[markerSetKey(DefaultMarkers())]
	if len(set) != 2 {
		t.Fatalf("entries = %d, want 2", len(set))
	}
	for k, e := range set {
		if strings.HasSuffix(k, shaOf(t, root, "a.go")) {
			e.Seen = c.today - markerCacheTTLDays - 1
		}
	}
	c.changed = true
	if err := c.Save(); err != nil {
		t.Fatal(err)
	}
	c2, _ := OpenRepoCache(root)
	if got := len(c2.data.Sets[markerSetKey(DefaultMarkers())]); got != 1 {
		t.Fatalf("entries after prune = %d, want 1", got)
	}
}

func shaOf(t *testing.T, root, rel string) string {
	t.Helper()
	c, err := OpenRepoCache(root)
	if err != nil {
		t.Fatal(err)
	}
	return c.index[rel].sha
}

func TestRepoCache_ConcurrentWriters(t *testing.T) {
	files := map[string]string{}
	var rels []string
	for i := range 50 {
		name := filepath.Join("d", string(rune('a'+i%26))+strings.Repeat("x", i/26)+".go")
		files[name] = "// TODO: " + name + "\n"
		rels = append(rels, name)
	}
	root := newRepo(t, files)
	probe, err := OpenRepoCache(root)
	if err != nil {
		t.Fatal(err)
	}
	// A reader running alongside the writers must only ever see a whole file:
	// a writer that truncated and rewrote the file in place would show it
	// empty or partial.
	stop := make(chan struct{})
	readerDone := make(chan struct{})
	go func() {
		defer close(readerDone)
		for {
			select {
			case <-stop:
				return
			default:
			}
			raw, err := os.ReadFile(probe.path)
			if err != nil {
				continue
			}
			var d cacheData
			if err := json.Unmarshal(raw, &d); err != nil {
				t.Errorf("reader saw a partial cache file (%d bytes): %v", len(raw), err)
				return
			}
		}
	}()
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c, err := OpenRepoCache(root)
			if err != nil {
				t.Error(err)
				return
			}
			paths := make([]string, len(rels))
			for i, r := range rels {
				paths[i] = filepath.Join(root, r)
			}
			if _, err := c.ScanFiles(paths, DefaultMarkers()); err != nil {
				t.Error(err)
			}
			if err := c.Save(); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	close(stop)
	<-readerDone
	ms, c := scanOnce(t, root, rels...)
	if c.hits != len(rels) || len(ms) != len(rels) {
		t.Fatalf("after concurrent writers: hits=%d matches=%d, want %d", c.hits, len(ms), len(rels))
	}
	tmps, _ := filepath.Glob(filepath.Join(filepath.Dir(c.path), "*.tmp"))
	if len(tmps) != 0 {
		t.Fatalf("leftover temp files: %v", tmps)
	}
}

func TestRepoCache_SharedAcrossWorktrees(t *testing.T) {
	root := newRepo(t, map[string]string{"a.go": "// TODO: a\n"})
	scanOnce(t, root, "a.go")
	wt := filepath.Join(filepath.Dir(root), filepath.Base(root)+"-wt")
	runGit(t, root, "worktree", "add", "-q", wt)
	t.Cleanup(func() { os.RemoveAll(wt) })
	_, c := scanOnce(t, wt, "a.go")
	if c.hits != 1 {
		t.Fatalf("worktree: hits=%d, want 1 from the main checkout's entry", c.hits)
	}
}

func TestRepoCache_ConflictedFileRead(t *testing.T) {
	root := newRepo(t, map[string]string{"a.go": "// TODO: base\n"})
	runGit(t, root, "checkout", "-q", "-b", "other")
	write(t, root, "a.go", "// TODO: other\n")
	runGit(t, root, "commit", "-q", "-am", "other")
	runGit(t, root, "checkout", "-q", "-")
	write(t, root, "a.go", "// TODO: main\n")
	runGit(t, root, "commit", "-q", "-am", "main")
	cmd := exec.Command("git", "merge", "-q", "other")
	cmd.Dir = root
	cmd.Env = append(cleanGitEnv(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	_ = cmd.Run() // conflicts, exit 1
	_, c := scanOnce(t, root, "a.go")
	if f, ok := c.index["a.go"]; !ok || f.sha != "" || f.cacheable {
		t.Fatalf("a.go index entry = %+v (present %v), want an unmerged entry", f, ok)
	}
	if c.hits != 0 || c.reads != 1 {
		t.Fatalf("hits=%d reads=%d, want 0/1", c.hits, c.reads)
	}
}

func TestRepoCache_NilScansWithoutCache(t *testing.T) {
	dir := t.TempDir()
	p := write(t, dir, "a.go", "// TODO: x\n")
	c, err := OpenRepoCache(dir)
	if err == nil {
		t.Skip("temp dir is inside a git work tree")
	}
	ms, err := c.ScanFiles([]string{p}, DefaultMarkers())
	if err != nil || len(ms) != 1 {
		t.Fatalf("ms=%v err=%v", ms, err)
	}
	if err := c.Save(); err != nil {
		t.Fatal(err)
	}
}

// pinnedScannerSource is markerCacheVersion and the SHA-256 of scanner.go and
// languages.go. If this test fails you changed the scanning code: if the
// change can alter what any file scans to, bump markerCacheVersion; either way,
// update the pinned hash.
const pinnedScannerSource = "3:43f8ef5e806cc13e15bef51f61adce255b3465091909ea4102f8767a2b7273f1"

func TestMarkerCacheVersionPinned(t *testing.T) {
	h := sha256.New()
	for _, f := range []string{"scanner.go", "languages.go"} {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		// Hash the committed (LF) form, so a CRLF checkout still matches.
		h.Write(bytes.ReplaceAll(raw, []byte("\r\n"), []byte("\n")))
	}
	got := fmt.Sprintf("%d:%s", markerCacheVersion, hex.EncodeToString(h.Sum(nil)))
	if got != pinnedScannerSource {
		t.Fatalf("scanner source changed (version %d): got %q, pinned %q.\n"+
			"If the change can alter scan results, bump markerCacheVersion; then update pinnedScannerSource.",
			markerCacheVersion, got, pinnedScannerSource)
	}
}

func TestScanFilesMarkers_ParallelKeepsOrderAndFirstError(t *testing.T) {
	dir := t.TempDir()
	var paths []string
	var want []string
	for i := range 200 {
		name := fmt.Sprintf("f%03d.go", i)
		paths = append(paths, write(t, dir, name, "// TODO: "+name+"\n"))
		want = append(want, name)
	}
	ms, err := ScanFilesMarkers(paths, DefaultMarkers())
	if err != nil {
		t.Fatal(err)
	}
	if got := messages(ms); !reflect.DeepEqual(got, want) {
		t.Fatalf("order not preserved: %v", got[:5])
	}

	// A missing file is skipped, so the failures are unreadable files.
	if os.Geteuid() == 0 {
		t.Skip("root can read a mode-000 file")
	}
	bad := append([]string{}, paths...)
	for i, name := range map[int]string{150: "unreadable-b.go", 40: "unreadable-a.go"} {
		bad[i] = write(t, dir, name, "// TODO\n")
		if err := os.Chmod(bad[i], 0); err != nil {
			t.Fatal(err)
		}
	}
	_, err = ScanFilesMarkers(bad, DefaultMarkers())
	if err == nil || !strings.Contains(err.Error(), "unreadable-a.go") {
		t.Fatalf("err = %v, want the earliest unreadable file", err)
	}
}

func TestRepoCache_DiffRelativeConfig(t *testing.T) {
	root := newRepo(t, map[string]string{"src/a.go": "// TODO: old\n"})
	runGit(t, root, "config", "diff.relative", "true")
	src := filepath.Join(root, "src")
	scan := func() []Match {
		t.Helper()
		c, err := OpenRepoCache(src)
		if err != nil {
			t.Fatal(err)
		}
		ms, err := c.ScanFiles([]string{filepath.Join(src, "a.go")}, DefaultMarkers())
		if err != nil {
			t.Fatal(err)
		}
		if err := c.Save(); err != nil {
			t.Fatal(err)
		}
		return ms
	}
	scan()
	write(t, root, "src/a.go", "// TODO: new\n")
	if got := messages(scan()); !reflect.DeepEqual(got, []string{"new"}) {
		t.Fatalf("messages = %v, want the unstaged edit", got)
	}
}

func TestRepoCache_ContentNotMatchingBlobNotStored(t *testing.T) {
	root := newRepo(t, map[string]string{"a.go": "// TODO: committed\n"})
	p := filepath.Join(root, "a.go")
	// The file is clean when git runs, then edited before it is read.
	c, err := OpenRepoCache(root)
	if err != nil {
		t.Fatal(err)
	}
	write(t, root, "a.go", "// TODO: edited\n")
	ms, err := c.ScanFiles([]string{p}, DefaultMarkers())
	if err != nil || !reflect.DeepEqual(messages(ms), []string{"edited"}) {
		t.Fatalf("ms=%v err=%v", messages(ms), err)
	}
	if err := c.Save(); err != nil {
		t.Fatal(err)
	}
	// Back to the committed content: the edit must not have been stored under
	// the committed blob.
	write(t, root, "a.go", "// TODO: committed\n")
	ms, c = scanOnce(t, root, "a.go")
	if c.hits != 0 || c.reads != 1 || !reflect.DeepEqual(messages(ms), []string{"committed"}) {
		t.Fatalf("hits=%d reads=%d messages=%v", c.hits, c.reads, messages(ms))
	}
}

func TestRepoCache_ConvertedCheckoutNotStored(t *testing.T) {
	root := newRepo(t, map[string]string{
		".gitattributes": "*.go text eol=crlf\n",
		"a.go":           "// TODO: x\n",
	})
	if err := os.Remove(filepath.Join(root, "a.go")); err != nil {
		t.Fatal(err)
	}
	runGit(t, root, "checkout", "--", "a.go") // written with CRLF; the blob has LF
	scanOnce(t, root, "a.go")
	_, c := scanOnce(t, root, "a.go")
	if c.hits != 0 || c.reads != 1 {
		t.Fatalf("hits=%d reads=%d, want the converted file read every time", c.hits, c.reads)
	}
}

func TestRepoCache_DotDotAfterSymlinkNotLookedUp(t *testing.T) {
	root := newRepo(t, map[string]string{
		"target.go":           "// nothing\n",
		"nested/target.go":    "// TODO: nested\n",
		"nested/deep/keep.go": "\n",
	})
	if err := os.Symlink(filepath.Join("nested", "deep"), filepath.Join(root, "alias")); err != nil {
		t.Fatal(err)
	}
	scanOnce(t, root, "target.go") // caches the root file's empty result
	c, err := OpenRepoCache(root)
	if err != nil {
		t.Fatal(err)
	}
	// alias/.. is nested on disk, so this names nested/target.go.
	ms, err := c.ScanFiles([]string{root + "/alias/../target.go"}, DefaultMarkers())
	if err != nil || c.hits != 0 || !reflect.DeepEqual(messages(ms), []string{"nested"}) {
		t.Fatalf("hits=%d messages=%v err=%v", c.hits, messages(ms), err)
	}
}

func TestRepoCache_NullEntriesIgnored(t *testing.T) {
	root := newRepo(t, map[string]string{"a.go": "// TODO: a\n"})
	_, c := scanOnce(t, root, "a.go")
	raw := fmt.Sprintf(`{"version":%d,"sets":{"x":{"go:abc":null},"y":null}}`, markerCacheVersion)
	if err := os.WriteFile(c.path, []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}
	ms, _ := scanOnce(t, root, "a.go")
	if !reflect.DeepEqual(messages(ms), []string{"a"}) {
		t.Fatalf("messages = %v", messages(ms))
	}
}

func TestRepoCache_NonUTF8MessageNotStored(t *testing.T) {
	root := newRepo(t, map[string]string{"a.py": "# TODO: caf\xe9\n"})
	scanOnce(t, root, "a.py")
	ms, c := scanOnce(t, root, "a.py")
	if c.hits != 0 || c.reads != 1 || messages(ms)[0] != "caf\xe9" {
		t.Fatalf("hits=%d reads=%d messages=%q", c.hits, c.reads, messages(ms))
	}
}

func TestRepoCache_GitlinkReplacedByFileRead(t *testing.T) {
	root := newRepo(t, map[string]string{"a.go": "\n"})
	runGit(t, root, "update-index", "--add", "--cacheinfo", "160000,"+shaOf(t, root, "a.go")+",module.go")
	write(t, root, "module.go", "// TODO: replaced\n")
	ms, _ := scanOnce(t, root, "module.go")
	if !reflect.DeepEqual(messages(ms), []string{"replaced"}) {
		t.Fatalf("messages = %v", messages(ms))
	}
}

func TestMarkerSetKey_Unambiguous(t *testing.T) {
	two := []Marker{{Keyword: "TODO"}, {Keyword: "FIXME"}}
	one := []Marker{{Keyword: "TODO", Suppress: ",FIXME/false/"}}
	if markerSetKey(two) == markerSetKey(one) {
		t.Fatalf("distinct marker sets share key %q", markerSetKey(one))
	}
}

func TestRepoCache_FileIsPrivate(t *testing.T) {
	root := newRepo(t, map[string]string{"a.go": "// TODO: private\n"})
	_, c := scanOnce(t, root, "a.go")
	info, err := os.Stat(c.path)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("cache mode %o, want 600", perm)
	}
}

// git -C "" stays in the current directory, so OpenRepoCache("") must not
// follow an inherited GIT_DIR/GIT_WORK_TREE to another checkout's cache.
func TestOpenRepoCacheEmptyDirIgnoresInheritedGitDir(t *testing.T) {
	cwdRepo := newRepo(t, map[string]string{"a.go": "package a\n"})
	other := newRepo(t, map[string]string{"b.go": "package b\n"})
	t.Chdir(cwdRepo)
	t.Setenv("GIT_DIR", filepath.Join(other, ".git"))
	t.Setenv("GIT_WORK_TREE", other)
	c, err := OpenRepoCache("")
	if err != nil {
		t.Fatal(err)
	}
	if c.root != cwdRepo {
		t.Errorf("root = %q, want the current directory's repo %q", c.root, cwdRepo)
	}
}
