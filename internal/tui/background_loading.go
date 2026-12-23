package tui

import (
	"fmt"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/mattduck/diffyduck/pkg/diff"
	"github.com/mattduck/diffyduck/pkg/git"
	"github.com/mattduck/diffyduck/pkg/movedetect"
	"github.com/mattduck/diffyduck/pkg/sidebyside"
)

// Unfolding many files at once doesn't wait for them to load. The fold changes
// first, showing what is loaded so far, and queueForFold queues the rest:
//
//   - commitQueue: commits (log mode) whose diff has not been read, so that
//     their files are still skeletons. Their files are queued once it arrives.
//   - startupQueue: files with no highlights yet, which the startup preload
//     also uses.
//
// processStartupQueue starts what is queued, nearest the cursor first, with at
// most MaxStartupConcurrent running over both queues. A file is marked in its
// header until its load has finished (isFileWaiting).

// queueForFold queues everything that files [start, end) still need to show
// their structure or hunks, and returns the command that starts loading.
func (m *Model) queueForFold(start, end int) tea.Cmd {
	queued := make(map[int]bool, len(m.startupQueue))
	for _, i := range m.startupQueue {
		queued[i] = true
	}
	for i := start; i < end && i < len(m.files); i++ {
		if ci := m.commitForFile(i); m.commitNeedsDiff(ci) {
			m.queueCommitDiff(ci)
			continue
		}
		if !queued[i] && !m.startupInFlight[i] && m.fileNeedsLoad(i) {
			m.startupQueue = append(m.startupQueue, i)
		}
	}
	return m.processStartupQueue()
}

// queueCommitsForFold is queueForFold for the files of commits [start, end). A
// commit whose diff is not read may have no skeleton files to go by (a merge).
func (m *Model) queueCommitsForFold(start, end int) tea.Cmd {
	for ci := start; ci < end; ci++ {
		if m.commitNeedsDiff(ci) {
			m.queueCommitDiff(ci)
		}
	}
	return m.queueForFold(m.commitFileStarts[start], m.commitFileEnd(end-1))
}

// fileNeedsLoad reports whether a load would add anything to the file. One that
// failed has empty highlights, and is not tried again until the view reloads.
func (m *Model) fileNeedsLoad(i int) bool {
	return !m.files[i].IsBinary && m.highlightSpans[i] == nil
}

// commitNeedsDiff reports whether the commit's files are still skeletons.
func (m *Model) commitNeedsDiff(ci int) bool {
	return m.git != nil && ci >= 0 && ci < len(m.commits) && !m.commits[ci].FilesLoaded
}

func (m *Model) queueCommitDiff(ci int) {
	if !m.isCommitWaiting(ci) {
		m.commitQueue = append(m.commitQueue, ci)
	}
}

// isCommitWaiting reports whether the commit's diff is queued or being read in
// the background.
func (m *Model) isCommitWaiting(ci int) bool {
	if m.commitInFlight[ci] {
		return true
	}
	for _, q := range m.commitQueue {
		if q == ci {
			return true
		}
	}
	return false
}

// isFileWaiting reports whether the file is queued or loading in the
// background, so what is shown of it is not complete yet.
func (m Model) isFileWaiting(i int) bool {
	if i < 0 || i >= len(m.files) {
		return false
	}
	if len(m.commitQueue) > 0 || len(m.commitInFlight) > 0 {
		if ci := m.commitForFile(i); m.commitNeedsDiff(ci) && m.isCommitWaiting(ci) {
			return true
		}
	}
	if !m.fileNeedsLoad(i) {
		return false
	}
	if m.startupInFlight[i] {
		return true
	}
	for _, q := range m.startupQueue {
		if q == i {
			return true
		}
	}
	return false
}

// loadOrder ranks queued files and commits: those on screen in any window
// first, then the nearest to the active window's cursor.
type loadOrder struct {
	files, commits map[int]bool // on screen
	file, commit   int          // at the cursor
}

func (m *Model) loadOrder() loadOrder {
	o := loadOrder{files: make(map[int]bool), commits: make(map[int]bool)}
	active, height := m.activeWindowIdx, m.height
	defer func() { m.activeWindowIdx, m.height = active, height }()
	stacked := len(m.windows) > 1 && !m.windowSplitV
	top, bottom := m.stackedWindowHeights()
	for i, w := range m.windows {
		if !w.rowsCacheValid {
			continue // the row indices mean nothing until it is rebuilt
		}
		m.activeWindowIdx = i
		if stacked {
			// Each window is drawn as if the terminal had its height.
			if m.height = top; i > 0 {
				m.height = bottom
			}
		}
		rows := w.cachedRows
		start := max(m.contentStartLine(), 0)
		end := min(start+m.contentHeight(), len(rows))
		for r := start; r < end; r++ {
			file, commit := m.rowFileAndCommit(&rows[r])
			if file >= 0 {
				o.files[file] = true
			}
			if commit >= 0 {
				o.commits[commit] = true
			}
		}
		if cursor := m.cursorLine(); i == active && cursor >= 0 && cursor < len(rows) {
			file, commit := m.rowFileAndCommit(&rows[cursor])
			if file < 0 && commit >= 0 && commit < len(m.commitFileStarts) {
				file = m.commitFileStarts[commit]
			}
			o.file, o.commit = max(file, 0), max(commit, 0)
		}
	}
	return o
}

// rowFileAndCommit returns the file and commit a row belongs to, or -1.
func (m *Model) rowFileAndCommit(row *displayRow) (file, commit int) {
	switch {
	case row.fileIndex >= 0:
		return row.fileIndex, m.commitForFile(row.fileIndex)
	case row.kind == RowKindTruncationIndicator, row.kind == RowKindSkippedNotice, row.kind == RowKindPaginationIndicator:
		return -1, -1
	}
	return -1, row.commitIndex
}

// popNearest removes and returns the entry of queue that is on screen, or else
// anywhere, and nearest to at. Ties go to the lower index.
func popNearest(queue []int, onScreen map[int]bool, at int) (int, []int) {
	best := 0
	for i := 1; i < len(queue); i++ {
		a, b := queue[i], queue[best]
		if onScreen[a] != onScreen[b] {
			if onScreen[a] {
				best = i
			}
			continue
		}
		da, db := max(a-at, at-a), max(b-at, at-b)
		if da < db || da == db && a < b {
			best = i
		}
	}
	entry := queue[best]
	return entry, append(queue[:best:best], queue[best+1:]...)
}

// anyOnScreen reports whether an entry of queue is on screen.
func anyOnScreen(queue []int, onScreen map[int]bool) bool {
	for _, i := range queue {
		if onScreen[i] {
			return true
		}
	}
	return false
}

// fetchCommitDiffCmd returns a command that reads a commit's diff.
func (m *Model) fetchCommitDiffCmd(ci int) tea.Cmd {
	g, info, pathspec, gen := m.git, m.commits[ci].Info, m.logPathspec, m.reloadGen
	return func() tea.Msg {
		return CommitDiffLoadedMsg{CommitIndex: ci, SHA: info.SHA, Diff: fetchCommitDiff(g, info, pathspec), Gen: gen}
	}
}

// handleCommitDiffLoaded shows a commit's diff read in the background, and
// queues the content of those of its files that some window has unfolded.
func (m *Model) handleCommitDiffLoaded(msg CommitDiffLoadedMsg) tea.Cmd {
	ci := msg.CommitIndex
	delete(m.commitInFlight, ci)
	if ci < len(m.commits) && m.commits[ci].Info.SHA == msg.SHA && !m.commits[ci].FilesLoaded {
		m.applyCommitDiffKeepingCursors(ci, msg.Diff)
		m.queueUnfoldedFiles(ci)
	}
	return m.continueLoading()
}

// queueUnfoldedFiles queues the content of the files of a commit whose diff has
// just been read, if some window has unfolded them.
func (m *Model) queueUnfoldedFiles(ci int) {
	if !m.commits[ci].FilesLoaded {
		return
	}
	for i := m.commitFileStarts[ci]; i < m.commitFileEnd(ci); i++ {
		if m.fileUnfoldedInAnyWindow(i) {
			m.startupQueue = append(m.startupQueue, i)
		}
	}
}

// fileUnfoldedInAnyWindow reports whether some window shows the file's
// structure or hunks.
func (m *Model) fileUnfoldedInAnyWindow(i int) bool {
	active := m.activeWindowIdx
	defer func() { m.activeWindowIdx = active }()
	ci := m.commitForFile(i)
	for wi, w := range m.windows {
		m.activeWindowIdx = wi
		if m.fileFoldLevel(i) == sidebyside.FoldHeader {
			continue
		}
		if m.commitFoldLevel(ci) != sidebyside.CommitFolded || !m.commits[ci].Info.HasMetadata() ||
			w.narrow.Active && w.narrow.FileIdx == i {
			return true
		}
	}
	return false
}

// continueLoading starts more of what is queued, after a load has finished, and
// the spinner if it stopped.
func (m *Model) continueLoading() tea.Cmd {
	return tea.Batch(m.processStartupQueue(), m.startSpinnerIfNeeded())
}

// commitDiff is a commit's diff as fetchCommitDiff read it.
type commitDiff struct {
	files     []sidebyside.FilePair
	truncated int    // files left out by the diff's limits
	done      bool   // the commit counts as loaded
	replace   bool   // files take the place of the commit's skeleton files
	err       string // to show in the status bar
}

// fetchCommitDiff reads and parses a commit's diff. It touches no model state,
// so it can run off the UI thread.
//
// After a failed git read the commit is not done, so the next unfold tries
// again. A parse failure would fail the same way again, so it is done, and
// keeps its skeleton files.
func fetchCommitDiff(g git.Git, info sidebyside.CommitInfo, pathspec []string) commitDiff {
	var diffStr string
	var err error

	if info.ParentCount >= 2 {
		// Merge commit: git show produces combined diff (diff --cc) which
		// our parser can't handle. Get conflict-resolution files and
		// generate a standard unified diff against the first parent.
		if info.ParentCount >= 3 {
			// Octopus merge: can't display in two-pane view
			return commitDiff{done: true}
		}
		// The user's pathspec limits the conflict files; it is not added
		// to them (pathspecs after "--" are alternatives).
		conflictFiles, cfErr := g.MergeConflictFiles(info.SHA, pathspec...)
		if cfErr != nil {
			return commitDiff{err: fmt.Sprintf("Load merge %s: %v", shortSHA(info.SHA), cfErr)}
		}
		if len(conflictFiles) == 0 {
			// Clean merge: no conflict-resolution files
			return commitDiff{done: true}
		}
		// --no-relative: the conflict files are repo-relative, and
		// diff.relative=true would drop the ones outside the cwd.
		diffArgs := []string{"--no-relative", info.SHA + "^", info.SHA, "--"}
		diffArgs = append(diffArgs, git.LiteralPathspecs(conflictFiles)...)
		diffStr, err = g.Diff(diffArgs...)
	} else {
		// Normal commit: use git show
		showArgs := []string{info.SHA}
		showArgs = append(showArgs, pathspec...)
		diffStr, err = g.Show(showArgs...)
	}
	if err != nil {
		return commitDiff{err: fmt.Sprintf("Load commit %s: %v", shortSHA(info.SHA), err)}
	}

	d, err := diff.Parse(diffStr)
	if err != nil {
		return commitDiff{done: true, err: fmt.Sprintf("Parse commit %s: %v", shortSHA(info.SHA), err)}
	}
	files, truncated := sidebyside.TransformDiff(d)
	return commitDiff{files: files, truncated: truncated, done: true, replace: true}
}

// loadCommitDiff fetches and parses the diff for a commit on demand.
// This replaces the skeleton files with fully parsed FilePairs. A failure is
// reported in the status bar (see fetchCommitDiff). The other windows' cursors
// and selections stay on the same logical rows; the caller moves the active
// window's, and rebuilds its rows.
func (m *Model) loadCommitDiff(commitIdx int) {
	if commitIdx < 0 || commitIdx >= len(m.commits) || m.commits[commitIdx].FilesLoaded {
		return
	}
	waiting := m.isCommitWaiting(commitIdx)
	d := fetchCommitDiff(m.git, m.commits[commitIdx].Info, m.logPathspec)
	if d.replace {
		m.replaceKeepingCursors(commitIdx, d, m.activeWindowIdx)
		m.w().rowsCacheValid = false
	} else {
		m.applyCommitDiff(commitIdx, d)
	}
	if waiting {
		// The background read would have queued the files when it arrived, but
		// is now ignored. They start when a load that is running finishes.
		m.queueUnfoldedFiles(commitIdx)
	}
}

// loadDiffOfFile reads the diff of the file's commit now if it is not loaded,
// and returns the file's index afterwards, or -1 if the diff doesn't have it.
func (m *Model) loadDiffOfFile(i int) int {
	ci := m.commitForFile(i)
	if !m.commitNeedsDiff(ci) {
		return i
	}
	start, end := m.commitFileStarts[ci], m.commitFileEnd(ci)
	old := append([]sidebyside.FilePair{}, m.files[start:end]...)
	m.loadCommitDiff(ci)
	return fileIndexAfterReplace(old, m.files[start:m.commitFileEnd(ci)], start)(i)
}

// applyCommitDiffKeepingCursors applies a diff that arrived in the background,
// leaving every window's cursor and selection on the same logical rows.
func (m *Model) applyCommitDiffKeepingCursors(ci int, d commitDiff) {
	start, end := m.commitFileStarts[ci], m.commitFileEnd(ci)
	if !d.replace || !replaceMovesFiles(m.files[start:end], d.files) {
		// No file changes its index, so the rows stay usable until the next
		// rebuild.
		m.applyCommitDiff(ci, d)
		m.markRowsDirty()
		return
	}
	m.replaceKeepingCursors(ci, d, -1)
}

// replaceKeepingCursors applies a diff that replaces the commit's files, and
// rebuilds the rows of every window but skip (-1 for none), leaving its cursor
// and selection on the same logical rows.
func (m *Model) replaceKeepingCursors(ci int, d commitDiff, skip int) {
	start, end := m.commitFileStarts[ci], m.commitFileEnd(ci)
	type place struct{ cursor, anchor cursorRowIdentity }
	places := make([]place, len(m.windows))
	active := m.activeWindowIdx
	for i, w := range m.windows {
		if i == skip {
			continue
		}
		m.activeWindowIdx = i
		places[i].cursor = m.getCursorRowIdentity()
		if w.visualSelection.Active {
			places[i].anchor = m.rowIdentityAt(w.visualSelection.AnchorRow)
		}
	}

	moveTo := fileIndexAfterReplace(m.files[start:end], d.files, start)
	move := func(id cursorRowIdentity) cursorRowIdentity {
		if id.fileIndex < 0 {
			return id
		}
		if id.fileIndex = moveTo(id.fileIndex); id.fileIndex < 0 {
			return cursorRowIdentity{kind: RowKindCommitHeader, fileIndex: -1, commitIndex: ci}
		}
		return id
	}
	m.applyCommitDiff(ci, d)
	for i, w := range m.windows {
		if i == skip {
			continue
		}
		m.activeWindowIdx = i
		m.rebuildRowsCache()
		m.adjustScrollToRow(m.findRowOrNearestAbove(move(places[i].cursor)))
		if w.visualSelection.Active {
			w.visualSelection.AnchorRow = m.findRowOrNearestAbove(move(places[i].anchor))
		}
	}
	m.activeWindowIdx = active
}

// fileIndexAfterReplace returns a function giving the new index of each file
// when the files old, from index start, are replaced by files. A replaced file
// is found by its path, or is -1 if it has gone. Between lists of one length, a
// file whose path is not in the new list takes the same place, unless the file
// there is another of the old ones: the two can name a file differently.
func fileIndexAfterReplace(old, files []sidebyside.FilePair, start int) func(int) int {
	byPath := make(map[string]int, len(files))
	for i, f := range files {
		byPath[foldFilePath(f)] = start + i
	}
	oldPaths := make(map[string]bool, len(old))
	for _, f := range old {
		oldPaths[foldFilePath(f)] = true
	}
	sameLen := len(old) == len(files)
	moved := make([]int, len(old))
	for i, f := range old {
		path := foldFilePath(f)
		to, ok := byPath[path]
		switch {
		case sameLen && foldFilePath(files[i]) == path: // a path can be listed twice
			moved[i] = start + i
		case ok:
			moved[i] = to
		case sameLen && !oldPaths[foldFilePath(files[i])]:
			moved[i] = start + i
		default:
			moved[i] = -1
		}
	}
	return func(i int) int {
		switch {
		case i < start:
			return i
		case i < start+len(old):
			return moved[i-start]
		}
		return i + len(files) - len(old)
	}
}

// replaceMovesFiles reports whether any file has another index once files take
// the place of old.
func replaceMovesFiles(old, files []sidebyside.FilePair) bool {
	if len(old) != len(files) {
		return true
	}
	moveTo := fileIndexAfterReplace(old, files, 0)
	for i := range old {
		if moveTo(i) != i {
			return true
		}
	}
	return false
}

// applyCommitDiff puts a commit's diff in place of its skeleton files, and
// reports whether the files changed. Everything that names a later file by
// index moves with it. The rows are left as they are: they are out of date, and
// if any file moved (replaceMovesFiles) they can't be used at all.
func (m *Model) applyCommitDiff(ci int, d commitDiff) bool {
	if d.err != "" {
		m.setStatusError(d.err)
	}
	commit := &m.commits[ci]
	commit.FilesLoaded = d.done
	if !d.replace {
		return false
	}

	start, end := m.commitFileStarts[ci], m.commitFileEnd(ci)
	delta := len(d.files) - (end - start)

	// What was loaded or asked for is for the skeletons, which have no hunks
	// to compute a structural diff from.
	m.forgetFileLoads(start, end)
	m.fileMoves = append(m.fileMoves, fileMove{start: start, end: end, delta: delta})

	if replaceMovesFiles(m.files[start:end], d.files) {
		moveTo := fileIndexAfterReplace(m.files[start:end], d.files, start)
		newFiles := make([]sidebyside.FilePair, 0, len(m.files)+delta)
		newFiles = append(newFiles, m.files[:start]...)
		newFiles = append(newFiles, d.files...)
		newFiles = append(newFiles, m.files[end:]...)
		m.files = newFiles

		for i := ci + 1; i < len(m.commitFileStarts); i++ {
			m.commitFileStarts[i] += delta
		}

		// Shift file-indexed maps (highlights, structure, comments, etc.)
		// so data for subsequent commits stays aligned with their new indices.
		m.shiftFileIndexMapsFrom(end, delta)
		m.moveWindowFiles(ci, moveTo)
	} else {
		copy(m.files[start:end], d.files)
	}

	commit.TruncatedFileCount = d.truncated

	// Recalculate cached commit stats from loaded files
	// (as the commit row counts unloaded stats: a binary file is +1/-1).
	commit.TotalAdded = 0
	commit.TotalRemoved = 0
	for _, f := range d.files {
		added, removed := countFileStats(f)
		commit.TotalAdded += added
		commit.TotalRemoved += removed
	}

	// Match persisted comments for the newly loaded files
	if m.commentIndex != nil {
		m.matchCommentsForFiles(start, m.commitFileEnd(ci))
	}
	delete(m.moveDetectResults, ci) // found in the skeletons
	if len(d.files) > 0 {
		m.recomputeMoveDetectIfActive(start)
	}
	return true
}

// forgetFileLoads drops the highlights, structure and loads of files
// [start, end), which are about to be replaced. A result still on its way is
// dropped when it arrives (fileIndexNow).
func (m *Model) forgetFileLoads(start, end int) {
	for i := start; i < end; i++ {
		delete(m.highlightSpans, i)
		delete(m.structureMaps, i)
		delete(m.loadingFiles, i)
		delete(m.startupInFlight, i)
	}
	var queue []int
	for _, i := range m.startupQueue {
		if i < start || i >= end {
			queue = append(queue, i)
		}
	}
	m.startupQueue = queue
}

// moveWindowFiles moves what each window holds by file index after commit ci's
// skeleton files were replaced by files with other indices. The commit's
// files keep their fold levels by path, and new ones take the commit's level.
func (m *Model) moveWindowFiles(ci int, moveTo func(int) int) {
	active := m.activeWindowIdx
	for wi, w := range m.windows {
		m.activeWindowIdx = wi
		levels := make(map[int]sidebyside.FoldLevel, len(w.fileFoldLevels))
		for i, level := range w.fileFoldLevels {
			if to := moveTo(i); to >= 0 {
				levels[to] = level
			}
		}
		w.fileFoldLevels = levels
		for i := m.commitFileStarts[ci]; i < m.commitFileEnd(ci); i++ {
			if _, ok := levels[i]; !ok {
				levels[i] = sidebyside.CommitFileFold[m.commitFoldLevel(ci)]
			}
		}
		if w.narrow.Active && w.narrow.FileIdx >= 0 {
			w.narrow.FileIdx = moveTo(w.narrow.FileIdx) // -1 widens it to the commit
		}
		if w.commentMode {
			w.commentKey.fileIndex = max(moveTo(w.commentKey.fileIndex), 0)
		}
	}
	m.activeWindowIdx = active
}

// shiftMoveResultsFrom moves the move detection results of commits after the file
// at fromIdx by delta files.
func (m *Model) shiftMoveResultsFrom(fromIdx, delta int) {
	for ci, r := range m.moveDetectResults {
		if ci >= 0 && ci < len(m.commitFileStarts) && r != nil && resultStartsFrom(r, fromIdx) {
			m.moveDetectResults[ci] = shiftMoveResult(r, delta)
		}
	}
}

// resultStartsFrom reports whether r is for files at fromIdx or later. A result
// covers the files of one commit, so any of its lines tells.
func resultStartsFrom(r *movedetect.Result, fromIdx int) bool {
	for k := range r.Groups {
		return k.FileIndex >= fromIdx
	}
	return false
}

// fileMove records a change to the file indices: files [start, end) were
// replaced, and those from end on moved by delta.
type fileMove struct{ start, end, delta int }
