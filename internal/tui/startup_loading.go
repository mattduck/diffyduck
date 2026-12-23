package tui

import (
	"path/filepath"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/mattduck/diffyduck/pkg/highlight"
	"github.com/mattduck/diffyduck/pkg/sidebyside"
)

// MaxStartupConcurrent is the most background loads that run at once: files,
// and commit diffs (see queueForFold). It is as many as are highlighted at once.
var MaxStartupConcurrent = highlight.MaxJobs()

// initStartupQueue initializes the startup loading queue with supported files.
// Only queues files in non-folded commits to avoid unnecessary work.
// Should be called once on first WindowSizeMsg when we know the model is ready.
func (m *Model) initStartupQueue() tea.Cmd {
	if m.startupQueuedInit {
		return nil
	}
	m.startupQueuedInit = true

	// Queue supported files for preloading.
	// In diff/show mode (fetcher set), preload everything — the user will expand the commit.
	// In log mode (no fetcher), skip files in folded commits with metadata (they'll be
	// loaded on demand when expanded), but not for no-metadata commits where
	// CommitFolded doesn't hide files.
	for i, file := range m.files {
		if m.fetcher == nil {
			commitIdx := m.commitForFile(i)
			if commitIdx >= 0 && commitIdx < len(m.commits) {
				if m.commitFoldLevel(commitIdx) == sidebyside.CommitFolded &&
					m.commits[commitIdx].Info.HasMetadata() {
					continue
				}
			}
		}

		if m.shouldQueueFile(file) {
			m.startupQueue = append(m.startupQueue, i)
		}
	}

	// Start loading up to MaxStartupConcurrent files
	return m.processStartupQueue()
}

// shouldQueueFile returns true if the file should be queued for loading.
func (m *Model) shouldQueueFile(file sidebyside.FilePair) bool {
	// Skip files that already have content loaded
	if len(file.NewContent) > 0 || len(file.OldContent) > 0 {
		return false
	}

	// Check if this file is supported by tree-sitter
	filename := file.NewPath
	if filename == "" {
		filename = file.OldPath
	}
	if filename == "" {
		return false
	}

	// Use the filename (not full path) for extension/filename matching.
	// Note: this can't detect shebang-only files since content isn't loaded yet.
	// Those files will still get highlighted on demand when expanded.
	basename := filepath.Base(filename)
	return m.highlighter != nil && m.highlighter.SupportsFile(basename)
}

// queueFilesForAllCommits queues files for all non-folded commits.
// Called after a reload, which keeps the fold levels.
func (m *Model) queueFilesForAllCommits() tea.Cmd {
	for i := range m.commits {
		if m.commitFoldLevel(i) != sidebyside.CommitFolded {
			// Get file range for this commit
			startIdx := m.commitFileStarts[i]
			endIdx := len(m.files)
			if i+1 < len(m.commits) {
				endIdx = m.commitFileStarts[i+1]
			}

			// Queue supported files that don't already have content
			for j := startIdx; j < endIdx; j++ {
				if m.shouldQueueFile(m.files[j]) {
					m.startupQueue = append(m.startupQueue, j)
				}
			}
		}
	}

	return m.processStartupQueue()
}

// processStartupQueue starts loading the queued files and commit diffs, those
// on screen and nearest the cursor first, until MaxStartupConcurrent loads are
// running or the queues are empty.
func (m *Model) processStartupQueue() tea.Cmd {
	if len(m.startupQueue) == 0 && len(m.commitQueue) == 0 {
		return nil
	}

	var cmds []tea.Cmd
	order := m.loadOrder()
	for len(m.startupInFlight)+len(m.commitInFlight) < MaxStartupConcurrent {
		// A commit's diff goes before files that are off screen: it shows more.
		if len(m.commitQueue) > 0 && !anyOnScreen(m.startupQueue, order.files) {
			var ci int
			ci, m.commitQueue = popNearest(m.commitQueue, order.commits, order.commit)
			if m.commitNeedsDiff(ci) && !m.commitInFlight[ci] {
				if m.commitInFlight == nil {
					m.commitInFlight = make(map[int]bool)
				}
				m.commitInFlight[ci] = true
				cmds = append(cmds, m.fetchCommitDiffCmd(ci))
			}
			continue
		}
		if len(m.startupQueue) == 0 {
			break
		}
		var fileIndex int
		fileIndex, m.startupQueue = popNearest(m.startupQueue, order.files, order.file)

		// Skip a file loaded since by another path, or queued twice
		if fileIndex >= len(m.files) || m.startupInFlight[fileIndex] || !m.fileNeedsLoad(fileIndex) {
			continue
		}
		// nil when there is nowhere to read the file from
		cmd := m.FetchFileContent(fileIndex)
		if m.files[fileIndex].HasContent() {
			cmd = m.RequestHighlight(fileIndex)
		}
		if cmd != nil {
			if m.startupInFlight == nil {
				m.startupInFlight = make(map[int]bool)
			}
			m.startupInFlight[fileIndex] = true
			m.markFileLoading(fileIndex)
			cmds = append(cmds, cmd)
		}
	}

	if len(cmds) == 0 {
		return nil
	}

	// Start spinner if not already ticking
	if cmd := m.startSpinnerIfNeeded(); cmd != nil {
		cmds = append(cmds, cmd)
	}

	return tea.Batch(cmds...)
}

// finishFileLoad clears a file's loading state once its highlights have
// arrived, and starts the next load.
func (m *Model) finishFileLoad(fileIndex int) tea.Cmd {
	m.clearFileLoading(fileIndex)
	return tea.Batch(m.onStartupFileComplete(fileIndex), m.startSpinnerIfNeeded())
}

// onStartupFileComplete is called when a file's highlight arrives. If the
// startup queue was loading that file, its slot is freed and the next queued
// file starts. A highlight asked for by another path (a snapshot's content,
// an expand) frees nothing, so it can't start loads past
// MaxStartupConcurrent.
func (m *Model) onStartupFileComplete(fileIndex int) tea.Cmd {
	if !m.startupInFlight[fileIndex] {
		return nil
	}
	delete(m.startupInFlight, fileIndex)
	return m.processStartupQueue()
}
