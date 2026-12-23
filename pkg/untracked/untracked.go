// Package untracked decides which untracked files dfd shows. Dependency and
// cache directories are left out by name, and a new directory over a size
// limit is collapsed, each into one Skipped entry the caller must show, so
// nothing disappears without a line naming it. dfd status and dfd diff --all
// share it.
package untracked

import (
	"fmt"
	"path"
	"sort"
	"strconv"
	"strings"

	"github.com/mattduck/diffyduck/pkg/gitls"
)

const (
	DefaultMaxFiles = 500
	DefaultMaxMB    = 20
)

// DefaultDirs are the dependency and cache directories always skipped.
// Ambiguous names (vendor, build, dist, target) are left out: they can hold
// source, and the limits catch them when they are large.
var DefaultDirs = []string{
	"node_modules", ".venv", "venv", "__pycache__", ".tox",
	".mypy_cache", ".pytest_cache", ".ruff_cache",
}

// Policy says which untracked files to leave out. The zero value keeps
// everything.
type Policy struct {
	// Dirs are the directories to skip, as path.Match patterns. One without a
	// slash matches a directory of that name at any depth; one with a slash
	// matches the directory's path from the repo root.
	Dirs []string
	// MaxFiles and MaxBytes are the most a directory holding no tracked files
	// may hold before it is collapsed. 0 is no limit.
	MaxFiles int
	MaxBytes int64
}

// New returns the default policy with extra directory patterns and the given
// limits (0 or less is no limit).
func New(extraDirs []string, maxFiles, maxMB int) (Policy, error) {
	p := Policy{
		Dirs:     append([]string{}, DefaultDirs...),
		MaxFiles: max(maxFiles, 0),
		MaxBytes: int64(max(maxMB, 0)) << 20,
	}
	for _, d := range extraDirs {
		if _, err := path.Match(d, ""); err != nil {
			return Policy{}, fmt.Errorf("bad directory pattern %q: %w", d, err)
		}
		if strings.Trim(d, "/") == "" {
			return Policy{}, fmt.Errorf("empty directory pattern %q", d)
		}
		p.Dirs = append(p.Dirs, d)
	}
	return p, nil
}

// Skipped is a directory whose untracked files were left out.
type Skipped struct {
	Dir   string // repo-relative, no trailing slash
	Files int
	Bytes int64 // set when the directory's size, not its file count, is why
}

// Notice returns the line that tells the user about s, such as
// "node_modules/ (6,000 untracked files skipped)".
func (s Skipped) Notice() string {
	files := "files"
	if s.Files == 1 {
		files = "file"
	}
	size := ""
	if s.Bytes > 0 {
		size = fmt.Sprintf(", %s MB", thousands(int((s.Bytes+1<<19)>>20)))
	}
	return fmt.Sprintf("%s (%s untracked %s skipped%s)", gitls.Printable(s.Dir+"/"), thousands(s.Files), files, size)
}

func thousands(n int) string {
	s := strconv.Itoa(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

// Listing is the outcome of Apply: the files to show and what was left out.
type Listing struct {
	Files   []string
	Skipped []Skipped // sorted by directory
}

// Repo is what Apply may need to know about the repo. Each function is called
// only when the answer matters.
type Repo struct {
	// Size returns the size in bytes of a file.
	Size func(file string) int64
	// Tracked returns the paths in the index. A directory holding one is
	// never collapsed for its size.
	Tracked func() ([]string, error)
	// Base returns the paths tracked by the revision being compared with, if
	// there is one. A file it holds counts as tracked: leaving it out would
	// show it as deleted.
	Base func() ([]string, error)
}

// Apply splits files, the untracked paths git listed (repo-relative, a nested
// repository as a path ending in "/"), into those to show and those skipped.
func (p Policy) Apply(files []string, repo Repo) (Listing, error) {
	var base map[string]bool
	loadBase := func() (map[string]bool, error) {
		if base != nil || repo.Base == nil {
			return base, nil
		}
		paths, err := repo.Base()
		if err != nil {
			return nil, err
		}
		base = make(map[string]bool, len(paths))
		for _, f := range paths {
			base[f] = true
		}
		return base, nil
	}

	// inBase reports whether the base holds f, once loaded. git lists a nested
	// repository as "lib/" when untracked, and as "lib" in a tree.
	inBase := func(f string) bool { return base[strings.TrimSuffix(f, "/")] }

	matched := map[string]bool{} // matchDir's answers
	named := map[string]int{}    // directory skipped by name -> files under it
	dirOf := make([]string, len(files))
	for i, f := range files {
		dir := p.namedDir(f, matched)
		if dir == "" {
			continue
		}
		if _, err := loadBase(); err != nil {
			return Listing{}, err
		}
		if !inBase(f) {
			dirOf[i] = dir
			named[dir]++
		}
	}
	skipped := make([]Skipped, 0, len(named))
	for d, n := range named {
		skipped = append(skipped, Skipped{Dir: d, Files: n})
	}

	over, err := p.collapse(files, dirOf, repo, loadBase, inBase)
	if err != nil {
		return Listing{}, err
	}
	skipped = append(skipped, over...)
	sort.Slice(skipped, func(i, j int) bool { return skipped[i].Dir < skipped[j].Dir })

	var keep []string
	for i, f := range files {
		if dirOf[i] == "" {
			keep = append(keep, f)
		}
	}
	return Listing{Files: keep, Skipped: skipped}, nil
}

// namedDir returns the outermost directory of file that matches p.Dirs, or "".
// seen caches the answer for each directory.
func (p Policy) namedDir(file string, seen map[string]bool) string {
	for i := 0; i < len(file); i++ {
		if file[i] != '/' {
			continue
		}
		dir := file[:i]
		match, ok := seen[dir]
		if !ok {
			match = p.matchDir(dir)
			seen[dir] = match
		}
		if match {
			return dir
		}
	}
	return ""
}

func (p Policy) matchDir(dir string) bool {
	name := path.Base(dir)
	for _, pat := range p.Dirs {
		target := name
		pat = strings.TrimRight(pat, "/")
		if strings.Contains(pat, "/") {
			target = dir
			pat = strings.TrimPrefix(strings.TrimPrefix(pat, "./"), "/")
		}
		if ok, _ := path.Match(pat, target); ok {
			return true
		}
	}
	return false
}

// usage is what a directory holds.
type usage struct {
	files int
	bytes int64
}

func (u *usage) add(v usage) { u.files += v.files; u.bytes += v.bytes }

func (p Policy) exceeded(u usage) bool {
	return p.MaxFiles > 0 && u.files > p.MaxFiles || p.MaxBytes > 0 && u.bytes > p.MaxBytes
}

func (p Policy) anyExceeded(dirs map[string]*usage) bool {
	for _, u := range dirs {
		if p.exceeded(*u) {
			return true
		}
	}
	return false
}

// collapse finds the directories over the limits among the files not yet
// assigned a directory in dirOf, and assigns theirs. It works from the deepest
// directory up, and a collapsed directory doesn't count towards its parent,
// so one large folder doesn't hide its siblings. When what remains of the
// parent is over the limit too, the parent stands for both.
func (p Policy) collapse(files, dirOf []string, repo Repo, loadBase func() (map[string]bool, error), inBase func(string) bool) ([]Skipped, error) {
	if p.MaxFiles <= 0 && p.MaxBytes <= 0 {
		return nil, nil
	}
	total := map[string]*usage{} // everything under a directory
	direct := map[string]int{}   // files directly in it
	for i, f := range files {
		if dirOf[i] != "" {
			continue
		}
		direct[parent(f)]++
		eachDir(f, func(d string) { addTo(total, d, usage{files: 1}) })
	}

	// Most repos stop at one of the two checks below, having listed no
	// tracked files.
	var tracked map[string]bool // directories that aren't new
	load := func() error {
		if tracked != nil {
			return nil
		}
		base, err := loadBase()
		if err != nil {
			return err
		}
		index, err := repo.Tracked()
		if err != nil {
			return err
		}
		tracked = map[string]bool{}
		mark := func(d string) { tracked[d] = true }
		for _, f := range index {
			eachDir(f, mark)
		}
		for f := range base {
			eachDir(f, mark)
		}
		return nil
	}
	if p.anyExceeded(total) {
		if err := load(); err != nil {
			return nil, err
		}
	}

	size := make([]int64, len(files))
	if p.MaxBytes > 0 {
		for i, f := range files {
			if dirOf[i] != "" || parent(f) == "" {
				continue
			}
			// The files under a directory that its own file count collapses
			// needn't be sized.
			certain := false
			if tracked != nil && p.MaxFiles > 0 {
				eachDir(f, func(d string) {
					certain = certain || direct[d] > p.MaxFiles && !tracked[d]
				})
			}
			if !certain {
				size[i] = repo.Size(f)
				eachDir(f, func(d string) { addTo(total, d, usage{bytes: size[i]}) })
			}
		}
		if p.anyExceeded(total) {
			if err := load(); err != nil {
				return nil, err
			}
		}
	}
	if tracked == nil {
		return nil, nil
	}

	left := map[string]*usage{} // what a directory holds outside collapsed ones
	dirs := make([]string, 0, len(total))
	for d := range total {
		dirs = append(dirs, d)
	}
	for i, f := range files {
		if dirOf[i] == "" && !inBase(f) {
			addTo(left, parent(f), usage{1, size[i]})
		}
	}
	sort.Slice(dirs, func(i, j int) bool { // deepest first
		return strings.Count(dirs[i], "/") > strings.Count(dirs[j], "/")
	})
	collapsed := map[string]bool{}
	for _, d := range dirs {
		u := left[d]
		if u == nil {
			continue
		}
		if !tracked[d] && p.exceeded(*u) {
			collapsed[d] = true
			continue
		}
		addTo(left, parent(d), *u)
	}

	found := map[string]*usage{}
	for i, f := range files {
		if dirOf[i] != "" || inBase(f) {
			continue
		}
		outermost := ""
		eachDir(f, func(d string) {
			if collapsed[d] {
				outermost = d // eachDir goes from the deepest up
			}
		})
		if outermost != "" {
			dirOf[i] = outermost
			addTo(found, outermost, usage{1, size[i]})
		}
	}
	var out []Skipped
	for d, u := range found {
		s := Skipped{Dir: d, Files: u.files}
		if p.MaxFiles <= 0 || u.files <= p.MaxFiles {
			s.Bytes = u.bytes
		}
		out = append(out, s)
	}
	return out, nil
}

func addTo(m map[string]*usage, dir string, v usage) {
	u := m[dir]
	if u == nil {
		u = &usage{}
		m[dir] = u
	}
	u.add(v)
}

// parent returns the directory holding p, or "" for the repo root. A nested
// repository ("lib/") is held by itself.
func parent(p string) string {
	i := strings.LastIndexByte(p, '/')
	if i < 0 {
		return ""
	}
	return p[:i]
}

// eachDir calls fn for each directory above file, from the deepest up,
// without the repo root.
func eachDir(file string, fn func(dir string)) {
	for d := parent(file); d != ""; d = parent(d) {
		fn(d)
	}
}
