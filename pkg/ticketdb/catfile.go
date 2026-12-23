package ticketdb

import (
	"bytes"
	"encoding/hex"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"

	"github.com/mattduck/diffyduck/pkg/gitcat"
)

// startCatFile starts `git cat-file --batch` in the store's directory. A read
// of the store makes every object request through one, so it starts one git
// process however many rounds it needs.
func (s *Store) startCatFile() (*gitcat.Process, error) {
	return gitcat.Start(s.gitCmd("cat-file", "--batch"))
}

// parseTree parses a raw tree object, as cat-file --batch prints it, into a
// name -> object SHA map: records of "<mode> <name>\0<hash bytes>", where the
// hash is hashLen bytes. Every entry is listed, whatever its type, as
// `git ls-tree` would.
func parseTree(data []byte, hashLen int) (map[string]string, error) {
	entries := make(map[string]string)
	for len(data) > 0 {
		sp := bytes.IndexByte(data, ' ')
		if sp < 0 {
			return nil, errors.New("malformed tree entry")
		}
		data = data[sp+1:]
		nul := bytes.IndexByte(data, 0)
		if nul < 0 || len(data) < nul+1+hashLen {
			return nil, errors.New("malformed tree entry")
		}
		name := string(data[:nul])
		entries[name] = hex.EncodeToString(data[nul+1 : nul+1+hashLen])
		data = data[nul+1+hashLen:]
	}
	return entries, nil
}

// openRead resolves the comments ref and finds the common git dir with one
// `git rev-parse`, while a cat-file --batch process starts beside it. It
// returns treeSHA "" (and no process) when the ref doesn't exist. The caller
// must close the process.
func (s *Store) openRead() (treeSHA, commonDir string, cf *gitcat.Process, err error) {
	var (
		wg     sync.WaitGroup
		cfErr  error
		cfOpen *gitcat.Process
	)
	wg.Add(1)
	go func() {
		defer wg.Done()
		cfOpen, cfErr = s.startCatFile()
	}()
	treeSHA, commonDir, err = s.resolveRefAndCommonDir()
	wg.Wait()
	if err != nil || treeSHA == "" {
		cfOpen.Close()
		return "", "", nil, err
	}
	if cfErr != nil {
		return "", "", nil, cfErr
	}
	return treeSHA, commonDir, cfOpen, nil
}

// resolveRefAndCommonDir is resolveRef that also returns the repository's
// common git dir (shared by its worktrees), from the same `git rev-parse`:
// `--git-common-dir` prints the dir on the first line and `--verify --quiet`
// the ref's SHA on the second. A missing ref exits non-zero with empty
// stderr, exactly as in resolveRef (see isMissingRef). The write path keeps using resolveRef.
func (s *Store) resolveRefAndCommonDir() (treeSHA, commonDir string, err error) {
	cmd := s.gitCmd("rev-parse", "--git-common-dir", "--verify", "--quiet", RefPath)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if isMissingRef(err, stderr.Len()) {
			return "", "", nil
		}
		return "", "", fmt.Errorf("resolving %s: %s: %w", RefPath, strings.TrimSpace(stderr.String()), err)
	}
	// The SHA is the last line; everything before it is the dir, which may
	// itself contain a newline.
	out := strings.TrimSuffix(stdout.String(), "\n")
	nl := strings.LastIndexByte(out, '\n')
	if nl < 0 {
		return "", "", fmt.Errorf("resolving %s: unexpected rev-parse output %q", RefPath, stdout.String())
	}
	commonDir = out[:nl]
	sha := strings.TrimSpace(out[nl+1:])
	if !filepath.IsAbs(commonDir) {
		// Relative to the directory git ran in.
		base := cmd.Dir
		if base == "" {
			base = "."
		}
		if abs, err := filepath.Abs(filepath.Join(base, commonDir)); err == nil {
			commonDir = abs
		} else {
			commonDir = ""
		}
	}
	return sha, commonDir, nil
}

// readStats counts where a read's comment blobs came from, for tests.
type readStats struct {
	hits, reads int
}

// readComments reads the comment index (when withIndex) and the given comment
// IDs from one resolved tree. With withIndex, ids is ignored and every ID the
// index lists is read. IDs absent from the data tree are skipped, as are blobs
// that are missing or don't parse.
//
// Everything goes through one cat-file --batch process: the index blob and
// the data tree in one round, then the comment blobs the local cache
// (blobCache) doesn't hold in a second. A store with no ref reads as empty.
func (s *Store) readComments(ids []string, withIndex bool) ([]*Comment, readStats, error) {
	var st readStats
	treeSHA, commonDir, cf, err := s.openRead()
	if err != nil || treeSHA == "" {
		return nil, st, err
	}
	defer cf.Close()

	names := []string{treeSHA + ":data"}
	if withIndex {
		names = append(names, treeSHA+":index")
	}
	objs, err := cf.Get(names)
	if err != nil {
		return nil, st, err
	}
	dataObj := objs[0]
	if dataObj.Missing || dataObj.Type != "tree" {
		return nil, st, fmt.Errorf("listing data entries from tree %s: no data tree", treeSHA)
	}
	entries, err := parseTree(dataObj.Data, len(dataObj.SHA)/2)
	if err != nil {
		return nil, st, fmt.Errorf("listing data entries from tree %s: %w", treeSHA, err)
	}
	if withIndex {
		idxObj := objs[1]
		if idxObj.Missing || idxObj.Type != "blob" {
			return nil, st, fmt.Errorf("reading index from tree %s: no index blob", treeSHA)
		}
		ids = ParseIndex(string(idxObj.Data)).All()
	}

	cache := loadBlobCache(commonDir)
	contents := make(map[string][]byte)
	var misses []string
	found := false
	for _, id := range ids {
		sha, ok := entries[id]
		if !ok {
			continue
		}
		found = true
		if _, done := contents[sha]; done {
			continue
		}
		// A hit is not checked against `git replace`: the tree still names
		// this SHA and the cached bytes still hash to it, so a replace ref
		// over a comment blob is seen only by a cold read. Accepted, as on
		// blobCache: nothing replaces comment blobs.
		if data, ok := cache.get(sha); ok {
			contents[sha] = data
			st.hits++
			continue
		}
		contents[sha] = nil
		misses = append(misses, sha)
	}
	if len(misses) > 0 {
		st.reads = len(misses)
		objs, err := cf.Get(misses)
		if err != nil {
			return nil, st, err
		}
		for i, obj := range objs {
			if obj.Missing || obj.Type != "blob" {
				delete(contents, misses[i])
				continue
			}
			contents[misses[i]] = obj.Data
			cache.put(misses[i], obj.Data)
		}
	}
	_ = cache.save()
	if !found {
		// No requested ID is in the store: nil, as before the cache, rather
		// than an empty slice.
		return nil, st, nil
	}

	result := make([]*Comment, 0, len(ids))
	for _, id := range ids {
		sha, ok := entries[id]
		if !ok {
			continue
		}
		data, ok := contents[sha]
		if !ok {
			continue
		}
		c, err := ParseComment(id, string(data))
		if err != nil {
			continue
		}
		result = append(result, c)
	}
	return result, st, nil
}
