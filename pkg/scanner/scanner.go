// Package scanner finds marker annotations (TODO, FIXME, RPT, …) in source
// files. Markers are configurable: each binary registers the keyword families it
// cares about. rpt scans for RPT (with NORPT suppression); tdb scans for the
// conventional code-comment markers (TODO/FIXME/RPT).
package scanner

import (
	"bufio"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"

	"github.com/mattduck/diffyduck/pkg/gitls"
)

// maxScanLine caps the per-line buffer used when scanning source files for
// markers. Lines longer than this are skipped (see scanFileMarkers): a comment
// annotation never lives on a multi-megabyte line.
const maxScanLine = 4 * 1024 * 1024

// initialScanBuf is the starting size of the per-file line buffer. bufio grows
// it (up to maxScanLine) when a file has a longer line.
const initialScanBuf = 64 * 1024

// scanBufPool holds line buffers for scanFileMarkers, so a scan over thousands
// of files reuses a handful of buffers instead of allocating one per file.
var scanBufPool = sync.Pool{New: func() any {
	b := make([]byte, initialScanBuf)
	return &b
}}

// scanWorkers is the number of files ScanFilesMarkers reads at once. The scan is
// dominated by open/read syscalls rather than CPU, so it uses at least a few
// workers even on a small GOMAXPROCS.
func scanWorkers() int {
	return min(max(runtime.GOMAXPROCS(0), 4), 16)
}

// Marker defines a keyword family to scan for in source comments.
type Marker struct {
	// Keyword is the leading token of the annotation, e.g. "TODO" or "RPT".
	Keyword string
	// Strict requires the conventional-commit form "type(scope):" or "type:"
	// immediately after the keyword. When false the marker also matches a bare
	// keyword with no type, no scope, and an optional freeform message.
	Strict bool
	// Suppress is the keyword that suppresses this marker (e.g. "NORPT"). An
	// empty value disables suppression for the family.
	Suppress string
}

// RPTMarker returns the marker spec for rpt's RPT/NORPT annotations.
func RPTMarker() Marker {
	return Marker{Keyword: "RPT", Strict: true, Suppress: "NORPT"}
}

// DefaultMarkers returns the conventional code-comment markers tdb scans for.
// RPT is included in loose (non-strict) mode so malformed annotations are
// visible; rpt uses RPTMarker() directly for its strict enforcement.
func DefaultMarkers() []Marker {
	return []Marker{
		{Keyword: "TODO"},
		{Keyword: "FIXME"},
		{Keyword: "RPT"},
	}
}

// Match is a marker occurrence found in a source file.
type Match struct {
	File    string
	Line    int    // 1-based
	Keyword string // the marker keyword, e.g. "TODO" or "RPT"
	Type    string // optional conventional-commit type ("feat", "refactor", …)
	Scope   string // optional scope/code identifier ("auth", "use-pathlib", …)
	Ticket  string // optional external tracker ref parsed from the message ("ABC-123", "#123")
	Message string // message with any leading ticket ref removed
}

func (m Match) String() string {
	var kw string
	switch {
	case m.Type != "" && m.Scope != "":
		kw = fmt.Sprintf("%s %s(%s)", m.Keyword, m.Type, m.Scope)
	case m.Type != "":
		kw = fmt.Sprintf("%s %s", m.Keyword, m.Type)
	case m.Scope != "":
		kw = fmt.Sprintf("%s(%s)", m.Keyword, m.Scope)
	default:
		kw = m.Keyword
	}
	msg := joinTicket(m.Ticket, m.Message)
	if msg == "" {
		return fmt.Sprintf("%s:%d: %s", m.File, m.Line, kw)
	}
	return fmt.Sprintf("%s:%d: %s %s", m.File, m.Line, kw, msg)
}

// ticketRE matches a leading external tracker reference in a marker message:
// a JIRA-style key ("ABC-123", uppercase project key + number) or a GitHub-style
// issue reference ("#123"), terminated by whitespace or end of string.
var ticketRE = regexp.MustCompile(`^(#\d+|[A-Z][A-Z0-9]*-\d+)(\s|$)`)

// splitTicket extracts a leading ticket reference from a marker message,
// returning the ticket ("" if none) and the remaining message. See ticketRE.
func splitTicket(msg string) (ticket, rest string) {
	loc := ticketRE.FindStringSubmatchIndex(msg)
	if loc == nil {
		return "", msg
	}
	return msg[loc[2]:loc[3]], strings.TrimSpace(msg[loc[3]:])
}

// joinTicket recombines a ticket ref and message into a single string, the
// inverse of splitTicket for display/back-compat (e.g. rpt's Violation.Message).
func joinTicket(ticket, msg string) string {
	switch {
	case ticket == "":
		return msg
	case msg == "":
		return ticket
	default:
		return ticket + " " + msg
	}
}

// Violation is an RPT annotation found in a source file. It is the RPT-specific
// view of a Match, preserving rpt's exact output format.
type Violation struct {
	File    string
	Line    int // 1-based
	Type    string
	Code    string
	Message string
}

func (v Violation) String() string {
	if v.Type != "" {
		return fmt.Sprintf("%s:%d: RPT %s(%s) %s", v.File, v.Line, v.Type, v.Code, v.Message)
	}
	return fmt.Sprintf("%s:%d: RPT(%s) %s", v.File, v.Line, v.Code, v.Message)
}

// ScanFile scans a single file for RPT annotations, applying NORPT
// suppressions. Returns violations that are not suppressed. Files with unknown
// extensions are skipped (returns nil, nil).
func ScanFile(path string) ([]Violation, error) {
	ms, err := ScanFileMarkers(path, []Marker{RPTMarker()})
	if err != nil {
		return nil, err
	}
	return toViolations(ms), nil
}

// ScanDir recursively scans files under dir for RPT violations.
func ScanDir(dir string, opts WalkOptions) ([]Violation, error) {
	ms, err := ScanDirMarkers(dir, []Marker{RPTMarker()}, opts)
	if err != nil {
		return nil, err
	}
	return toViolations(ms), nil
}

// ScanFiles scans an explicit list of files for RPT violations, applying NORPT
// suppressions. Unlike ScanDir it performs no directory traversal: callers that
// already hold a file list (e.g. from git) avoid walking ignored trees. Files
// with unknown extensions are skipped.
func ScanFiles(paths []string) ([]Violation, error) {
	ms, err := ScanFilesMarkers(paths, []Marker{RPTMarker()})
	if err != nil {
		return nil, err
	}
	return toViolations(ms), nil
}

func toViolations(ms []Match) []Violation {
	if len(ms) == 0 {
		return nil
	}
	out := make([]Violation, len(ms))
	for i, m := range ms {
		// rpt does not model a separate ticket field, so fold any parsed ticket
		// back into the message to keep its output unchanged.
		out[i] = Violation{File: m.File, Line: m.Line, Type: m.Type, Code: m.Scope, Message: joinTicket(m.Ticket, m.Message)}
	}
	return out
}

// ScanFileMarkers scans a single file for the given markers, applying each
// marker's suppression keyword. Files with unknown extensions are skipped
// (returns nil, nil).
func ScanFileMarkers(path string, markers []Marker) ([]Match, error) {
	lang, ok := langForFile(filepath.Base(path))
	if !ok {
		return nil, nil
	}
	return scanFileMarkers(path, lang, markers)
}

func scanFileMarkers(path string, lang language, markers []Marker) ([]Match, error) {
	ms, _, err := scanFile(path, lang, markers, "")
	return ms, err
}

// blobHasher returns a hash for git object IDs of blobSHA's length (SHA-1 or
// SHA-256) primed with the blob header for size bytes, or nil for any other
// length.
func blobHasher(blobSHA string, size int64) hash.Hash {
	var h hash.Hash
	switch len(blobSHA) {
	case 2 * sha1.Size:
		h = sha1.New()
	case 2 * sha256.Size:
		h = sha256.New()
	default:
		return nil
	}
	fmt.Fprintf(h, "blob %d\x00", size)
	return h
}

// scanFile scans one file. When blobSHA is set it also hashes the bytes it
// reads as a git blob, and verified reports whether they hash to blobSHA, so a
// caller caching the result under blobSHA knows the content it scanned is that
// blob: not a file edited since git was asked, nor a checkout that a filter,
// working-tree-encoding or line-ending conversion made differ from the blob.
//
// A path that isn't there, or isn't a regular file once symlinks are followed,
// has no markers: git lists a tracked file deleted without staging, one outside
// a sparse checkout, and a symlink to a FIFO or a directory. The file is opened
// non-blocking and checked through the open descriptor, so a FIFO (even one
// swapped in after git listed the path) can't block the scan; the flag has no
// effect on reading a regular file.
func scanFile(path string, lang language, markers []Marker, blobSHA string) (out []Match, verified bool, err error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		// Opening a socket fails (ENXIO on Linux, EOPNOTSUPP on macOS)
		// before the regular-file check below can skip it.
		if gitls.Absent(err) || errors.Is(err, syscall.ENXIO) || errors.Is(err, syscall.EOPNOTSUPP) {
			return nil, false, nil
		}
		return nil, false, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, false, err
	}
	if !info.Mode().IsRegular() {
		return nil, false, nil
	}

	var r io.Reader = f
	var h hash.Hash
	var size int64
	if blobSHA != "" {
		size = info.Size()
		h = blobHasher(blobSHA, size)
		if h != nil {
			r = io.TeeReader(f, h)
		}
	}

	type rawMatch struct {
		line     int
		keyword  string
		typeName string
		scope    string
		ticket   string
		msg      string
	}
	type suppress struct {
		line    int    // line number the suppression targets
		keyword string // marker keyword this suppression applies to
		code    string // empty = all codes
	}

	var matches []rawMatch
	var suppressions []suppress
	var pending []suppress // whole-line suppressions awaiting the next code line

	bufp := scanBufPool.Get().(*[]byte)
	defer scanBufPool.Put(bufp)
	sc := bufio.NewScanner(r)
	// Allow lines well past bufio's 64KB default so ordinary long lines
	// (minified JS, bundled assets, big JSON blobs) don't trip the scanner.
	sc.Buffer(*bufp, maxScanLine)
	lineNum := 0

	for sc.Scan() {
		lineNum++
		text := sc.Text()

		segments := commentSegments(text, lang)
		// Flush any pending preceding-line suppressions onto the first line
		// that holds code outside its comments: one with no comment, or one
		// with code around them ("f() // RPT ...", "/* a */ f() // RPT ..."),
		// so a trailing annotation there is suppressed. A blank or
		// comment-only line keeps them pending.
		lineHasCode := hasCode(text, segments)
		if len(pending) > 0 && lineHasCode {
			for _, p := range pending {
				p.line = lineNum
				suppressions = append(suppressions, p)
			}
			pending = nil
		}
		if len(segments) == 0 {
			continue
		}

		for _, seg := range segments {
			// A segment matches at most one marker keyword (the families share no
			// common prefix), so stop at the first hit.
			for _, m := range markers {
				if typeName, scope, msg, ok := parseMarker(m, seg.body); ok {
					ticket, rest := splitTicket(msg)
					matches = append(matches, rawMatch{lineNum, m.Keyword, typeName, scope, ticket, rest})
					break
				}
			}
			// A suppression can co-occur with a match on the same line (e.g.
			// "RPT(x): msg // NORPT(x)"), so scan suppressions independently.
			for _, m := range markers {
				if m.Suppress == "" {
					continue
				}
				if code, ok := parseSuppress(m.Suppress, seg.body); ok {
					// A suppression leading a line that also holds code
					// ("/* NORPT(x) */ f()") is for that line.
					if seg.isWholeLine && !lineHasCode {
						pending = append(pending, suppress{keyword: m.Keyword, code: code})
					} else {
						suppressions = append(suppressions, suppress{line: lineNum, keyword: m.Keyword, code: code})
					}
				}
			}
		}
	}
	if err := sc.Err(); err != nil {
		// A line longer than maxScanLine is never a hand-written comment (it is
		// almost always minified or generated content). Rather than aborting the
		// whole scan, treat it as end-of-file for this file and keep the matches
		// found before it. Other read errors are still fatal.
		if !errors.Is(err, bufio.ErrTooLong) {
			return nil, false, err
		}
	}
	if h != nil {
		// Hash whatever the scanner left unread (after an over-long line), then
		// compare. The header carries the size from Stat, so a file that grew or
		// shrank while being read cannot verify.
		if _, err := io.Copy(io.Discard, r); err != nil {
			return nil, false, err
		}
		verified = hex.EncodeToString(h.Sum(nil)) == blobSHA
	}

	// Build suppression lookup: (line, keyword) -> set of suppressed codes
	// ("" = all).
	type supKey struct {
		line    int
		keyword string
	}
	suppressed := make(map[supKey]map[string]bool)
	for _, s := range suppressions {
		k := supKey{s.line, s.keyword}
		if suppressed[k] == nil {
			suppressed[k] = make(map[string]bool)
		}
		suppressed[k][s.code] = true
	}

	for _, m := range matches {
		if isSuppressed(suppressed[supKey{m.line, m.keyword}], m.scope) {
			continue
		}
		out = append(out, Match{File: path, Line: m.line, Keyword: m.keyword, Type: m.typeName, Scope: m.scope, Ticket: m.ticket, Message: m.msg})
	}
	return out, verified, nil
}

// isSuppressed returns true if the given code is suppressed by the set of
// suppression entries for a line. An empty-string key means "suppress all".
func isSuppressed(entries map[string]bool, code string) bool {
	if entries == nil {
		return false
	}
	return entries[""] || entries[code]
}

// commentSegment is a single comment occurrence found on a line.
type commentSegment struct {
	startIdx    int    // byte index of the prefix in the original line
	endIdx      int    // byte index just past the comment (len(line) for a line comment)
	body        string // text after the prefix, trimmed
	isWholeLine bool   // true if nothing but whitespace precedes the first prefix
}

// hasCode reports whether line has non-blank text outside its comment
// segments. A prefix found inside an earlier line comment lies within that
// comment, so it is skipped.
func hasCode(line string, segs []commentSegment) bool {
	pos := 0
	for _, s := range segs {
		if s.startIdx < pos {
			continue
		}
		if strings.TrimSpace(line[pos:s.startIdx]) != "" {
			return true
		}
		pos = s.endIdx
	}
	return strings.TrimSpace(line[pos:]) != ""
}

// commentSegments returns all comment segments on a line, in order. It handles
// both single-line comments (lang.linePrefix, consuming to end of line) and
// single-line block comments (lang.blockStart..lang.blockEnd) where the
// language defines them. The block form is what makes JSX `{/* RPT ... */}`
// annotations scannable: a "//" between JSX tags renders as literal text, so
// block comments are the only usable annotation form there.
//
// We do not parse strings — this is intentionally simple; false positives from
// comment-like content inside string literals are acceptable. Block comments
// are only recognised when they open and close on the same line; a block that
// opens without closing takes the rest of the line as its body.
func commentSegments(line string, lang language) []commentSegment {
	var segs []commentSegment
	prefix := lang.linePrefix
	bStart, bEnd := lang.blockStart, lang.blockEnd

	pos := 0
	firstComment := true
	// Once we enter a line comment, the rest of the line is that comment; we
	// keep scanning only for further line-prefixes (to catch a co-located
	// suppression like "RPT ... // NORPT(x)"), not for block starts.
	inLineComment := false
	for pos < len(line) {
		lineIdx := -1
		if prefix != "" {
			if r := strings.Index(line[pos:], prefix); r >= 0 {
				lineIdx = pos + r
			}
		}
		blockIdx := -1
		if !inLineComment && bStart != "" {
			if r := strings.Index(line[pos:], bStart); r >= 0 {
				blockIdx = pos + r
			}
		}
		if lineIdx < 0 && blockIdx < 0 {
			break
		}

		if blockIdx >= 0 && (lineIdx < 0 || blockIdx < lineIdx) {
			// Block comment.
			contentStart := blockIdx + len(bStart)
			endRel := -1
			if bEnd != "" {
				endRel = strings.Index(line[contentStart:], bEnd)
			}
			var body string
			if endRel >= 0 {
				endIdx := contentStart + endRel
				body = strings.TrimSpace(line[contentStart:endIdx])
				pos = endIdx + len(bEnd)
			} else {
				body = strings.TrimSpace(line[contentStart:])
				pos = len(line)
			}
			segs = append(segs, commentSegment{
				startIdx:    blockIdx,
				endIdx:      pos,
				body:        body,
				isWholeLine: firstComment && strings.TrimSpace(line[:blockIdx]) == "",
			})
			firstComment = false
			continue
		}

		// Line comment: consumes to end of line, but advance only past the
		// prefix so a trailing suppression comment is still found.
		body := strings.TrimSpace(line[lineIdx+len(prefix):])
		segs = append(segs, commentSegment{
			startIdx:    lineIdx,
			endIdx:      len(line),
			body:        body,
			isWholeLine: firstComment && strings.TrimSpace(line[:lineIdx]) == "",
		})
		firstComment = false
		inLineComment = true
		pos = lineIdx + len(prefix)
	}
	return segs
}

// parseMarker attempts to parse a marker occurrence from a comment body.
// body is the text after the line-comment prefix, trimmed. Returns the optional
// type and scope captures, the message, and whether the body matched.
//
// Both strict and loose markers support the conventional-commit form:
//
//	KEYWORD type(scope): message   — type and scope
//	KEYWORD type: message          — type only
//
// Loose markers (Strict=false) additionally accept a bare keyword with no type,
// no scope, and an optional freeform message:
//
//	KEYWORD: message
//	KEYWORD message
//	KEYWORD
func parseMarker(m Marker, body string) (typeName, scope, msg string, ok bool) {
	if !strings.HasPrefix(body, m.Keyword) {
		return "", "", "", false
	}
	rest := body[len(m.Keyword):]

	// Try structured form: " type(scope):" or " type:".
	if strings.HasPrefix(rest, " ") {
		word, rest2, hasWord := parseWord(rest[1:]) // skip leading space
		if hasWord {
			if strings.HasPrefix(rest2, "(") {
				if closeIdx := strings.Index(rest2, "):"); closeIdx >= 0 {
					scopeVal := strings.TrimSpace(rest2[1:closeIdx])
					msgVal := strings.TrimSpace(rest2[closeIdx+2:])
					return word, scopeVal, msgVal, true
				}
			}
			if strings.HasPrefix(rest2, ":") {
				msgVal := strings.TrimSpace(rest2[1:])
				return word, "", msgVal, true
			}
		}
	}

	if m.Strict {
		return "", "", "", false
	}

	// Loose: the next character after the keyword must not be alphanumeric
	// (prevents "TODOLIST" from matching).
	if rest != "" && isWordChar(rest[0]) {
		return "", "", "", false
	}
	// Strip optional leading space and optional ":" separator.
	rest = strings.TrimPrefix(rest, " ")
	rest = strings.TrimPrefix(rest, ":")
	return "", "", strings.TrimSpace(rest), true
}

// parseWord scans a word token (letters, digits, hyphens, underscores) from the
// start of s. Returns the word, the remainder, and whether a word was found.
func parseWord(s string) (word, rest string, ok bool) {
	i := 0
	for i < len(s) && (isWordChar(s[i]) || s[i] == '-' || s[i] == '_') {
		i++
	}
	if i == 0 {
		return "", s, false
	}
	return s[:i], s[i:], true
}

// parseSuppress attempts to parse a suppression from a comment body for the
// given suppression keyword. Returns the rule code (empty = suppress all) and
// true on success. Examples (keyword "NORPT"):
// "NORPT" -> ("", true), "NORPT(bare-dict)" -> ("bare-dict", true).
func parseSuppress(keyword, body string) (code string, ok bool) {
	if !strings.HasPrefix(body, keyword) {
		return "", false
	}
	rest := body[len(keyword):]
	if rest == "" || strings.TrimSpace(rest) == "" {
		return "", true
	}
	if strings.HasPrefix(rest, "(") {
		closeIdx := strings.Index(rest, ")")
		if closeIdx < 0 {
			return "", false
		}
		return strings.TrimSpace(rest[1:closeIdx]), true
	}
	return "", false
}

// isWordChar reports whether c is an ASCII letter or digit.
func isWordChar(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
}

// WalkOptions controls which paths ScanDir visits. Either predicate may be nil,
// in which case it accepts everything.
type WalkOptions struct {
	// KeepFile reports whether the file at path should be scanned. The path is
	// the same form WalkDir produces (rooted at the dir passed to ScanDir).
	KeepFile func(path string) bool
	// KeepDir reports whether ScanDir should descend into the directory at path.
	// Returning false prunes the directory and everything beneath it.
	KeepDir func(path string) bool
}

// ScanFilesMarkers scans an explicit list of files for the given markers,
// returning all unsuppressed matches in the order of paths. It performs no
// directory traversal. Files with unknown extensions are skipped. Files are
// read concurrently; on error it returns the error for the earliest failing
// path.
func ScanFilesMarkers(paths []string, markers []Marker) ([]Match, error) {
	jobs := make([]scanJob, 0, len(paths))
	for _, path := range paths {
		if lang, ok := langForFile(filepath.Base(path)); ok {
			jobs = append(jobs, scanJob{path: path, lang: lang})
		}
	}
	results, _, err := scanJobs(jobs, markers)
	if err != nil {
		return nil, err
	}
	var out []Match
	for _, ms := range results {
		out = append(out, ms...)
	}
	return out, nil
}

// scanJob is one file to read and scan. A job with a blobSHA also checks the
// content it reads against that git blob (see scanFile).
type scanJob struct {
	path    string
	lang    language
	blobSHA string
}

// scanJobs scans each job's file with a pool of workers and returns the
// matches per job, indexed like jobs, and per job whether its content verified
// against its blobSHA. If any file fails, it returns the error for the
// lowest-indexed failing job, wrapped with its path, which is the error a
// sequential scan would have stopped at. After a failure, workers take no new
// jobs: every lower-indexed job was already taken, so the earliest error is
// still found.
func scanJobs(jobs []scanJob, markers []Marker) ([][]Match, []bool, error) {
	results := make([][]Match, len(jobs))
	verified := make([]bool, len(jobs))
	errs := make([]error, len(jobs))
	workers := min(scanWorkers(), len(jobs))
	if workers <= 1 {
		for i, j := range jobs {
			results[i], verified[i], errs[i] = scanFile(j.path, j.lang, markers, j.blobSHA)
			if errs[i] != nil {
				break
			}
		}
	} else {
		var next atomic.Int64
		var failed atomic.Bool
		var wg sync.WaitGroup
		for range workers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for !failed.Load() {
					i := int(next.Add(1) - 1)
					if i >= len(jobs) {
						return
					}
					j := jobs[i]
					results[i], verified[i], errs[i] = scanFile(j.path, j.lang, markers, j.blobSHA)
					if errs[i] != nil {
						failed.Store(true)
					}
				}
			}()
		}
		wg.Wait()
	}
	for i, err := range errs {
		if err != nil {
			return nil, nil, fmt.Errorf("scanning %s: %w", jobs[i].path, err)
		}
	}
	return results, verified, nil
}

// ScanDirMarkers recursively scans files under dir for the given markers,
// returning all unsuppressed matches. Files with unknown extensions are skipped.
// The opts predicates further restrict which files are scanned and which
// directories are walked.
func ScanDirMarkers(dir string, markers []Marker, opts WalkOptions) ([]Match, error) {
	var out []Match
	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if opts.KeepDir != nil && !opts.KeepDir(path) {
				return filepath.SkipDir
			}
			return nil
		}
		if opts.KeepFile != nil && !opts.KeepFile(path) {
			return nil
		}
		ms, err := ScanFileMarkers(path, markers)
		if err != nil {
			return fmt.Errorf("scanning %s: %w", path, err)
		}
		out = append(out, ms...)
		return nil
	})
	return out, err
}
