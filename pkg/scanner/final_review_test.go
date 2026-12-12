package scanner_test

import (
	"testing"

	"github.com/mattduck/diffyduck/pkg/scanner"
)

// A block NORPT leading a code line suppresses that line, not the next.
func TestScanFile_LeadingBlockSuppressionOnCodeLine(t *testing.T) {
	dir := t.TempDir()
	path := writeFile(t, dir, "foo.go", "package foo\n/* NORPT(x) */ f() // RPT fix(x): first\ng() // RPT fix(x): second\n")
	vs, err := scanner.ScanFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(vs) != 1 || vs[0].Line != 3 {
		t.Fatalf("got %v, want only line 3 reported", vs)
	}
}
