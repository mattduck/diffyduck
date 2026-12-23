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

	// batchWait is how long a read waits for its turn before it runs git show
	// instead. A read takes about a millisecond, unless git has to download
	// the object (a partial clone), which mustn't hold up other files.
	batchWait = 100 * time.Millisecond
)

// blobReader reads files through one `git cat-file --batch` process, started
// by the first read and kept while reads keep coming. Concurrent reads take
// turns. The zero value is ready to use.
//
// It answers only what cat-file and git show are sure to agree on: a file
// (not a submodule or a directory) that exists and is not huge. git show
// answers the rest, so its errors stay what they were.
type blobReader struct {
	// mu guards turn and proc, and is never held while waiting for git, so
	// that Close can kill a process that is stuck.
	mu   sync.Mutex
	turn chan struct{}   // holds an entry while a goroutine has its turn
	proc *gitcat.Process // nil when not running; only changed in a turn

	// The rest is only used in a turn.
	lastUse  time.Time
	idle     *time.Timer
	idleTime time.Duration // batchIdle if zero

	// indexPath is the index file, found on the first read from it, and
	// index what it was before proc started. git reads the index once per
	// process, so proc can't be asked about a newer one.
	indexPath string
	index     os.FileInfo
}

// takeTurn waits up to wait for the turn to use the process. If it returns
// true, endTurn must be called.
func (b *blobReader) takeTurn(wait time.Duration) bool {
	b.mu.Lock()
	if b.turn == nil {
		b.turn = make(chan struct{}, 1)
	}
	b.mu.Unlock()
	select {
	case b.turn <- struct{}{}:
		return true
	default:
	}
	if wait <= 0 {
		return false
	}
	timeout := time.NewTimer(wait)
	defer timeout.Stop()
	select {
	case b.turn <- struct{}{}:
		return true
	case <-timeout.C:
		return false
	}
}

func (b *blobReader) endTurn() { <-b.turn }

// setProc changes proc and returns the one before.
func (b *blobReader) setProc(proc *gitcat.Process) *gitcat.Process {
	b.mu.Lock()
	defer b.mu.Unlock()
	was := b.proc
	b.proc = proc
	return was
}

// readBlob returns the content of path at ref (the index if empty), or false
// if git show must be asked.
func (g *RealGit) readBlob(ref, path string) ([]byte, bool) {
	name := ref + ":" + path
	if strings.ContainsAny(name, "\n\r\x00") {
		return nil, false // not a name cat-file can read from a line
	}
	b := &g.blobs
	if !b.takeTurn(batchWait) {
		return nil, false
	}
	defer b.endTurn()

	if ref == "" && !g.refreshIndex() {
		return nil, false
	}
	if b.proc == nil {
		proc, err := gitcat.Start(g.command("cat-file", "--batch"))
		if err != nil {
			return nil, false
		}
		b.setProc(proc)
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
		b.idle = time.AfterFunc(b.idleAfter(), b.stopIfIdle)
	} else {
		b.idle.Reset(b.idleAfter())
	}
	if obj.Missing || obj.Type != "blob" {
		return nil, false
	}
	return obj.Data, true
}

// refreshIndex stops the batch process if the index has changed since before
// it started. It reports whether the index can be read through a process.
// It must be called in a turn.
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

// stop ends the batch process, if it is running. It must be called in a turn.
func (b *blobReader) stop() {
	b.setProc(nil).Close()
}

func (b *blobReader) idleAfter() time.Duration {
	if b.idleTime > 0 {
		return b.idleTime
	}
	return batchIdle
}

// stopIfIdle ends the batch process unless it has been used since the timer
// was set, in which case the timer has been set again.
func (b *blobReader) stopIfIdle() {
	if !b.takeTurn(0) {
		return // in use, and that read sets the timer again
	}
	defer b.endTurn()
	if time.Since(b.lastUse) >= b.idleAfter() {
		b.stop()
	}
}

// Close ends the process that file content is read through, without waiting
// for a read that is using it: that one runs git show instead. A later read
// starts a new process.
func (g *RealGit) Close() {
	b := &g.blobs
	if b.takeTurn(0) {
		defer b.endTurn()
		if b.idle != nil {
			b.idle.Stop()
		}
		b.stop()
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.proc != nil {
		b.proc.Kill() // the read using it, or the next one, cleans up
	}
}
