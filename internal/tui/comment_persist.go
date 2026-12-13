package tui

import (
	"errors"
	"fmt"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/mattduck/diffyduck/pkg/sidebyside"
	"github.com/mattduck/diffyduck/pkg/ticketdb"
)

// cleanFilePath strips the a/ or b/ prefix from diff file paths.
// Diff format uses "a/path" for old and "b/path" for new, but we want
// clean paths for storage so comments are portable across diff views.
func cleanFilePath(path string) string {
	// git quotes a header path under core.quotePath ("b/caf\303\251.go"),
	// and the store keys comments by the real name.
	path = unquoteDiffPath(path)
	if strings.HasPrefix(path, "a/") {
		return strings.TrimPrefix(path, "a/")
	}
	if strings.HasPrefix(path, "b/") {
		return strings.TrimPrefix(path, "b/")
	}
	return path
}

// storeCommentsLoad tracks the read of allStoreComments that runs after first
// paint. While pending, allStoreComments stays nil and in-TUI mutations are
// queued in ops, then replayed over the result: the read may have resolved
// the ref before a mutation's write landed, and replaying an upsert or a
// remove that the read already saw is harmless.
type storeCommentsLoad struct {
	pending bool
	failed  bool             // the read errored: the count is unknown, not zero
	gen     uint64           // bumped by reloadComments so an older result is dropped
	ops     []storeCommentOp // mutations made while pending, in order
}

// storeCommentOp is one queued mutation of allStoreComments: an upsert when
// upsert is set, otherwise a removal of removeID.
type storeCommentOp struct {
	upsert   *ticketdb.Comment
	removeID string
}

// startStoreCommentsLoad marks allStoreComments for loading after first paint.
// An empty index needs no read, so it's settled here. Requires
// loadCommentIndex to have been called first.
func (m *Model) startStoreCommentsLoad() {
	if m.commentStore == nil || m.commentIndex == nil || m.allStoreComments != nil {
		return
	}
	if len(m.commentIndex.All()) == 0 {
		m.allStoreComments = []*ticketdb.Comment{}
		m.recomputeCommentCounts()
		return
	}
	m.storeCommentsLoad.pending = true
}

// loadStoreCommentsCmd returns the command that reads every comment in the
// index, or nil when no load is pending.
func (m Model) loadStoreCommentsCmd() tea.Cmd {
	if !m.storeCommentsLoad.pending || m.commentStore == nil || m.commentIndex == nil {
		return nil
	}
	store := m.commentStore
	ids := m.commentIndex.All()
	gen := m.storeCommentsLoad.gen
	return func() tea.Msg {
		all, err := store.ReadCommentsBatch(ids)
		return StoreCommentsLoadedMsg{Comments: all, Err: err, Gen: gen}
	}
}

// applyStoreCommentsLoaded installs the result of loadStoreCommentsCmd,
// replays mutations made while it ran, and recounts. A result from before a
// reloadComments is dropped: the reload read the store itself.
func (m *Model) applyStoreCommentsLoaded(msg StoreCommentsLoadedMsg) {
	if !m.storeCommentsLoad.pending || msg.Gen != m.storeCommentsLoad.gen {
		return
	}
	ops := m.storeCommentsLoad.ops
	m.storeCommentsLoad.pending = false
	m.storeCommentsLoad.ops = nil
	if msg.Err != nil {
		m.allStoreComments = []*ticketdb.Comment{} // don't retry on error
		m.storeCommentsLoad.failed = true
	} else if msg.Comments == nil {
		m.allStoreComments = []*ticketdb.Comment{}
	} else {
		m.allStoreComments = msg.Comments
	}
	for _, op := range ops {
		if op.upsert != nil {
			m.upsertStoreComment(op.upsert)
		} else {
			m.removeStoreComment(op.removeID)
		}
	}
	m.recomputeCommentCounts()
}

// loadAllStoreComments fetches every comment from the store synchronously and
// caches them for the top-bar count. Startup uses the async path instead
// (startStoreCommentsLoad); this serves reloadComments. Call recomputeCommentCounts after this (and
// after any mutation or filter change) to update the cached totals.
// Requires loadCommentIndex to have been called first (reuses the cached index
// to avoid a redundant git call).
func (m *Model) loadAllStoreComments() {
	if m.commentStore == nil || m.commentIndex == nil {
		return
	}
	if m.allStoreComments != nil {
		return // already loaded
	}
	ids := m.commentIndex.All()
	if len(ids) == 0 {
		m.allStoreComments = []*ticketdb.Comment{}
		m.recomputeCommentCounts()
		return
	}
	all, err := m.commentStore.ReadCommentsBatch(ids)
	if err != nil {
		m.allStoreComments = []*ticketdb.Comment{} // don't retry on error
		m.storeCommentsLoad.failed = true
		return
	}
	m.allStoreComments = all
	m.recomputeCommentCounts()
}

// recomputeCommentCounts recalculates cachedUnresolved and cachedResolved
// from allStoreComments, respecting the current branch filter.
func (m *Model) recomputeCommentCounts() {
	var unresolved, resolved int
	for _, c := range m.allStoreComments {
		if c.IsStandalone() {
			continue
		}
		if !m.isCommentIncluded(c) {
			continue
		}
		if c.Resolved {
			resolved++
		} else {
			unresolved++
		}
	}
	m.cachedUnresolved = unresolved
	m.cachedResolved = resolved
}

// upsertStoreComment updates or appends a comment in allStoreComments.
// While the startup load is pending, the change is queued and replayed over
// its result.
func (m *Model) upsertStoreComment(c *ticketdb.Comment) {
	if m.storeCommentsLoad.pending {
		m.storeCommentsLoad.ops = append(m.storeCommentsLoad.ops, storeCommentOp{upsert: c})
		return
	}
	for i, sc := range m.allStoreComments {
		if sc.ID == c.ID {
			m.allStoreComments[i] = c
			return
		}
	}
	m.allStoreComments = append(m.allStoreComments, c)
}

// removeStoreComment removes a comment from allStoreComments by ID.
// While the startup load is pending, the change is queued as for upsertStoreComment.
func (m *Model) removeStoreComment(id string) {
	if m.storeCommentsLoad.pending {
		m.storeCommentsLoad.ops = append(m.storeCommentsLoad.ops, storeCommentOp{removeID: id})
		return
	}
	for i, sc := range m.allStoreComments {
		if sc.ID == id {
			m.allStoreComments = append(m.allStoreComments[:i], m.allStoreComments[i+1:]...)
			return
		}
	}
}

// loadCommentIndex loads the comment index from the git store.
// The index is cheap (one git cat-file call for a small text blob) and maps
// file paths to comment IDs. It's loaded once and kept in memory.
func (m *Model) loadCommentIndex() {
	if m.commentStore == nil {
		return
	}

	// Cache the current branch for display-time comment filtering.
	// Set unconditionally (before the index guard) so the branch filter
	// works even when the index hasn't been created yet.
	if m.currentBranch == "" {
		if branch, err := m.commentStore.CurrentBranch(); err == nil && branch != "" {
			m.currentBranch = branch
		}
	}

	if m.commentIndex != nil {
		return
	}

	// First load: warn if detached HEAD means branch filtering is inactive.
	if m.currentBranch == "" {
		m.statusMessage = "Comments: showing all branches (detached HEAD)"
		m.statusMessageTime = time.Now()
	}
	idx, err := m.commentStore.ReadIndex()
	if err != nil {
		// The count is unknown, not zero: say so in the status bar and the
		// comment stats rather than showing a number.
		m.storeCommentsLoad.failed = true
		m.setStatusError(fmt.Sprintf("Comments: couldn't read the comment index: %v", err))
		return
	}
	m.commentIndex = idx
}

// matchCommentsForFiles batch-fetches and matches persisted comments for the
// given file range. Files with no Pairs (skeletons) are silently skipped.
// Uses the cached index to determine which comments are relevant, and
// loadedCommentIDs to avoid re-fetching on fold/unfold cycles. An ID is
// marked loaded only once its anchor matches a line (or it has no stored
// comment), so a comment that doesn't match one file (say, the wrong
// commit's version of it) is tried again when another file comes in.
//
// A match on the line's text alone is provisional (provisionalComments): the
// comment is shown there, once, but not marked loaded, so a later anchor
// match on another file (its own revision) moves it there.
// Returns the number of newly matched comments.
func (m *Model) matchCommentsForFiles(startIdx, endIdx int) int {
	if m.commentStore == nil || m.commentIndex == nil {
		return 0
	}

	// Collect comment IDs we need, grouped by file index
	type fileMapping struct {
		fileIdx int
		ids     []string
	}
	var mappings []fileMapping
	var idsToFetch []string

	for i := startIdx; i < endIdx && i < len(m.files); i++ {
		f := m.files[i]
		if len(f.Pairs) == 0 {
			continue
		}

		// Check both new and old paths against the index
		paths := []string{cleanFilePath(f.NewPath)}
		if f.OldPath != "" && f.OldPath != f.NewPath {
			paths = append(paths, cleanFilePath(f.OldPath))
		}

		var relevantIDs []string
		seen := make(map[string]bool)
		for _, path := range paths {
			for _, id := range m.commentIndex.Get(path) {
				if !seen[id] && !m.loadedCommentIDs[id] {
					seen[id] = true
					relevantIDs = append(relevantIDs, id)
				}
			}
		}

		if len(relevantIDs) > 0 {
			idsToFetch = append(idsToFetch, relevantIDs...)
			mappings = append(mappings, fileMapping{fileIdx: i, ids: relevantIDs})
		}
	}

	if len(idsToFetch) == 0 {
		return 0
	}

	// Batch-fetch all needed comments in one git call
	fetched, err := m.commentStore.ReadCommentsBatch(idsToFetch)
	if err != nil {
		return 0
	}

	// Build lookup by ID. An ID the index lists but the store has no
	// comment for is marked loaded now: no later file can match it.
	commentByID := make(map[string]*ticketdb.Comment, len(fetched))
	for _, c := range fetched {
		commentByID[c.ID] = c
	}
	for _, id := range idsToFetch {
		if _, ok := commentByID[id]; !ok {
			m.loadedCommentIDs[id] = true
		}
	}

	// Match comments to file positions. Matched IDs are marked loaded after
	// the loop, so every file in this range that holds the line by its
	// anchor shows it. Text-only matches wait until every anchor match is
	// known: a comment with one isn't shown by its text anywhere.
	type textMatch struct {
		key commentKey
		c   *ticketdb.Comment
	}
	loaded := 0
	exact := make(map[string]bool)
	var textOnly []textMatch
	for _, mapping := range mappings {
		file := m.files[mapping.fileIdx]
		fileLines := getFileLinesForMatching(file)
		if len(fileLines) == 0 {
			continue
		}

		for _, id := range mapping.ids {
			c, ok := commentByID[id]
			if !ok || !m.fileHoldsCommentPath(mapping.fileIdx, c.File) {
				// A comment tdb edit has moved to another file since the
				// index was read belongs to that file only.
				continue
			}

			result := findCommentPositionInFile(c, file, fileLines)
			if !result.Found {
				continue
			}

			key := commentKey{
				fileIndex:  mapping.fileIdx,
				newLineNum: result.Line,
			}
			if !result.Exact {
				textOnly = append(textOnly, textMatch{key, c})
				continue
			}
			if m.provisionalComments[id] {
				// Shown by its text on another file until now: move it.
				m.removeCommentEverywhere(id)
				delete(m.provisionalComments, id)
			}
			m.appendCommentToThread(key, c)
			exact[id] = true
			loaded++
		}
	}
	for id := range exact {
		m.loadedCommentIDs[id] = true
	}
	for _, tm := range textOnly {
		id := tm.c.ID
		if exact[id] || m.provisionalComments[id] || m.commentShown(id) {
			continue // never shown twice (a comment saved here is shown, not loaded)
		}
		m.appendCommentToThread(tm.key, tm.c)
		m.provisionalComments[id] = true
		loaded++
	}

	return loaded
}

// loadPersistedComments loads the index and matches all ticketdb.
// This is the all-at-once path used in tests and single-commit mode.
func (m *Model) loadPersistedComments() int {
	m.loadCommentIndex()
	return m.matchCommentsForFiles(0, len(m.files))
}

// reloadComments clears cached comment state and re-reads everything from the
// git store. This picks up external changes (e.g. comments resolved via CLI).
func (m *Model) reloadComments() int {
	if m.commentStore == nil {
		return 0
	}
	m.commentIndex = nil
	m.comments = make(map[commentKey][]*ticketdb.Comment)
	m.loadedCommentIDs = make(map[string]bool)
	m.provisionalComments = make(map[string]bool)
	m.allStoreComments = nil // force re-fetch from store
	// The synchronous read below supersedes any pending startup load and
	// already holds the mutations queued for it, so drop both.
	m.storeCommentsLoad = storeCommentsLoad{gen: m.storeCommentsLoad.gen + 1}
	m.loadCommentIndex()
	m.loadAllStoreComments()
	// Keep collapsedComments — user's UI toggle state shouldn't reset.
	return m.loadPersistedComments()
}

// matchCommentsForLoadedContent matches a file's still-unmatched comments
// once its full new-side content has been fetched: a comment on a line past
// the last hunk can only match against the full content. Returns the number
// of comments newly matched.
func (m *Model) matchCommentsForLoadedContent(fileIdx int) int {
	if fileIdx < 0 || fileIdx >= len(m.files) || len(m.files[fileIdx].NewContent) == 0 {
		return 0
	}
	return m.matchCommentsForFiles(fileIdx, fileIdx+1)
}

// findCommentPositionInFile finds where comment c shows in file, whose lines
// for matching are fileLines (getFileLinesForMatching). When those come from
// the file's full content, a comment saved before the full content was used
// may have its anchor hashed over the pairs' lines only (gaps empty): an
// anchor match there, on a line a pair holds whose text is the full
// content's, is accepted as exact too (its saved line first, then top down,
// as FindCommentPosition searches). Stored anchors are left as they are.
//
// Before the full content arrives the lines between hunks are empty
// placeholders, so an anchor match on one (a blank-line comment) isn't
// final: it is returned as a text-only match, which the full content can
// still move.
func findCommentPositionInFile(c *ticketdb.Comment, file sidebyside.FilePair, fileLines []string) ticketdb.MatchResult {
	result := ticketdb.FindCommentPosition(c, fileLines)
	held := make(map[int]bool, len(file.Pairs))
	for _, p := range file.Pairs {
		if p.New.Num > 0 {
			held[p.New.Num] = true
		}
	}
	if len(file.NewContent) == 0 {
		if result.Exact && !held[result.Line] {
			result.Exact = false
		}
		return result
	}
	if result.Exact {
		return result
	}
	pairLines := pairLinesForMatching(file)
	legacyAt := func(n int) bool {
		return held[n] && n <= len(fileLines) && fileLines[n-1] == pairLines[n-1] &&
			ticketdb.AnchorMatchesAt(c, pairLines, n)
	}
	if legacyAt(c.Line) {
		return ticketdb.MatchResult{Found: true, Line: c.Line, Exact: true}
	}
	for n := 1; n <= len(pairLines); n++ {
		if n != c.Line && legacyAt(n) {
			return ticketdb.MatchResult{Found: true, Line: n, Exact: true}
		}
	}
	return result
}

// getFileLinesForMatching extracts file lines suitable for comment matching.
// It uses the full new-side content when it has been fetched (the full-file
// view shows lines past the last hunk, and they can be commented on), and
// the new/left side line content from the file pairs past its end (the
// content fetch stops at a line limit, but a hunk beyond it is still shown).
func getFileLinesForMatching(file sidebyside.FilePair) []string {
	lines := pairLinesForMatching(file)
	if len(file.NewContent) >= len(lines) {
		if len(file.NewContent) > 0 {
			return file.NewContent
		}
		return lines
	}
	copy(lines, file.NewContent)
	return lines
}

// pairLinesForMatching returns the new-side lines the file's pairs hold, by
// line number, with gaps (lines no hunk shows) left empty.
func pairLinesForMatching(file sidebyside.FilePair) []string {
	// Build a map of line number -> content from the pairs
	lineMap := make(map[int]string)
	maxLine := 0

	for _, pair := range file.Pairs {
		if pair.New.Num > 0 {
			lineMap[pair.New.Num] = pair.New.Content
			if pair.New.Num > maxLine {
				maxLine = pair.New.Num
			}
		}
	}

	if maxLine == 0 {
		return nil
	}

	// Convert to slice (may have gaps for deleted lines, but that's ok).
	lines := make([]string, maxLine)
	for i := 1; i <= maxLine; i++ {
		if content, ok := lineMap[i]; ok {
			lines[i-1] = content
		}
	}

	return lines
}

// persistComment saves the comment being edited in the current window to the
// git store: a new comment at key, or, when commentEditID is set, new text for
// that stored comment. It returns the comment as stored, (nil, nil) when there
// is no store, and an error when the write failed, so the caller can keep the
// draft and report it instead of dropping it.
func (m *Model) persistComment(key commentKey, text string) (*ticketdb.Comment, error) {
	if m.commentStore == nil {
		return nil, nil
	}
	if id := m.w().commentEditID; id != "" {
		return m.persistCommentText(id, m.editShownText(key, id), text)
	}

	// Get file info
	if key.fileIndex < 0 || key.fileIndex >= len(m.files) {
		return nil, fmt.Errorf("file %d is not loaded", key.fileIndex)
	}
	file := m.files[key.fileIndex]

	// Get context for the line
	fileLines := getFileLinesForMatching(file)
	if key.newLineNum < 1 || key.newLineNum > len(fileLines) {
		return nil, fmt.Errorf("line %d of %s is not loaded", key.newLineNum, cleanFilePath(file.NewPath))
	}

	ctx := ticketdb.ExtractContextForLine(fileLines, key.newLineNum)
	now := time.Now()

	c := &ticketdb.Comment{
		Text:    text,
		File:    cleanFilePath(file.NewPath),
		Line:    key.newLineNum,
		Context: ctx,
		Anchor:  ctx.ComputeAnchor(),
		Created: now,
		Updated: now,
	}

	// Get current git state for metadata
	if m.git != nil {
		if branch, err := m.git.CurrentBranch(); err == nil {
			c.Branch = branch
		}
	}

	// Get the SHA of the commit holding the line (in a log, each file
	// belongs to one of several commits).
	if ci := m.commitForFile(key.fileIndex); ci < len(m.commits) && m.commits[ci].Info.SHA != "" {
		c.CommitSHA = m.commits[ci].Info.SHA
	}

	// Record branch tip when not viewing a specific commit
	if c.CommitSHA == "" && m.git != nil {
		if head, err := m.git.RevParse("HEAD"); err == nil {
			c.BranchHead = head
		}
	}

	// Viewing a pull request: the comment belongs to the PR's branch, not
	// whatever happens to be checked out.
	if m.pr != nil {
		c.Branch = m.pr.Branch
		c.BranchHead = m.pr.HeadOID
		c.PRRemote = m.pr.Repo
		c.PR = m.pr.Number
	}

	// Write to store
	id, err := m.commentStore.WriteComment(c)
	if err != nil {
		return nil, err
	}
	c.ID = id

	// Keep in-memory index in sync so the comment can be matched
	// against other commits' versions of the same file.
	if m.commentIndex != nil {
		m.commentIndex.Add(c.File, id)
	}

	return c, nil
}

// errCommentTextChanged is returned when a comment's stored text no longer
// matches the text the TUI showed when its edit began.
var errCommentTextChanged = errors.New("its text was changed elsewhere; cancel and reload (R) to see it")

// persistCommentText changes the text of a stored comment and nothing else.
// It reads the stored comment and writes it back in one locked cycle, so the
// rest of the record (resolved state, status, ticket fields, anchor, PR
// provenance) and any change made elsewhere since the TUI loaded it survive.
// shown is the text the TUI displayed when the edit began; if the stored text
// has since changed to something other than text, the edit is refused rather
// than overwriting that change ("" skips the check).
func (m *Model) persistCommentText(id, shown, text string) (*ticketdb.Comment, error) {
	now := time.Now()
	return m.commentStore.UpdateComment(id, func(c *ticketdb.Comment) error {
		if shown != "" && c.Text != shown && c.Text != text {
			return errCommentTextChanged
		}
		c.Text = text
		c.Updated = now
		return nil
	})
}

// deletePersistedComment removes a comment from the git store by ID, and from
// the in-memory index once the store has dropped it.
func (m *Model) deletePersistedComment(commentID string) error {
	return m.deletePersistedCommentIfUnchanged(commentID, "")
}

// deletePersistedCommentIfUnchanged is deletePersistedComment for an edit
// emptied to delete: shown is the text the TUI displayed when the edit began,
// and if the stored text has since changed the delete is refused, as an edit
// would be ("" skips the check).
func (m *Model) deletePersistedCommentIfUnchanged(commentID, shown string) error {
	if m.commentStore == nil || commentID == "" {
		return nil
	}
	var check func(*ticketdb.Comment) error
	if shown != "" {
		check = func(c *ticketdb.Comment) error {
			if c.Text != shown {
				return errCommentTextChanged
			}
			return nil
		}
	}
	if err := m.commentStore.DeleteCommentIf(commentID, check); err != nil {
		return err
	}
	if m.commentIndex != nil {
		m.commentIndex.RemoveID(commentID)
	}
	return nil
}
