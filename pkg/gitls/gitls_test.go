package gitls

import (
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"testing"
)

func TestParse(t *testing.T) {
	out := []byte("café.go\x00a b.go\x00conflict.go\x00conflict.go\x00conflict.go\x00\x00")
	got := Parse(out)
	want := []string{"café.go", "a b.go", "conflict.go"}
	if !slices.Equal(got, want) {
		t.Errorf("Parse = %q, want %q", got, want)
	}
	if got := Parse(nil); len(got) != 0 {
		t.Errorf("Parse(nil) = %q, want empty", got)
	}
}

func TestPresent(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "a.go")
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	fifo := filepath.Join(dir, "fifo")
	if err := syscall.Mkfifo(fifo, 0o644); err != nil {
		t.Skip("mkfifo:", err)
	}
	link := func(name, target string) string {
		p := filepath.Join(dir, name)
		if err := os.Symlink(target, p); err != nil {
			t.Fatal(err)
		}
		return p
	}
	for _, tc := range []struct {
		path string
		want bool
	}{
		{file, true},
		{link("file-link.go", file), true},
		{filepath.Join(dir, "missing.go"), false},
		{dir, false},
		{fifo, false},
		{link("fifo-link.go", fifo), false},
		{link("dangling.go", filepath.Join(dir, "nowhere")), false},
	} {
		if got := Present(tc.path); got != tc.want {
			t.Errorf("Present(%s) = %v, want %v", filepath.Base(tc.path), got, tc.want)
		}
	}
}
