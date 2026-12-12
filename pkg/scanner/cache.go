package scanner

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// markerCacheVersion is written into the marker cache file. A file written
// with a different version is discarded whole. Bump it whenever a change to
// the scanning rules (scanner.go, languages.go) could change what a file
// scans to; TestMarkerCacheVersionPinned fails on any edit to those files
// until its pinned hash is updated, as a prompt to decide.
const markerCacheVersion = 2

// markerCacheTTLDays is how long an entry may go unused before Save prunes it.
// Pruning is by age rather than by the current index, because worktrees share
// the file and one worktree's index says nothing about another's.
const markerCacheTTLDays = 30

// markerCacheFile is the cache's path under the repository's common git dir.
const markerCacheFile = "diffyduck/marker-cache.json"

// RepoCache scans files in a git repository, reusing results for clean tracked
// files keyed by their index blob SHA. Open it with OpenRepoCache, scan with
// ScanFiles, and persist new results with Save.
//
// A file's cached result is used only when git reports the working file as
// unchanged from the index: a regular file at stage 0, absent from `git diff
// --name-only`, and not flagged assume-unchanged or skip-worktree (git does not
// compare those against the working file). Everything else (modified,
// untracked, conflicted, flagged and symlinked files) is read from disk. A
// clean file's result is stored only if the bytes read hash to its index blob,
// so a file edited after git ran, or checked out through a filter, encoding or
// line-ending conversion, is never stored under that blob; nor is a result
// whose text JSON cannot hold byte for byte (invalid UTF-8). A path with a
// ".." after another element is never looked up, since a symlink before the
// ".." makes the lexical repo path differ from the file read. Gitlinks
// (submodules) are skipped unless a regular file has replaced the directory.
//
// The cache is one JSON file in the common git dir, so a repository's
// worktrees share it. Results are keyed by marker set, file extension and
// blob SHA. Writes replace the file atomically; concurrent writers do not
// merge, the last one wins.
//
// A nil *RepoCache is valid: ScanFiles reads every file and Save does nothing.
type RepoCache struct {
	root  string             // repository top level, symlinks resolved
	cwd   string             // working directory, symlinks resolved, for relative paths
	path  string             // cache file path
	index map[string]idxFile // repo-relative path -> index entry
	dirty map[string]bool    // repo-relative paths git reports as modified

	data    cacheData
	today   int64 // days since the Unix epoch
	changed bool  // data differs from the file on disk

	// Counters for tests.
	hits, reads int
}

// idxFile is a file's entry in the git index.
type idxFile struct {
	sha       string
	cacheable bool // regular file, stage 0, no assume-unchanged/skip-worktree
	gitlink   bool
}

// cacheData is the on-disk form of the cache.
type cacheData struct {
	Version int `json:"version"`
	// Sets maps a marker-set key (see markerSetKey) to its entries, keyed by
	// "<extension>:<blob sha>".
	Sets map[string]map[string]*cacheEntry `json:"sets"`
}

// cacheEntry is one file's scan result. A file with no markers is stored as
// just its last-seen day.
type cacheEntry struct {
	Seen    int64         `json:"s"` // day last used, in days since the Unix epoch
	Matches []cachedMatch `json:"m,omitempty"`
}

// cachedMatch is a Match without its File, which comes from the scanned path.
type cachedMatch struct {
	Line    int    `json:"l"`
	Keyword string `json:"k"`
	Type    string `json:"t,omitempty"`
	Scope   string `json:"sc,omitempty"`
	Ticket  string `json:"tk,omitempty"`
	Message string `json:"msg,omitempty"`
}

// OpenRepoCache prepares a marker cache for the git repository containing dir.
// It runs three git commands concurrently (rev-parse, ls-files -s -v, and
// diff --name-only) and loads the cache file; a missing, unreadable or
// other-version cache file starts empty. It returns an error only if git
// fails, e.g. when dir is not in a work tree.
//
// Git runs with -C dir and without inherited GIT_DIR, GIT_WORK_TREE and
// GIT_INDEX_FILE, so an inherited environment cannot point it at another repo.
func OpenRepoCache(dir string) (*RepoCache, error) {
	var (
		wg                     sync.WaitGroup
		revOut, lsOut, diffOut []byte
		revErr, lsErr, diffErr error
	)
	wg.Add(3)
	go func() {
		defer wg.Done()
		revOut, revErr = gitOutput(dir, "rev-parse", "--show-toplevel", "--git-common-dir")
	}()
	go func() {
		defer wg.Done()
		lsOut, lsErr = gitOutput(dir, "ls-files", "-s", "-v", "-z", "--full-name", "--", ":/")
	}()
	go func() {
		defer wg.Done()
		// --no-relative: diff.relative=true would otherwise print paths relative
		// to dir, which would not match the index's repo-relative paths.
		diffOut, diffErr = gitOutput(dir, "diff", "--name-only", "-z", "--no-relative", "--no-ext-diff", "--ignore-submodules")
	}()
	wg.Wait()
	if err := errors.Join(revErr, lsErr, diffErr); err != nil {
		return nil, err
	}

	lines := strings.Split(strings.TrimRight(string(revOut), "\n"), "\n")
	if len(lines) != 2 {
		return nil, errors.New("git rev-parse: unexpected output")
	}
	root, commonDir := lines[0], lines[1]
	if !filepath.IsAbs(commonDir) {
		commonDir = filepath.Join(dir, commonDir)
	}
	if r, err := filepath.EvalSymlinks(root); err == nil {
		root = r
	}
	cwd, _ := os.Getwd()
	if c, err := filepath.EvalSymlinks(cwd); err == nil {
		cwd = c
	}

	c := &RepoCache{
		root:  root,
		cwd:   cwd,
		path:  filepath.Join(commonDir, markerCacheFile),
		index: parseLsFiles(lsOut),
		dirty: map[string]bool{},
		today: time.Now().Unix() / 86400,
	}
	for _, p := range bytes.Split(diffOut, []byte{0}) {
		if len(p) > 0 {
			c.dirty[string(p)] = true
		}
	}
	c.load()
	return c, nil
}

// gitOutput runs git -C dir with a sanitised environment and returns stdout.
func gitOutput(dir string, args ...string) ([]byte, error) {
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	env := make([]string, 0, len(os.Environ())+1)
	for _, e := range os.Environ() {
		if strings.HasPrefix(e, "GIT_DIR=") || strings.HasPrefix(e, "GIT_WORK_TREE=") || strings.HasPrefix(e, "GIT_INDEX_FILE=") {
			continue
		}
		env = append(env, e)
	}
	cmd.Env = append(env, "GIT_OPTIONAL_LOCKS=0")
	out, err := cmd.Output()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return nil, errors.New("git " + args[0] + ": " + strings.TrimSpace(string(exitErr.Stderr)))
		}
		return nil, err
	}
	return out, nil
}

// parseLsFiles parses `git ls-files -s -v -z` output: records of
// "<tag> <mode> <sha> <stage>\t<path>". The tag is "H" for an ordinary cached
// file, lowercase for assume-unchanged, "S" for skip-worktree.
func parseLsFiles(out []byte) map[string]idxFile {
	idx := map[string]idxFile{}
	for _, rec := range bytes.Split(out, []byte{0}) {
		tab := bytes.IndexByte(rec, '\t')
		if tab < 0 || len(rec) < 2 {
			continue
		}
		fields := strings.Fields(string(rec[2:tab]))
		if len(fields) != 3 {
			continue
		}
		mode, sha, stage := fields[0], fields[1], fields[2]
		path := string(rec[tab+1:])
		if stage != "0" {
			// Conflicted: one entry per stage. Never cacheable.
			idx[path] = idxFile{}
			continue
		}
		idx[path] = idxFile{
			sha:       sha,
			cacheable: rec[0] == 'H' && (mode == "100644" || mode == "100755"),
			gitlink:   mode == "160000",
		}
	}
	return idx
}

// load reads the cache file into c.data, starting empty on any problem.
func (c *RepoCache) load() {
	c.data = cacheData{Version: markerCacheVersion, Sets: map[string]map[string]*cacheEntry{}}
	raw, err := os.ReadFile(c.path)
	if err != nil {
		return
	}
	var d cacheData
	if json.Unmarshal(raw, &d) != nil || d.Version != markerCacheVersion || d.Sets == nil {
		c.changed = true // rewrite the stale file on Save
		return
	}
	// A hand-edited or damaged file can hold null sets or entries; drop them.
	for name, set := range d.Sets {
		for k, e := range set {
			if e == nil {
				delete(set, k)
				c.changed = true
			}
		}
		if set == nil {
			delete(d.Sets, name)
			c.changed = true
		}
	}
	c.data = d
}

// markerSetKey identifies a marker set in the cache, so results for one set
// are never returned for another. Keyword and Suppress are quoted so no
// separator inside them can make two sets encode alike.
func markerSetKey(markers []Marker) string {
	parts := make([]string, len(markers))
	for i, m := range markers {
		parts[i] = strconv.Quote(m.Keyword) + "/" + strconv.FormatBool(m.Strict) + "/" + strconv.Quote(m.Suppress)
	}
	return strings.Join(parts, ",")
}

// relPath returns path relative to the repository root with forward slashes,
// and false if it lies outside the root or has a ".." element after another
// element: cleaning "link/../a.go" to "a.go" is lexical, but the OS resolves
// it through the symlink, so the file read need not be the one at "a.go".
// Leading ".." elements are fine, as cwd has its symlinks resolved.
func (c *RepoCache) relPath(path string) (string, bool) {
	seenName := false
	for _, el := range strings.Split(filepath.ToSlash(path), "/") {
		switch el {
		case "", ".":
		case "..":
			if seenName {
				return "", false
			}
		default:
			seenName = true
		}
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(c.cwd, path)
	}
	rel, err := filepath.Rel(c.root, path)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false
	}
	return filepath.ToSlash(rel), true
}

// ScanFiles scans paths for markers like ScanFilesMarkers, with the same
// output, serving clean tracked files from the cache and recording the results
// of clean files it reads. Gitlinks are skipped. Call Save afterwards to
// persist new results.
func (c *RepoCache) ScanFiles(paths []string, markers []Marker) ([]Match, error) {
	if c == nil {
		return ScanFilesMarkers(paths, markers)
	}
	set := c.data.Sets[markerSetKey(markers)]
	if set == nil {
		set = map[string]*cacheEntry{}
		c.data.Sets[markerSetKey(markers)] = set
	}

	results := make([][]Match, len(paths))
	var jobs []scanJob
	var jobIdx []int     // jobs[i] fills results[jobIdx[i]]
	var jobKeys []string // cache key to store jobs[i]'s result under, or ""
	for i, path := range paths {
		name := filepath.Base(path)
		lang, ok := langForFile(name)
		if !ok {
			continue
		}
		key, sha := "", ""
		if rel, ok := c.relPath(path); ok {
			if f, ok := c.index[rel]; ok {
				if f.gitlink {
					// A submodule's directory is skipped; a regular file that
					// replaced it is read, uncached.
					if info, err := os.Lstat(path); err != nil || !info.Mode().IsRegular() {
						continue
					}
				}
				if f.cacheable && !c.dirty[rel] {
					key = fileExt(name) + ":" + f.sha
					sha = f.sha
				}
			}
		}
		if key != "" {
			if e, ok := set[key]; ok {
				c.hits++
				if e.Seen != c.today {
					e.Seen = c.today
					c.changed = true
				}
				results[i] = e.toMatches(path)
				continue
			}
		}
		jobs = append(jobs, scanJob{path: path, lang: lang, blobSHA: sha})
		jobIdx = append(jobIdx, i)
		jobKeys = append(jobKeys, key)
	}

	c.reads += len(jobs)
	scanned, verified, err := scanJobs(jobs, markers)
	if err != nil {
		return nil, err
	}
	for j, ms := range scanned {
		results[jobIdx[j]] = ms
		if jobKeys[j] != "" && verified[j] && validUTF8(ms) {
			set[jobKeys[j]] = newCacheEntry(ms, c.today)
			c.changed = true
		}
	}

	var out []Match
	for _, ms := range results {
		out = append(out, ms...)
	}
	return out, nil
}

// ScanFilesRPT is ScanFiles for rpt's strict RPT marker, returning violations
// like the package-level ScanFiles.
func (c *RepoCache) ScanFilesRPT(paths []string) ([]Violation, error) {
	ms, err := c.ScanFiles(paths, []Marker{RPTMarker()})
	if err != nil {
		return nil, err
	}
	return toViolations(ms), nil
}

// validUTF8 reports whether every string in ms is valid UTF-8, which JSON
// round-trips unchanged; json.Marshal would replace an invalid byte with U+FFFD,
// so a later hit would differ from reading the file.
func validUTF8(ms []Match) bool {
	for _, m := range ms {
		for _, s := range []string{m.Keyword, m.Type, m.Scope, m.Ticket, m.Message} {
			if !utf8.ValidString(s) {
				return false
			}
		}
	}
	return true
}

func newCacheEntry(ms []Match, today int64) *cacheEntry {
	e := &cacheEntry{Seen: today}
	for _, m := range ms {
		e.Matches = append(e.Matches, cachedMatch{Line: m.Line, Keyword: m.Keyword, Type: m.Type, Scope: m.Scope, Ticket: m.Ticket, Message: m.Message})
	}
	return e
}

func (e *cacheEntry) toMatches(path string) []Match {
	if len(e.Matches) == 0 {
		return nil
	}
	out := make([]Match, len(e.Matches))
	for i, m := range e.Matches {
		out[i] = Match{File: path, Line: m.Line, Keyword: m.Keyword, Type: m.Type, Scope: m.Scope, Ticket: m.Ticket, Message: m.Message}
	}
	return out
}

// Save prunes entries unused for markerCacheTTLDays and writes the cache file
// if anything changed, via a temporary file and a rename so a concurrent reader
// never sees a partial file.
func (c *RepoCache) Save() error {
	if c == nil {
		return nil
	}
	for name, set := range c.data.Sets {
		for k, e := range set {
			if c.today-e.Seen > markerCacheTTLDays {
				delete(set, k)
				c.changed = true
			}
		}
		if len(set) == 0 {
			delete(c.data.Sets, name)
		}
	}
	if !c.changed {
		return nil
	}
	raw, err := json.Marshal(c.data)
	if err != nil {
		return err
	}
	dir := filepath.Dir(c.path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "marker-cache-*.tmp")
	if err != nil {
		return err
	}
	// The file stays 0600, as CreateTemp makes it: it holds marker text from
	// source files, and the comment cache beside it is private too.
	_, werr := tmp.Write(raw)
	cerr := tmp.Close()
	if err := errors.Join(werr, cerr); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	if err := os.Rename(tmp.Name(), c.path); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	c.changed = false
	return nil
}
