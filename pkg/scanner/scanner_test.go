package scanner_test

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/mattduck/diffyduck/pkg/scanner"
)

func writeFile(t *testing.T, dir, name, content string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestScanFile_Basic(t *testing.T) {
	dir := t.TempDir()
	path := writeFile(t, dir, "foo.py", `
x = 1
# RPT refactor(bare-dict): use a dataclass here
y = {"a": 1}
z = 2
`)
	vs, err := scanner.ScanFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(vs) != 1 {
		t.Fatalf("expected 1 violation, got %d: %v", len(vs), vs)
	}
	if vs[0].Code != "bare-dict" {
		t.Errorf("expected bare-dict, got %q", vs[0].Code)
	}
	if vs[0].Line != 3 {
		t.Errorf("expected line 3, got %d", vs[0].Line)
	}
}

func TestScanFile_NorevpInline(t *testing.T) {
	dir := t.TempDir()
	path := writeFile(t, dir, "foo.py", `
x = {"a": 1}  # NORPT(bare-dict)
# RPT refactor(bare-dict): should not appear because suppressed inline
`)
	// The RPT is on line 3, which has no inline suppression —
	// it should still appear. The inline NORPT only suppresses line 2.
	vs, err := scanner.ScanFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(vs) != 1 {
		t.Fatalf("expected 1 violation (line 3 not suppressed), got %d: %v", len(vs), vs)
	}
}

func TestScanFile_NorevpInlineSuppressesRevpOnSameLine(t *testing.T) {
	dir := t.TempDir()
	// RPT and NORPT on the same line (unusual but valid).
	path := writeFile(t, dir, "foo.go", `package foo
// RPT fix(some-rule): message  // NORPT(some-rule)
`)
	vs, err := scanner.ScanFile(path)
	if err != nil {
		t.Fatal(err)
	}
	// The RPT and NORPT are both on line 2; suppression should apply.
	if len(vs) != 0 {
		t.Errorf("expected 0 violations, got %d: %v", len(vs), vs)
	}
}

func TestScanFile_NorevpBareInline(t *testing.T) {
	dir := t.TempDir()
	path := writeFile(t, dir, "foo.py", `
# RPT fix(rule-a): violation a  # NORPT
`)
	vs, err := scanner.ScanFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(vs) != 0 {
		t.Errorf("expected 0 violations (bare NORPT suppresses all), got %d", len(vs))
	}
}

func TestScanFile_NorevpPrecedingLine(t *testing.T) {
	dir := t.TempDir()
	path := writeFile(t, dir, "foo.py", `
# NORPT(bare-dict)
# RPT refactor(bare-dict): annotation on comment line
y = {"a": 1}
`)
	// NORPT on line 2 applies to next non-blank code line.
	// The RPT comment on line 3 is itself a comment line — the NORPT stays
	// pending until the code line on line 4.
	// The RPT annotation itself is on line 3 — it is not suppressed.
	vs, err := scanner.ScanFile(path)
	if err != nil {
		t.Fatal(err)
	}
	// RPT on line 3: not suppressed (preceding NORPT targets line 4, not line 3).
	if len(vs) != 1 {
		t.Fatalf("expected 1 violation, got %d: %v", len(vs), vs)
	}
}

func TestScanFile_UnknownExtSkipped(t *testing.T) {
	dir := t.TempDir()
	path := writeFile(t, dir, "file.unknownext", `# RPT fix(rule): message`)
	vs, err := scanner.ScanFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(vs) != 0 {
		t.Errorf("expected 0 violations for unknown ext, got %d", len(vs))
	}
}

func TestScanFile_Type(t *testing.T) {
	dir := t.TempDir()
	path := writeFile(t, dir, "foo.py", `
# RPT refactor(use-pathlib): switch to pathlib
x = 1
# RPT fix(use-bare-dict): no type on this one (just scope)
y = {"a": 1}
`)
	vs, err := scanner.ScanFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(vs) != 2 {
		t.Fatalf("expected 2 violations, got %d: %v", len(vs), vs)
	}
	if vs[0].Type != "refactor" || vs[0].Code != "use-pathlib" {
		t.Errorf("expected type=refactor code=use-pathlib, got type=%q code=%q", vs[0].Type, vs[0].Code)
	}
	if vs[1].Type != "fix" || vs[1].Code != "use-bare-dict" {
		t.Errorf("expected type=fix code=use-bare-dict, got type=%q code=%q", vs[1].Type, vs[1].Code)
	}
}

func TestScanFileMarkers_Ticket(t *testing.T) {
	dir := t.TempDir()
	path := writeFile(t, dir, "foo.py", `
# RPT refactor(scope): ABC-123 extract this helper
# TODO #45 handle the empty case
# FIXME no ticket on this line
# TODO use-tailwind not a ticket, it is lowercase
`)
	ms, err := scanner.ScanFileMarkers(path, scanner.DefaultMarkers())
	if err != nil {
		t.Fatal(err)
	}
	if len(ms) != 4 {
		t.Fatalf("expected 4 matches, got %d: %v", len(ms), ms)
	}
	// Structured form: JIRA ticket stripped from the message.
	if ms[0].Ticket != "ABC-123" || ms[0].Message != "extract this helper" {
		t.Errorf("match 0: got ticket=%q msg=%q", ms[0].Ticket, ms[0].Message)
	}
	// Loose form: GitHub ref stripped from the message.
	if ms[1].Ticket != "#45" || ms[1].Message != "handle the empty case" {
		t.Errorf("match 1: got ticket=%q msg=%q", ms[1].Ticket, ms[1].Message)
	}
	// No ticket: message unchanged.
	if ms[2].Ticket != "" || ms[2].Message != "no ticket on this line" {
		t.Errorf("match 2: got ticket=%q msg=%q", ms[2].Ticket, ms[2].Message)
	}
	// A lowercase hyphenated word is not a ticket.
	if ms[3].Ticket != "" || ms[3].Message != "use-tailwind not a ticket, it is lowercase" {
		t.Errorf("match 3: got ticket=%q msg=%q", ms[3].Ticket, ms[3].Message)
	}
}

func TestScanFile_TicketFoldedIntoViolationMessage(t *testing.T) {
	// rpt has no ticket field, so a parsed ticket stays in Violation.Message.
	dir := t.TempDir()
	path := writeFile(t, dir, "foo.py", `# RPT fix(rule-a): ABC-9 do the thing`)
	vs, err := scanner.ScanFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(vs) != 1 || vs[0].Message != "ABC-9 do the thing" {
		t.Errorf("expected message with ticket preserved, got %v", vs)
	}
}

func TestScanFile_GoSlashSlash(t *testing.T) {
	dir := t.TempDir()
	path := writeFile(t, dir, "foo.go", `package foo

// RPT refactor(some-rule): fix this
func foo() {}
`)
	vs, err := scanner.ScanFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(vs) != 1 || vs[0].Code != "some-rule" {
		t.Errorf("expected 1 violation with code some-rule, got %v", vs)
	}
}

func TestScanFile_MultipleViolations(t *testing.T) {
	dir := t.TempDir()
	path := writeFile(t, dir, "foo.py", `
# RPT fix(rule-a): first
x = 1
# RPT fix(rule-b): second
y = 2
`)
	vs, err := scanner.ScanFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(vs) != 2 {
		t.Fatalf("expected 2 violations, got %d: %v", len(vs), vs)
	}
}

func TestScanDir_Basic(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "a.py", "# RPT fix(r1): one\nx = 1\n")
	if err := os.MkdirAll(filepath.Join(dir, "sub"), 0755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, "", filepath.Join(dir, "sub", "b.py"), "# RPT fix(r2): two\ny = 2\n")

	vs, err := scanner.ScanDir(dir, scanner.WalkOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(vs) != 2 {
		t.Fatalf("expected 2 violations, got %d: %v", len(vs), vs)
	}
}

func TestScanDir_KeepFileFilters(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "keep.py", "# RPT fix(r1): one\nx = 1\n")
	writeFile(t, dir, "skip.py", "# RPT fix(r2): two\ny = 2\n")

	vs, err := scanner.ScanDir(dir, scanner.WalkOptions{
		KeepFile: func(p string) bool { return filepath.Base(p) == "keep.py" },
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(vs) != 1 || vs[0].Code != "r1" {
		t.Fatalf("expected only r1 from keep.py, got %v", vs)
	}
}

// TestScanFile_LongLineNotFatal covers a file with a line far longer than
// bufio's 64KB default token size (minified/bundled content). The scan must not
// fail with "token too long"; markers before the long line are still returned.
func TestScanFile_LongLineNotFatal(t *testing.T) {
	dir := t.TempDir()
	long := strings.Repeat("x", 300*1024) // 300KB single line, > 64KB default
	path := writeFile(t, dir, "big.py", "# RPT fix(r1): before long line\n"+long+"\ny = 2\n")

	vs, err := scanner.ScanFile(path)
	if err != nil {
		t.Fatalf("expected no error on long line, got %v", err)
	}
	if len(vs) != 1 || vs[0].Code != "r1" {
		t.Fatalf("expected r1 before the long line, got %v", vs)
	}
}

// TestScanFile_OverCapLineTolerated covers a line longer than the scanner's
// buffer cap: it must be treated as end-of-file (matches before it kept, no
// error) rather than aborting the whole scan.
func TestScanFile_OverCapLineTolerated(t *testing.T) {
	dir := t.TempDir()
	monster := strings.Repeat("y", 5*1024*1024) // 5MB, exceeds the 4MB cap
	path := writeFile(t, dir, "monster.py", "# RPT fix(r1): before monster\n"+monster+"\n# RPT fix(r2): after monster\n")

	vs, err := scanner.ScanFile(path)
	if err != nil {
		t.Fatalf("expected over-cap line to be tolerated, got %v", err)
	}
	if len(vs) != 1 || vs[0].Code != "r1" {
		t.Fatalf("expected only r1 (scan stops at the over-cap line), got %v", vs)
	}
}

func TestScanFiles_ExplicitList(t *testing.T) {
	dir := t.TempDir()
	a := writeFile(t, dir, "a.py", "# RPT fix(r1): one\nx = 1\n")
	b := writeFile(t, dir, "b.py", "# RPT fix(r2): two\ny = 2\n")
	// A third file exists but is not in the list, so it must not be scanned.
	writeFile(t, dir, "c.py", "# RPT fix(r3): three\nz = 3\n")

	vs, err := scanner.ScanFiles([]string{a, b})
	if err != nil {
		t.Fatal(err)
	}
	if len(vs) != 2 {
		t.Fatalf("expected 2 violations from the listed files, got %d: %v", len(vs), vs)
	}
	got := map[string]bool{vs[0].Code: true, vs[1].Code: true}
	if !got["r1"] || !got["r2"] || got["r3"] {
		t.Fatalf("expected r1 and r2 only, got %v", vs)
	}
}

func TestScanFilesMarkers_UnknownExtSkipped(t *testing.T) {
	dir := t.TempDir()
	py := writeFile(t, dir, "a.py", "# TODO: real one\n")
	unknown := writeFile(t, dir, "notes.xyz", "# TODO: should be skipped\n")

	ms, err := scanner.ScanFilesMarkers([]string{py, unknown}, scanner.DefaultMarkers())
	if err != nil {
		t.Fatal(err)
	}
	if len(ms) != 1 || ms[0].Keyword != "TODO" {
		t.Fatalf("expected 1 TODO from the .py file only, got %v", ms)
	}
}

func TestScanDir_KeepDirPrunes(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "top.py", "# RPT fix(r1): one\nx = 1\n")
	if err := os.MkdirAll(filepath.Join(dir, ".git"), 0755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, "", filepath.Join(dir, ".git", "hook.py"), "# RPT fix(r2): two\ny = 2\n")

	vs, err := scanner.ScanDir(dir, scanner.WalkOptions{
		KeepDir: func(p string) bool { return filepath.Base(p) != ".git" },
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(vs) != 1 || vs[0].Code != "r1" {
		t.Fatalf("expected only r1 (pruned .git), got %v", vs)
	}
}

// A whole-line NORPT applies to the next code line even when that line carries
// a trailing annotation (RVW 577).
func TestScanFile_NorptPrecedingLineSuppressesTrailingAnnotation(t *testing.T) {
	dir := t.TempDir()
	for _, tc := range []struct {
		name, src string
		want      []int // lines of the violations left
	}{
		{"suppressed.go", "package p\n// NORPT(x)\nvar _ = f() // RPT fix(x): issue\n", nil},
		{"other-code.go", "package p\n// NORPT(y)\nvar _ = f() // RPT fix(x): issue\n", []int{3}},
		{"unsuppressed.go", "package p\nvar _ = f() // RPT fix(x): issue\n", []int{2}},
		// A comment-only line in between keeps the suppression pending, so
		// the annotation on it is reported and the code line's is not.
		{"comment-between.go", "package p\n// NORPT(x)\n// RPT fix(x): on a comment line\nvar _ = f() // RPT fix(x): issue\n", []int{3}},
		// Code after a leading block comment is a code line: the suppression
		// lands there, not on the line after it (RVW 1797092724969).
		{"block-then-code.go", "package p\n// NORPT(x)\n/* note */ var a = 1 // RPT fix(x): first\nvar b = 2 // RPT fix(x): second\n", []int{4}},
		{"block-only.go", "package p\n// NORPT(x)\n/* note */\nvar b = 2 // RPT fix(x): second\n", nil},
	} {
		vs, err := scanner.ScanFile(writeFile(t, dir, tc.name, tc.src))
		if err != nil {
			t.Fatal(err)
		}
		var got []int
		for _, v := range vs {
			got = append(got, v.Line)
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: got violations on lines %v (%v), want %v", tc.name, got, vs, tc.want)
		}
	}
}

// Paths git lists that aren't regular files in the working tree are skipped,
// not fatal and not opened: a deleted tracked file (RVW 507) and a symlink to a
// FIFO, whose open would block forever (RVW 872).
func TestScanFilesMarkers_SkipsAbsentAndNonRegular(t *testing.T) {
	dir := t.TempDir()
	real := writeFile(t, dir, "real.go", "package p\n// TODO: kept\n")
	fifo := filepath.Join(dir, "fifo")
	if err := syscall.Mkfifo(fifo, 0o644); err != nil {
		t.Skip("mkfifo:", err)
	}
	link := filepath.Join(dir, "stream.go")
	if err := os.Symlink(fifo, link); err != nil {
		t.Fatal(err)
	}
	paths := []string{filepath.Join(dir, "deleted.go"), link, real}

	type result struct {
		n   int
		err error
	}
	done := make(chan result, 1)
	go func() {
		ms, err := scanner.ScanFilesMarkers(paths, scanner.DefaultMarkers())
		done <- result{len(ms), err}
	}()
	select {
	case r := <-done:
		if r.err != nil || r.n != 1 {
			t.Errorf("got %d matches, err %v; want 1 match from real.go", r.n, r.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("scan blocked on the FIFO")
	}
}

// An error one worker finds is returned even when other paths are FIFOs: the
// non-blocking open means no worker can sit on a pipe while wg.Wait holds the
// error back (RVW 1797069816501).
func TestScanFilesMarkers_ErrorWithFIFOs(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can read a mode-000 file")
	}
	dir := t.TempDir()
	locked := writeFile(t, dir, "locked.go", "package p\n")
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	// The FIFOs come first, so every worker reaches one before the error:
	// a blocking open would hang there.
	var paths []string
	for i := range 32 {
		fifo := filepath.Join(dir, fmt.Sprintf("pipe%d.go", i))
		if err := syscall.Mkfifo(fifo, 0o644); err != nil {
			t.Skip("mkfifo:", err)
		}
		paths = append(paths, fifo)
	}
	paths = append(paths, locked)
	done := make(chan error, 1)
	go func() {
		_, err := scanner.ScanFilesMarkers(paths, scanner.DefaultMarkers())
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "locked.go") {
			t.Errorf("got err %v, want the error for locked.go", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("scan blocked on a FIFO")
	}
}
