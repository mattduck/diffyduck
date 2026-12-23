package diff

import (
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

var (
	diffHeaderRe   = regexp.MustCompile(`^diff --git`)
	oldFileRe      = regexp.MustCompile(`^--- (.+)$`)
	newFileRe      = regexp.MustCompile(`^\+\+\+ (.+)$`)
	hunkHeaderRe   = regexp.MustCompile(`^@@ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@`)
	renameFromRe   = regexp.MustCompile(`^rename from (.+)$`)
	renameToRe     = regexp.MustCompile(`^rename to (.+)$`)
	copyFromRe     = regexp.MustCompile(`^copy from (.+)$`)
	copyToRe       = regexp.MustCompile(`^copy to (.+)$`)
	similarityRe   = regexp.MustCompile(`^similarity index (\d+)%`)
	diffGitPathsRe = regexp.MustCompile(`^diff --git a/(.+) b/(.+)$`)
	// Both names C-quoted, prefix inside the quotes, as git writes a name
	// holding a control character or a quote.
	diffGitQuotedRe = regexp.MustCompile(`^diff --git ("a/(?:[^"\\]|\\.)*") ("b/(?:[^"\\]|\\.)*")$`)
	binaryFilesRe   = regexp.MustCompile(`^Binary files (.+) and (.+) differ$`)
)

// Parse parses a unified diff string into a Diff structure, keeping the first
// MaxFiles files.
func Parse(input string) (*Diff, error) {
	return ParseLimit(input, MaxFiles)
}

// ParseLimit is Parse with a file limit of the caller's; 0 is no limit.
func ParseLimit(input string, maxFiles int) (*Diff, error) {
	if maxFiles <= 0 {
		maxFiles = math.MaxInt
	}
	return parse(input, maxFiles, nil)
}

// ParsePreferring is ParseLimit, except that over the limit, files that last
// reports true for are dropped before any other. It holds no more than one file
// over the limit at a time.
func ParsePreferring(input string, maxFiles int, last func(File) bool) (*Diff, error) {
	var lastIdx []int // of the kept files that last reports true for
	return parse(input, math.MaxInt, func(d *Diff) {
		n := len(d.Files) - 1
		if last(d.Files[n]) {
			lastIdx = append(lastIdx, n)
		}
		if n < maxFiles {
			return
		}
		drop := n
		if len(lastIdx) > 0 {
			drop = lastIdx[len(lastIdx)-1]
			lastIdx = lastIdx[:len(lastIdx)-1]
		}
		d.Files = slices.Delete(d.Files, drop, drop+1)
		d.TruncatedFileCount++
	})
}

// parse parses a diff, keeping the first maxFiles files. It calls added, if
// set, after adding each file.
func parse(input string, maxFiles int, added func(*Diff)) (*Diff, error) {
	if input == "" {
		return &Diff{}, nil
	}

	lines := strings.Split(input, "\n")
	diff := &Diff{}
	var currentFile *File
	var currentHunk *Hunk
	var fileLineCount int
	var inTruncatedGitDiff bool // true if we saw a diff --git but couldn't create a file due to limit.
	// Lines the current hunk's header says are still to come on each side.
	// While any are, a line is hunk content even if it reads like a header:
	// an added "++ x" is written "+++ x", a removed "-- x" "--- x".
	var oldLeft, newLeft int

	// saveFile saves the current file to the diff, respecting the file limit.
	// Returns true if the file was saved, false if we've hit the limit.
	saveFile := func() bool {
		if currentFile == nil {
			return true
		}
		if len(diff.Files) >= maxFiles {
			diff.TruncatedFileCount++
			return false
		}
		diff.Files = append(diff.Files, *currentFile)
		if added != nil {
			added(diff)
		}
		return true
	}

	for i := 0; i < len(lines); i++ {
		line := lines[i]
		inHunkBody := currentHunk != nil && (oldLeft > 0 || newLeft > 0) && len(line) > 0 &&
			(line[0] == '+' || line[0] == '-' || line[0] == ' ')

		// Start of a new file diff
		if diffHeaderRe.MatchString(line) {
			// Save the last hunk of the previous file before moving on.
			if currentHunk != nil && currentFile != nil {
				currentFile.Hunks = append(currentFile.Hunks, *currentHunk)
			}
			saved := saveFile()
			currentHunk = nil
			fileLineCount = 0
			inTruncatedGitDiff = false

			if !saved || len(diff.Files) >= maxFiles {
				// We've hit the file limit, don't create new files
				// Mark that we're in a truncated git diff block so --- doesn't double-count.
				if len(diff.Files) >= maxFiles && saved {
					// saveFile() returned true (nothing to save) but we're at limit
					// Count this new file as truncated
					diff.TruncatedFileCount++
				}
				currentFile = nil
				inTruncatedGitDiff = true
				continue
			}

			currentFile = &File{Similarity: -1} // -1 means not present.

			// Extract fallback filenames from "diff --git a/X b/Y" header.
			// These will be overridden by --- and +++ lines if present.
			if m := diffGitQuotedRe.FindStringSubmatch(line); m != nil {
				currentFile.OldPath = m[1]
				currentFile.NewPath = m[2]
			} else if m := diffGitPathsRe.FindStringSubmatch(line); m != nil {
				currentFile.OldPath = "a/" + m[1]
				currentFile.NewPath = "b/" + m[2]
			}
			continue
		}

		// Git metadata lines (between diff header and ---/+++ lines).
		if currentFile != nil {
			// New file mode - mark OldPath as /dev/null for proper status display
			if strings.HasPrefix(line, "new file mode") {
				currentFile.OldPath = "/dev/null"
				continue
			}
			// Deleted file mode - mark NewPath as /dev/null for proper status display
			if strings.HasPrefix(line, "deleted file mode") {
				currentFile.NewPath = "/dev/null"
				continue
			}
			// Rename metadata.
			if m := renameFromRe.FindStringSubmatch(line); m != nil {
				currentFile.IsRename = true
				currentFile.OldPath = "a/" + m[1]
				continue
			}
			if m := renameToRe.FindStringSubmatch(line); m != nil {
				currentFile.IsRename = true
				currentFile.NewPath = "b/" + m[1]
				continue
			}
			// Copy metadata.
			if m := copyFromRe.FindStringSubmatch(line); m != nil {
				currentFile.IsCopy = true
				currentFile.OldPath = "a/" + m[1]
				continue
			}
			if m := copyToRe.FindStringSubmatch(line); m != nil {
				currentFile.IsCopy = true
				currentFile.NewPath = "b/" + m[1]
				continue
			}
			// Similarity index.
			if m := similarityRe.FindStringSubmatch(line); m != nil {
				currentFile.Similarity = mustAtoi(m[1])
				continue
			}
			// Binary file indicator - also extract paths which may differ from diff --git
			// (e.g., "/dev/null" for new/deleted files).
			if m := binaryFilesRe.FindStringSubmatch(line); m != nil {
				currentFile.IsBinary = true
				currentFile.OldPath = m[1]
				currentFile.NewPath = m[2]
				continue
			}
		}

		// Old file path (--- line).
		if m := oldFileRe.FindStringSubmatch(line); m != nil && !inHunkBody {
			// If we're in a truncated git diff block, this --- is for the same file
			// that was already counted as truncated in the diff --git handler
			if inTruncatedGitDiff {
				inTruncatedGitDiff = false
				continue
			}

			// Support standard unified diff (no "diff --git" header)
			// Only create a new file if we have an in-progress file with content
			// (i.e., we've moved past the header into hunks)
			// Check both saved hunks and the current unsaved hunk
			hasContent := currentFile != nil && (len(currentFile.Hunks) > 0 || currentHunk != nil)
			if hasContent {
				// Save the last hunk of the previous file
				if currentHunk != nil {
					currentFile.Hunks = append(currentFile.Hunks, *currentHunk)
					currentHunk = nil
				}
				saved := saveFile()
				if !saved {
					// We've hit the file limit, just count remaining files as truncated.
					currentFile = nil
					continue
				}
				currentFile = &File{Similarity: -1}
				fileLineCount = 0
			} else if currentFile == nil {
				// Check if we've already hit the limit (this can happen after
				// we stopped creating files due to truncation)
				if len(diff.Files) >= maxFiles {
					diff.TruncatedFileCount++
					continue
				}
				currentFile = &File{Similarity: -1}
				fileLineCount = 0
			} else {
				// currentFile exists but has no content - this means either:
				// 1. Git diff: created from diff --git, this --- confirms the path
				// 2. Standard unified diff: previous file's content was skipped (at limit)
				//    and this --- is for a NEW file
				//
				// In case 1, the path matches and we just update OldPath.
				// In case 2, we need to count the current file AND the new file.
				if len(diff.Files) >= maxFiles {
					// Count the current file that couldn't get content
					diff.TruncatedFileCount++
					// For standard unified diff, also count the new file we can't start
					// (In git diff format, inTruncatedGitDiff would have been set)
					if !inTruncatedGitDiff && m[1] != currentFile.OldPath {
						// This is a different file in standard unified diff format
						diff.TruncatedFileCount++
					}
					currentFile = nil // Prevent saveFile() from counting again
					continue
				}
				// Don't create a new file, just update OldPath below
			}
			currentFile.OldPath = headerPath(m[1])
			continue
		}

		// Skip processing content if we've already hit the file limit
		if len(diff.Files) >= maxFiles {
			continue
		}

		// New file path
		if m := newFileRe.FindStringSubmatch(line); m != nil && !inHunkBody {
			if currentFile != nil {
				currentFile.NewPath = headerPath(m[1])
			}
			continue
		}

		// Hunk header
		if m := hunkHeaderRe.FindStringSubmatch(line); m != nil {
			if currentHunk != nil && currentFile != nil {
				currentFile.Hunks = append(currentFile.Hunks, *currentHunk)
			}
			currentHunk = &Hunk{
				OldStart: mustAtoi(m[1]),
				OldCount: atoiOrDefault(m[2], 1),
				NewStart: mustAtoi(m[3]),
				NewCount: atoiOrDefault(m[4], 1),
			}
			oldLeft, newLeft = currentHunk.OldCount, currentHunk.NewCount
			continue
		}

		// Skip "\ No newline at end of file" markers
		if strings.HasPrefix(line, `\`) {
			continue
		}

		// Diff content lines
		if currentHunk != nil && currentFile != nil && len(line) > 0 {
			switch line[0] {
			case '+':
				newLeft--
			case '-':
				oldLeft--
			case ' ':
				oldLeft--
				newLeft--
			}
			// Always count added/removed lines for accurate stats
			switch line[0] {
			case '+':
				currentFile.TotalAdded++
			case '-':
				currentFile.TotalRemoved++
			}

			// Check if we've hit the line limit for this file
			if fileLineCount >= MaxLinesPerFile {
				currentFile.Truncated = true
				continue
			}

			switch line[0] {
			case ' ':
				currentHunk.Lines = append(currentHunk.Lines, Line{
					Type:    Context,
					Content: truncateLine(line[1:]),
				})
				fileLineCount++
			case '+':
				currentHunk.Lines = append(currentHunk.Lines, Line{
					Type:    Added,
					Content: truncateLine(line[1:]),
				})
				fileLineCount++
			case '-':
				currentHunk.Lines = append(currentHunk.Lines, Line{
					Type:    Removed,
					Content: truncateLine(line[1:]),
				})
				fileLineCount++
			}
		}
	}

	// Don't forget the last hunk and file
	if currentHunk != nil && currentFile != nil {
		currentFile.Hunks = append(currentFile.Hunks, *currentHunk)
	}
	saveFile()

	return diff, nil
}

// headerPath returns the path of a ---/+++ header line. Git ends an unquoted
// path that holds a space with a tab (a path with a real tab is quoted).
func headerPath(p string) string {
	if !strings.HasPrefix(p, `"`) {
		return strings.TrimSuffix(p, "\t")
	}
	return p
}

func mustAtoi(s string) int {
	n, _ := strconv.Atoi(s)
	return n
}

func atoiOrDefault(s string, def int) int {
	if s == "" {
		return def
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		return def
	}
	return n
}

// truncateLine truncates a line if it exceeds MaxLineLength, appending the truncation suffix.
// It truncates at a rune boundary to avoid producing invalid UTF-8, which would
// cause panics in the TUI byte-to-column mapping code.
func truncateLine(content string) string {
	if len(content) <= MaxLineLength {
		return content
	}
	// Leave room for the truncation text
	cutoff := MaxLineLength - len(LineTruncationText)
	if cutoff < 0 {
		cutoff = 0
	}
	// Walk back to a valid rune boundary to avoid splitting multi-byte characters
	for cutoff > 0 && !utf8.RuneStart(content[cutoff]) {
		cutoff--
	}
	return content[:cutoff] + LineTruncationText
}

// HeaderName returns the real repo-relative name from a path the diff
// parser took from a header line: git C-quotes a name holding a control
// character, a quote or (under core.quotePath) a non-ASCII byte, and ends a
// ---/+++ name containing a space with a tab.
func HeaderName(p, prefix string) string {
	if p == "/dev/null" {
		return p
	}
	p = strings.TrimSuffix(p, "\t")
	// rename/copy metadata names reach here as prefix + the quoted name.
	if strings.HasPrefix(p, prefix+`"`) {
		p = strings.TrimPrefix(p, prefix)
		if u, err := strconv.Unquote(p); err == nil {
			return u
		}
		return p
	}
	if len(p) >= 2 && p[0] == '"' {
		if u, err := strconv.Unquote(p); err == nil {
			p = u
		}
	}
	return strings.TrimPrefix(p, prefix)
}
