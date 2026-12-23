package tui

import (
	"errors"
	"fmt"
	"math"
	"sort"
	"time"

	"github.com/charmbracelet/bubbles/spinner"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/mattduck/diffyduck/pkg/diff"
	"github.com/mattduck/diffyduck/pkg/git"
	"github.com/mattduck/diffyduck/pkg/movedetect"
	"github.com/mattduck/diffyduck/pkg/sidebyside"
)

// Update implements tea.Model. It handles the message (handleMsg), then builds
// the rows of any window whose cache the message left invalid. View has a
// value receiver and can't keep the rows it builds, so an invalid cache left
// behind would be built again for every frame until something else built it.
//
// Rows that loading files made dirty are rebuilt first if the message needs
// current ones, and otherwise once every rowsFlushInterval at most
// (settleDirtyRows).
func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	// Usually nothing to do: the last Update left them valid. The rows have to
	// match the files before a load message changes them, as the cursor is
	// kept on its row by comparing the rows from before and after.
	m.refillRowCaches()
	if !handlesDirtyRows(msg) {
		m.flushDirtyRows()
	}
	nm, cmd := m.handleMsg(msg)
	next, ok := nm.(Model)
	if !ok {
		return nm, cmd
	}
	next.refillRowCaches()
	flush := next.settleDirtyRows(isLoadMsg(msg))
	next.holdFrame(isLoadMsg(msg))
	if flush != nil {
		if cmd == nil {
			return next, flush
		}
		return next, tea.Batch(cmd, flush)
	}
	return next, cmd
}

// handleMsg applies one message to the model.
func (m Model) handleMsg(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.FocusMsg:
		m.focused = true
		return m, nil

	case tea.BlurMsg:
		m.focused = false
		return m, nil

	case tea.KeyMsg:
		nm, cmd := m.handleKeyMsg(msg)
		return releaseDeferredHistory(nm, cmd)

	case tea.MouseMsg:
		// Any mouse activity implies we're focused (fixes tmux pane click not sending FocusMsg)
		m.focused = true
		switch msg.Button {
		case tea.MouseButtonWheelUp:
			m.w().scroll -= 3
			m.clampScroll()
			m.resetSearchMatchForRow()
		case tea.MouseButtonWheelDown:
			m.w().scroll += 3
			m.clampScroll()
			m.resetSearchMatchForRow()
			// Check if we should load more commits after scrolling down.
			if m.shouldLoadMoreCommits() {
				return m, m.fetchMoreCommits()
			}
		}
		return m, nil

	case tea.WindowSizeMsg:
		// Capture cursor row index before resize changes cursorOffset().
		savedRowIdx := m.cursorLine()

		m.width = msg.Width
		m.height = msg.Height

		// Comment row counts depend on text wrapping which is width-dependent.
		// so invalidate all row caches when comments exist.
		if len(m.comments) > 0 {
			m.invalidateAllRowCaches()
		}

		// Rebuild help content on resize (column layout depends on width).
		if m.helpMode {
			m.helpLines = m.buildHelpLines()
			m.clampHelpScroll()
		}

		// Set initial fold levels on first window size message.
		// Log view commits keep their fold levels set at creation time.
		if !m.initialFoldSet && len(m.files) > 0 && len(m.commits) > 0 && m.loadedCommitCount == 0 {
			m.initialFoldSet = true
			if len(m.files) == 1 || m.estimateNormalRows() <= m.autoUnfoldLimit {
				// Fits within limit: fully expand (hunks + info).
				m.setCommitsToLevel(0, len(m.commits), sidebyside.CommitFileHunks)
				// Sync load content + highlighting so the first render is complete.
				if m.fetcher != nil {
					for i := range m.files {
						m.loadAndHighlightFileSync(i)
					}
				}
			} else if m.commits[0].Info.HasMetadata() {
				// Show view over limit: expand info + files at structure level.
				m.setCommitsToLevel(0, len(m.commits), sidebyside.CommitFileStructure)
				m.setCommitInfoExpanded(0, true)
			} else {
				// Diff view over limit: file headers only.
				m.setCommitsToLevel(0, len(m.commits), sidebyside.CommitFileHeaders)
			}
			m.calculateTotalLines()
		}

		// Restore cursor to same row index.
		m.adjustScrollToRow(savedRowIdx)

		// Start loading supported files on first window size.
		cmd := m.initStartupQueue()
		return m, cmd

	case FileContentLoadedMsg:
		if msg.Gen != m.reloadGen {
			return m, nil // stale message from before reload
		}
		msg.FileIndex = m.fileIndexNow(msg.FileIndex, msg.Prepended)
		if msg.FileIndex >= 0 && msg.FileIndex < len(m.files) {
			m.files[msg.FileIndex].OldContent = msg.OldContent
			m.files[msg.FileIndex].NewContent = msg.NewContent
			m.files[msg.FileIndex].ContentTruncated = msg.ContentTruncated
			m.files[msg.FileIndex].OldContentTruncated = msg.OldTruncated
			m.files[msg.FileIndex].NewContentTruncated = msg.NewTruncated
			m.matchCommentsForLoadedContent(msg.FileIndex)

			// The content can add rows in every window that shows the file:
			// the whole file in full-file view, a separator after the last
			// hunk, and comments that match only once it has arrived.
			m.markRowsDirty()

			// File content loaded, but still loading until highlight is ready.
			// (loading state will be cleared when HighlightReadyMsg arrives)

			// Trigger syntax highlighting for this file.
			return m, m.RequestHighlight(msg.FileIndex)
		}
		return m, nil

	case HighlightReadyMsg:
		if msg.Gen != m.reloadGen {
			return m, nil // stale message from before reload
		}
		msg.FileIndex = m.fileIndexNow(msg.FileIndex, msg.Prepended)
		// expandSemanticContext adds context lines, structural diff adds rows.
		if m.storeHighlightSpans(msg) {
			m.markRowsDirty()
		}
		// Clear loading state - file is fully loaded now.
		m.clearFileLoading(msg.FileIndex)
		if m.pendingHighlights > 0 && !m.startupInFlight[msg.FileIndex] {
			m.pendingHighlights--
		}

		// Check if there are more files to load from startup queue
		var cmds []tea.Cmd
		if cmd := m.onStartupFileComplete(msg.FileIndex); cmd != nil {
			cmds = append(cmds, cmd)
		}
		if cmd := m.startSpinnerIfNeeded(); cmd != nil {
			cmds = append(cmds, cmd)
		}
		return m, tea.Batch(cmds...)

	case StoreCommentsLoadedMsg:
		m.applyStoreCommentsLoaded(msg)
		return m, nil

	case CommitStatsLoadedMsg:
		if msg.Stats != nil {
			// Apply stats to commits
			for i := range m.commits {
				sha := m.commits[i].Info.SHA
				if m.commits[i].FilesLoaded {
					// Counted from its parsed diff (see commitNeedsStats),
					// which is limited to the diff's pathspec.
					continue
				}
				if stats, ok := msg.Stats[sha]; ok {
					m.commits[i].TotalAdded = stats.TotalAdded
					m.commits[i].TotalRemoved = stats.TotalRemoved
					m.commits[i].StatsLoaded = true

					// Apply per-file stats if they match
					startIdx := m.commitFileStarts[i]
					endIdx := len(m.files)
					if i+1 < len(m.commits) {
						endIdx = m.commitFileStarts[i+1]
					}
					for j, fs := range stats.FileStats {
						fileIdx := startIdx + j
						if fileIdx < endIdx {
							// numstat reports a binary file as -1/-1; decode it as
							// SkeletonFilePair does, so the file keeps its binary
							// change indicator.
							if fs.Added < 0 || fs.Removed < 0 {
								m.files[fileIdx].IsBinary = true
								m.files[fileIdx].TotalAdded = 0
								m.files[fileIdx].TotalRemoved = 0
							} else {
								m.files[fileIdx].TotalAdded = fs.Added
								m.files[fileIdx].TotalRemoved = fs.Removed
							}
						}
					}
				}
			}
			// Invalidate row cache for all windows (widths stay at defaults until 'r' refresh)
			m.invalidateAllRowCaches()
		}

		return m, nil

	case SnapshotCreatedMsg:
		if msg.ChainGen != m.snapshotChainGen || msg.Branch != m.branch || msg.BaseSHA != m.baseSHA {
			return m, nil // taken for the chain R has since replaced
		}
		if msg.Err != nil {
			// Snapshot creation failed (no git identity, say): turn
			// snapshots off and say why. A snapshot view still waiting for
			// this first snapshot can't be built, so leave it; a timeline
			// already shown stays, and s still leaves it.
			m.autoSnapshots = false
			m.setStatusError(fmt.Sprintf("Snapshots off: %v", msg.Err))
			if m.showSnapshots && m.snapshotViewCommits == nil {
				return m, m.leaveSnapshotView()
			}
			return m, nil
		}
		m.snapshots = append(m.snapshots, msg.SHA)

		// Persist the snapshot as a git ref
		m.persistSnapshot(msg.SHA, msg.PrevRef)

		// If we're supposed to be in snapshot view but haven't built it yet
		// (no persisted history existed at startup), build it now that the
		// initial snapshot exists.
		if m.showSnapshots && m.snapshotViewCommits == nil {
			m.logf("SnapshotCreatedMsg: showSnapshots=true but no snapshot view yet, building")
			if m.normalViewCommits == nil {
				m.normalViewCommits = make([]sidebyside.CommitSet, len(m.commits))
				copy(m.normalViewCommits, m.commits)
			}
			return m, m.buildSnapshotHistoryCmd()
		}

		// A timeline already shown keeps its entries as they are. Its
		// working-tree entry was diffed against a temporary snapshot, not
		// this one, so it isn't labelled with this snapshot's SHA: its
		// content and its comments' anchors would name another tree.
		return m, nil

	case SnapshotDiffReadyMsg:
		if msg.ChainGen != m.snapshotChainGen || msg.Branch != m.branch || msg.BaseSHA != m.baseSHA {
			return m, nil // taken for the chain R has since replaced
		}
		// S from the normal view switched to a snapshot view that is built
		// once this snapshot is in the chain (below), so it includes it.
		waitingForView := m.showSnapshots && m.snapshotViewCommits == nil
		if msg.Err != nil {
			now := time.Now()
			m.statusMessage = "Snapshot diff failed"
			m.statusMessageTime = now
			if waitingForView {
				return m, tea.Batch(m.clearStatusAfter(now), m.buildSnapshotHistoryCmd())
			}
			return m, m.clearStatusAfter(now)
		}

		// Store the new snapshot SHA (even if no changes, so next diff starts from this point)
		persistFailed := false
		if msg.SnapshotSHA != "" {
			m.snapshots = append(m.snapshots, msg.SnapshotSHA)

			// Persist the snapshot as a git ref (for automatic continuation).
			// A failure is reported; the snapshot is still in memory.
			persistFailed = m.persistSnapshot(msg.SnapshotSHA, msg.PrevRef)
		}

		switch {
		case !m.showSnapshots:
			// R or s left the snapshot view since S: a cached timeline
			// lacks this snapshot, so build it again next time.
			m.snapshotViewCommits = nil
			return m, nil
		case waitingForView || msg.Gen != m.reloadGen:
			// The timeline is not showing yet, or the view was swapped
			// since S (toggled out and back to a cached timeline): build
			// it from the chain, which now ends with this snapshot.
			return m, m.buildSnapshotHistoryCmd()
		case len(m.commits) > 0 && isWorkingTreeEntry(m.commits[0]):
			// The timeline's working-tree entry holds the edits this
			// snapshot just took: build the timeline again, rather than
			// show them twice.
			return m, m.buildSnapshotHistoryCmd()
		}

		// Check for "no changes" case (a persist warning takes the status
		// bar). An entry whose files were all left out by the cap still
		// goes in, so the truncation notice counts them.
		if len(msg.CommitSet.Files) == 0 && msg.CommitSet.TruncatedFileCount == 0 {
			if persistFailed {
				return m, nil
			}
			now := time.Now()
			m.statusMessage = "No changes since last snapshot"
			m.statusMessageTime = now
			return m, m.clearStatusAfter(now)
		}

		// Increment the snapshot count (only for actual diffs, not empty ones)
		m.snapshotCount++

		// Insert the new diff at the beginning of commits
		m.insertSnapshotCommit(msg.CommitSet)

		// Fetch content and request highlighting for the new files (indices 0 to newFileCount-1)
		newFileCount := len(msg.CommitSet.Files)
		var cmds []tea.Cmd

		// Fetch full file content for context expansion
		if msg.CommitSet.SnapshotOldRef != "" && msg.CommitSet.SnapshotNewRef != "" {
			cmds = append(cmds, m.FetchSnapshotFilesContent(
				msg.CommitSet.SnapshotOldRef,
				msg.CommitSet.SnapshotNewRef,
				0, newFileCount,
			))
		}

		return m, tea.Batch(cmds...)

	case SnapshotCreatedSilentMsg:
		if msg.Err != nil {
			m.autoSnapshots = false
			return m, nil
		}
		m.snapshots = append(m.snapshots, msg.SHA)
		// Invalidate cached snapshot view (new snapshot exists)
		m.snapshotViewCommits = nil
		if m.persistSnapshot(msg.SHA, msg.PrevRef) {
			return m, nil
		}
		now := time.Now()
		m.statusMessage = "Snapshot taken"
		m.statusMessageTime = now
		return m, m.clearStatusAfter(now)

	case SnapshotHistoryReadyMsg:
		m.logf("SnapshotHistoryReadyMsg: err=%v commits=%d showSnapshots=%v gen=%d/%d", msg.Err, len(msg.Commits), m.showSnapshots, msg.Gen, m.reloadGen)
		// Built for a view since replaced (R, or s back to the normal view):
		// installing it would undo that. Checked before deferring, so a
		// stale result can't take the place of a current deferred one.
		if msg.Gen != m.reloadGen || !m.showSnapshots {
			return m, nil
		}
		if m.anyCommentEditorOpen() {
			// Swapping the view would drop the draft: wait until the
			// editor closes (releaseDeferredHistory), which checks the
			// generation again. A later current timeline replaces this one,
			// but one built over a shorter chain doesn't replace a longer.
			if d := m.deferredHistory; d != nil && d.Gen == msg.Gen && d.ChainLen > msg.ChainLen {
				return m, nil
			}
			m.deferredHistory = &msg
			return m, nil
		}
		if msg.ChainLen >= m.snapshotBuild.chainLen {
			m.snapshotBuild.pending = false // the newest build asked for
		}
		if msg.Err != nil {
			if msg.ChainLen < m.snapshotBuild.chainLen && m.snapshotBuildPending() {
				// A newer build (S) is coming: it may succeed, and leaving
				// the view now would drop it.
				return m, nil
			}
			now := time.Now()
			m.statusMessage = "Failed to load snapshot history"
			m.statusMessageTime = now
			return m, tea.Batch(m.clearStatusAfter(now), m.leaveSnapshotView())
		}
		if len(msg.Commits) == 0 && msg.ChainLen < len(m.snapshots) {
			// Built before a snapshot that may hold changes: no entries
			// says nothing about the chain now, so wait for a build that
			// includes it rather than leave the view.
			if m.snapshotBuildPending() && m.snapshotBuild.chainLen >= len(m.snapshots) {
				return m, nil
			}
			return m, m.buildSnapshotHistoryCmd()
		}
		if len(msg.Commits) == 0 {
			if msg.Warning != nil {
				// No entries because the working-tree one failed: say so.
				m.setStatusError(msg.Warning.Error())
				return m, m.leaveSnapshotView()
			}
			now := time.Now()
			m.statusMessage = "No snapshot history"
			m.statusMessageTime = now
			return m, tea.Batch(m.clearStatusAfter(now), m.leaveSnapshotView())
		}
		m.snapshotViewCommits = msg.Commits
		cmd := m.swapToView(msg.Commits)
		m.logf("SnapshotHistoryReadyMsg: swapped to %d commits, %d files", len(m.commits), len(m.files))
		if msg.Warning != nil {
			m.setStatusError(msg.Warning.Error())
		}
		if msg.ChainLen < len(m.snapshots) {
			// A snapshot taken while this was built is missing from it,
			// and the build S asked for was dropped by this swap: build
			// again.
			return m, tea.Batch(cmd, m.buildSnapshotHistoryCmd())
		}
		return m, cmd

	case spinner.TickMsg:
		cmd := m.handleSpinnerTick(msg)
		return m, cmd

	case AllContentLoadedMsg:
		if msg.Gen != m.reloadGen {
			return m, nil // stale message from before reload
		}
		if len(msg.Contents) > 0 {
			for i := range msg.Contents {
				fc := &msg.Contents[i]
				fc.FileIndex = m.fileIndexNow(fc.FileIndex, msg.Prepended)
				if fc.FileIndex >= 0 && fc.FileIndex < len(m.files) {
					m.files[fc.FileIndex].OldContent = fc.OldContent
					m.files[fc.FileIndex].NewContent = fc.NewContent
					m.files[fc.FileIndex].ContentTruncated = fc.ContentTruncated
					m.files[fc.FileIndex].OldContentTruncated = fc.OldTruncated
					m.files[fc.FileIndex].NewContentTruncated = fc.NewTruncated
					// As FileContentLoadedMsg: a comment past the last
					// hunk matches only against the full content.
					m.matchCommentsForLoadedContent(fc.FileIndex)
				}
			}
			m.markRowsDirty()

			// Highlight the files this batch filled. Not every file: one
			// whose content hasn't loaded would get an empty highlight,
			// which then stops its full content from being fetched.
			var cmds []tea.Cmd
			for _, fc := range msg.Contents {
				if fc.FileIndex >= 0 && fc.FileIndex < len(m.files) {
					if cmd := m.RequestHighlight(fc.FileIndex); cmd != nil {
						cmds = append(cmds, cmd)
						m.pendingHighlights++
					}
				}
			}
			return m, tea.Batch(cmds...)
		}
		return m, nil

	case rowsFlushMsg:
		m.rowsFlushPending = false
		start := time.Now()
		m.flushDirtyRows()
		m.rowsFlushTook = time.Since(start)
		return m, nil

	case BackgroundCheckMsg:
		if msg.Gen != m.reloadGen {
			return m, nil
		}
		switch {
		case msg.Err != nil:
			m.statusMessage = msg.Err.Error()
			m.statusError = m.statusMessage
			m.statusMessageTime = time.Now()
		case msg.Text != "":
			m.statusMessage = msg.Text
			m.statusMessageTime = time.Now()
		}
		return m, nil

	case ClearStatusMsg:
		// Only clear if this message matches the current message time
		// (prevents clearing a newer message set after this timer started)
		if m.statusMessage != "" && m.statusMessageTime == msg.SetTime {
			m.statusMessage = ""
		}
		return m, nil

	case MoreCommitsLoadedMsg:
		// A page requested before a reload (R) belongs to the old view.
		// Leave loadingMoreCommits alone: a request for the new view may
		// be in flight.
		if msg.Gen != m.reloadGen {
			return m, nil
		}
		m.loadingMoreCommits = false
		if msg.Err != nil {
			// Remove the ellipsis since we can't load more
			m.invalidateAllRowCaches()
			return m, nil
		}
		if len(msg.Commits) == 0 {
			// No more commits - we've loaded everything.
			// Always update totalCommitCount so the pagination indicator disappears.
			// This handles pathspec-filtered logs where the initial rev-list count
			// may be higher than the actual number of matching commits.
			m.totalCommitCount = m.loadedCommitCount
			// Rebuild rows to remove the pagination indicator
			m.invalidateAllRowCaches()
			m.calculateTotalLines()
			return m, nil
		}

		// Append the new commits. Since rows are only appended at the end,
		// existing row indices are unchanged — no scroll adjustment needed.
		m.appendCommits(msg.Commits)

		// Queue stats loading for the new commits
		return m, m.fetchCommitStats()

	case TotalCommitCountMsg:
		if msg.Gen != m.reloadGen {
			return m, nil
		}
		m.totalCommitCount = msg.Count
		// Rebuild rows in case the ellipsis should appear or disappear
		m.invalidateAllRowCaches()
		m.calculateTotalLines()
		return m, nil

	case prefixTimeoutMsg:
		// Stale timeout (user continued the chord or cancelled) — ignore
		if msg.gen != m.prefixTimeoutGen || m.pendingKey == "" {
			return m, nil
		}
		// Timeout expired: fire the solo (single-key) binding
		pending := m.pendingKey
		pendingMsg := m.pendingKeyMsg
		m.pendingKey = ""
		if m.keys.soloSet[pending] {
			action := resolveKeyAction(pendingMsg, m.keys)
			return m.dispatchWithModeChecks(action)
		}
		return m, nil
	}

	return m, nil
}

// statusHiddenByPrompt reports whether an open prompt is showing in place of
// the status message (renderStatusBar).
func (m Model) statusHiddenByPrompt() bool {
	if m.searchMode {
		return true
	}
	return m.w().commentMode && m.statusMessage != m.statusError
}

func (m Model) handleKeyMsg(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	// Clear stale status message on any keypress (after minimum display
	// time). A prompt that hides the status bar (search, or the comment
	// editor for a message that isn't an error, which its help line shows)
	// keeps the message unseen: its display time starts again, so it shows
	// once the prompt closes.
	if m.statusMessage != "" {
		switch {
		case m.statusHiddenByPrompt():
			m.statusMessageTime = time.Now()
		case time.Since(m.statusMessageTime) >= statusMessageMinDuration:
			m.statusMessage = ""
		}
	}

	// Handle comment input mode first (highest priority)
	if m.w().commentMode {
		return m.handleCommentInput(msg)
	}

	// Handle search input mode separately
	if m.searchMode {
		return m.handleSearchInput(msg)
	}

	// ctrl+c always exits help mode (universal escape, not a configurable binding)
	if m.helpMode && msg.String() == "ctrl+c" {
		m.helpMode = false
		return m, nil
	}

	// Handle multi-key sequences first (before mode checks, since prefix
	// could have been set in any mode that supports sequences)
	if m.pendingKey != "" {
		return m.handlePendingKey(msg)
	}

	// Check for prefix keys that start multi-key sequences
	if token := keyToken(msg); m.keys.prefixSet[token] {
		m.pendingKey = token
		m.pendingKeyMsg = msg
		// Dual-use key: start a timeout for the solo (single-key) binding
		if m.keys.soloSet[token] && m.chordTimeout > 0 {
			m.prefixTimeoutGen++
			gen := m.prefixTimeoutGen
			return m, tea.Tick(m.chordTimeout, func(t time.Time) tea.Msg {
				return prefixTimeoutMsg{gen: gen}
			})
		}
		return m, nil
	}

	action := resolveKeyAction(msg, m.keys)
	return m.dispatchWithModeChecks(action)
}

// dispatchWithModeChecks resolves mode-dependent behavior before dispatching.
// Help mode, visual mode, and other mode-specific handling is done here.
func (m Model) dispatchWithModeChecks(action Action) (tea.Model, tea.Cmd) {
	if action == ActionNone {
		return m, nil
	}

	// Help toggle is always available (except text-editing modes,
	// which are filtered out before we get here)
	if action == ActionHelp {
		m.helpMode = !m.helpMode
		m.helpScroll = 0
		if m.helpMode {
			m.helpLines = m.buildHelpLines()
		}
		return m, nil
	}

	// Help mode: only navigation subset + close
	if m.helpMode {
		return m.dispatchHelpAction(action)
	}

	if !handlesDirtyRowsAction(action) {
		m.flushDirtyRows()
	}

	// Visual mode: intercept exit and yank, fall through for movement/quit
	if m.w().visualSelection.Active {
		if action == ActionVisualExit {
			m.w().visualSelection.Active = false
			return m, nil
		}
		if action == ActionYank {
			return m.handleVisualYank()
		}
	}

	return m.dispatchAction(action)
}

// dispatchAction handles all actions in a single switch.
// Both single-key and sequence bindings are dispatched through here.
func (m Model) dispatchAction(action Action) (tea.Model, tea.Cmd) {
	switch action {
	case ActionQuit:
		if len(m.windows) > 1 {
			return m.windowClose()
		}
		return m, tea.Quit

	case ActionSearchForward:
		m.searchMode = true
		m.searchForward = true
		m.searchInput = ""
		return m, nil

	case ActionSearchBack:
		m.searchMode = true
		m.searchForward = false
		m.searchInput = ""
		return m, nil

	case ActionNextMatch:
		m.nextMatch()
		return m, nil

	case ActionPrevMatch:
		m.prevMatch()
		return m, nil

	case ActionNarrowNext:
		if m.narrowNext() && m.shouldPaginateForNarrowNav() {
			return m, m.fetchMoreCommits()
		}
		return m, nil

	case ActionNarrowPrev:
		m.narrowPrev()
		return m, nil

	case ActionScrollUp:
		m.w().scroll--
		m.clampScroll()
		m.resetSearchMatchForRow()

	case ActionScrollDown:
		m.w().scroll++
		m.clampScroll()
		m.resetSearchMatchForRow()

	case ActionPageUp:
		m.w().scroll -= m.height
		m.clampScroll()
		m.resetSearchMatchForRow()

	case ActionPageDown:
		m.w().scroll += m.height
		m.clampScroll()
		m.resetSearchMatchForRow()

	case ActionHalfUp:
		m.w().scroll -= m.height / 2
		m.clampScroll()
		m.resetSearchMatchForRow()

	case ActionHalfDown:
		m.w().scroll += m.height / 2
		m.clampScroll()
		m.resetSearchMatchForRow()

	case ActionTop, ActionGoToTop:
		m.w().scroll = m.minScroll()
		m.resetSearchMatchForRow()

	case ActionGoToBottom:
		m.w().scroll = m.maxScroll()
		m.resetSearchMatchForRow()
		if m.shouldLoadMoreCommits() {
			return m, m.fetchMoreCommits()
		}

	case ActionScrollLeft:
		m.w().hscroll -= m.hscrollStep
		if m.w().hscroll < 0 {
			m.w().hscroll = 0
		}

	case ActionScrollRight:
		m.w().hscroll += m.hscrollStep

	case ActionNextHeading:
		m.goToNextHeading()
		m.resetSearchMatchForRow()
		return m, nil

	case ActionPrevHeading:
		m.goToPrevHeading()
		m.resetSearchMatchForRow()
		return m, nil

	case ActionNextComment:
		m.goToNextComment(false)
		m.resetSearchMatchForRow()
		return m, nil

	case ActionPrevComment:
		m.goToPrevComment(false)
		m.resetSearchMatchForRow()
		return m, nil

	case ActionNextAllComment:
		m.goToNextComment(true)
		m.resetSearchMatchForRow()
		return m, nil

	case ActionPrevAllComment:
		m.goToPrevComment(true)
		m.resetSearchMatchForRow()
		return m, nil

	case ActionNextChange:
		m.goToNextChange()
		m.resetSearchMatchForRow()
		return m, nil

	case ActionPrevChange:
		m.goToPrevChange()
		m.resetSearchMatchForRow()
		return m, nil

	case ActionNarrowToggle:
		m.toggleNarrow()
		return m, nil

	case ActionFoldToggle:
		return m.handleFoldToggle()

	case ActionFoldToggleAll:
		return m.handleFoldToggleAll()

	case ActionFullFileToggle:
		return m.handleFullFileToggle()

	case ActionEnter:
		if m.startComment() {
			return m, nil
		}

	case ActionYank:
		return m.handleYank()

	case ActionYankUnresolved:
		return m.handleYankComments(false)

	case ActionYankAllComments:
		return m.handleYankComments(true)

	case ActionRefreshLayout:
		refreshStart := time.Now()
		m.RefreshLayout()
		if !m.statusErrorSetSince(refreshStart) {
			m.statusMessage = "Refreshed"
			m.statusMessageTime = time.Now()
		}

	case ActionHardReset:
		cmd := m.handleHardReset()
		return m, cmd

	case ActionSnapshot:
		if cmd := m.handleSnapshot(); cmd != nil {
			return m, cmd
		}

	case ActionSnapshotToggle:
		if cmd := m.handleSnapshotToggle(); cmd != nil {
			return m, cmd
		}

	case ActionVisualMode:
		m.w().visualSelection.Active = true
		m.w().visualSelection.AnchorRow = m.w().scroll
		return m, nil

	case ActionMoveDetect:
		ci := m.currentCommitIndex()
		if m.moveDetectCommits == nil {
			m.moveDetectCommits = make(map[int]bool)
		}
		m.moveDetectCommits[ci] = !m.moveDetectCommits[ci]
		enabled := m.moveDetectCommits[ci]
		if enabled {
			if ci >= 0 && ci < len(m.commits) && !m.commits[ci].FilesLoaded && m.git != nil {
				m.loadCommitDiff(ci)
				if !m.commits[ci].FilesLoaded {
					// The load failed and set a status error; leave move
					// detection off rather than report "no moved blocks".
					m.moveDetectCommits[ci] = false
					return m, nil
				}
			}
			if m.moveDetectResults == nil {
				m.moveDetectResults = make(map[int]*movedetect.Result)
			}
			if m.moveDetectResults[ci] == nil {
				m.moveDetectResults[ci] = m.computeMoveDetectForCommit(ci)
			}
		}
		m.invalidateAllRowCaches()
		if enabled {
			r := m.moveDetectResults[ci]
			n := 0
			if r != nil {
				n = r.MaxGroup
			}
			if n == 0 {
				m.statusMessage = "move detect: no moved blocks found"
			} else {
				m.statusMessage = fmt.Sprintf("move detect: %d moved block(s)", n)
			}
		} else {
			m.statusMessage = "move detect: off"
		}
		m.statusMessageTime = time.Now()
		return m, nil

	case ActionCommentToggle:
		if len(m.collapsedComments) > 0 {
			m.collapsedComments = make(map[string]bool)
			m.commentDisplayMode = CommentShowUnresolved
			m.statusMessage = "Comments: unresolved only"
			m.statusMessageTime = time.Now()
			m.rebuildAllRowCachesPreservingCursor()
			return m, nil
		}
		switch m.commentDisplayMode {
		case CommentShowUnresolved:
			m.commentDisplayMode = CommentShowAll
			m.statusMessage = "Comments: all"
		case CommentShowAll:
			m.commentDisplayMode = CommentShowNone
			m.statusMessage = "Comments: hidden"
		case CommentShowNone:
			m.commentDisplayMode = CommentShowUnresolved
			m.statusMessage = "Comments: unresolved only"
		}
		m.statusMessageTime = time.Now()
		m.rebuildAllRowCachesPreservingCursor()
		return m, nil

	case ActionBranchFilter:
		switch m.commentBranchFilter {
		case CommentBranchCurrent:
			m.commentBranchFilter = CommentBranchAll
			m.statusMessage = "Comments: all branches"
		case CommentBranchAll:
			m.commentBranchFilter = CommentBranchCurrent
			m.statusMessage = "Comments: current branch"
		}
		m.statusMessageTime = time.Now()
		m.recomputeCommentCounts()
		m.rebuildAllRowCachesPreservingCursor()
		return m, nil

	case ActionResolveToggle:
		m.toggleResolveComment()
		return m, nil

	case ActionVisualExit:
		if m.w().visualSelection.Active {
			m.w().visualSelection.Active = false
		}
		return m, nil

	case ActionWinSplitV:
		return m.windowSplitVertical()
	case ActionWinSplitH:
		return m.windowSplitHorizontal()
	case ActionWinClose:
		return m.windowClose()
	case ActionWinFocusLeft:
		return m.windowFocusLeft()
	case ActionWinFocusRight:
		return m.windowFocusRight()
	case ActionWinFocusUp:
		return m.windowFocusUp()
	case ActionWinFocusDown:
		return m.windowFocusDown()
	case ActionWinResizeLeft:
		return m.windowResizeLeft()
	case ActionWinResizeRight:
		return m.windowResizeRight()
	case ActionWinResizeUp:
		return m.windowResizeUp()
	case ActionWinResizeDown:
		return m.windowResizeDown()
	}

	// Check if we should load more commits after scroll changes
	if m.shouldLoadMoreCommits() {
		return m, m.fetchMoreCommits()
	}

	return m, nil
}

// computeMoveDetectForCommit runs move detection for a single commit's files.
func (m Model) computeMoveDetectForCommit(ci int) *movedetect.Result {
	if ci < 0 || ci >= len(m.commitFileStarts) {
		return &movedetect.Result{}
	}
	start := m.commitFileStarts[ci]
	end := len(m.files)
	if ci+1 < len(m.commitFileStarts) {
		end = m.commitFileStarts[ci+1]
	}
	if start >= end {
		return &movedetect.Result{}
	}
	return movedetect.Detect(m.files[start:end], m.moveDetectMin, start)
}

// recomputeMoveDetectIfActive recomputes move detection for the commit
// containing fileIdx, but only if move detection is currently enabled for
// that commit. Called when pair indices change (semantic context expansion,
// fold reset, user context expansion).
func (m *Model) recomputeMoveDetectIfActive(fileIdx int) {
	if m.moveDetectResults == nil {
		return
	}
	ci := m.commitForFile(fileIdx)
	if !m.moveDetectCommits[ci] {
		delete(m.moveDetectResults, ci)
		return
	}
	m.moveDetectResults[ci] = m.computeMoveDetectForCommit(ci)
}

// cursorRowIdentity captures the "identity" of the row the cursor is on.
// This is used to preserve scroll position across fold changes and resize.
// Using RowKind ensures this stays in sync with displayRow types automatically.
type cursorRowIdentity struct {
	kind        RowKind // row type - must match for non-content rows
	fileIndex   int     // file this row belongs to (-1 for commit rows)
	commitIndex int     // commit this row belongs to (for commit headers/body)
	// For blank rows, which blank row within the file's blank area (0-indexed)
	blankIndex int
	// For commit body rows, which body row within the commit (0-indexed)
	commitBodyIndex int
	// For commit info body rows, which body row within the info section (0-indexed)
	commitInfoBodyIndex int
	// For structural diff rows, which row within the file's structural diff area (0-indexed)
	structuralDiffIndex int
	// For comment rows, identify by the line they belong to, comment ID, and position within the box
	commentLineNum  int
	commentID       string
	commentRowIndex int
	// For content rows, the line numbers to match
	oldNum int
	newNum int
	// For separator rows (top, middle, bottom): the first old and new line
	// numbers of the hunk that follows (0 when there is none, as for a
	// trailing separator), so the cursor keeps its separator when a hunk
	// appears above it; and which separator of that kind within the file
	// (0-indexed), the fallback when the hunk's lines changed too
	separatorOld   int
	separatorNew   int
	separatorIndex int
}

// getCursorRowIdentity returns the identity of the row at the cursor position.
func (m Model) getCursorRowIdentity() cursorRowIdentity {
	return m.rowIdentityAt(m.cursorLine())
}

// rowIdentityAt returns the identity of the row at index cursorPos, clamped to
// the rows there are.
func (m Model) rowIdentityAt(cursorPos int) cursorRowIdentity {
	// Use cached rows if valid, otherwise rebuild
	rows := m.w().cachedRows
	if !m.w().rowsCacheValid {
		rows = m.buildRows()
	}

	// Clamp to valid range
	if cursorPos < 0 {
		cursorPos = 0
	}
	if cursorPos >= len(rows) {
		cursorPos = len(rows) - 1
	}
	if cursorPos < 0 {
		return cursorRowIdentity{}
	}

	row := &rows[cursorPos]

	// For blank rows, count which blank row this is within the file's blank area
	blankIndex := 0
	if row.kind == RowKindBlank {
		for i := cursorPos - 1; i >= 0; i-- {
			if rows[i].kind == RowKindBlank && rows[i].fileIndex == row.fileIndex {
				blankIndex++
			} else {
				break
			}
		}
	}

	// For commit body rows, count which body row this is within the commit
	commitBodyIndex := 0
	if row.kind == RowKindCommitBody {
		for i := cursorPos - 1; i >= 0; i-- {
			if rows[i].kind == RowKindCommitBody && rows[i].commitIndex == row.commitIndex {
				commitBodyIndex++
			} else {
				break
			}
		}
	}

	// For structural diff rows, count which row this is within the file's structural diff area
	structuralDiffIndex := 0
	if row.kind == RowKindStructuralDiff {
		for i := cursorPos - 1; i >= 0; i-- {
			if rows[i].kind == RowKindStructuralDiff && rows[i].fileIndex == row.fileIndex {
				structuralDiffIndex++
			} else {
				break
			}
		}
	}

	// For separator rows, the hunk below it, and the file's separators of
	// this kind above it
	separatorIndex := 0
	var separatorOld, separatorNew int
	if isSeparatorRowKind(row.kind) {
		for i := cursorPos - 1; i >= 0 && rows[i].fileIndex == row.fileIndex; i-- {
			if rows[i].kind == row.kind {
				separatorIndex++
			}
		}
		separatorOld, separatorNew = hunkStartBelow(rows, cursorPos)
	}

	// For commit info body rows, count which row this is within the info section
	commitInfoBodyIndex := 0
	if row.kind == RowKindCommitInfoBody {
		for i := cursorPos - 1; i >= 0; i-- {
			if rows[i].kind == RowKindCommitInfoBody && rows[i].commitIndex == row.commitIndex {
				commitInfoBodyIndex++
			} else {
				break
			}
		}
	}

	return cursorRowIdentity{
		kind:                row.kind,
		fileIndex:           row.fileIndex,
		commitIndex:         row.commitIndex,
		blankIndex:          blankIndex,
		commitBodyIndex:     commitBodyIndex,
		commitInfoBodyIndex: commitInfoBodyIndex,
		structuralDiffIndex: structuralDiffIndex,
		separatorIndex:      separatorIndex,
		separatorOld:        separatorOld,
		separatorNew:        separatorNew,
		commentLineNum:      row.commentLineNum,
		commentID:           row.commentID,
		commentRowIndex:     row.commentRowIndex,
		oldNum:              row.pair.Old.Num,
		newNum:              row.pair.New.Num,
	}
}

// findRowOrNearestAbove finds the row matching identity, or the nearest header/separator above.
// Returns the line index of the found row.
func (m Model) findRowOrNearestAbove(identity cursorRowIdentity) int {
	// Use cached rows if valid, otherwise rebuild
	rows := m.w().cachedRows
	if !m.w().rowsCacheValid {
		rows = m.buildRows()
	}
	if len(rows) == 0 {
		return 0
	}

	// Track blanks seen per file for matching specific blank rows
	blanksSeen := 0
	lastFileIndexForBlanks := -2 // Start with invalid value

	// Track commit body rows seen per commit for matching specific body rows
	commitBodySeen := 0
	lastCommitIndex := -2 // Start with invalid value

	// Track commit info body rows seen per commit for matching specific body rows
	commitInfoBodySeen := 0
	lastCommitIndexForInfo := -2 // Start with invalid value

	// Track structural diff rows seen per file for matching specific rows
	structuralDiffSeen := 0
	lastFileIndexForStructDiff := -2 // Start with invalid value

	// A separator is found by the hunk that follows it, then by ordinal.
	if isSeparatorRowKind(identity.kind) {
		if i, ok := findSeparatorRow(rows, identity); ok {
			return i
		}
	}

	// Separators of the identity's kind seen in its file
	separatorsSeen := 0

	// First, try to find an exact match
	for i := range rows {
		row := &rows[i]
		// Reset blank counter when file changes
		if row.fileIndex != lastFileIndexForBlanks {
			blanksSeen = 0
			lastFileIndexForBlanks = row.fileIndex
		}

		// Reset commit body counter when commit changes
		if row.commitIndex != lastCommitIndex {
			commitBodySeen = 0
			lastCommitIndex = row.commitIndex
		}

		// Reset commit info body counter when commit changes
		if row.commitIndex != lastCommitIndexForInfo {
			commitInfoBodySeen = 0
			lastCommitIndexForInfo = row.commitIndex
		}

		// Reset structural diff counter when file changes
		if row.fileIndex != lastFileIndexForStructDiff {
			structuralDiffSeen = 0
			lastFileIndexForStructDiff = row.fileIndex
		}

		if isSeparatorRowKind(identity.kind) && row.kind == identity.kind && row.fileIndex == identity.fileIndex {
			if separatorsSeen == identity.separatorIndex {
				return i
			}
			separatorsSeen++
			continue
		}

		if m.rowMatchesIdentity(row, identity, blanksSeen, commitBodySeen, commitInfoBodySeen, structuralDiffSeen) {
			return i
		}

		// Count blanks after checking (so first blank has index 0)
		if row.kind == RowKindBlank && row.fileIndex == identity.fileIndex {
			blanksSeen++
		}

		// Count commit body rows after checking (so first body row has index 0)
		if row.kind == RowKindCommitBody && row.commitIndex == identity.commitIndex {
			commitBodySeen++
		}

		// Count commit info body rows after checking (so first row has index 0)
		if row.kind == RowKindCommitInfoBody && row.commitIndex == identity.commitIndex {
			commitInfoBodySeen++
		}

		// Count structural diff rows after checking (so first row has index 0)
		if row.kind == RowKindStructuralDiff && row.fileIndex == identity.fileIndex {
			structuralDiffSeen++
		}
	}

	// A comment can move while files load: one matched by its text goes to its
	// exact line once that is known, maybe in another file. Follow it, in its
	// own file if it is shown there.
	if identity.kind == RowKindComment && identity.commentID != "" {
		moved := -1
		for i := range rows {
			row := &rows[i]
			if row.kind != RowKindComment || row.commentID != identity.commentID || row.commentRowIndex != identity.commentRowIndex {
				continue
			}
			if row.fileIndex == identity.fileIndex {
				return i
			}
			if moved < 0 {
				moved = i
			}
		}
		if moved >= 0 {
			return moved
		}
	}

	// No exact match — for comment rows, fall back to the content line
	// the comment was attached to (e.g. when the comment was deleted or shortened).
	if identity.kind == RowKindComment {
		for i := range rows {
			row := &rows[i]
			if row.kind == RowKindContent && row.fileIndex == identity.fileIndex &&
				row.pair.New.Num == identity.commentLineNum {
				return i
			}
		}
	}

	// For other rows, find the nearest header or separator above the original position.
	// For commit rows, find the commit header; for file rows, find the file header.
	lastHeaderOrSep := 0
	for i := range rows {
		row := &rows[i]
		// For commit-related rows (fileIndex == -1), stop when we pass the target commit
		if identity.fileIndex == -1 {
			if row.commitIndex > identity.commitIndex {
				break
			}
			if row.kind == RowKindCommitHeader && row.commitIndex == identity.commitIndex {
				lastHeaderOrSep = i
			}
		} else {
			// For file rows, stop when we pass the target file
			if row.fileIndex > identity.fileIndex {
				break
			}
			if row.kind == RowKindHeader || row.kind == RowKindSeparator {
				lastHeaderOrSep = i
			}
		}
	}

	return lastHeaderOrSep
}

// rowMatchesIdentity checks if a row matches the given identity.
// isSeparatorRowKind reports whether kind is one of a hunk separator's rows.
func isSeparatorRowKind(kind RowKind) bool {
	return kind == RowKindSeparatorTop || kind == RowKindSeparator || kind == RowKindSeparatorBottom
}

// hunkStartBelow returns the first old and new line numbers of the hunk
// that follows the separator row at pos (0 for a side with none, or both
// when no hunk follows in the file).
func hunkStartBelow(rows []displayRow, pos int) (oldNum, newNum int) {
	file := rows[pos].fileIndex
	i := pos + 1
	for i < len(rows) && rows[i].fileIndex == file && isSeparatorRowKind(rows[i].kind) {
		i++
	}
	for ; i < len(rows) && rows[i].fileIndex == file && !isSeparatorRowKind(rows[i].kind); i++ {
		if rows[i].kind != RowKindContent {
			continue
		}
		if oldNum == 0 {
			oldNum = rows[i].pair.Old.Num
		}
		if newNum == 0 {
			newNum = rows[i].pair.New.Num
		}
		if oldNum > 0 && newNum > 0 {
			break
		}
	}
	return oldNum, newNum
}

// findSeparatorRow finds the separator of identity's kind and file that
// precedes the same hunk: by both its first old and new line numbers, else
// by either one (an edit above shifts the new side only, an edit to the
// base the old side only). A separator with no hunk below (trailing)
// matches only another such one. Reports false when none does, so the
// caller falls back to the separator's ordinal.
func findSeparatorRow(rows []displayRow, identity cursorRowIdentity) (int, bool) {
	type candidate struct{ pos, oldNum, newNum int }
	var cands []candidate
	for i := range rows {
		row := &rows[i]
		if row.kind == identity.kind && row.fileIndex == identity.fileIndex {
			o, n := hunkStartBelow(rows, i)
			cands = append(cands, candidate{i, o, n})
		}
	}
	trailing := identity.separatorOld == 0 && identity.separatorNew == 0
	for _, c := range cands {
		if c.oldNum == identity.separatorOld && c.newNum == identity.separatorNew {
			return c.pos, true
		}
	}
	if trailing {
		return 0, false
	}
	if identity.separatorOld > 0 {
		for _, c := range cands {
			if c.oldNum == identity.separatorOld {
				return c.pos, true
			}
		}
	}
	if identity.separatorNew > 0 {
		for _, c := range cands {
			if c.newNum == identity.separatorNew {
				return c.pos, true
			}
		}
	}
	return 0, false
}

// For blank rows, blanksSeen tracks how many blanks we've seen for this file.
// For commit body rows, commitBodySeen tracks how many body rows we've seen for this commit.
// For structural diff rows, structuralDiffSeen tracks how many rows we've seen for this file.
func (m Model) rowMatchesIdentity(row *displayRow, identity cursorRowIdentity, blanksSeen, commitBodySeen, commitInfoBodySeen, structuralDiffSeen int) bool {
	// File index must match
	if row.fileIndex != identity.fileIndex {
		return false
	}

	// For non-content rows, kind must match exactly
	switch identity.kind {
	case RowKindHeader:
		return row.kind == RowKindHeader
	case RowKindHeaderSpacer:
		return row.kind == RowKindHeaderSpacer
	case RowKindHeaderTopBorder:
		return row.kind == RowKindHeaderTopBorder
	case RowKindBlank:
		// Match the specific blank row by index within the file
		return row.kind == RowKindBlank && blanksSeen == identity.blankIndex
	case RowKindSeparatorTop:
		return row.kind == RowKindSeparatorTop
	case RowKindSeparator:
		return row.kind == RowKindSeparator
	case RowKindSeparatorBottom:
		return row.kind == RowKindSeparatorBottom
	case RowKindTruncationIndicator, RowKindBinaryIndicator, RowKindPaginationIndicator:
		// One of each at most in a file, or for pagination in the view
		return row.kind == identity.kind
	case RowKindCommitHeader:
		return row.kind == RowKindCommitHeader && row.commitIndex == identity.commitIndex
	case RowKindCommitHeaderTopBorder:
		return row.kind == RowKindCommitHeaderTopBorder && row.commitIndex == identity.commitIndex
	case RowKindCommitHeaderBottomBorder:
		return row.kind == RowKindCommitHeaderBottomBorder && row.commitIndex == identity.commitIndex
	case RowKindCommitBody:
		// Match the specific commit body row by index within the commit
		return row.kind == RowKindCommitBody && row.commitIndex == identity.commitIndex && commitBodySeen == identity.commitBodyIndex
	case RowKindCommitInfoHeader:
		return row.kind == RowKindCommitInfoHeader && row.commitIndex == identity.commitIndex
	case RowKindCommitInfoBottomBorder:
		return row.kind == RowKindCommitInfoBottomBorder && row.commitIndex == identity.commitIndex
	case RowKindCommitInfoBody:
		// Match the specific commit info body row by index within the info section
		return row.kind == RowKindCommitInfoBody && row.commitIndex == identity.commitIndex && commitInfoBodySeen == identity.commitInfoBodyIndex
	case RowKindStructuralDiff:
		// Match the specific structural diff row by index within the file
		return row.kind == RowKindStructuralDiff && structuralDiffSeen == identity.structuralDiffIndex
	case RowKindComment:
		// Match by the line the comment belongs to, comment ID, and position within the box
		return row.kind == RowKindComment && row.commentLineNum == identity.commentLineNum &&
			row.commentID == identity.commentID && row.commentRowIndex == identity.commentRowIndex
	case RowKindContent:
		// For content rows, match by line numbers
		// Handle cases where one side might be 0 (added/removed lines)
		if row.kind != RowKindContent {
			return false
		}
		if identity.oldNum > 0 && row.pair.Old.Num == identity.oldNum {
			return true
		}
		if identity.newNum > 0 && row.pair.New.Num == identity.newNum {
			return true
		}
		// If both are 0, no match (can't identify the row)
		return false
	}

	return false
}

// adjustScrollToRow adjusts scroll so the cursor points to the given row index.
func (m *Model) adjustScrollToRow(rowIndex int) {
	// In the new cursor model, scroll directly represents the cursor line
	m.w().scroll = rowIndex
	m.clampScroll()
}

// nextFoldLevel returns the next fold level.
// Cycle: Normal -> Expanded -> Folded -> Normal
// (structural diff -> hunks -> header only -> structural diff)
func (m Model) nextFoldLevel(current sidebyside.FoldLevel) sidebyside.FoldLevel {
	return current.NextLevel()
}

// nextFoldLevelForFile returns the next fold level for a specific file.
// Like nextFoldLevel but also skips FoldStructure for binary files
// (binary files have no structural diff).
func (m Model) nextFoldLevelForFile(currentLevel sidebyside.FoldLevel, fp sidebyside.FilePair) sidebyside.FoldLevel {
	next := currentLevel.NextLevel()
	if fp.IsBinary && next == sidebyside.FoldStructure {
		// Skip FoldStructure for binary files
		return next.NextLevel() // Returns FoldHunks
	}
	return next
}

// handleFoldToggle cycles the fold level of the current file or commit,
// but only when on the respective header row.
func (m Model) handleFoldToggle() (tea.Model, tea.Cmd) {
	// If cursor is on commit info header, toggle commit info expanded
	if m.isOnCommitInfoHeader() {
		return m.handleCommitInfoFoldToggle()
	}

	// If cursor is on commit header, do commit fold cycle
	if m.isOnCommitHeader() {
		return m.handleCommitFoldCycle()
	}

	// If on a comment box row, toggle fold for that individual comment
	if !m.isOnFileHeader() {
		rows := m.getRows()
		cursorPos := m.cursorLine()
		if cursorPos >= 0 && cursorPos < len(rows) {
			row := rows[cursorPos]
			if row.kind == RowKindComment && row.commentID != "" {
				m.collapsedComments[row.commentID] = !m.collapsedComments[row.commentID]
				m.rebuildAllRowCachesPreservingCursor()
				return m, nil
			}
		}

		// If on a content line with a comment thread, toggle all comments in thread
		if key, ok := m.findCommentForContentLine(); ok {
			thread := m.comments[key]
			if len(thread) > 0 {
				for _, c := range thread {
					if c.ID != "" {
						m.collapsedComments[c.ID] = !m.collapsedComments[c.ID]
					}
				}
				m.rebuildAllRowCachesPreservingCursor()
				return m, nil
			}
		}
		return m.handleContextExpand()
	}

	fileIdx := m.currentFileIndex()
	if fileIdx < 0 || fileIdx >= len(m.files) {
		return m, nil
	}

	// Capture cursor identity before fold change
	identity := m.getCursorRowIdentity()

	newLevel := m.nextFoldLevelForFile(m.fileFoldLevel(fileIdx), m.files[fileIdx])
	m.setFileFoldLevel(fileIdx, newLevel)
	wasFull, pairsBefore := m.files[fileIdx].ShowFullFile, len(m.files[fileIdx].Pairs)
	// Clear full-file view when cycling away from FoldHunks
	if newLevel != sidebyside.FoldHunks {
		m.files[fileIdx].ShowFullFile = false
	}
	// Reset pairs to original state (undo any user context expansion)
	m.files[fileIdx].ResetPairs()
	if m.files[fileIdx].ShowFullFile != wasFull || len(m.files[fileIdx].Pairs) != pairsBefore {
		m.markRowsDirty() // the other window shows these too
	}
	// Recompute move detection if active — pair indices changed
	m.recomputeMoveDetectIfActive(fileIdx)

	// If file is expanded beyond FoldHeader, ensure parent commit is at least CommitFileHeaders
	// (so the file is visible), but don't force CommitFileHunks (keep commit info fold state independent)
	if newLevel != sidebyside.FoldHeader && len(m.commits) > 0 {
		commitIdx := m.commitForFile(fileIdx)
		if commitIdx >= 0 && commitIdx < len(m.commits) {
			if m.commitFoldLevel(commitIdx) == sidebyside.CommitFolded {
				m.setCommitFoldLevel(commitIdx, sidebyside.CommitFileHeaders)
			}
		}
	}

	// If expanding to show content (hunks or structure), ensure the parent
	// commit's diff is loaded (skeleton → real files) and content/highlighting
	// are ready so the first render is complete.
	if newLevel == sidebyside.FoldHunks || newLevel == sidebyside.FoldStructure {
		if len(m.commits) > 0 && m.git != nil {
			commitIdx := m.commitForFile(fileIdx)
			if commitIdx >= 0 && commitIdx < len(m.commits) && !m.commits[commitIdx].FilesLoaded {
				m.loadCommitDiff(commitIdx)
			}
		}
		m.loadAndHighlightFileSync(fileIdx)
	}

	m.calculateTotalLines()

	// Preserve scroll position
	newRowIdx := m.findRowOrNearestAbove(identity)
	m.adjustScrollToRow(newRowIdx)

	return m, nil
}

// handleFullFileToggle toggles the full-file content view for the current file.
// When enabled, FoldHunks shows full file content (with diff alignment) instead of hunks.
// This is independent of the fold cycle — Tab still cycles normally.
func (m Model) handleFullFileToggle() (tea.Model, tea.Cmd) {
	fileIdx := m.currentFileIndex()
	if fileIdx < 0 || fileIdx >= len(m.files) {
		return m, nil
	}

	// Capture cursor identity before layout change
	identity := m.getCursorRowIdentity()

	// When cursor is on a hunk separator, determine a target line number to
	// navigate to after the layout changes (separators disappear in full-file view).
	targetNewLineNum := m.fullFileToggleSeparatorTarget(fileIdx)

	// If file is not at FoldHunks, expand it first
	if m.fileFoldLevel(fileIdx) != sidebyside.FoldHunks {
		m.setFileFoldLevel(fileIdx, sidebyside.FoldHunks)
		// Ensure parent commit is visible
		if len(m.commits) > 0 {
			commitIdx := m.commitForFile(fileIdx)
			if commitIdx >= 0 && commitIdx < len(m.commits) {
				if m.commitFoldLevel(commitIdx) == sidebyside.CommitFolded {
					m.setCommitFoldLevel(commitIdx, sidebyside.CommitFileHeaders)
				}
			}
		}
	}

	// Toggle full-file view, in every window that shows the file
	m.files[fileIdx].ShowFullFile = !m.files[fileIdx].ShowFullFile
	m.markRowsDirty()

	// When enabling full-file view, also narrow to this file if not already narrowed
	if m.files[fileIdx].ShowFullFile && !m.w().narrow.Active {
		m.w().narrow = NarrowScope{
			Active:    true,
			CommitIdx: m.commitForFile(fileIdx),
			FileIdx:   fileIdx,
			HunkIdx:   -1,
		}
	}

	// If enabling full-file, ensure content and highlighting are loaded, before
	// the cursor is placed: they change the rows.
	if m.files[fileIdx].ShowFullFile {
		m.loadAndHighlightFileSync(fileIdx)
	}

	m.calculateTotalLines()

	// Position cursor after layout change
	if targetNewLineNum > 0 && m.files[fileIdx].ShowFullFile {
		// Cursor was on a separator — find the target line in the new layout
		newRowIdx := m.findRowByNewLineNum(fileIdx, targetNewLineNum)
		m.adjustScrollToRow(newRowIdx)
	} else {
		// Normal identity-based scroll preservation
		newRowIdx := m.findRowOrNearestAbove(identity)
		m.adjustScrollToRow(newRowIdx)
	}

	return m, nil
}

// fullFileToggleSeparatorTarget determines the target new-side line number when
// toggling full-file view while the cursor is on a hunk separator.
// Returns 0 if cursor is not on a separator.
//
// Rules:
//   - SeparatorTop: go to last content line above the separator.
//   - SeparatorBottom: go to first content line below the separator.
//   - Separator (middle): if a breadcrumb exists, go to the innermost entry's
//     start line; otherwise go to the first content line below.
func (m Model) fullFileToggleSeparatorTarget(fileIdx int) int {
	rows := m.w().cachedRows
	if !m.w().rowsCacheValid {
		rows = m.buildRows()
	}
	cursorPos := m.cursorLine()
	if cursorPos < 0 || cursorPos >= len(rows) {
		return 0
	}
	row := rows[cursorPos]

	switch row.kind {
	case RowKindSeparatorTop:
		// Go to last content line above the separator
		if lineNum := m.separatorContentAbove(rows, cursorPos, fileIdx); lineNum > 0 {
			return lineNum
		}
		return 0

	case RowKindSeparatorBottom:
		return m.separatorContentBelow(rows, cursorPos, fileIdx)

	case RowKindSeparator:
		return m.separatorMiddleTarget(rows, cursorPos, fileIdx)
	}

	return 0
}

// separatorContentAbove returns the new-side line number of the last content row
// above cursorPos in the same file, or 0 if none found.
func (m Model) separatorContentAbove(rows []displayRow, cursorPos int, fileIdx int) int {
	for i := cursorPos - 1; i >= 0; i-- {
		if rows[i].kind == RowKindContent && rows[i].fileIndex == fileIdx {
			if rows[i].pair.New.Num > 0 {
				return rows[i].pair.New.Num
			}
			if rows[i].pair.Old.Num > 0 {
				return rows[i].pair.Old.Num
			}
		}
	}
	return 0
}

// separatorContentBelow returns the new-side line number of the first content row
// below cursorPos in the same file, or 0 if none found.
func (m Model) separatorContentBelow(rows []displayRow, cursorPos int, fileIdx int) int {
	for i := cursorPos + 1; i < len(rows); i++ {
		if rows[i].kind == RowKindContent && rows[i].fileIndex == fileIdx {
			if rows[i].pair.New.Num > 0 {
				return rows[i].pair.New.Num
			}
			if rows[i].pair.Old.Num > 0 {
				return rows[i].pair.Old.Num
			}
		}
		if rows[i].fileIndex != fileIdx {
			break
		}
	}
	return 0
}

// separatorMiddleTarget returns the target line for a middle separator row:
// use the breadcrumb's innermost entry start line if available, otherwise
// fall back to the first content line below.
func (m Model) separatorMiddleTarget(rows []displayRow, cursorPos int, fileIdx int) int {
	// Find the Separator row (middle) in this separator block for its chunkStartLine
	sepRow := rows[cursorPos]
	if sepRow.kind != RowKindSeparator {
		// We're on Top or Bottom — scan for the middle row in this block
		for i := cursorPos - 1; i <= cursorPos+2 && i < len(rows); i++ {
			if i >= 0 && rows[i].kind == RowKindSeparator && rows[i].fileIndex == fileIdx {
				sepRow = rows[i]
				break
			}
		}
	}

	if sepRow.chunkStartLine > 0 {
		entries := m.getStructureAtLine(fileIdx, sepRow.chunkStartLine)
		if len(entries) > 0 {
			return entries[len(entries)-1].StartLine
		}
	}
	// No breadcrumb — go to first content line below
	return m.separatorContentBelow(rows, cursorPos, fileIdx)
}

// findRowByNewLineNum finds the row in the current layout that matches the given
// new-side line number for a specific file. Falls back to the nearest row above.
func (m Model) findRowByNewLineNum(fileIdx int, targetLineNum int) int {
	rows := m.w().cachedRows
	if !m.w().rowsCacheValid {
		rows = m.buildRows()
	}

	bestIdx := 0
	for i, row := range rows {
		if row.fileIndex != fileIdx {
			continue
		}
		if row.kind != RowKindContent {
			continue
		}
		if row.pair.New.Num == targetLineNum {
			return i
		}
		// Track the closest content row at or before the target
		if row.pair.New.Num > 0 && row.pair.New.Num < targetLineNum {
			bestIdx = i
		}
	}
	return bestIdx
}

// handleFoldToggleAll cycles the fold level for all commits.
// When in narrow mode, only affects the narrowed scope.
// Commit visibility levels:
//   - CommitFolded (just commit header)
//   - CommitFileHeaders (commit + file headers)
//   - CommitFileStructure (commit + file headers + structural diff)
//   - CommitFileHunks (commit + file headers + hunks + info expanded)
//
// If all commits are at the same level, advance to next level.
// If commits are at different levels (mixed), collapse all to level 1.
func (m Model) handleFoldToggleAll() (tea.Model, tea.Cmd) {
	// Fall back to legacy file-based behavior if no commits
	if len(m.commits) == 0 {
		return m.handleFoldToggleAllFiles()
	}

	// When narrowed to a file, delegate to file-based toggle (single file)
	if m.w().narrow.Active && m.w().narrow.FileIdx >= 0 {
		return m.handleFoldToggleAllFiles()
	}

	// Capture cursor identity before fold change
	identity := m.getCursorRowIdentity()

	// Determine which commits to operate on
	startCommit, endCommit := 0, len(m.commits)
	if m.w().narrow.Active && m.w().narrow.CommitIdx >= 0 {
		// Narrowed to a commit: only toggle that commit
		startCommit = m.w().narrow.CommitIdx
		endCommit = m.w().narrow.CommitIdx + 1
	}

	// Check the effective level of commits in scope
	firstEffective, firstConsistent := m.effectiveCommitLevel(startCommit)
	allConsistent := firstConsistent
	for i := startCommit + 1; i < endCommit; i++ {
		effective, consistent := m.effectiveCommitLevel(i)
		if !consistent || effective != firstEffective {
			allConsistent = false
			break
		}
	}

	// In diff view (no commit metadata), CommitFolded is meaningless —
	// there's no commit header to collapse to. Skip it in the cycle.
	skipFolded := !m.hasCommitInfo()

	var newLevel sidebyside.CommitFoldLevel
	if allConsistent {
		// All same and consistent — advance to next level in the cycle
		newLevel = firstEffective.NextLevel()
	} else {
		// Mixed or inconsistent — reset all to folded
		newLevel = sidebyside.CommitFolded
	}
	if skipFolded && newLevel == sidebyside.CommitFolded {
		newLevel = newLevel.NextLevel()
	}

	// When total files exceed the expand-all budget, limit the cycle to
	// CommitFolded ↔ CommitFileHeaders. This prevents expensive sync loading
	// of content for many commits. Individual commit expansion (Tab) is unaffected.
	// Skip when CommitFolded is not in the cycle (diff view without metadata) —
	// there's no cheaper level to fall back to.
	if !skipFolded && len(m.files) > m.expandAllBudget && newLevel > sidebyside.CommitFileHeaders {
		newLevel = sidebyside.CommitFolded
	}

	// Apply the new level to commits in scope
	m.setCommitsToLevel(startCommit, endCommit, newLevel)

	m.calculateTotalLines()

	// Preserve scroll position
	newRowIdx := m.findRowOrNearestAbove(identity)
	m.adjustScrollToRow(newRowIdx)

	// Load diff content + highlighting when expanding to show structure or beyond.
	// Diff loading (skeleton → real files) is deferred to here rather than
	// CommitFileHeaders so that shift-tab to file headers stays instant.
	if newLevel >= sidebyside.CommitFileStructure {
		for ci := startCommit; ci < endCommit; ci++ {
			if !m.commits[ci].FilesLoaded && m.git != nil {
				m.loadCommitDiff(ci)
			}
		}
		for ci := startCommit; ci < endCommit; ci++ {
			startIdx := m.commitFileStarts[ci]
			endIdx := len(m.files)
			if ci+1 < len(m.commits) {
				endIdx = m.commitFileStarts[ci+1]
			}
			for i := startIdx; i < endIdx; i++ {
				m.loadAndHighlightFileSync(i)
			}
		}
		m.calculateTotalLines()
	}

	return m, nil
}

// effectiveCommitLevel determines which CommitFoldLevel best matches the actual
// state of a commit's files and info. If all files are at the same fold level and
// the info expanded state matches a known level, returns (level, true).
// If files are mixed or the combo doesn't match any level, returns (CommitFolded, false).
func (m Model) effectiveCommitLevel(commitIdx int) (sidebyside.CommitFoldLevel, bool) {
	storedLevel := m.commitFoldLevel(commitIdx)

	// CommitFolded is always consistent (files are hidden)
	if storedLevel == sidebyside.CommitFolded {
		return storedLevel, true
	}

	// Check all files are at the same fold level
	startIdx := m.commitFileStarts[commitIdx]
	endIdx := len(m.files)
	if commitIdx+1 < len(m.commitFileStarts) {
		endIdx = m.commitFileStarts[commitIdx+1]
	}
	if startIdx >= endIdx {
		return storedLevel, true
	}

	firstFileFold := m.fileFoldLevel(startIdx)
	for i := startIdx + 1; i < endIdx; i++ {
		if m.fileFoldLevel(i) != firstFileFold {
			return sidebyside.CommitFolded, false // Mixed file levels
		}
	}

	// All files at same level. Find which CommitFoldLevel matches both
	// the file fold level and the info expanded state.
	infoExpanded := m.isCommitInfoExpanded(commitIdx)
	for _, level := range sidebyside.CommitCycle {
		if level == sidebyside.CommitFolded {
			continue // Skip — commit is visible, not folded
		}
		if sidebyside.CommitFileFold[level] == firstFileFold &&
			sidebyside.CommitInfoExpandedAt[level] == infoExpanded {
			return level, true
		}
	}

	// Files are consistent but info+files combo doesn't match any level
	return sidebyside.CommitFolded, false
}

// setAllCommitsToLevel sets all commits and their files to the specified commit fold level.
func (m *Model) setAllCommitsToLevel(level sidebyside.CommitFoldLevel) {
	m.setCommitsToLevel(0, len(m.commits), level)
}

// setCommitsToLevel sets commits in range [start, end) and their files to the specified level.
// Uses CommitFileFold and CommitInfoExpandedAt tables for the mapping.
func (m *Model) setCommitsToLevel(start, end int, level sidebyside.CommitFoldLevel) {
	fileFold := sidebyside.CommitFileFold[level]
	infoExpanded := sidebyside.CommitInfoExpandedAt[level]

	for i := start; i < end && i < len(m.commits); i++ {
		m.setCommitFoldLevel(i, level)
		m.setCommitInfoExpanded(i, infoExpanded)

		// Set fold level for files belonging to this commit
		fileStart := m.commitFileStarts[i]
		fileEnd := len(m.files)
		if i+1 < len(m.commitFileStarts) {
			fileEnd = m.commitFileStarts[i+1]
		}
		for j := fileStart; j < fileEnd; j++ {
			m.setFileFoldLevel(j, fileFold)
		}
	}
}

// handleFoldToggleAllFiles is the legacy behavior for toggling all files
// when there are no commits (e.g., pager mode or tests that bypass commits).
// When in narrow mode with a file scope, only toggles that file.
func (m Model) handleFoldToggleAllFiles() (tea.Model, tea.Cmd) {
	if len(m.files) == 0 {
		return m, nil
	}

	// Capture cursor identity before fold change
	identity := m.getCursorRowIdentity()

	// Determine file range to operate on
	startFile, endFile := 0, len(m.files)
	if m.w().narrow.Active && m.w().narrow.FileIdx >= 0 {
		// Narrowed to a single file: only toggle that file
		startFile = m.w().narrow.FileIdx
		endFile = m.w().narrow.FileIdx + 1
	}

	// Check if all files in scope are at the same level
	firstLevel := m.fileFoldLevel(startFile)
	allSame := true
	for i := startFile + 1; i < endFile; i++ {
		if m.fileFoldLevel(i) != firstLevel {
			allSame = false
			break
		}
	}

	var newLevel sidebyside.FoldLevel
	if allSame {
		// All same - advance to next level (respecting pager mode)
		newLevel = m.nextFoldLevel(firstLevel)
	} else {
		// Different levels - collapse all to Header
		newLevel = sidebyside.FoldHeader
	}

	for i := startFile; i < endFile; i++ {
		m.setFileFoldLevel(i, newLevel)
	}

	m.calculateTotalLines()

	// Preserve scroll position
	newRowIdx := m.findRowOrNearestAbove(identity)
	m.adjustScrollToRow(newRowIdx)

	return m, nil
}

// currentFileIndex returns the index of the file at the cursor position.
// Returns -1 if cursor is on the summary row (no file association).
// This matches what the status bar displays.
func (m Model) currentFileIndex() int {
	if len(m.files) == 0 {
		return -1
	}

	cursorLine := m.cursorLine()

	// Use cursor position, not scroll position
	// This ensures Tab acts on the file shown in the status bar
	fileIdx, _ := m.fileAtLine(cursorLine)
	return fileIdx - 1 // fileAtLine returns 1-based, we need 0-based
}

// handleSearchInput handles keypresses while in search input mode.
func (m Model) handleSearchInput(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.Type {
	case tea.KeyEnter:
		m.flushDirtyRows() // the matches are row indices
		m.executeSearch()
		return m, nil

	case tea.KeyEsc:
		m.flushDirtyRows()
		m.cancelSearch()
		return m, nil

	case tea.KeyBackspace:
		if len(m.searchInput) > 0 {
			m.searchInput = m.searchInput[:len(m.searchInput)-1]
		}
		return m, nil

	case tea.KeySpace:
		m.searchInput += " "
		return m, nil

	case tea.KeyRunes:
		m.searchInput += string(msg.Runes)
		return m, nil
	}

	return m, nil
}

// handlePendingKey handles the next key in a multi-key sequence.
// Accumulates keys: if the accumulated sequence is still a prefix of a
// longer binding, it stays pending. Otherwise it tries to match a
// complete binding or cancels.
func (m Model) handlePendingKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	accumulated := m.pendingKey + " " + keyToken(msg)

	// If the accumulated sequence is still a prefix, stay pending
	if m.keys.prefixSet[accumulated] {
		m.pendingKey = accumulated
		m.prefixTimeoutGen++ // invalidate any stale prefix timeout
		return m, nil
	}

	// Not a prefix — try to dispatch as a complete binding
	prefix := m.pendingKey
	m.pendingKey = "" // Clear pending state

	action := resolveSequenceAction(prefix, msg, m.keys)
	if action != ActionNone {
		return m.dispatchWithModeChecks(action)
	}

	// Any follow-up key cancels the pending state without action.
	// For dual-use keys, only the timeout (no follow-up) fires the solo binding.
	return m, nil
}

// createWindowCopy creates a new window copying state from the current window.
func (m Model) createWindowCopy() *Window {
	currentWindow := m.w()
	newWindow := &Window{
		scroll:           currentWindow.scroll,
		hscroll:          currentWindow.hscroll,
		narrow:           currentWindow.narrow,
		fileFoldLevels:   make(map[int]sidebyside.FoldLevel),
		commitFoldLevels: make(map[int]sidebyside.CommitFoldLevel),
		cachedRows:       nil,
		rowsCacheValid:   false,
		totalLines:       currentWindow.totalLines,
		searchMatchIdx:   currentWindow.searchMatchIdx,
		searchMatchSide:  currentWindow.searchMatchSide,
	}

	// Copy fold state from current window
	for k, v := range currentWindow.fileFoldLevels {
		newWindow.fileFoldLevels[k] = v
	}
	for k, v := range currentWindow.commitFoldLevels {
		newWindow.commitFoldLevels[k] = v
	}

	return newWindow
}

// windowSplitVertical creates a new window as a vertical split (side-by-side).
// Maximum 2 windows.
func (m Model) windowSplitVertical() (tea.Model, tea.Cmd) {
	if len(m.windows) >= 2 {
		m.statusMessage = "Maximum 2 windows"
		m.statusMessageTime = time.Now()
		return m, nil
	}

	m.windows = append(m.windows, m.createWindowCopy())
	m.activeWindowIdx = len(m.windows) - 1 // Focus the new window
	m.windowSplitV = true                  // Mark as vertical split

	// Both windows are narrower than the one there was.
	m.rebuildAllRowCachesPreservingCursor()

	return m, nil
}

// windowSplitHorizontal creates a new window as a horizontal split (stacked top/bottom).
// Maximum 2 windows.
func (m Model) windowSplitHorizontal() (tea.Model, tea.Cmd) {
	if len(m.windows) >= 2 {
		m.statusMessage = "Maximum 2 windows"
		m.statusMessageTime = time.Now()
		return m, nil
	}

	m.windows = append(m.windows, m.createWindowCopy())
	m.activeWindowIdx = len(m.windows) - 1 // Focus the new window
	m.windowSplitV = false                 // Mark as horizontal split

	return m, nil
}

// windowClose closes the current window.
// Cannot close the last remaining window.
func (m Model) windowClose() (tea.Model, tea.Cmd) {
	if len(m.windows) <= 1 {
		m.statusMessage = "Cannot close last window"
		m.statusMessageTime = time.Now()
		return m, nil
	}

	// Remove current window
	m.windows = append(m.windows[:m.activeWindowIdx], m.windows[m.activeWindowIdx+1:]...)

	// Adjust active index if needed
	if m.activeWindowIdx >= len(m.windows) {
		m.activeWindowIdx = len(m.windows) - 1
	}

	// The window left takes the whole width.
	if m.windowSplitV {
		m.rebuildAllRowCachesPreservingCursor()
	}

	return m, nil
}

// windowFocusLeft moves focus to the left window (vertical split only).
func (m Model) windowFocusLeft() (tea.Model, tea.Cmd) {
	if len(m.windows) < 2 || !m.windowSplitV {
		return m, nil // Only works for vertical split
	}
	if m.activeWindowIdx > 0 {
		m.activeWindowIdx--
	}
	return m, nil
}

// windowFocusRight moves focus to the right window (vertical split only).
func (m Model) windowFocusRight() (tea.Model, tea.Cmd) {
	if len(m.windows) < 2 || !m.windowSplitV {
		return m, nil // Only works for vertical split
	}
	if m.activeWindowIdx < len(m.windows)-1 {
		m.activeWindowIdx++
	}
	return m, nil
}

// windowFocusUp moves focus to the upper window (horizontal split only).
func (m Model) windowFocusUp() (tea.Model, tea.Cmd) {
	if len(m.windows) < 2 || m.windowSplitV {
		return m, nil // Only works for horizontal split
	}
	if m.activeWindowIdx > 0 {
		m.activeWindowIdx--
	}
	return m, nil
}

// windowFocusDown moves focus to the lower window (horizontal split only).
func (m Model) windowFocusDown() (tea.Model, tea.Cmd) {
	if len(m.windows) < 2 || m.windowSplitV {
		return m, nil // Only works for horizontal split
	}
	if m.activeWindowIdx < len(m.windows)-1 {
		m.activeWindowIdx++
	}
	return m, nil
}

// windowResizeStep is the number of characters/lines to move the divider per resize.
const windowResizeStep = 8

// windowResizeLeft shrinks the left window (vertical split only).
func (m Model) windowResizeLeft() (tea.Model, tea.Cmd) {
	if len(m.windows) < 2 || !m.windowSplitV {
		return m, nil // Only works for vertical split
	}

	if m.width > 0 {
		stepRatio := float64(windowResizeStep) / float64(m.width)
		m.windowSplitRatio -= stepRatio
		if m.windowSplitRatio < 0.2 {
			m.windowSplitRatio = 0.2
		}
		m.rebuildAllRowCachesPreservingCursor()
	}
	return m, nil
}

// windowResizeRight grows the left window (vertical split only).
func (m Model) windowResizeRight() (tea.Model, tea.Cmd) {
	if len(m.windows) < 2 || !m.windowSplitV {
		return m, nil // Only works for vertical split
	}

	if m.width > 0 {
		stepRatio := float64(windowResizeStep) / float64(m.width)
		m.windowSplitRatio += stepRatio
		if m.windowSplitRatio > 0.8 {
			m.windowSplitRatio = 0.8
		}
		m.rebuildAllRowCachesPreservingCursor()
	}
	return m, nil
}

// windowResizeUp shrinks the top window (horizontal split only).
func (m Model) windowResizeUp() (tea.Model, tea.Cmd) {
	if len(m.windows) < 2 || m.windowSplitV {
		return m, nil // Only works for horizontal split
	}

	if m.height > 0 {
		stepRatio := float64(windowResizeStep) / float64(m.height)
		m.windowSplitRatioH -= stepRatio
		if m.windowSplitRatioH < 0.2 {
			m.windowSplitRatioH = 0.2
		}
	}
	return m, nil
}

// windowResizeDown grows the top window (horizontal split only).
func (m Model) windowResizeDown() (tea.Model, tea.Cmd) {
	if len(m.windows) < 2 || m.windowSplitV {
		return m, nil // Only works for horizontal split
	}

	if m.height > 0 {
		stepRatio := float64(windowResizeStep) / float64(m.height)
		m.windowSplitRatioH += stepRatio
		if m.windowSplitRatioH > 0.8 {
			m.windowSplitRatioH = 0.8
		}
	}
	return m, nil
}

// isNavigationTarget returns true if the row is a node header (commit,
// commit info, or file) for gj/gk navigation.
func isNavigationTarget(row displayRow) bool {
	return row.isCommitHeader || row.isCommitInfoHeader || row.isHeader
}

// goToNextHeading moves the cursor to the next node header
// (commit, commit info, or file).
func (m *Model) goToNextHeading() {
	rows := m.getRows()
	cursorPos := m.cursorLine()

	if cursorPos < 0 || cursorPos >= len(rows) {
		return
	}

	for i := cursorPos + 1; i < len(rows); i++ {
		if isNavigationTarget(rows[i]) {
			m.adjustScrollToRow(i)
			return
		}
	}
}

// goToPrevHeading moves the cursor to the previous node header
// (commit, commit info, or file).
func (m *Model) goToPrevHeading() {
	rows := m.getRows()
	cursorPos := m.cursorLine()

	if cursorPos < 0 || cursorPos >= len(rows) {
		return
	}

	for i := cursorPos - 1; i >= 0; i-- {
		if isNavigationTarget(rows[i]) {
			m.adjustScrollToRow(i)
			return
		}
	}
}

// isChangedContentRow returns true if the row is a content row with
// non-context changes (Added, Removed, or Empty on one side).
func isChangedContentRow(row displayRow) bool {
	if row.kind != RowKindContent {
		return false
	}
	return !(row.pair.Old.Type == sidebyside.Context && row.pair.New.Type == sidebyside.Context)
}

// goToNextChange moves the cursor to the start of the next change block.
// A change block is a contiguous run of non-context content rows.
// If currently inside a change block, skips past it first.
func (m *Model) goToNextChange() {
	rows := m.getRows()
	cursorPos := m.cursorLine()
	if cursorPos < 0 || cursorPos >= len(rows) {
		return
	}

	i := cursorPos
	// Skip past current change block if inside one.
	for i < len(rows) && isChangedContentRow(rows[i]) {
		i++
	}
	// Skip past non-change rows to find the next block.
	for i < len(rows) && !isChangedContentRow(rows[i]) {
		i++
	}
	if i < len(rows) {
		m.adjustScrollToRow(i)
	}
}

// goToPrevChange moves the cursor to the start of the previous change block.
// If inside a block but not at the start, goes to the start of the current block.
// If at the start of a block, goes to the start of the previous one.
func (m *Model) goToPrevChange() {
	rows := m.getRows()
	cursorPos := m.cursorLine()
	if cursorPos < 0 || cursorPos >= len(rows) {
		return
	}

	i := cursorPos
	if isChangedContentRow(rows[i]) {
		// Find start of current block.
		blockStart := i
		for blockStart > 0 && isChangedContentRow(rows[blockStart-1]) {
			blockStart--
		}
		if blockStart < i {
			// Inside block but not at start: go to start.
			m.adjustScrollToRow(blockStart)
			return
		}
		// At start of block: look for previous block.
		i = blockStart - 1
	} else {
		i = cursorPos - 1
	}

	// Skip backwards past non-change rows.
	for i >= 0 && !isChangedContentRow(rows[i]) {
		i--
	}
	if i < 0 {
		return
	}
	// Back up to the start of this block.
	for i > 0 && isChangedContentRow(rows[i-1]) {
		i--
	}
	m.adjustScrollToRow(i)
}

// commentTarget identifies a specific comment for navigation.
type commentTarget struct {
	key       commentKey
	commentID string
	created   time.Time // cached for efficient sorting
}

// goToNextComment moves the cursor to the next comment, even if the
// containing file or commit is folded. Unfolds as needed. Does not wrap.
func (m *Model) goToNextComment(includeAll bool) {
	target, ok := m.findNextCommentTarget(true, includeAll)
	if !ok {
		return
	}
	m.navigateToComment(target.key, target.commentID)
}

// goToPrevComment moves the cursor to the previous comment, even if the
// containing file or commit is folded. Unfolds as needed. Does not wrap.
func (m *Model) goToPrevComment(includeAll bool) {
	target, ok := m.findNextCommentTarget(false, includeAll)
	if !ok {
		return
	}
	m.navigateToComment(target.key, target.commentID)
}

// cursorFilePosition returns the file index and line number at the cursor.
// For non-content rows, lineNum is 0. For commit headers, fileIndex is
// the first file in the commit (or -1 if no files).
func (m *Model) cursorFilePosition() (fileIndex, lineNum int) {
	rows := m.getRows()
	cursorPos := m.cursorLine()
	if cursorPos < 0 || cursorPos >= len(rows) {
		return -1, 0
	}
	row := rows[cursorPos]
	fi := row.fileIndex
	ln := 0
	if row.kind == RowKindContent {
		ln = row.pair.New.Num
	} else if row.kind == RowKindComment {
		ln = row.commentLineNum
	}
	// For commit-level rows (fileIndex == -1), use the first file in the commit
	if fi < 0 && row.commitIndex >= 0 && row.commitIndex < len(m.commitFileStarts) {
		fi = m.commitFileStarts[row.commitIndex]
	}
	return fi, ln
}

// sortedCommentKeys returns all comment keys from m.comments sorted by
// fileIndex then newLineNum.
func (m *Model) sortedCommentKeys() []commentKey {
	keys := make([]commentKey, 0, len(m.comments))
	for k := range m.comments {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].fileIndex != keys[j].fileIndex {
			return keys[i].fileIndex < keys[j].fileIndex
		}
		return keys[i].newLineNum < keys[j].newLineNum
	})
	return keys
}

// sortedCommentTargets returns a flat list of all individual comments sorted by
// (fileIndex, lineNum, Created).
func (m *Model) sortedCommentTargets() []commentTarget {
	var targets []commentTarget
	for key, thread := range m.comments {
		for _, c := range thread {
			targets = append(targets, commentTarget{key: key, commentID: c.ID, created: c.Created})
		}
	}
	sort.Slice(targets, func(i, j int) bool {
		if targets[i].key.fileIndex != targets[j].key.fileIndex {
			return targets[i].key.fileIndex < targets[j].key.fileIndex
		}
		if targets[i].key.newLineNum != targets[j].key.newLineNum {
			return targets[i].key.newLineNum < targets[j].key.newLineNum
		}
		return targets[i].created.Before(targets[j].created)
	})
	return targets
}

// findNextCommentTarget finds the next (or previous) individual comment target,
// checking both loaded comments (m.comments) and skeleton files
// (m.commentIndex). Returns the target and true, or false if no comment found.
func (m *Model) findNextCommentTarget(forward bool, includeAll bool) (commentTarget, bool) {
	curFileIdx, curLineNum := m.cursorFilePosition()

	// On non-content rows (lineNum == 0), going backward means the cursor is
	// at a structural position (header, blank, separator). Treat it as "after
	// all content in this file" so any comment in the same file is found.
	if !forward && curLineNum == 0 && curFileIdx >= 0 {
		curLineNum = math.MaxInt
	}

	// Determine current comment's Created time (for same-line navigation).
	// If cursor is on a comment row, we use its Created to navigate between
	// individual comments on the same line.
	var curCreated time.Time
	rows := m.getRows()
	cursorPos := m.cursorLine()
	if cursorPos >= 0 && cursorPos < len(rows) {
		row := rows[cursorPos]
		if row.kind == RowKindComment {
			curCreated = row.commentCreated
		}
	}

	// Phase 1: Check loaded comments (filtered by branch + resolved state)
	targets := m.sortedCommentTargets()

	isAfterCursor := func(t commentTarget) bool {
		if t.key.fileIndex != curFileIdx {
			return t.key.fileIndex > curFileIdx
		}
		if t.key.newLineNum != curLineNum {
			return t.key.newLineNum > curLineNum
		}
		// Same line: only navigate between individual comments if cursor is on a comment row
		if !curCreated.IsZero() {
			return t.created.After(curCreated)
		}
		return false
	}

	isBeforeCursor := func(t commentTarget) bool {
		if t.key.fileIndex != curFileIdx {
			return t.key.fileIndex < curFileIdx
		}
		if t.key.newLineNum != curLineNum {
			return t.key.newLineNum < curLineNum
		}
		// Same line: only navigate between individual comments if cursor is on a comment row
		if !curCreated.IsZero() {
			return t.created.Before(curCreated)
		}
		return false
	}

	if forward {
		for _, t := range targets {
			if isAfterCursor(t) {
				c := m.findCommentInThread(t.key, t.commentID)
				if c != nil && m.isCommentIncluded(c) && (includeAll || !c.Resolved) {
					return t, true
				}
			}
		}
	} else {
		for i := len(targets) - 1; i >= 0; i-- {
			t := targets[i]
			if isBeforeCursor(t) {
				c := m.findCommentInThread(t.key, t.commentID)
				if c != nil && m.isCommentIncluded(c) && (includeAll || !c.Resolved) {
					return t, true
				}
			}
		}
	}

	// Phase 2: Check skeleton files for comments via the index
	if m.commentIndex == nil || m.git == nil {
		return commentTarget{}, false
	}

	if forward {
		return m.findSkeletonComment(curFileIdx, true, includeAll)
	}
	return m.findSkeletonComment(curFileIdx, false, includeAll)
}

// findSkeletonComment scans skeleton (unloaded) files for comments via
// m.commentIndex. If found, loads the commit diff and returns the first
// matching comment from m.comments. When includeAll is false, resolved
// comments are skipped.
func (m *Model) findSkeletonComment(curFileIdx int, forward, includeAll bool) (commentTarget, bool) {
	if forward {
		for i := curFileIdx + 1; i < len(m.files); i++ {
			if target, ok := m.tryLoadSkeletonForComment(i, true, includeAll); ok {
				return target, true
			}
		}
	} else {
		for i := curFileIdx - 1; i >= 0; i-- {
			if target, ok := m.tryLoadSkeletonForComment(i, false, includeAll); ok {
				return target, true
			}
		}
	}
	return commentTarget{}, false
}

// tryLoadSkeletonForComment checks if a file's path has comments in the
// index and its commit hasn't been loaded yet. If so, loads the commit
// diff and returns the first/last matching comment in the newly loaded range.
// When includeAll is false, resolved comments are skipped.
func (m *Model) tryLoadSkeletonForComment(fileIdx int, first, includeAll bool) (commentTarget, bool) {
	commitIdx := m.commitForFile(fileIdx)
	if commitIdx < 0 || commitIdx >= len(m.commits) {
		return commentTarget{}, false
	}
	if m.commits[commitIdx].FilesLoaded {
		return commentTarget{}, false // Already loaded — comments already in m.comments
	}

	// Check if this file's path has comments in the index
	f := m.files[fileIdx]
	paths := []string{cleanFilePath(f.NewPath)}
	if f.OldPath != "" && f.OldPath != f.NewPath {
		paths = append(paths, cleanFilePath(f.OldPath))
	}

	// TODO: the index doesn't track resolved status, so when includeAll is
	// false we may eagerly load a commit diff for files with only resolved
	// ticketdb. Consider adding resolved awareness to the index if skeleton
	// loading becomes noticeably slow.
	hasComments := false
	for _, path := range paths {
		if len(m.commentIndex.Get(path)) > 0 {
			hasComments = true
			break
		}
	}
	if !hasComments {
		return commentTarget{}, false
	}

	// Load the commit diff — this also calls matchCommentsForFiles
	m.loadCommitDiff(commitIdx)

	// Get the file range for this commit (may have changed after loading)
	startIdx := m.commitFileStarts[commitIdx]
	endIdx := len(m.files)
	if commitIdx+1 < len(m.commits) {
		endIdx = m.commitFileStarts[commitIdx+1]
	}

	// Find the first/last matching comment in the loaded range
	targets := m.sortedCommentTargets()
	if first {
		for _, t := range targets {
			if t.key.fileIndex >= startIdx && t.key.fileIndex < endIdx {
				c := m.findCommentInThread(t.key, t.commentID)
				if c != nil && m.isCommentIncluded(c) && (includeAll || !c.Resolved) {
					return t, true
				}
			}
		}
	} else {
		for i := len(targets) - 1; i >= 0; i-- {
			t := targets[i]
			if t.key.fileIndex >= startIdx && t.key.fileIndex < endIdx {
				c := m.findCommentInThread(t.key, t.commentID)
				if c != nil && m.isCommentIncluded(c) && (includeAll || !c.Resolved) {
					return t, true
				}
			}
		}
	}

	return commentTarget{}, false
}

// navigateToComment unfolds the target file/commit if needed and scrolls
// to the comment row. If commentID is non-empty, navigates to that specific
// comment box; otherwise navigates to the content line.
func (m *Model) navigateToComment(key commentKey, commentID string) {
	if key.fileIndex < 0 || key.fileIndex >= len(m.files) {
		return
	}

	// Ensure the commit is visible
	if len(m.commits) > 0 {
		commitIdx := m.commitForFile(key.fileIndex)
		if commitIdx >= 0 && commitIdx < len(m.commits) {
			// Load diff if skeleton
			if !m.commits[commitIdx].FilesLoaded && m.git != nil {
				m.loadCommitDiff(commitIdx)
			}
			// Unfold commit to at least file headers
			if m.commitFoldLevel(commitIdx) == sidebyside.CommitFolded {
				m.setCommitFoldLevel(commitIdx, sidebyside.CommitFileHeaders)
			}
		}
	}

	// Unfold the target file to show hunks
	if m.fileFoldLevel(key.fileIndex) != sidebyside.FoldHunks {
		m.setFileFoldLevel(key.fileIndex, sidebyside.FoldHunks)
	}

	// Ensure content and highlighting are loaded
	m.loadAndHighlightFileSync(key.fileIndex)

	// Rebuild rows
	m.calculateTotalLines()

	rows := m.getRows()

	// Try to navigate to the specific comment row first
	if commentID != "" {
		for i, row := range rows {
			if row.kind == RowKindComment && row.fileIndex == key.fileIndex &&
				row.commentID == commentID {
				m.adjustScrollToRow(i)
				return
			}
		}
	}

	// Fall back to the content line for this comment
	for i, row := range rows {
		if row.kind == RowKindContent && row.fileIndex == key.fileIndex &&
			row.pair.New.Num == key.newLineNum {
			m.adjustScrollToRow(i)
			return
		}
	}
}

// handleContextExpand handles Tab on hunk separators by expanding context.
// SeparatorTop: expand 15 lines downward from the hunk above.
// SeparatorBottom: expand 15 lines upward from the hunk below.
// Separator (middle): expand upward to the breadcrumb's signature start - 2 lines.
func (m Model) handleContextExpand() (tea.Model, tea.Cmd) {
	rows := m.getRows()
	cursorPos := m.cursorLine()
	if cursorPos < 0 || cursorPos >= len(rows) {
		return m, nil
	}

	row := rows[cursorPos]
	if row.kind != RowKindSeparatorTop && row.kind != RowKindSeparator && row.kind != RowKindSeparatorBottom {
		return m, nil
	}

	fileIdx := row.fileIndex
	if fileIdx < 0 || fileIdx >= len(m.files) {
		return m, nil
	}
	fp := &m.files[fileIdx]

	// Require full file content to be loaded
	if !fp.HasContent() {
		return m, nil
	}

	boundaries := findHunkBoundaries(fp.Pairs)
	if len(boundaries) == 0 {
		return m, nil
	}

	// Find which hunk boundary this separator represents.
	// The separator's chunkStartLine is the first new-side line of the hunk below.
	// Find the Separator (middle) row in this separator block for chunkStartLine.
	sepRow := row
	if sepRow.kind != RowKindSeparator {
		for i := cursorPos - 2; i <= cursorPos+2 && i < len(rows); i++ {
			if i >= 0 && rows[i].kind == RowKindSeparator && rows[i].fileIndex == fileIdx {
				sepRow = rows[i]
				break
			}
		}
	}

	// Match chunkStartLine to a hunk boundary
	hunkBelow := -1
	for i, b := range boundaries {
		hunkPairs := fp.Pairs[b.startIdx:b.endIdx]
		firstNew := getFirstNewLineNum(hunkPairs)
		if firstNew == sepRow.chunkStartLine {
			hunkBelow = i
			break
		}
	}

	// For the first separator (before first hunk), chunkStartLine matches boundary 0
	// and there is no hunk above.
	hunkAbove := hunkBelow - 1

	var targetNewLine int

	switch row.kind {
	case RowKindSeparatorTop:
		// Determine which hunk to expand down from.
		// For inter-hunk separators, expand from the hunk above.
		// For the trailing separator (after last hunk), hunkBelow is -1,
		// so expand from the last boundary.
		expandIdx := hunkAbove
		if hunkBelow < 0 && len(boundaries) > 0 {
			expandIdx = len(boundaries) - 1
		}
		if expandIdx >= 0 {
			hunkPairs := fp.Pairs[boundaries[expandIdx].startIdx:boundaries[expandIdx].endIdx]
			lastNew := getLastNewLineNum(hunkPairs)
			inserted := expandContextDown(fp, boundaries, expandIdx)
			if inserted > 0 {
				// Land on the first newly-inserted line (just below where we clicked)
				targetNewLine = lastNew + 1
			}
		}

	case RowKindSeparatorBottom:
		if hunkBelow >= 0 {
			hunkPairs := fp.Pairs[boundaries[hunkBelow].startIdx:boundaries[hunkBelow].endIdx]
			firstNew := getFirstNewLineNum(hunkPairs)
			inserted := expandContextUp(fp, boundaries, hunkBelow)
			if inserted > 0 {
				// Land on the last newly-inserted line (just above the hunk below)
				targetNewLine = firstNew - 1
			}
		}

	case RowKindSeparator:
		targetNewLine = m.enterExpandMiddle(fp, boundaries, hunkBelow, sepRow)
	}

	// Recompute move detection if active — context expansion shifts pair indices
	m.recomputeMoveDetectIfActive(fileIdx)
	m.markRowsDirty() // the other window shows the added lines too

	m.calculateTotalLines()

	// Position cursor on the target line (or nearest content row)
	if targetNewLine > 0 {
		newRowIdx := m.findRowByNewLineNum(fileIdx, targetNewLine)
		m.adjustScrollToRow(newRowIdx)
	}

	return m, nil
}

// enterExpandMiddle handles the middle-separator Enter expansion.
// If a breadcrumb signature exists, expands to include it (+ 2 lines above).
// Returns the target new-side line number for cursor positioning, or 0 for no-op.
func (m Model) enterExpandMiddle(fp *sidebyside.FilePair, boundaries []hunkBoundary, hunkBelow int, sepRow displayRow) int {
	if hunkBelow < 0 || sepRow.chunkStartLine <= 0 {
		return 0
	}

	entries := m.getStructureAtLine(sepRow.fileIndex, sepRow.chunkStartLine)
	if len(entries) == 0 {
		return 0
	}

	innermost := findInnermostEntry(entries)
	if innermost == nil {
		return 0
	}

	// Only expand if the signature is above the current hunk start
	hunkPairs := fp.Pairs[boundaries[hunkBelow].startIdx:boundaries[hunkBelow].endIdx]
	firstNew := getFirstNewLineNum(hunkPairs)
	if innermost.StartLine >= firstNew {
		return 0 // signature is already visible
	}

	expandContextToSignature(fp, boundaries, hunkBelow, innermost.StartLine)
	// Land on the last inserted line (just above the hunk below), like SeparatorBottom
	return firstNew - 1
}

// isOnCommitHeader returns true if the cursor is on a commit header row.
func (m Model) isOnCommitHeader() bool {
	rows := m.getRows()
	cursorPos := m.cursorLine()

	if cursorPos < 0 || cursorPos >= len(rows) {
		return false
	}

	return rows[cursorPos].isCommitHeader
}

// isOnCommitInfoHeader returns true if the cursor is on a commit info header row.
func (m Model) isOnCommitInfoHeader() bool {
	rows := m.getRows()
	cursorPos := m.cursorLine()

	if cursorPos < 0 || cursorPos >= len(rows) {
		return false
	}

	return rows[cursorPos].isCommitInfoHeader
}

// isOnFileHeader returns true if the cursor is on a file header row.
func (m Model) isOnFileHeader() bool {
	rows := m.getRows()
	cursorPos := m.cursorLine()

	if cursorPos < 0 || cursorPos >= len(rows) {
		return false
	}

	return rows[cursorPos].isHeader
}

// cursorCommitIndex returns the commit index for the row at cursor position.
// Returns -1 if cursor is not on a commit-related row.
func (m Model) cursorCommitIndex() int {
	rows := m.getRows()
	cursorPos := m.cursorLine()

	if cursorPos < 0 || cursorPos >= len(rows) {
		return -1
	}

	row := rows[cursorPos]
	if row.isCommitHeader || row.isCommitBody {
		return row.commitIndex
	}
	return -1
}

// isOnCommitSection returns true if the cursor is on any commit-related row
// (commit header, commit body, or commit header borders).
func (m Model) isOnCommitSection() bool {
	rows := m.getRows()
	cursorPos := m.cursorLine()

	if cursorPos < 0 || cursorPos >= len(rows) {
		return false
	}

	row := rows[cursorPos]
	return row.isCommitHeader || row.isCommitBody || row.isCommitHeaderBottomBorder || row.isCommitHeaderTopBorder
}

// handleCommitFoldCycle cycles through commit visibility levels (org-mode style).
// Uses CommitCycle for the transition order:
// CommitFolded -> CommitFileHeaders -> CommitFileStructure -> CommitFileHunks -> CommitFolded
func (m Model) handleCommitFoldCycle() (tea.Model, tea.Cmd) {
	commitIdx := m.cursorCommitIndex()
	// Fall back to commit 0 for backward compatibility (when cursor isn't on a commit header)
	if commitIdx < 0 {
		commitIdx = 0
	}
	if commitIdx >= len(m.commits) {
		return m, nil
	}

	commit := &m.commits[commitIdx]

	// Determine the effective level from actual file + info state.
	// If files have been individually changed and don't match any known
	// commit level, fold up. Otherwise advance from the effective level.
	effective, consistent := m.effectiveCommitLevel(commitIdx)
	skipFolded := !commit.Info.HasMetadata()
	var newLevel sidebyside.CommitFoldLevel
	if !consistent {
		newLevel = sidebyside.CommitFolded
	} else {
		newLevel = effective.NextLevel()
	}
	if skipFolded && newLevel == sidebyside.CommitFolded {
		newLevel = newLevel.NextLevel()
	}

	// Load diff content on demand when expanding. Not only from folded: a
	// load that failed earlier left the commit unloaded at a later level,
	// and is retried here.
	if newLevel != sidebyside.CommitFolded && !commit.FilesLoaded && m.git != nil {
		m.loadCommitDiff(commitIdx)
	}

	// Apply new level via the shared helper
	m.setCommitsToLevel(commitIdx, commitIdx+1, newLevel)

	// Synchronously load content + highlighting when expanding to show structure or beyond
	if newLevel >= sidebyside.CommitFileStructure {
		startIdx := m.commitFileStarts[commitIdx]
		endIdx := len(m.files)
		if commitIdx+1 < len(m.commits) {
			endIdx = m.commitFileStarts[commitIdx+1]
		}
		for i := startIdx; i < endIdx; i++ {
			m.loadAndHighlightFileSync(i)
		}
	}

	m.calculateTotalLines()

	return m, nil
}

// handleCommitInfoFoldToggle toggles the commit info between header-only and expanded.
// This toggles the commitInfoExpanded flag without changing the commit fold level.
func (m Model) handleCommitInfoFoldToggle() (tea.Model, tea.Cmd) {
	rows := m.getRows()
	cursorPos := m.cursorLine()
	if cursorPos < 0 || cursorPos >= len(rows) {
		return m, nil
	}

	commitIdx := rows[cursorPos].commitIndex
	if commitIdx < 0 || commitIdx >= len(m.commits) {
		return m, nil
	}

	// Only toggle if commit is not folded (info header must be visible)
	if m.commitFoldLevel(commitIdx) == sidebyside.CommitFolded {
		return m, nil
	}

	// Toggle info expanded state independently
	m.setCommitInfoExpanded(commitIdx, !m.isCommitInfoExpanded(commitIdx))

	m.calculateTotalLines()

	return m, nil
}

// loadCommitDiff fetches and parses the diff for a commit on demand.
// This replaces the skeleton files with fully parsed FilePairs.
//
// A failed git read reports the error in the status bar and leaves the
// commit unloaded (skeleton files kept), so the next unfold tries again.
func (m *Model) loadCommitDiff(commitIdx int) {
	if commitIdx < 0 || commitIdx >= len(m.commits) {
		return
	}

	commit := &m.commits[commitIdx]
	if commit.FilesLoaded {
		return
	}

	var diffStr string
	var err error

	if commit.Info.ParentCount >= 2 {
		// Merge commit: git show produces combined diff (diff --cc) which
		// our parser can't handle. Get conflict-resolution files and
		// generate a standard unified diff against the first parent.
		if commit.Info.ParentCount >= 3 {
			// Octopus merge: can't display in two-pane view
			commit.FilesLoaded = true
			return
		}
		// The user's pathspec limits the conflict files; it is not added
		// to them (pathspecs after "--" are alternatives).
		conflictFiles, cfErr := m.git.MergeConflictFiles(commit.Info.SHA, m.logPathspec...)
		if cfErr != nil {
			m.setStatusError(fmt.Sprintf("Load merge %s: %v", shortSHA(commit.Info.SHA), cfErr))
			return
		}
		if len(conflictFiles) == 0 {
			// Clean merge: no conflict-resolution files
			commit.FilesLoaded = true
			return
		}
		// --no-relative: the conflict files are repo-relative, and
		// diff.relative=true would drop the ones outside the cwd.
		diffArgs := []string{"--no-relative", commit.Info.SHA + "^", commit.Info.SHA, "--"}
		diffArgs = append(diffArgs, git.LiteralPathspecs(conflictFiles)...)
		diffStr, err = m.git.Diff(diffArgs...)
	} else {
		// Normal commit: use git show
		showArgs := []string{commit.Info.SHA}
		showArgs = append(showArgs, m.logPathspec...)
		diffStr, err = m.git.Show(showArgs...)
	}

	if err != nil {
		m.setStatusError(fmt.Sprintf("Load commit %s: %v", shortSHA(commit.Info.SHA), err))
		return
	}

	// Parse the diff. A parse failure would fail the same way again, so the
	// commit is marked loaded (with its skeleton files) after reporting it.
	d, err := diff.Parse(diffStr)
	if err != nil {
		m.setStatusError(fmt.Sprintf("Parse commit %s: %v", shortSHA(commit.Info.SHA), err))
		commit.FilesLoaded = true
		return
	}

	// Transform to side-by-side format
	files, truncatedCount := sidebyside.TransformDiff(d)

	// Get the file range for this commit
	startIdx := m.commitFileStarts[commitIdx]
	endIdx := len(m.files)
	if commitIdx+1 < len(m.commits) {
		endIdx = m.commitFileStarts[commitIdx+1]
	}
	oldFileCount := endIdx - startIdx

	// Replace skeleton files with real ones
	// If file counts differ, we need to adjust the files slice and update commitFileStarts
	if len(files) != oldFileCount {
		// Build new files slice
		newFiles := make([]sidebyside.FilePair, 0, len(m.files)-oldFileCount+len(files))
		newFiles = append(newFiles, m.files[:startIdx]...)
		newFiles = append(newFiles, files...)
		newFiles = append(newFiles, m.files[endIdx:]...)
		m.files = newFiles

		// Update commitFileStarts for subsequent commits
		delta := len(files) - oldFileCount
		for i := commitIdx + 1; i < len(m.commitFileStarts); i++ {
			m.commitFileStarts[i] += delta
		}

		// Shift file-indexed maps (highlights, structure, comments, etc.)
		// so data for subsequent commits stays aligned with their new indices.
		m.shiftFileIndexMapsFrom(endIdx, delta)
	} else {
		// Same file count - just replace in place
		for i, f := range files {
			m.files[startIdx+i] = f
		}
	}

	commit.FilesLoaded = true
	commit.TruncatedFileCount = truncatedCount

	// Recalculate cached commit stats from loaded files
	// (as the commit row counts unloaded stats: a binary file is +1/-1).
	commit.TotalAdded = 0
	commit.TotalRemoved = 0
	for _, f := range files {
		added, removed := countFileStats(f)
		commit.TotalAdded += added
		commit.TotalRemoved += removed
	}

	// Match persisted comments for the newly loaded files
	if m.commentIndex != nil {
		// Recompute endIdx since file count may have changed
		newEndIdx := len(m.files)
		if commitIdx+1 < len(m.commits) {
			newEndIdx = m.commitFileStarts[commitIdx+1]
		}
		m.matchCommentsForFiles(startIdx, newEndIdx)
	}

	// The files are shared, and their indices may have shifted, so every
	// window's rows are out of date.
	m.invalidateAllRowCaches()
}

// persistSnapshot moves the snapshot ref from prevRef to sha, when this
// session persists snapshots. The write fails, leaving the ref alone, if
// another session moved the ref since prevRef was read; any failure is shown
// in the status bar as an error. The snapshot stays in memory either way.
// Reports whether the write failed.
//
// A ref that moved without another session is written anyway: one that now
// holds a snapshot this session took (the startup snapshot and S both chose
// the same parent) or that no longer exists (startup expiry deleted a stale
// tip after this session read it). Neither holds a chain this session
// would drop.
func (m *Model) persistSnapshot(sha, prevRef string) bool {
	if !m.autoSnapshots || m.git == nil || m.baseSHA == "" {
		return false
	}
	err := m.git.UpdateSnapshotRef(m.branch, m.baseSHA, sha, prevRef)
	if errors.Is(err, git.ErrSnapshotRefMoved) {
		if tip, tipErr := m.git.SnapshotRefTip(m.branch, m.baseSHA); tipErr == nil && m.ownsSnapshotRefTip(tip, sha) {
			err = m.git.UpdateSnapshotRef(m.branch, m.baseSHA, sha, tip)
		}
	}
	if err == nil {
		return false
	}
	m.logf("persistSnapshot: %v", err)
	now := time.Now()
	if errors.Is(err, git.ErrSnapshotRefMoved) {
		m.statusMessage = "Snapshot not saved: another dfd session saved one for this branch"
	} else {
		m.statusMessage = "Warning: failed to persist snapshot"
	}
	m.statusError = m.statusMessage
	m.statusMessageTime = now
	return true
}

// ownsSnapshotRefTip reports whether the snapshot ref holding tip may be
// moved to sha without dropping a chain this session hasn't seen: the ref is
// gone, or it holds another snapshot from this session.
func (m *Model) ownsSnapshotRefTip(tip, sha string) bool {
	if tip == "" {
		return true
	}
	if tip == sha {
		return false
	}
	for _, s := range m.snapshots {
		if s == tip {
			return true
		}
	}
	return false
}

// handleSnapshot handles the S key to create a snapshot.
// Always switches to snapshot view if not already there, then shows the
// incremental diff (lastSnapshot → newSnapshot). From the normal view the
// timeline is built once the new snapshot is in the chain
// (SnapshotDiffReadyMsg), so the view swaps even if it has no changes.
func (m *Model) handleSnapshot() tea.Cmd {
	if !m.autoSnapshots {
		now := time.Now()
		m.statusMessage = "Snapshots are off (see --snapshots)"
		m.statusMessageTime = now
		return m.clearStatusAfter(now)
	}

	if m.git == nil {
		return nil
	}

	// No snapshots yet — just switch to snapshot view and wait for the
	// initial SnapshotCreatedMsg (which triggers buildSnapshotHistoryCmd).
	if len(m.snapshots) == 0 {
		if !m.showSnapshots {
			m.normalViewCommits = make([]sidebyside.CommitSet, len(m.commits))
			copy(m.normalViewCommits, m.commits)
			m.showSnapshots = true
		}
		return nil
	}

	if !m.showSnapshots {
		m.normalViewCommits = make([]sidebyside.CommitSet, len(m.commits))
		copy(m.normalViewCommits, m.commits)
		m.showSnapshots = true
		m.snapshotViewCommits = nil // invalidate — new snapshot changes the timeline
	}

	// Capture values for closure
	gitClient := m.git
	baseSHA := m.baseSHA
	branch := m.branch
	gen := m.reloadGen
	chainGen := m.snapshotChainGen
	allMode := m.allMode
	pathspec := append([]string(nil), m.snapshotPathspec...)
	prevSnapshot := m.snapshots[len(m.snapshots)-1]

	// Format commit message: "dfd: <sha> @ <datetime>"
	baseShort := baseSHA
	if len(baseShort) > 7 {
		baseShort = baseShort[:7]
	}
	dateStr := time.Now().Format("Jan 2 15:04")
	message := fmt.Sprintf("dfd: %s @ %s", baseShort, dateStr)

	return func() tea.Msg {
		ready := SnapshotDiffReadyMsg{PrevRef: prevSnapshot, Branch: branch, BaseSHA: baseSHA, Gen: gen, ChainGen: chainGen}
		newSnapshot, err := gitClient.CreateSnapshot(prevSnapshot, message)
		if err != nil {
			ready.Err = err
			return ready
		}
		ready.SnapshotSHA = newSnapshot

		// The incremental diff, compared as the timeline is: limited to the
		// CLI's paths, and outside --all without untracked files.
		untracked, err := untrackedSet(gitClient, allMode)
		if err != nil {
			ready.Err = err
			return ready
		}
		files, truncated, err := snapshotDiffFiles(gitClient, prevSnapshot, newSnapshot, pathspec, untracked, allMode)
		if err != nil {
			ready.Err = err
			return ready
		}
		if len(files) == 0 && truncated == 0 {
			ready.CommitSet = sidebyside.CommitSet{
				Info: sidebyside.CommitInfo{Subject: "No changes since last snapshot"},
			}
			return ready
		}

		// Create the commit set using the commit message (single source of
		// truth). The entry names its snapshot as the timeline's entry for
		// it does (BuildSnapshotHistory), so a comment on it is anchored
		// to the snapshot, and the same way when the timeline is rebuilt.
		ready.CommitSet = snapshotCommit(sidebyside.CommitInfo{SHA: shortSHA(newSnapshot), Subject: message, Date: dateStr},
			files, truncated, sidebyside.CommitFileHeaders, prevSnapshot, newSnapshot)
		return ready
	}
}

// anyCommentEditorOpen reports whether a window is editing a comment.
func (m Model) anyCommentEditorOpen() bool {
	for _, w := range m.windows {
		if w.commentMode {
			return true
		}
	}
	return false
}

// releaseDeferredHistory applies a snapshot timeline that arrived while a
// comment editor was open (SnapshotHistoryReadyMsg), once a key has closed
// the last open editor. The timeline's generation is checked as on arrival,
// so one built for a view replaced since is still dropped.
func releaseDeferredHistory(nm tea.Model, cmd tea.Cmd) (tea.Model, tea.Cmd) {
	m, ok := nm.(Model)
	if !ok || m.deferredHistory == nil || m.anyCommentEditorOpen() {
		return nm, cmd
	}
	msg := *m.deferredHistory
	m.deferredHistory = nil
	nm, swap := m.Update(msg)
	return nm, tea.Batch(cmd, swap)
}

// shortSHA returns the first 7 characters of sha, for messages.
func shortSHA(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}
