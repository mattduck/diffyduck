package ticketdb

import (
	"bytes"
	"errors"
	"fmt"
	"math/rand/v2"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/mattduck/diffyduck/pkg/gitenv"
)

// errCASConflict signals that update-ref rejected our compare-and-swap because
// the ref's current value didn't match the oldSHA we passed. Only this error
// triggers a retry in update(); any other error is fatal.
var errCASConflict = errors.New("comments ref: CAS conflict")

// ErrCommentNotFound is returned by UpdateComment and ReplaceComment when the
// store has no comment with the given ID.
var ErrCommentNotFound = errors.New("comment not found")

// ErrCommentChanged is returned by ReplaceComment when the stored comment is
// no longer the version the caller read: it was resolved, edited or
// rewritten by another writer in the meantime.
var ErrCommentChanged = errors.New("comment changed since it was read")

// newID draws the ID for a comment written without one. A variable so tests
// can force two writes onto the same millisecond.
var newID = NewID

// casRetryHook, when set, is called each time update() retries after a CAS
// conflict. A test seam: it lets a test prove a retry happened.
var casRetryHook func()

// Store handles reading and writing comments to git refs.
//
// Comments are stored in a tree structure under refs/dfd/comments:
//
//	refs/dfd/comments -> tree
//	                      ├── index (blob: file path -> comment IDs)
//	                      └── data/ (subtree)
//	                           ├── <id1> (blob: comment content)
//	                           └── <id2> (blob: comment content)
//
// Writes go through a read-modify-write loop with compare-and-swap on
// update-ref, so concurrent writers from multiple processes (e.g. a TUI
// and a CLI `dfd comment add`) can't clobber each other.
//
// TODO: Future support for remote fetch/merge of the comments ref for collaboration.
type Store struct {
	// dir is the working directory for git commands.
	dir string
}

// NewStore creates a new Store for the given repository directory.
// If dir is empty, uses the current working directory.
func NewStore(dir string) *Store {
	return &Store{dir: dir}
}

// maxUpdateAttempts caps how many times update() retries the read-modify-write
// cycle when CAS fails. Each retry re-reads the ref so a stale read doesn't
// keep failing forever. The bound prevents infinite loops on persistent
// failures (e.g. permission denied) and is generous enough to cover realistic
// contention from multiple writers — well above any sane multi-writer scenario.
const maxUpdateAttempts = 32

// ReadIndex reads the comment index from the git ref.
// Returns an empty index if the ref doesn't exist.
// Returns an error for any other failure (corrupt ref, transient git error,
// missing index blob) — silently treating those as "empty" would clobber every
// other comment on the next WriteComment.
func (s *Store) ReadIndex() (*Index, error) {
	treeSHA, err := s.resolveRef()
	if err != nil {
		return nil, err
	}
	if treeSHA == "" {
		return NewIndex(), nil
	}
	return s.readIndexFromTree(treeSHA)
}

// ReadComment reads a single comment by ID.
func (s *Store) ReadComment(id string) (*Comment, error) {
	data, err := s.readBlob(RefPath + ":data/" + id)
	if err != nil {
		return nil, fmt.Errorf("reading comment %s: %w", id, err)
	}
	return ParseComment(id, data)
}

// ReadComments reads multiple comments by IDs.
func (s *Store) ReadComments(ids []string) ([]*Comment, error) {
	comments := make([]*Comment, 0, len(ids))
	for _, id := range ids {
		c, err := s.ReadComment(id)
		if err != nil {
			// Skip comments that can't be read (may have been deleted).
			continue
		}
		comments = append(comments, c)
	}
	return comments, nil
}

// ReadCommentsBatch reads multiple comments from one resolved tree, through a
// single git cat-file --batch process. Missing or unparseable blobs are
// silently skipped.
//
// Comment blobs are fetched by SHA from the tree's data listing, never by
// "refs/dfd/comments:data/<id>" path, which would make git re-resolve the ref
// and walk the data tree for every line. Blobs held in the local comment
// cache (see blobCache) are not fetched at all.
func (s *Store) ReadCommentsBatch(ids []string) ([]*Comment, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	cs, _, err := s.readComments(ids, false)
	return cs, err
}

// WriteComment writes a comment to the git ref.
// If the comment ID already exists, it is overwritten, and the ID is moved to
// the comment's current file in the index.
// Returns the comment ID.
//
// A comment with no ID gets a new one from NewID. IDs are milliseconds, so
// two writers can draw the same one; the new ID is checked against the store
// under the CAS, and bumped by one until it is free, so a new comment never
// overwrites another.
//
// Concurrent-safe: the read-modify-write happens under CAS on update-ref,
// so racing writers retry instead of stomping each other.
func (s *Store) WriteComment(c *Comment) (string, error) {
	if err := validateFile(c.File); err != nil {
		return "", err
	}
	fresh := c.ID == ""
	if fresh {
		c.ID = newID()
	}

	if c.Anchor == "" {
		c.Anchor = c.Context.ComputeAnchor()
	}

	// Write the comment blob outside the CAS loop. Blobs are content-addressed,
	// so even if update() retries, the same blob SHA pops out — no work wasted,
	// and the inner loop stays minimal. The blob records the ID, so a bumped
	// ID needs its own blob; those are written inside the loop and kept.
	baseID := c.ID
	blobs := make(map[string]string)
	blobFor := func(id string) (string, error) {
		if sha, ok := blobs[id]; ok {
			return sha, nil
		}
		c.ID = id
		sha, err := s.writeBlob(c.Serialize())
		if err != nil {
			return "", fmt.Errorf("writing comment blob: %w", err)
		}
		blobs[id] = sha
		return sha, nil
	}
	if _, err := blobFor(baseID); err != nil {
		// As below: a fresh comment must not keep an ID it never claimed.
		if fresh {
			c.ID = ""
		}
		return "", err
	}

	var written string
	err := s.update(func(idx *Index, dataEntries map[string]string) error {
		id := baseID
		if fresh {
			for {
				if _, taken := dataEntries[id]; !taken && !idx.Contains(id) {
					break
				}
				id = nextID(id)
			}
		}
		sha, err := blobFor(id)
		if err != nil {
			return err
		}
		idx.RemoveID(id)
		idx.Add(c.File, id)
		dataEntries[id] = sha
		written = id
		return nil
	})
	if err != nil {
		// A fresh comment goes back to having no ID, so a retry with the
		// same Comment draws and checks a new one rather than writing over
		// whichever comment owns baseID.
		if fresh {
			c.ID = ""
		} else {
			c.ID = baseID
		}
		return "", err
	}
	c.ID = written
	return written, nil
}

// nextID returns the ID after id: one more millisecond for a numeric ID, so
// bumped IDs stay numeric and sortable.
func nextID(id string) string {
	if n, err := strconv.ParseInt(id, 10, 64); err == nil {
		return strconv.FormatInt(n+1, 10)
	}
	return id + "-1"
}

// validateFile rejects a file path the storage formats can't hold. The index
// and the comment blob are line-based, so a newline in the path would split
// its record and the comment would drop out of the index.
func validateFile(file string) error {
	if strings.ContainsAny(file, "\n\r") {
		return fmt.Errorf("file path %q contains a newline, which the comment store can't record", file)
	}
	return nil
}

// ReadCommentVersion reads a comment and the SHA of its blob, both from the
// same resolved tree. Pass the SHA to ReplaceComment to write the comment back
// only if nobody else has changed it in between.
func (s *Store) ReadCommentVersion(id string) (*Comment, string, error) {
	treeSHA, err := s.resolveRef()
	if err != nil {
		return nil, "", err
	}
	if treeSHA == "" {
		return nil, "", fmt.Errorf("comment %s: %w", id, ErrCommentNotFound)
	}
	entries, err := s.listDataEntriesFromTree(treeSHA)
	if err != nil {
		return nil, "", err
	}
	sha, ok := entries[id]
	if !ok {
		return nil, "", fmt.Errorf("comment %s: %w", id, ErrCommentNotFound)
	}
	data, err := s.readBlob(sha)
	if err != nil {
		return nil, "", fmt.Errorf("reading comment %s: %w", id, err)
	}
	c, err := ParseComment(id, data)
	if err != nil {
		return nil, "", err
	}
	return c, sha, nil
}

// ReplaceComment writes c over the stored comment with the same ID, but only
// while that comment's blob is still baseSHA (from ReadCommentVersion). It
// returns ErrCommentChanged if another writer changed the comment since, and
// ErrCommentNotFound if it was deleted, so a stale copy (an editor buffer, say)
// can't undo a resolve or bring a deleted comment back.
func (s *Store) ReplaceComment(c *Comment, baseSHA string) error {
	if c.ID == "" {
		return fmt.Errorf("ReplaceComment: comment has no ID")
	}
	if err := validateFile(c.File); err != nil {
		return err
	}
	if c.Anchor == "" {
		c.Anchor = c.Context.ComputeAnchor()
	}
	sha, err := s.writeBlob(c.Serialize())
	if err != nil {
		return fmt.Errorf("writing comment blob: %w", err)
	}
	return s.update(func(idx *Index, dataEntries map[string]string) error {
		cur, ok := dataEntries[c.ID]
		if !ok {
			return fmt.Errorf("comment %s: %w", c.ID, ErrCommentNotFound)
		}
		if cur != baseSHA {
			return fmt.Errorf("comment %s: %w", c.ID, ErrCommentChanged)
		}
		idx.RemoveID(c.ID)
		idx.Add(c.File, c.ID)
		dataEntries[c.ID] = sha
		return nil
	})
}

// UpdateComment reads the comment with the given ID, applies fn to it and
// writes the result, all inside one CAS cycle, so a change made by another
// writer between the read and the write is never overwritten: on a conflict
// the cycle re-reads and fn runs again on the newer comment. fn must
// therefore be idempotent, and must not change the comment's ID. Returns the
// comment as written.
//
// The file path is validated only when fn changes it, so a comment stored
// under a path that validateFile would now reject can still be resolved.
func (s *Store) UpdateComment(id string, fn func(*Comment) error) (*Comment, error) {
	var out *Comment
	err := s.update(func(idx *Index, dataEntries map[string]string) error {
		cur, ok := dataEntries[id]
		if !ok {
			return fmt.Errorf("comment %s: %w", id, ErrCommentNotFound)
		}
		data, err := s.readBlob(cur)
		if err != nil {
			return fmt.Errorf("reading comment %s: %w", id, err)
		}
		c, err := ParseComment(id, data)
		if err != nil {
			return fmt.Errorf("parsing comment %s: %w", id, err)
		}
		origFile := c.File
		if err := fn(c); err != nil {
			return err
		}
		if c.ID != id {
			return fmt.Errorf("UpdateComment: comment %s: fn changed the ID to %q", id, c.ID)
		}
		if c.File != origFile {
			if err := validateFile(c.File); err != nil {
				return err
			}
		}
		if c.Anchor == "" {
			c.Anchor = c.Context.ComputeAnchor()
		}
		sha, err := s.writeBlob(c.Serialize())
		if err != nil {
			return fmt.Errorf("writing comment blob: %w", err)
		}
		idx.RemoveID(id)
		idx.Add(c.File, id)
		dataEntries[id] = sha
		out = c
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// DeleteComment removes a comment from the git ref.
func (s *Store) DeleteComment(id string) error {
	return s.DeleteCommentIf(id, nil)
}

// DeleteCommentIf removes a comment from the git ref if check, given the
// stored comment, returns nil. The check and the delete happen in one locked
// cycle, so a change made elsewhere can't land between them. A nil check
// always deletes.
func (s *Store) DeleteCommentIf(id string, check func(*Comment) error) error {
	return s.update(func(idx *Index, dataEntries map[string]string) error {
		cur, ok := dataEntries[id]
		if !ok {
			return fmt.Errorf("comment %s: %w", id, ErrCommentNotFound)
		}
		if check != nil {
			data, err := s.readBlob(cur)
			if err != nil {
				return fmt.Errorf("reading comment %s: %w", id, err)
			}
			c, err := ParseComment(id, data)
			if err != nil {
				return fmt.Errorf("parsing comment %s: %w", id, err)
			}
			if err := check(c); err != nil {
				return err
			}
		}
		// Clear every bucket, not just the comment's current file: an
		// index written before WriteComment moved IDs between buckets can
		// still list it under an old one.
		idx.RemoveID(id)
		delete(dataEntries, id)
		return nil
	})
}

// CommentsForFile returns all comments for a given file path.
func (s *Store) CommentsForFile(filePath string) ([]*Comment, error) {
	idx, err := s.ReadIndex()
	if err != nil {
		return nil, err
	}

	ids := idx.Get(filePath)
	if len(ids) == 0 {
		return nil, nil
	}

	return s.ReadComments(ids)
}

// AllComments returns all comments in the store, read like
// ReadCommentsBatch.
//
// The index and the comment blobs are read from one resolved tree, so a
// concurrent write can't leave the two out of step.
func (s *Store) AllComments() ([]*Comment, error) {
	cs, _, err := s.readComments(nil, true)
	return cs, err
}

// gitCmd creates an exec.Command for git. When the store has a dir, gitenv
// strips the repo-location GIT_* variables so that cmd.Dir is respected even
// inside git hooks (e.g. pre-commit). Without one, the environment is
// inherited untouched, so a GIT_DIR the user set reaches the same repository
// that pkg/git resolved the commit in.
func (s *Store) gitCmd(args ...string) *exec.Cmd {
	cmd := exec.Command("git", args...)
	if s.dir != "" {
		cmd.Dir = s.dir
	}
	cmd.Env = gitenv.For(s.dir)
	return cmd
}

// readBlob reads a blob from git.
func (s *Store) readBlob(ref string) (string, error) {
	cmd := s.gitCmd("cat-file", "blob", ref)

	out, err := cmd.Output()
	if err != nil {
		return "", err
	}

	return string(out), nil
}

// resolveRef returns the SHA the comments ref currently points to, or ""
// if the ref doesn't exist. Errors are returned for any other failure
// (corrupt repo, transient git, permission). Callers MUST treat a non-nil
// error as "I don't know the state" — never as "ref is missing" — otherwise
// they'd build a fresh tree and clobber every existing comment.
//
// Implementation: `git rev-parse --verify --quiet` prints the SHA on success
// and exits 1 with empty stderr when the ref is missing (see isMissingRef).
// Anything else is a real error (e.g. broken repo).
func (s *Store) resolveRef() (string, error) {
	cmd := s.gitCmd("rev-parse", "--verify", "--quiet", RefPath)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	if err != nil {
		if isMissingRef(err, stderr.Len()) {
			return "", nil
		}
		return "", fmt.Errorf("resolving %s: %s: %w", RefPath, strings.TrimSpace(stderr.String()), err)
	}
	return strings.TrimSpace(stdout.String()), nil
}

// isMissingRef reports whether a failed `git rev-parse --verify --quiet`
// means only that the ref doesn't exist. --quiet swallows the "not a valid
// object" message, so a missing ref is exit status 1 with empty stderr. A git
// killed by a signal also exits with empty stderr, but with no status (-1),
// and a git that couldn't start isn't an ExitError at all; both are errors,
// or a populated store would read back as empty.
func isMissingRef(err error, stderrLen int) bool {
	var exitErr *exec.ExitError
	return errors.As(err, &exitErr) && exitErr.ExitCode() == 1 && stderrLen == 0
}

// readIndexFromTree reads the index blob from a specific tree SHA, so the
// caller can read index and data entries from the same point-in-time view.
func (s *Store) readIndexFromTree(treeSHA string) (*Index, error) {
	data, err := s.readBlob(treeSHA + ":index")
	if err != nil {
		return nil, fmt.Errorf("reading index from tree %s: %w", treeSHA, err)
	}
	return ParseIndex(data), nil
}

// listDataEntriesFromTree returns the comment ID -> blob SHA map from a
// specific tree SHA, paired with readIndexFromTree to give a consistent
// snapshot independent of any concurrent ref updates.
//
// --full-tree is load-bearing, not cosmetic. Without it `git ls-tree` applies
// the current working directory's path prefix as an implicit pathspec, so a
// caller running from <repo>/apps/studio would ask for "apps/studio" inside
// the data tree, get no match, and receive an empty listing with exit 0 —
// indistinguishable from "the store is empty". update() would then rebuild
// the tree from that empty map and drop every existing comment. --full-tree
// pins the listing to the tree root regardless of the caller's cwd.
func (s *Store) listDataEntriesFromTree(treeSHA string) (map[string]string, error) {
	cmd := s.gitCmd("ls-tree", "-z", "--full-tree", treeSHA+":data")
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("listing data entries from tree %s: %s: %w", treeSHA, strings.TrimSpace(stderr.String()), err)
	}

	// -z: records are NUL-terminated and names are not quoted, so a name
	// with spaces or unusual bytes comes back as written. Each record is
	// "<mode> <type> <sha>\t<name>"; the name is everything after the tab.
	entries := make(map[string]string)
	for _, rec := range strings.Split(stdout.String(), "\x00") {
		meta, name, ok := strings.Cut(rec, "\t")
		if !ok || name == "" {
			continue
		}
		parts := strings.Fields(meta)
		if len(parts) >= 3 {
			entries[name] = parts[2]
		}
	}

	return entries, nil
}

// update runs a read-modify-write cycle against the comments ref, retrying
// on CAS conflict. The mutate callback receives the index and data-tree
// entries read from the same pinned tree SHA, so the snapshot is internally
// consistent even when other writers are racing.
//
// mutate MUST be idempotent: on a CAS conflict it will be invoked again
// with a freshly-read snapshot, and any work it did against the previous
// snapshot is discarded. Don't perform external side effects (logging
// progress, appending to slices, incrementing counters owned by the caller,
// I/O) inside it — restrict mutations to the supplied idx and dataEntries.
func (s *Store) update(mutate func(*Index, map[string]string) error) error {
	var lastErr error
	for attempt := 0; attempt < maxUpdateAttempts; attempt++ {
		oldSHA, err := s.resolveRef()
		if err != nil {
			return fmt.Errorf("resolving ref: %w", err)
		}

		var idx *Index
		dataEntries := make(map[string]string)
		if oldSHA != "" {
			idx, err = s.readIndexFromTree(oldSHA)
			if err != nil {
				return err
			}
			dataEntries, err = s.listDataEntriesFromTree(oldSHA)
			if err != nil {
				return err
			}
			// Guard against a silently-empty snapshot. The index and the data
			// tree are read from the same pinned tree, so an index listing
			// comments while the data tree reads back empty means the read
			// lied to us (a git invocation misbehaving, not a real state).
			// Rebuilding from that map would write a tree containing only
			// whatever mutate() adds and drop every existing comment, so fail
			// the write instead — a returned error is recoverable, a clobbered
			// ref is not.
			if len(dataEntries) == 0 && len(idx.All()) > 0 {
				return fmt.Errorf("refusing to write %s: index lists %d comment(s) but data tree %s:data read back empty (aborting to avoid clobbering the store)",
					RefPath, len(idx.All()), oldSHA)
			}
		} else {
			idx = NewIndex()
		}

		if err := mutate(idx, dataEntries); err != nil {
			return err
		}

		dataTreeSHA, err := s.buildDataTree(dataEntries)
		if err != nil {
			return fmt.Errorf("building data tree: %w", err)
		}
		indexBlobSHA, err := s.writeBlob(idx.Serialize())
		if err != nil {
			return fmt.Errorf("writing index blob: %w", err)
		}
		rootTreeSHA, err := s.buildRootTree(indexBlobSHA, dataTreeSHA)
		if err != nil {
			return fmt.Errorf("building root tree: %w", err)
		}

		err = s.casUpdateRef(rootTreeSHA, oldSHA, len(dataEntries))
		if err == nil {
			return nil
		}
		// Only CAS conflicts justify a retry — a real failure (disk full,
		// permission, broken repo) would otherwise burn through the entire
		// retry budget before surfacing.
		if !errors.Is(err, errCASConflict) {
			return err
		}
		lastErr = err
		if casRetryHook != nil {
			casRetryHook()
		}

		// Jitter so synchronized retries don't deadlock-march in lockstep.
		// Tiny by design — git's ref lock is held briefly and we want to
		// converge fast under contention.
		time.Sleep(time.Duration(rand.IntN(5)+1) * time.Millisecond)
	}
	return fmt.Errorf("update-ref failed after %d attempts: %w", maxUpdateAttempts, lastErr)
}

// writeBlob writes data to a blob and returns the SHA.
func (s *Store) writeBlob(data string) (string, error) {
	cmd := s.gitCmd("hash-object", "-w", "--stdin")
	cmd.Stdin = strings.NewReader(data)

	out, err := cmd.Output()
	if err != nil {
		return "", err
	}

	return strings.TrimSpace(string(out)), nil
}

// buildDataTree creates a tree object from comment ID -> SHA mappings.
func (s *Store) buildDataTree(entries map[string]string) (string, error) {
	var treeInput bytes.Buffer
	for name, sha := range entries {
		fmt.Fprintf(&treeInput, "100644 blob %s\t%s\n", sha, name)
	}

	cmd := s.gitCmd("mktree")
	cmd.Stdin = &treeInput

	out, err := cmd.Output()
	if err != nil {
		return "", err
	}

	return strings.TrimSpace(string(out)), nil
}

// buildRootTree creates the root tree with index and data subtree.
func (s *Store) buildRootTree(indexSHA, dataSHA string) (string, error) {
	var treeInput bytes.Buffer
	fmt.Fprintf(&treeInput, "100644 blob %s\tindex\n", indexSHA)
	fmt.Fprintf(&treeInput, "040000 tree %s\tdata\n", dataSHA)

	cmd := s.gitCmd("mktree")
	cmd.Stdin = &treeInput

	out, err := cmd.Output()
	if err != nil {
		return "", err
	}

	return strings.TrimSpace(string(out)), nil
}

// casUpdateRef updates the comments ref with a compare-and-swap on its
// current value. oldSHA="" means "ref must not exist" (first-write case).
// Returns errCASConflict if the ref doesn't currently match oldSHA (the
// retry loop in update() catches that and re-reads); any other error is
// a real failure (broken repo, disk full, permission denied) and must
// not trigger a retry.
//
// CAS failures from update-ref are identifiable by their stderr signature:
//   - "cannot lock ref ...: reference already exists" (oldSHA="" but ref exists)
//   - "cannot lock ref ...: is at X but expected Y" (oldSHA mismatch)
//   - "cannot lock ref ...: Unable to create '...lock': File exists" (another
//     process holds the ref lock right now — pure timing contention)
//
// Anything else — non-zero exit without one of those messages — is treated
// as a real error so callers see it immediately instead of burning through
// the retry budget.
func (s *Store) casUpdateRef(newSHA, oldSHA string, dataCount int) error {
	// --create-reflog gives the store an audit trail. Refs outside
	// refs/heads, refs/remotes, refs/notes and HEAD aren't logged by default,
	// so before this every ref update was unrecoverable once git gc reaped the
	// superseded tree. dataCount goes in the message because a sudden drop in
	// entry count is the signature of a clobbering write, and it makes the
	// culprit obvious when reading the log back.
	//
	// The ref points at a tree, not a commit, so `git reflog show` prints
	// nothing (it walks commits). Read it with
	// `cat .git/logs/refs/dfd/comments`, and recover a prior state with
	// `git rev-parse refs/dfd/comments@{N}` — both work on tree-valued refs.
	reason := fmt.Sprintf("ticketdb: write (%d entries)", dataCount)
	cmd := s.gitCmd("update-ref", "--create-reflog", "-m", reason, RefPath, newSHA, oldSHA)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if isCASConflict(msg) {
			return errCASConflict
		}
		return fmt.Errorf("update-ref: %s: %w", msg, err)
	}
	return nil
}

// isCASConflict matches update-ref's stderr for the retryable ref-update
// failures. Conservative on purpose: any unrecognised failure is treated as a
// real error rather than silently retried.
//
// Two kinds of failure are retryable:
//
//  1. The compare-and-swap was rejected because the ref moved out from under us
//     ("reference already exists" when we expected no ref, or "…but expected…"
//     when the old SHA no longer matches). Re-reading and rebuilding converges.
//
//  2. update-ref couldn't acquire the ref lock because another process held it
//     at that instant ("Unable to create '…lock': File exists"). This is pure
//     timing contention between processes — the exact "multiple agents in
//     different terminals" case — and jittered retry lets the loser take the
//     lock next. We match on "File exists" specifically rather than any "cannot
//     lock ref" so a permission-denied or stale-lock failure stays fatal
//     instead of silently burning the whole retry budget.
func isCASConflict(stderr string) bool {
	if strings.Contains(stderr, "reference already exists") ||
		strings.Contains(stderr, "but expected") {
		return true
	}
	return strings.Contains(stderr, "cannot lock ref") &&
		strings.Contains(stderr, "File exists")
}

// ReachableCommits returns the set of commit SHAs reachable from ref.
// Uses a single git rev-list call for efficiency.
func (s *Store) ReachableCommits(ref string) (map[string]bool, error) {
	cmd := s.gitCmd("rev-list", ref)
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("rev-list %s: %w", ref, err)
	}

	result := make(map[string]bool)
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if line != "" {
			result[line] = true
		}
	}
	return result, nil
}

// CurrentBranch returns the current branch name.
// Returns "HEAD" if in detached HEAD state.
func (s *Store) CurrentBranch() (string, error) {
	cmd := s.gitCmd("symbolic-ref", "--short", "HEAD")
	out, err := cmd.Output()
	if err != nil {
		return "HEAD", nil
	}
	return strings.TrimSpace(string(out)), nil
}

// Clear removes all comments by deleting the ref. Deleting a ref that
// doesn't exist succeeds, so any failure (a held ref lock, a read-only ref
// directory) means the comments are still there and is returned. A symbolic
// ref is deleted itself (--no-deref), never the ref it points at.
func (s *Store) Clear() error {
	cmd := s.gitCmd("update-ref", "--no-deref", "-d", RefPath)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("deleting %s: %s: %w", RefPath, strings.TrimSpace(stderr.String()), err)
	}
	return nil
}
