package ticketdb

import (
	"bytes"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"hash"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"time"
)

// commentCacheVersion is written into the comment cache file's header. A file
// with any other header is discarded whole. Bump it if the file format
// changes.
const commentCacheVersion = 1

// commentCacheTTLDays is how long an entry may go unused before save prunes
// it. Pruning is by age rather than by the current data tree, because
// worktrees share the file and a comment deleted from the store costs only
// its bytes until it ages out.
const commentCacheTTLDays = 30

// commentCacheFile is the cache's path under the repository's common git dir,
// beside the code-marker cache (pkg/scanner).
const commentCacheFile = "diffyduck/comment-cache"

// blobCache is a local copy of comment blobs keyed by blob SHA, so a read of
// the store sends only blobs it has not seen before to `git cat-file`.
//
// It holds raw blob bytes, not parsed comments: ParseComment runs on a hit
// exactly as on a read from git, so a hit cannot differ from a read. Blobs are
// content-addressed, so an entry is never stale; each entry is also hashed
// against its SHA before use, so a damaged entry is a miss rather than wrong
// data.
//
// A hit ignores `git replace`: a cached blob is returned even if a replace ref
// now substitutes another object for its SHA, which cat-file would honour.
// Nothing replaces comment blobs in practice, so this is accepted rather than
// checked on every read.
//
// The file is "diffyduck-comment-cache <version>\n" followed by one record
// per blob, "<sha> <day last used> <size>\n<bytes>\n". Writes replace it via a
// temporary file and a rename, so a concurrent reader never sees a partial
// file; concurrent writers don't merge, the last one wins. Any problem
// reading it starts an empty cache, and a failed write is ignored: the cache
// only ever saves work.
//
// A nil *blobCache is valid and holds nothing.
//
// Only the read-only paths (AllComments, ReadCommentsBatch) use it. The write
// path, update(), reads the index and data tree from git directly.
type blobCache struct {
	path    string
	entries map[string]*blobCacheEntry
	today   int64 // days since the Unix epoch
	changed bool  // entries differ from the file on disk
}

type blobCacheEntry struct {
	seen     int64
	data     []byte
	verified bool // data has been hashed against its SHA in this process
}

func commentCacheHeader() string {
	return "diffyduck-comment-cache " + strconv.Itoa(commentCacheVersion) + "\n"
}

// loadBlobCache opens the comment cache in commonDir. It returns nil when
// commonDir is empty.
func loadBlobCache(commonDir string) *blobCache {
	if commonDir == "" {
		return nil
	}
	c := &blobCache{
		path:    filepath.Join(commonDir, commentCacheFile),
		entries: map[string]*blobCacheEntry{},
		today:   time.Now().Unix() / 86400,
	}
	raw, err := os.ReadFile(c.path)
	if err != nil {
		return c
	}
	entries, ok := parseBlobCache(raw)
	if !ok {
		c.changed = true // rewrite the stale or damaged file on save
		return c
	}
	c.entries = entries
	return c
}

// parseBlobCache parses the file's contents, reporting false if the header
// is not the current version or any record is malformed.
func parseBlobCache(raw []byte) (map[string]*blobCacheEntry, bool) {
	header := commentCacheHeader()
	if !bytes.HasPrefix(raw, []byte(header)) {
		return nil, false
	}
	data := raw[len(header):]
	entries := map[string]*blobCacheEntry{}
	for len(data) > 0 {
		nl := bytes.IndexByte(data, '\n')
		if nl < 0 {
			return nil, false
		}
		fields := bytes.Fields(data[:nl])
		if len(fields) != 3 {
			return nil, false
		}
		seen, err1 := strconv.ParseInt(string(fields[1]), 10, 64)
		size, err2 := strconv.Atoi(string(fields[2]))
		if err1 != nil || err2 != nil || size < 0 {
			return nil, false
		}
		data = data[nl+1:]
		// size >= len(data), not len(data) < size+1, which overflows for a
		// size near the largest int.
		if size >= len(data) || data[size] != '\n' {
			return nil, false
		}
		entries[string(fields[0])] = &blobCacheEntry{seen: seen, data: data[:size:size]}
		data = data[size+1:]
	}
	return entries, true
}

// get returns the cached bytes of the blob with this SHA. An entry whose bytes
// don't hash to the SHA is dropped and reported as a miss.
func (c *blobCache) get(sha string) ([]byte, bool) {
	if c == nil {
		return nil, false
	}
	e, ok := c.entries[sha]
	if !ok {
		return nil, false
	}
	if !e.verified {
		if blobSHA(sha, e.data) != sha {
			delete(c.entries, sha)
			c.changed = true
			return nil, false
		}
		e.verified = true
	}
	if e.seen != c.today {
		e.seen = c.today
		c.changed = true
	}
	return e.data, true
}

// put stores a blob read from git under its SHA.
func (c *blobCache) put(sha string, data []byte) {
	if c == nil {
		return
	}
	c.entries[sha] = &blobCacheEntry{seen: c.today, data: data, verified: true}
	c.changed = true
}

// blobSHA returns the git object ID of a blob with this content, using the
// hash function the length of sha implies (SHA-1 or SHA-256), or "" for any
// other length.
func blobSHA(sha string, data []byte) string {
	var h hash.Hash
	switch len(sha) {
	case 40:
		h = sha1.New()
	case 64:
		h = sha256.New()
	default:
		return ""
	}
	h.Write([]byte("blob " + strconv.Itoa(len(data)) + "\x00"))
	h.Write(data)
	return hex.EncodeToString(h.Sum(nil))
}

// save prunes entries unused for commentCacheTTLDays and writes the file if
// anything changed.
func (c *blobCache) save() error {
	if c == nil {
		return nil
	}
	for sha, e := range c.entries {
		if c.today-e.seen > commentCacheTTLDays {
			delete(c.entries, sha)
			c.changed = true
		}
	}
	if !c.changed {
		return nil
	}
	shas := make([]string, 0, len(c.entries))
	size := len(commentCacheHeader())
	for sha, e := range c.entries {
		shas = append(shas, sha)
		size += len(sha) + len(e.data) + 32
	}
	sort.Strings(shas)
	buf := make([]byte, 0, size)
	buf = append(buf, commentCacheHeader()...)
	for _, sha := range shas {
		e := c.entries[sha]
		buf = append(buf, sha...)
		buf = append(buf, ' ')
		buf = strconv.AppendInt(buf, e.seen, 10)
		buf = append(buf, ' ')
		buf = strconv.AppendInt(buf, int64(len(e.data)), 10)
		buf = append(buf, '\n')
		buf = append(buf, e.data...)
		buf = append(buf, '\n')
	}

	dir := filepath.Dir(c.path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "comment-cache-*.tmp")
	if err != nil {
		return err
	}
	// The file stays 0600, as CreateTemp makes it: it holds comment bodies,
	// whose loose objects git may have written private under the umask.
	_, werr := tmp.Write(buf)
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
