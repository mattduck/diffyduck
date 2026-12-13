package ticketdb

import (
	"bufio"
	"bytes"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
)

// catFile is one `git cat-file --batch` process, asked for objects in rounds.
// A read of the store makes every object request through one, so it starts
// one git process however many rounds it needs; starting a git process is the
// dominant cost of a small read (around 25-30ms each on macOS).
type catFile struct {
	cmd   *exec.Cmd
	stdin io.WriteCloser
	out   *bufio.Reader
}

// gitObject is one cat-file --batch response. missing is set when git could
// not resolve the name ("missing" or "ambiguous").
type gitObject struct {
	sha     string
	typ     string
	data    []byte
	missing bool
}

// startCatFile starts `git cat-file --batch` in the store's directory.
func (s *Store) startCatFile() (*catFile, error) {
	cmd := s.gitCmd("cat-file", "--batch")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("batch read: %w", err)
	}
	return &catFile{cmd: cmd, stdin: stdin, out: bufio.NewReaderSize(stdout, 64<<10)}, nil
}

// get requests the named objects and returns one response per name, in order.
// Names are written from a goroutine so a request larger than the pipe buffer
// can't deadlock against git's output.
func (c *catFile) get(names []string) ([]gitObject, error) {
	werr := make(chan error, 1)
	go func() {
		var buf bytes.Buffer
		for _, n := range names {
			buf.WriteString(n)
			buf.WriteByte('\n')
		}
		_, err := c.stdin.Write(buf.Bytes())
		werr <- err
	}()

	objs := make([]gitObject, 0, len(names))
	var rerr error
	for range names {
		obj, err := c.readObject()
		if err != nil {
			rerr = err
			break
		}
		objs = append(objs, obj)
	}
	if rerr != nil {
		// Stop git so a blocked writer returns.
		_ = c.cmd.Process.Kill()
		<-werr
		return nil, fmt.Errorf("batch read: %w", rerr)
	}
	if err := <-werr; err != nil {
		return nil, fmt.Errorf("batch read: %w", err)
	}
	return objs, nil
}

// readObject reads one response: "<sha> <type> <size>\n<content>\n", or
// "<name> missing\n" / "<name> ambiguous\n".
func (c *catFile) readObject() (gitObject, error) {
	line, err := c.out.ReadString('\n')
	if err != nil {
		return gitObject{}, err
	}
	header := strings.TrimSuffix(line, "\n")
	if strings.HasSuffix(header, " missing") || strings.HasSuffix(header, " ambiguous") {
		return gitObject{missing: true}, nil
	}
	parts := strings.Fields(header)
	if len(parts) != 3 {
		return gitObject{}, fmt.Errorf("unexpected header %q", header)
	}
	size, err := strconv.Atoi(parts[2])
	if err != nil || size < 0 {
		return gitObject{}, fmt.Errorf("unexpected header %q", header)
	}
	data := make([]byte, size+1)
	if _, err := io.ReadFull(c.out, data); err != nil {
		return gitObject{}, err
	}
	if data[size] != '\n' {
		return gitObject{}, errors.New("object not followed by a newline")
	}
	return gitObject{sha: parts[0], typ: parts[1], data: data[:size:size]}, nil
}

// close ends the process: git exits when its stdin closes.
func (c *catFile) close() {
	if c == nil {
		return
	}
	_ = c.stdin.Close()
	_ = c.cmd.Wait()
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
// returns treeSHA "" (and no catFile) when the ref doesn't exist. The caller
// must close the catFile.
func (s *Store) openRead() (treeSHA, commonDir string, cf *catFile, err error) {
	var (
		wg     sync.WaitGroup
		cfErr  error
		cfOpen *catFile
	)
	wg.Add(1)
	go func() {
		defer wg.Done()
		cfOpen, cfErr = s.startCatFile()
	}()
	treeSHA, commonDir, err = s.resolveRefAndCommonDir()
	wg.Wait()
	if err != nil || treeSHA == "" {
		cfOpen.close()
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
	defer cf.close()

	names := []string{treeSHA + ":data"}
	if withIndex {
		names = append(names, treeSHA+":index")
	}
	objs, err := cf.get(names)
	if err != nil {
		return nil, st, err
	}
	dataObj := objs[0]
	if dataObj.missing || dataObj.typ != "tree" {
		return nil, st, fmt.Errorf("listing data entries from tree %s: no data tree", treeSHA)
	}
	entries, err := parseTree(dataObj.data, len(dataObj.sha)/2)
	if err != nil {
		return nil, st, fmt.Errorf("listing data entries from tree %s: %w", treeSHA, err)
	}
	if withIndex {
		idxObj := objs[1]
		if idxObj.missing || idxObj.typ != "blob" {
			return nil, st, fmt.Errorf("reading index from tree %s: no index blob", treeSHA)
		}
		ids = ParseIndex(string(idxObj.data)).All()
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
		objs, err := cf.get(misses)
		if err != nil {
			return nil, st, err
		}
		for i, obj := range objs {
			if obj.missing || obj.typ != "blob" {
				delete(contents, misses[i])
				continue
			}
			contents[misses[i]] = obj.data
			cache.put(misses[i], obj.data)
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
