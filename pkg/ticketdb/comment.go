// Package comments provides persistence for diff comments using git refs.
//
// Comments are stored in a tree structure under refs/dfd/comments, similar to
// how git notes works. An index maps file paths to comment IDs for efficient
// lookup, and each comment is stored as a blob in patch format with metadata.
//
// TODO: Future support for remote fetch/merge of the comments ref for collaboration.
package ticketdb

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// RefPath is the git ref where comments are stored.
const RefPath = "refs/dfd/comments"

// Comment represents a persisted comment with its metadata and content.
type Comment struct {
	// ID is the unique identifier (unix timestamp in milliseconds).
	ID string

	// Text is the actual comment content (may be multi-line).
	Text string

	// File is the path of the file this comment is attached to.
	File string

	// Line is the original line number when the comment was created.
	Line int

	// Anchor is the hash of (line content + 2 lines above + 2 lines below).
	Anchor string

	// Context stores the original line content and surrounding context.
	Context LineContext

	// Created is when the comment was first created.
	Created time.Time

	// Updated is when the comment was last modified.
	Updated time.Time

	// CommitSHA is the commit that was being viewed when the comment was created.
	CommitSHA string

	// Branch is the branch the comment was made against: the checked-out
	// branch, or the pull request's head branch when made while viewing a PR.
	Branch string

	// BranchHead is the tip commit of that branch when the comment was created.
	BranchHead string

	// PRRemote identifies the repo of the pull request the comment was made
	// on, as host/owner/repo (e.g. github.com/owner/repo). Empty unless the
	// comment was made while viewing a PR. (Serialized as PR_REMOTE:.)
	PRRemote string

	// PR is the number of that pull request; 0 when none. (Serialized as PR:.)
	PR int

	// Resolved marks the comment as resolved (addressed/done).
	Resolved bool

	// Author is an optional identifier for who created the comment (e.g. agent name).
	Author string

	// Status is an optional richer lifecycle state (open, in-progress, closed).
	// When empty the effective status is derived from Resolved — see
	// EffectiveStatus. Stored additively so older readers ignore it.
	Status string

	// Title is an optional short title/summary for a ticket.
	Title string

	// Prefix is an optional keyword grouping this entry with a family of code
	// comments (e.g. "RPT", "TODO"). It is the leading keyword a file comment
	// carries; a db entry stores the same field so it can translate to/from a
	// file comment. (Serialized as PREFIX:; legacy blobs used MARKER:.)
	Prefix string

	// Type is an optional classification ("feat", "fix", "refactor", "epic",
	// …), the same field a file comment carries.
	Type string

	// Scope is an optional scope/code identifier (the "foo" in
	// "RPT refactor(foo):"). rpt reads this as its rule code.
	Scope string

	// Ticket is an optional reference to an item in an external tracker, e.g.
	// "ABC-123" (JIRA) or "#123" (GitHub). Shared across all entry kinds.
	Ticket string
}

// Lifecycle status values for a ticket. These extend the binary Resolved flag;
// a closed status implies resolved.
const (
	StatusOpen       = "open"
	StatusInProgress = "in-progress"
	StatusClosed     = "closed"
)

// EffectiveStatus returns the comment's lifecycle status. An explicit Status
// wins; otherwise it is derived from Resolved so legacy comments (written before
// the field existed) still report a sensible status.
func (c *Comment) EffectiveStatus() string {
	if c.Status != "" {
		return c.Status
	}
	if c.Resolved {
		return StatusClosed
	}
	return StatusOpen
}

// SetResolved sets Resolved and keeps an explicit Status consistent with it,
// so the JSON status can't contradict RESOLVED. Resolving clears a Status
// other than closed, and unresolving clears a closed Status; EffectiveStatus
// then derives the status from Resolved. A consistent Status is kept, so
// unresolving an in-progress entry stays in progress.
func (c *Comment) SetResolved(resolved bool) {
	c.Resolved = resolved
	switch {
	case resolved && c.Status != "" && c.Status != StatusClosed:
		c.Status = ""
	case !resolved && c.Status == StatusClosed:
		c.Status = ""
	}
}

// LineContext stores the original line and its surrounding context for matching.
type LineContext struct {
	// Line is the actual content of the commented line.
	Line string

	// Above contains up to 2 lines above the commented line.
	Above []string

	// Below contains up to 2 lines below the commented line.
	Below []string
}

// ComputeAnchor calculates a hash from the line context for matching.
func (lc LineContext) ComputeAnchor() string {
	var parts []string
	parts = append(parts, lc.Above...)
	parts = append(parts, lc.Line)
	parts = append(parts, lc.Below...)
	content := strings.Join(parts, "\n")
	hash := sha256.Sum256([]byte(content))
	return hex.EncodeToString(hash[:16]) // Use first 16 bytes (32 hex chars)
}

// NewID generates a new comment ID based on the current time.
func NewID() string {
	return strconv.FormatInt(time.Now().UnixMilli(), 10)
}

// IsStandalone returns true if the comment has no file attachment.
func (c *Comment) IsStandalone() bool {
	return c.File == ""
}

// ShortSuffixes computes the shortest unique suffix for each comment ID.
// The minimum suffix length is 3 characters (or the full ID if shorter).
// A suffix is unique when no other distinct ID ends with it; an ID that no
// suffix makes unique (one that is a suffix of another) gets the whole ID.
//
// It counts, for every suffix of every distinct ID, how many distinct IDs end
// with it, so the work is linear in the IDs' total length rather than
// quadratic in their number.
func ShortSuffixes(ids []string) map[string]string {
	result := make(map[string]string, len(ids))
	if len(ids) == 0 {
		return result
	}

	distinct := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		distinct[id] = struct{}{}
	}
	owners := make(map[string]int, len(distinct)*8)
	for id := range distinct {
		for start := 0; start < len(id); start++ {
			owners[id[start:]]++
		}
	}

	for _, id := range ids {
		maxN := len(id)
		minN := 3
		if minN > maxN {
			minN = maxN
		}
		suffix := id
		for n := minN; n <= maxN; n++ {
			if s := id[maxN-n:]; owners[s] <= 1 {
				suffix = s
				break
			}
		}
		result[id] = suffix
	}
	return result
}

// isKnownMetadataField reports whether s starts with a known metadata key.
func isKnownMetadataField(s string) bool {
	return strings.HasPrefix(s, "CREATED:") ||
		strings.HasPrefix(s, "UPDATED:") ||
		strings.HasPrefix(s, "COMMIT:") ||
		strings.HasPrefix(s, "BRANCH:") ||
		strings.HasPrefix(s, "BRANCH_HEAD:") ||
		strings.HasPrefix(s, "HEAD:") ||
		strings.HasPrefix(s, "PR_REMOTE:") ||
		isPRNumberField(s) ||
		strings.HasPrefix(s, "FILE:") ||
		strings.HasPrefix(s, "LINE:") ||
		strings.HasPrefix(s, "ANCHOR:") ||
		strings.HasPrefix(s, "AUTHOR:") ||
		strings.HasPrefix(s, "STATUS:") ||
		strings.HasPrefix(s, "TITLE:") ||
		strings.HasPrefix(s, "PREFIX:") ||
		strings.HasPrefix(s, "MARKER:") || // legacy name for PREFIX
		strings.HasPrefix(s, "TYPE:") ||
		strings.HasPrefix(s, "SCOPE:") ||
		strings.HasPrefix(s, "TICKET:") ||
		strings.HasPrefix(s, "RESOLVED:")
}

// isPRNumberField reports whether s is a "PR: <number>" metadata line. It is
// matched exactly, not by prefix, so legacy comment text starting "PR: ..."
// does not end the comment section.
func isPRNumberField(s string) bool {
	v, ok := strings.CutPrefix(s, "PR: ")
	if !ok || v == "" {
		return false
	}
	for _, r := range v {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// looksLikeMetadataField reports whether s looks like an unknown metadata
// field (e.g. "BRANCH_HEAD: abc123"). The key must be all uppercase letters
// and underscores, and the value must be a single token (no spaces) to
// distinguish from comment text like "FIX: use the correct buffer".
// Known fields are handled by isKnownMetadataField and don't go through
// this heuristic.
func looksLikeMetadataField(s string) bool {
	idx := strings.IndexByte(s, ':')
	if idx <= 0 {
		return false
	}
	key := s[:idx]
	for _, r := range key {
		if !((r >= 'A' && r <= 'Z') || r == '_') {
			return false
		}
	}
	// Require the value to be a single token — metadata values are
	// typically SHAs, timestamps, paths, or booleans, not prose.
	val := strings.TrimPrefix(s[idx+1:], " ")
	if val == "" {
		return true
	}
	return !strings.Contains(val, " ")
}

// Serialize converts a Comment to its blob format (patch with metadata).
func (c *Comment) Serialize() string {
	var b strings.Builder

	// Write patch header and context only for file-attached comments
	if c.File != "" {
		b.WriteString(fmt.Sprintf("--- a/%s\n", c.File))
		b.WriteString(fmt.Sprintf("+++ b/%s\n", c.File))

		// Calculate hunk header line numbers
		// We show 2 lines above, the line itself, and 2 lines below (up to 5 lines total)
		startLine := max(1, c.Line-len(c.Context.Above))
		totalLines := len(c.Context.Above) + 1 + len(c.Context.Below)
		b.WriteString(fmt.Sprintf("@@ -%d,%d +%d,%d @@\n", startLine, totalLines, startLine, totalLines))

		// Write context lines above
		for _, line := range c.Context.Above {
			b.WriteString(" ")
			b.WriteString(line)
			b.WriteString("\n")
		}

		// Write the commented line (as addition to make it stand out)
		b.WriteString("+")
		b.WriteString(c.Context.Line)
		b.WriteString("\n")

		// Write context lines below
		for _, line := range c.Context.Below {
			b.WriteString(" ")
			b.WriteString(line)
			b.WriteString("\n")
		}
	}

	// Write ID first so it's easy to find
	b.WriteString(fmt.Sprintf("# ID: %s\n", c.ID))

	// Write metadata before comment text so that unknown fields added by
	// newer versions appear in the metadata section (before COMMENT:) and
	// are naturally skipped by older parsers that don't recognise them.
	b.WriteString(fmt.Sprintf("# CREATED: %s\n", c.Created.Format(time.RFC3339)))
	b.WriteString(fmt.Sprintf("# UPDATED: %s\n", c.Updated.Format(time.RFC3339)))
	if c.CommitSHA != "" {
		b.WriteString(fmt.Sprintf("# COMMIT: %s\n", c.CommitSHA))
	}
	if c.Branch != "" {
		b.WriteString(fmt.Sprintf("# BRANCH: %s\n", c.Branch))
	}
	if c.BranchHead != "" {
		b.WriteString(fmt.Sprintf("# BRANCH_HEAD: %s\n", c.BranchHead))
	}
	if c.PRRemote != "" {
		b.WriteString(fmt.Sprintf("# PR_REMOTE: %s\n", c.PRRemote))
	}
	if c.PR > 0 {
		b.WriteString(fmt.Sprintf("# PR: %d\n", c.PR))
	}
	if c.Author != "" {
		b.WriteString(fmt.Sprintf("# AUTHOR: %s\n", c.Author))
	}
	if c.Status != "" {
		b.WriteString(fmt.Sprintf("# STATUS: %s\n", c.Status))
	}
	if c.Title != "" {
		b.WriteString(fmt.Sprintf("# TITLE: %s\n", c.Title))
	}
	// Prefix/Type/Scope/Ticket tag the entry with the same fields a file
	// comment carries. Written only when set.
	if c.Prefix != "" {
		b.WriteString(fmt.Sprintf("# PREFIX: %s\n", c.Prefix))
	}
	if c.Type != "" {
		b.WriteString(fmt.Sprintf("# TYPE: %s\n", c.Type))
	}
	if c.Scope != "" {
		b.WriteString(fmt.Sprintf("# SCOPE: %s\n", c.Scope))
	}
	if c.Ticket != "" {
		b.WriteString(fmt.Sprintf("# TICKET: %s\n", c.Ticket))
	}
	b.WriteString(fmt.Sprintf("# RESOLVED: %t\n", c.Resolved))
	b.WriteString(fmt.Sprintf("# FILE: %s\n", c.File))
	b.WriteString(fmt.Sprintf("# LINE: %d\n", c.Line))
	b.WriteString(fmt.Sprintf("# ANCHOR: %s\n", c.Anchor))

	// Write comment text last with #| prefix to distinguish from metadata
	b.WriteString("# COMMENT:\n")
	for _, line := range strings.Split(c.Text, "\n") {
		b.WriteString("#| ")
		b.WriteString(line)
		b.WriteString("\n")
	}

	return b.String()
}

// ParseComment parses a comment blob into a Comment struct.
func ParseComment(id string, data string) (*Comment, error) {
	c := &Comment{ID: id}

	lines := strings.Split(data, "\n")
	var inComment bool
	var commentLines []string
	var contextAbove []string
	var contextBelow []string
	var commentedLine string
	var seenCommentedLine bool
	// seenHunk is set at the "@@" line. Before it, a "+++" line is the patch
	// header; after it, every "+" line is the commented line, so a target
	// line that itself starts with "++" (serialised as "+++…") is kept.
	var seenHunk bool

	for _, line := range lines {
		// Parse comment text (checked first so metadata-like lines inside
		// the comment section aren't consumed by the handlers below).
		if line == "# COMMENT:" {
			inComment = true
			continue
		}
		// New format: #| prefix is unambiguously comment text
		if inComment && strings.HasPrefix(line, "#| ") {
			commentLines = append(commentLines, strings.TrimPrefix(line, "#| "))
			continue
		}
		if inComment && strings.HasPrefix(line, "# ") {
			// Old format: # prefix for comment text. Check if this is a
			// known metadata line (ends the comment section).
			rest := strings.TrimPrefix(line, "# ")
			if isKnownMetadataField(rest) {
				inComment = false
				// Trim trailing lines that look like unknown metadata
				// fields (e.g. BRANCH_HEAD:) so they don't leak into
				// the displayed comment text. Only trim from the end
				// to avoid false-positives on comment text like
				// "FIX: something" in the middle of the comment.
				for len(commentLines) > 0 && looksLikeMetadataField(commentLines[len(commentLines)-1]) {
					commentLines = commentLines[:len(commentLines)-1]
				}
				// Fall through to the metadata handlers below so this
				// line's value is parsed.
			} else {
				commentLines = append(commentLines, rest)
				continue
			}
		}

		// Parse metadata lines
		if strings.HasPrefix(line, "# ID: ") {
			// ID is already set from the blob name; skip this line.
			continue
		}
		if strings.HasPrefix(line, "# CREATED: ") {
			t, err := time.Parse(time.RFC3339, strings.TrimPrefix(line, "# CREATED: "))
			if err == nil {
				c.Created = t
			}
			continue
		}
		if strings.HasPrefix(line, "# UPDATED: ") {
			t, err := time.Parse(time.RFC3339, strings.TrimPrefix(line, "# UPDATED: "))
			if err == nil {
				c.Updated = t
			}
			continue
		}
		if strings.HasPrefix(line, "# COMMIT: ") {
			c.CommitSHA = strings.TrimPrefix(line, "# COMMIT: ")
			continue
		}
		if strings.HasPrefix(line, "# BRANCH: ") {
			c.Branch = strings.TrimPrefix(line, "# BRANCH: ")
			continue
		}
		if strings.HasPrefix(line, "# BRANCH_HEAD: ") {
			c.BranchHead = strings.TrimPrefix(line, "# BRANCH_HEAD: ")
			continue
		}
		if strings.HasPrefix(line, "# PR_REMOTE: ") {
			c.PRRemote = strings.TrimPrefix(line, "# PR_REMOTE: ")
			continue
		}
		if strings.HasPrefix(line, "# PR: ") {
			if n, err := strconv.Atoi(strings.TrimPrefix(line, "# PR: ")); err == nil {
				c.PR = n
			}
			continue
		}
		if strings.HasPrefix(line, "# HEAD: ") {
			// Backward compat with old format
			c.BranchHead = strings.TrimPrefix(line, "# HEAD: ")
			continue
		}
		if strings.HasPrefix(line, "# FILE: ") {
			c.File = strings.TrimPrefix(line, "# FILE: ")
			continue
		}
		if strings.HasPrefix(line, "# LINE: ") {
			n, err := strconv.Atoi(strings.TrimPrefix(line, "# LINE: "))
			if err == nil {
				c.Line = n
			}
			continue
		}
		if strings.HasPrefix(line, "# ANCHOR: ") {
			c.Anchor = strings.TrimPrefix(line, "# ANCHOR: ")
			continue
		}
		if strings.HasPrefix(line, "# AUTHOR: ") {
			c.Author = strings.TrimPrefix(line, "# AUTHOR: ")
			continue
		}
		if strings.HasPrefix(line, "# STATUS: ") {
			c.Status = strings.TrimPrefix(line, "# STATUS: ")
			continue
		}
		if strings.HasPrefix(line, "# TITLE: ") {
			c.Title = strings.TrimPrefix(line, "# TITLE: ")
			continue
		}
		if strings.HasPrefix(line, "# PREFIX: ") {
			c.Prefix = strings.TrimPrefix(line, "# PREFIX: ")
			continue
		}
		if strings.HasPrefix(line, "# MARKER: ") {
			// Legacy name for PREFIX; still read so old blobs parse.
			c.Prefix = strings.TrimPrefix(line, "# MARKER: ")
			continue
		}
		if strings.HasPrefix(line, "# TICKET: ") {
			c.Ticket = strings.TrimPrefix(line, "# TICKET: ")
			continue
		}
		if strings.HasPrefix(line, "# TYPE: ") {
			c.Type = strings.TrimPrefix(line, "# TYPE: ")
			continue
		}
		if strings.HasPrefix(line, "# SCOPE: ") {
			c.Scope = strings.TrimPrefix(line, "# SCOPE: ")
			continue
		}
		if strings.HasPrefix(line, "# RESOLVED: ") {
			val := strings.TrimPrefix(line, "# RESOLVED: ")
			switch val {
			case "true":
				c.Resolved = true
			case "false":
				c.Resolved = false
			default:
				return nil, fmt.Errorf("invalid RESOLVED value %q: expected true or false", val)
			}
			continue
		}

		// Parse diff context lines
		if strings.HasPrefix(line, "@@ ") && !seenHunk {
			seenHunk = true
			continue
		}
		if strings.HasPrefix(line, " ") && !seenCommentedLine {
			// Context line before the commented line
			contextAbove = append(contextAbove, strings.TrimPrefix(line, " "))
			continue
		}
		if strings.HasPrefix(line, "+") && !seenCommentedLine && (seenHunk || !strings.HasPrefix(line, "+++")) {
			// The commented line itself
			commentedLine = strings.TrimPrefix(line, "+")
			seenCommentedLine = true
			continue
		}
		if strings.HasPrefix(line, " ") && seenCommentedLine {
			// Context line after the commented line
			contextBelow = append(contextBelow, strings.TrimPrefix(line, " "))
			continue
		}
	}

	c.Text = strings.Join(commentLines, "\n")
	c.Context = LineContext{
		Line:  commentedLine,
		Above: contextAbove,
		Below: contextBelow,
	}

	return c, nil
}
