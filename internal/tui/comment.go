package tui

import (
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"github.com/mattduck/diffyduck/pkg/ticketdb"
)

// handleCommentInput handles keypresses while in comment input mode.
func (m Model) handleCommentInput(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	// Handle bracketed paste (Cmd+V in terminal) - sanitize the entire pasted content.
	if msg.Paste && len(msg.Runes) > 0 {
		text := sanitizePastedText(string(msg.Runes))
		if text != "" {
			before := m.w().commentInput[:m.w().commentCursor]
			after := m.w().commentInput[m.w().commentCursor:]
			m.w().commentInput = before + text + after
			m.w().commentCursor += len(text)
			m.commentEnsureCursorVisible()
			m.clampScroll() // main diff scroll may need adjustment due to prompt height change
		}
		return m, nil
	}

	switch msg.Type {
	case tea.KeyCtrlC, tea.KeyCtrlG, tea.KeyEsc:
		// Cancel comment editing
		m.cancelComment()
		return m, nil

	case tea.KeyCtrlJ:
		// Ctrl+J to submit
		m.submitComment()
		return m, nil

	case tea.KeyEnter:
		// Enter inserts newline.
		m.insertCommentRune('\n')
		m.commentEnsureCursorVisible()
		m.clampScroll() // main diff scroll may need adjustment due to prompt height change
		return m, nil

	case tea.KeyBackspace, tea.KeyCtrlH:
		m.commentDeleteBackward()
		m.commentEnsureCursorVisible()
		m.clampScroll() // main diff scroll may need adjustment due to prompt height change
		return m, nil

	case tea.KeyDelete, tea.KeyCtrlD:
		m.commentDeleteForward()
		m.commentEnsureCursorVisible()
		m.clampScroll() // main diff scroll may need adjustment due to prompt height change
		return m, nil

	case tea.KeyCtrlA:
		// Move to start of current line
		m.commentMoveLineStart()
		return m, nil

	case tea.KeyCtrlE:
		// Move to end of current line
		m.commentMoveLineEnd()
		return m, nil

	case tea.KeyCtrlF, tea.KeyRight:
		// Move forward one character
		m.commentMoveForward()
		return m, nil

	case tea.KeyCtrlB, tea.KeyLeft:
		// Move backward one character
		m.commentMoveBack()
		return m, nil

	case tea.KeyUp, tea.KeyCtrlP:
		// Move up one line
		m.commentMoveUp()
		return m, nil

	case tea.KeyDown, tea.KeyCtrlN:
		// Move down one line
		m.commentMoveDown()
		return m, nil

	case tea.KeyCtrlK:
		// Kill to end of line
		m.commentKillToEnd()
		m.commentEnsureCursorVisible()
		m.clampScroll() // main diff scroll may need adjustment due to prompt height change
		return m, nil

	case tea.KeyCtrlU:
		// Kill to beginning of line
		m.commentKillToStart()
		m.commentEnsureCursorVisible()
		m.clampScroll() // main diff scroll may need adjustment due to prompt height change
		return m, nil

	case tea.KeyCtrlV:
		// Paste from clipboard (explicit Ctrl+V) - read and sanitize
		text, err := m.clipboard.Paste()
		if err != nil || text == "" {
			return m, nil
		}
		text = sanitizePastedText(text)
		// Insert at cursor position
		before := m.w().commentInput[:m.w().commentCursor]
		after := m.w().commentInput[m.w().commentCursor:]
		m.w().commentInput = before + text + after
		m.w().commentCursor += len(text)
		m.commentEnsureCursorVisible()
		m.clampScroll() // main diff scroll may need adjustment due to prompt height change
		return m, nil

	case tea.KeySpace:
		m.insertCommentRune(' ')
		return m, nil

	case tea.KeyRunes:
		for _, r := range msg.Runes {
			m.insertCommentRune(r)
		}
		return m, nil
	}

	return m, nil
}

// startComment enters comment mode for the current line.
// On a comment box row: edits that specific comment.
// On a content row: always adds a new comment (even if others exist on that line).
func (m *Model) startComment() bool {
	if m.showSnapshots && m.snapshotViewCommits == nil {
		return false // nothing is drawn until the timeline arrives
	}
	cursorRow := m.cursorLine()

	// Get the display row at cursor
	rows := m.w().cachedRows
	if !m.w().rowsCacheValid {
		rows = m.buildRows()
	}
	if cursorRow < 0 || cursorRow >= len(rows) {
		return false
	}

	row := rows[cursorRow]

	// If cursor is on a comment row, edit that specific comment
	if row.kind == RowKindComment {
		m.w().commentKey = commentKey{
			fileIndex:  row.fileIndex,
			newLineNum: row.commentLineNum,
		}
		m.w().commentEditID = row.commentID
		m.w().commentEditShown = ""
		if existing := m.findCommentInThread(m.w().commentKey, row.commentID); existing != nil {
			m.w().commentEditShown = existing.Text
			m.w().commentInput = existing.Text
			m.w().commentCursor = len(existing.Text)
		} else {
			m.w().commentInput = ""
			m.w().commentCursor = 0
		}
	} else if m.canComment(row) {
		// Content row: always add a new comment
		m.w().commentKey = commentKey{
			fileIndex:  row.fileIndex,
			newLineNum: row.pair.New.Num,
		}
		m.w().commentEditID = ""
		m.w().commentEditShown = ""
		m.w().commentInput = ""
		m.w().commentCursor = 0
	} else {
		return false
	}

	m.w().commentMode = true
	m.w().commentScroll = 0
	m.commentEnsureCursorVisible()
	return true
}

// toggleResolveComment toggles the resolved state of the comment at cursor.
// Only works when cursor is on a comment box row (not content rows).
// Returns true if a comment was toggled.
func (m *Model) toggleResolveComment() bool {
	key, commentID, found := m.findCommentForCursor()
	if !found || commentID == "" {
		return false
	}

	c := m.findCommentInThread(key, commentID)
	if c == nil {
		return false
	}

	resolved := !c.Resolved
	now := time.Now()

	if m.commentStore == nil || c.ID == "" {
		// Not persisted: only the in-memory copy changes.
		c.SetResolved(resolved)
		c.Updated = now
		m.upsertStoreComment(c)
	} else {
		// Read-modify-write the stored comment under the store's lock, so a
		// change made elsewhere since it was loaded (a tdb edit) survives,
		// and a comment deleted elsewhere isn't written back.
		stored, err := m.commentStore.UpdateComment(c.ID, func(sc *ticketdb.Comment) error {
			sc.SetResolved(resolved)
			sc.Updated = now
			return nil
		})
		switch {
		case errors.Is(err, ticketdb.ErrCommentNotFound):
			m.forgetComment(c.ID)
			m.setStatusError("Comment not updated: it was deleted elsewhere")
		case err != nil:
			m.setStatusError(fmt.Sprintf("Comment not updated: %v", err))
			return true
		default:
			m.applyStoredComment(stored)
			m.upsertStoreComment(stored)
		}
	}
	m.recomputeCommentCounts()

	m.rebuildAllRowCachesPreservingCursor()
	return true
}

// forgetComment drops every in-memory copy of a comment that is no longer in
// the store: the threads it shows in, the cached store copy and the index.
func (m *Model) forgetComment(id string) {
	m.removeCommentEverywhere(id)
	m.removeStoreComment(id)
	if m.commentIndex != nil {
		m.commentIndex.RemoveID(id)
	}
}

// commentWriteFailed reports a failed save or delete in the status bar. The
// comment input stays open with the draft, so nothing typed is lost.
func (m *Model) commentWriteFailed(what string, err error) {
	m.setStatusError(fmt.Sprintf("Comment not %s: %v", what, err))
}

// submitComment saves the comment (or deletes if empty) and exits comment mode.
func (m *Model) submitComment() {
	text := strings.TrimSpace(m.w().commentInput)
	key := m.w().commentKey
	editID := m.w().commentEditID

	// A failed write leaves comment mode open with the draft intact, and
	// changes nothing in memory, so the TUI shows what the store holds. The
	// error of an earlier failed attempt is cleared first, so a retry that
	// succeeds doesn't leave it showing.
	if m.statusMessage != "" && m.statusMessage == m.statusError {
		m.statusMessage = ""
	}
	if editID != "" {
		// Editing an existing comment
		if text == "" {
			// Empty text = delete this specific comment, every copy of it
			// (a comment can show on several revisions of a file).
			// Already deleted elsewhere is what was asked for.
			shown := m.editShownText(key, editID)
			if err := m.deletePersistedCommentIfUnchanged(editID, shown); err != nil && !errors.Is(err, ticketdb.ErrCommentNotFound) {
				m.commentWriteFailed("deleted", err)
				return
			}
			m.forgetComment(editID)
		} else {
			// Update existing comment
			c, err := m.persistComment(key, text)
			if errors.Is(err, ticketdb.ErrCommentNotFound) {
				m.forgetComment(editID)
				m.commentWriteFailed("saved", errors.New("it was deleted elsewhere"))
				m.recomputeCommentCounts()
				m.rebuildAllRowCachesPreservingCursor()
				return
			}
			if err != nil {
				m.commentWriteFailed("saved", err)
				return
			}
			if c != nil {
				m.applyStoredComment(c)
				m.upsertStoreComment(c)
			}
		}
	} else if text != "" {
		// Adding a new comment
		c, err := m.persistComment(key, text)
		if err != nil {
			m.commentWriteFailed("saved", err)
			return
		}
		if c != nil {
			m.appendCommentToThread(key, c)
			m.upsertStoreComment(c)
		} else {
			// No store available — create a minimal in-memory comment
			now := time.Now()
			m.appendCommentToThread(key, &ticketdb.Comment{
				Text:    text,
				Created: now,
				Updated: now,
			})
		}
	}
	m.recomputeCommentCounts()

	m.w().commentMode = false
	m.w().commentInput = ""
	m.w().commentCursor = 0
	m.w().commentScroll = 0
	m.w().commentEditID = ""
	m.w().commentEditShown = ""

	// Rebuild row cache for ALL windows so they all see the new comment.
	// Each window's cursor is preserved on its same logical row.
	m.rebuildAllRowCachesPreservingCursor()
}

// cancelComment exits comment mode without saving.
func (m *Model) cancelComment() {
	m.w().commentMode = false
	m.w().commentInput = ""
	m.w().commentCursor = 0
	m.w().commentScroll = 0
	m.w().commentEditID = ""
	m.w().commentEditShown = ""
}

// canComment returns true if the given row can have a comment attached.
// Any line with a valid line number on the new side is commentable.
func (m Model) canComment(row displayRow) bool {
	// Must be a content row
	if row.kind != RowKindContent {
		return false
	}

	// Must have a line number on the new side
	return row.pair.New.Num > 0
}

// insertCommentRune inserts a rune at the cursor position.
func (m *Model) insertCommentRune(r rune) {
	// Insert at cursor position
	before := m.w().commentInput[:m.w().commentCursor]
	after := m.w().commentInput[m.w().commentCursor:]
	m.w().commentInput = before + string(r) + after
	m.w().commentCursor += len(string(r))
}

// commentDeleteBackward deletes the character before the cursor.
func (m *Model) commentDeleteBackward() {
	if m.w().commentCursor == 0 {
		return
	}

	// Find the start of the previous rune
	before := m.w().commentInput[:m.w().commentCursor]
	runes := []rune(before)
	if len(runes) == 0 {
		return
	}
	newBefore := string(runes[:len(runes)-1])
	after := m.w().commentInput[m.w().commentCursor:]

	m.w().commentInput = newBefore + after
	m.w().commentCursor = len(newBefore)
}

// commentDeleteForward deletes the character after the cursor.
func (m *Model) commentDeleteForward() {
	if m.w().commentCursor >= len(m.w().commentInput) {
		return
	}

	// Find the end of the current rune
	after := m.w().commentInput[m.w().commentCursor:]
	runes := []rune(after)
	if len(runes) == 0 {
		return
	}
	newAfter := string(runes[1:])

	m.w().commentInput = m.w().commentInput[:m.w().commentCursor] + newAfter
}

// commentMoveForward moves the cursor forward one character.
func (m *Model) commentMoveForward() {
	if m.w().commentCursor >= len(m.w().commentInput) {
		return
	}

	after := m.w().commentInput[m.w().commentCursor:]
	runes := []rune(after)
	if len(runes) > 0 {
		m.w().commentCursor += len(string(runes[0]))
	}
}

// commentMoveBack moves the cursor backward one character.
func (m *Model) commentMoveBack() {
	if m.w().commentCursor == 0 {
		return
	}

	before := m.w().commentInput[:m.w().commentCursor]
	runes := []rune(before)
	if len(runes) > 0 {
		m.w().commentCursor = len(string(runes[:len(runes)-1]))
	}
}

// commentMoveLineStart moves the cursor to the start of the current line.
func (m *Model) commentMoveLineStart() {
	before := m.w().commentInput[:m.w().commentCursor]
	lastNewline := strings.LastIndex(before, "\n")
	if lastNewline == -1 {
		m.w().commentCursor = 0
	} else {
		m.w().commentCursor = lastNewline + 1
	}
}

// commentMoveLineEnd moves the cursor to the end of the current line.
func (m *Model) commentMoveLineEnd() {
	after := m.w().commentInput[m.w().commentCursor:]
	nextNewline := strings.Index(after, "\n")
	if nextNewline == -1 {
		m.w().commentCursor = len(m.w().commentInput)
	} else {
		m.w().commentCursor += nextNewline
	}
}

// commentKillToEnd deletes from cursor to end of line.
func (m *Model) commentKillToEnd() {
	after := m.w().commentInput[m.w().commentCursor:]
	nextNewline := strings.Index(after, "\n")
	if nextNewline == -1 {
		// Kill to end of input
		m.w().commentInput = m.w().commentInput[:m.w().commentCursor]
	} else {
		// Kill to newline (keep the newline)
		m.w().commentInput = m.w().commentInput[:m.w().commentCursor] + after[nextNewline:]
	}
}

// commentKillToStart deletes from cursor to beginning of line.
func (m *Model) commentKillToStart() {
	before := m.w().commentInput[:m.w().commentCursor]
	after := m.w().commentInput[m.w().commentCursor:]

	lastNewline := strings.LastIndex(before, "\n")
	if lastNewline == -1 {
		// On first line, kill from beginning
		m.w().commentInput = after
		m.w().commentCursor = 0
	} else {
		// Kill from after the newline to cursor
		m.w().commentInput = before[:lastNewline+1] + after
		m.w().commentCursor = lastNewline + 1
	}
}

// sanitizePastedText normalizes line endings and removes problematic characters.
func sanitizePastedText(text string) string {
	// First pass: normalize all line ending variants to \n
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	text = strings.ReplaceAll(text, "\u2028", "\n") // Unicode Line Separator
	text = strings.ReplaceAll(text, "\u2029", "\n") // Unicode Paragraph Separator
	text = strings.ReplaceAll(text, "\x85", "\n")   // NEL (Next Line)

	// Second pass: filter out problematic characters
	var result strings.Builder
	result.Grow(len(text))
	for _, r := range text {
		// Skip ASCII control characters except \n and \t
		if r < 32 && r != '\n' && r != '\t' {
			continue
		}
		// Skip DEL
		if r == 127 {
			continue
		}
		// Skip zero-width and invisible Unicode characters
		if isProblematicUnicode(r) {
			continue
		}
		result.WriteRune(r)
	}

	// Strip trailing whitespace/newlines that can cause empty line issues.
	// Use unicode.IsSpace to catch all Unicode whitespace variants (e.g., NO-BREAK SPACE U+00A0).
	return strings.TrimRightFunc(result.String(), unicode.IsSpace)
}

// isProblematicUnicode returns true for Unicode characters that can cause display issues.
func isProblematicUnicode(r rune) bool {
	switch {
	// Zero-width characters (invisible, can confuse cursor/width)
	case r == '\u200B': // Zero Width Space
		return true
	case r == '\u200C': // Zero Width Non-Joiner
		return true
	case r == '\u200D': // Zero Width Joiner
		return true
	case r == '\uFEFF': // Zero Width No-Break Space (BOM)
		return true
	case r == '\u2060': // Word Joiner
		return true
	}
	return false
}

// commentPromptWrapWidth returns the text width available for wrapping in the prompt.
// Accounts for the " > " / " . " prefix.
func (m *Model) commentPromptWrapWidth() int {
	w := m.width - 3 // 3 = len(" > ")
	if w < 1 {
		return 1
	}
	return w
}

// wrapWithOffsets wraps a single line using ansi.Wordwrap and derives
// the byte start offset within the original line for each visual line.
// ansi.Wordwrap inserts newlines and drops spaces at break points, so
// we walk both strings to recover where each visual line starts in the original.
func wrapWithOffsets(line string, maxWidth int) ([]string, []int) {
	if maxWidth <= 0 || displayWidth(line) <= maxWidth {
		return []string{line}, []int{0}
	}

	wrapped := ansi.Wordwrap(line, maxWidth, "")
	visualLines := strings.Split(wrapped, "\n")
	offsets := make([]int, len(visualLines))

	// Walk the original and wrapped bytes in parallel to find offsets.
	// ansi.Wordwrap replaces whitespace at break points with '\n' and
	// may drop trailing spaces, so we skip spaces in the original when
	// we encounter a '\n' in the wrapped output.
	oi := 0 // position in original
	wi := 0 // position in wrapped
	li := 0 // visual line index

	for wi < len(wrapped) && oi < len(line) {
		if wrapped[wi] == '\n' {
			wi++
			// Skip whitespace in original that was consumed as the break
			for oi < len(line) && (line[oi] == ' ' || line[oi] == '\t') {
				oi++
			}
			li++
			if li < len(offsets) {
				offsets[li] = oi
			}
		} else {
			wi++
			oi++
		}
	}

	return visualLines, offsets
}

// commentVisualLines returns the visual (wrapped) lines for the comment input.
// Each logical line is word-wrapped to wrapWidth.
func commentVisualLines(input string, wrapWidth int) []string {
	var visual []string
	for _, para := range strings.Split(input, "\n") {
		wrapped, _ := wrapWithOffsets(para, wrapWidth)
		visual = append(visual, wrapped...)
	}
	if len(visual) == 0 {
		visual = []string{""}
	}
	return visual
}

// commentVisualLineCount returns the total number of visual lines after wrapping.
func (m *Model) commentVisualLineCount() int {
	return len(commentVisualLines(m.w().commentInput, m.commentPromptWrapWidth()))
}

// commentCursorVisualPos maps the byte cursor position to a visual line index
// and column offset within that visual line, after word-wrapping.
func commentCursorVisualPos(input string, cursor int, wrapWidth int) (visualLine int, visualCol int) {
	logicalLines := strings.Split(input, "\n")
	// Find which logical line the cursor is on
	logicalLine := 0
	logicalCol := cursor
	pos := 0
	for i, line := range logicalLines {
		lineEnd := pos + len(line)
		if i < len(logicalLines)-1 {
			lineEnd++ // newline char
		}
		if cursor < lineEnd || i == len(logicalLines)-1 {
			logicalLine = i
			logicalCol = cursor - pos
			break
		}
		pos = lineEnd
	}

	// Count visual lines from all logical lines before this one
	visualOffset := 0
	for i := 0; i < logicalLine; i++ {
		wrapped, _ := wrapWithOffsets(logicalLines[i], wrapWidth)
		visualOffset += len(wrapped)
	}

	// Now wrap the cursor's logical line and find which visual sub-line the cursor falls on.
	wrapped, wrappedOffsets := wrapWithOffsets(logicalLines[logicalLine], wrapWidth)
	for i := len(wrapped) - 1; i >= 0; i-- {
		if logicalCol >= wrappedOffsets[i] {
			return visualOffset + i, logicalCol - wrappedOffsets[i]
		}
	}
	return visualOffset, logicalCol
}

// commentCursorLineIndex returns the 0-based visual line index where the cursor is.
func (m *Model) commentCursorLineIndex() int {
	line, _ := commentCursorVisualPos(m.w().commentInput, m.w().commentCursor, m.commentPromptWrapWidth())
	return line
}

// commentEnsureCursorVisible adjusts commentScroll to keep the cursor visible.
func (m *Model) commentEnsureCursorVisible() {
	cursorLine := m.commentCursorLineIndex()
	maxVisible := m.commentMaxVisibleLines()

	// If cursor is above visible area, scroll up
	if cursorLine < m.w().commentScroll {
		m.w().commentScroll = cursorLine
	}

	// If cursor is below visible area, scroll down
	if cursorLine >= m.w().commentScroll+maxVisible {
		m.w().commentScroll = cursorLine - maxVisible + 1
	}

	// Clamp scroll to valid range
	totalLines := m.commentVisualLineCount()
	maxScroll := totalLines - maxVisible
	if maxScroll < 0 {
		maxScroll = 0
	}
	if m.w().commentScroll > maxScroll {
		m.w().commentScroll = maxScroll
	}
	if m.w().commentScroll < 0 {
		m.w().commentScroll = 0
	}
}

// commentMoveUp moves the cursor up one line, preserving column position.
// The column is counted in runes, so the cursor never lands inside a
// multi-byte character.
func (m *Model) commentMoveUp() {
	input := m.w().commentInput
	before := input[:m.w().commentCursor]

	// Find the start of the current line
	currentLineStart := strings.LastIndex(before, "\n")
	if currentLineStart == -1 {
		// Already on first line, can't go up
		return
	}

	col := utf8.RuneCountInString(before[currentLineStart+1:])

	// The previous line runs from after the newline before it (or the start
	// of the input) up to the current line's newline.
	prevLineStart := strings.LastIndex(before[:currentLineStart], "\n") + 1
	prevLine := input[prevLineStart:currentLineStart]

	m.w().commentCursor = prevLineStart + byteOffsetForRuneCol(prevLine, col)
	m.commentEnsureCursorVisible()
}

// commentMoveDown moves the cursor down one line, preserving column position
// (in runes, as for commentMoveUp).
func (m *Model) commentMoveDown() {
	input := m.w().commentInput
	before := input[:m.w().commentCursor]
	after := input[m.w().commentCursor:]

	col := utf8.RuneCountInString(before[strings.LastIndex(before, "\n")+1:])

	// Find the next newline (end of current line)
	nextNewline := strings.Index(after, "\n")
	if nextNewline == -1 {
		// Already on last line, can't go down
		return
	}

	nextLineStart := m.w().commentCursor + nextNewline + 1
	nextLine := input[nextLineStart:]
	if end := strings.Index(nextLine, "\n"); end != -1 {
		nextLine = nextLine[:end]
	}

	m.w().commentCursor = nextLineStart + byteOffsetForRuneCol(nextLine, col)
	m.commentEnsureCursorVisible()
}

// byteOffsetForRuneCol returns the byte offset of rune column col in line,
// or len(line) when the line is shorter.
func byteOffsetForRuneCol(line string, col int) int {
	for i := range line {
		if col == 0 {
			return i
		}
		col--
	}
	return len(line)
}
