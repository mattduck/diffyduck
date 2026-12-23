package git

import (
	"os"
	"strings"
	"sync"
	"time"

	"github.com/mattduck/diffyduck/pkg/gitcat"
)

const (
	// maxBatchBlob is the largest file read through the batch process. The
	// callers that read many files stop at 1MB (diff.MaxContentBytes), so a
	// larger one is left to git show, which they can stop.
	maxBatchBlob = 4 << 20

	// batchIdle is how long the batch process is kept with nothing to read.
	// git holds on to its caches and pack files until it exits.
	batchIdle = 5 * time.Second
)

// blobReader reads files through one `git cat-file --batch` process, started
// by the first read and kept while reads keep coming. Concurrent reads take
// turns. The zero value is ready to use.
//
// It answers only what cat-file and git show are sure to agree on: a file
// (not a submodule or a directory) that exists and is not huge. git show
// answers the rest, so its errors stay what they were.
type blobReader struct {
	mu      sync.Mutex
	proc    *gitcat.Process // nil when not running
	lastUse time.Time
	idle    *time.Timer

	// indexPath is the index file, found on the first read from it, and
	// index what it was before proc started. git reads the index once per
	// process, so proc can't be asked about a newer one.
	indexPath string
	index     os.FileInfo
}

// readBlob returns the content of path at ref (the index if empty), or false
// if git show must be asked.
func (g *RealGit) readBlob(ref, path string) ([]byte, bool) {
	name := ref + ":" + path
	if strings.ContainsAny(name, "\n\r\x00") {
		return nil, false // not a name cat-file can read from a line
	}
	b := &g.blobs
	b.mu.Lock()
	defer b.mu.Unlock()

	if ref == "" && !g.refreshIndex() {
		return nil, false
	}
	if b.proc == nil {
		proc, err := gitcat.Start(g.command("cat-file", "--batch"))
		if err != nil {
			return nil, false
		}
		b.proc = proc
	}
	obj, err := b.proc.GetLimited(name, maxBatchBlob)
	if err != nil {
		// Too large, or git has gone (killed, or it failed on an object).
		// The next read starts another.
		b.stop()
		return nil, false
	}
	b.lastUse = time.Now()
	if b.idle == nil {
		b.idle = time.AfterFunc(batchIdle, b.stopIfIdle)
	} else {
		b.idle.Reset(batchIdle)
	}
	if obj.Missing || obj.Type != "blob" {
		return nil, false
	}
	return obj.Data, true
}

// refreshIndex stops the batch process if the index has changed since before
// it started. It reports whether the index can be read through a process.
// blobs.mu must be held.
func (g *RealGit) refreshIndex() bool {
	b := &g.blobs
	if b.indexPath == "" {
		path, err := g.indexPath()
		if err != nil {
			return false
		}
		b.indexPath = path
	}
	now, err := os.Stat(b.indexPath)
	if err != nil {
		return false
	}
	// git replaces the index by renaming a new file over it.
	if b.index == nil || !os.SameFile(b.index, now) || b.index.Size() != now.Size() || !b.index.ModTime().Equal(now.ModTime()) {
		b.stop()
		b.index = now
	}
	return true
}

// stop ends the batch process, if it is running. mu must be held.
func (b *blobReader) stop() {
	b.proc.Close()
	b.proc = nil
}

// stopIfIdle ends the batch process unless it has been used since the timer
// was set, in which case the timer has been set again.
func (b *blobReader) stopIfIdle() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if time.Since(b.lastUse) >= batchIdle {
		b.stop()
	}
}

// Close ends the process that file content is read through. A later read
// starts it again.
func (g *RealGit) Close() {
	g.blobs.mu.Lock()
	defer g.blobs.mu.Unlock()
	if g.blobs.idle != nil {
		g.blobs.idle.Stop()
	}
	g.blobs.stop()
}
