// Package gitls turns git's path listings into the file list a scan or review
// should cover. It is shared by tdb (through pkg/git) and rpt, which keeps
// pkg/git out of its dependencies, so it stays small and cgo-free.
//
// Listings must be read with -z: without it git quotes any path holding a
// non-ASCII byte, a quote or a control character (core.quotePath), and the
// quoted text names no file.
package gitls

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"strconv"
	"syscall"
)

// Parse splits the NUL-separated output of `git ls-files -z` or `git diff
// --name-only -z` into paths, in order, dropping empty records and repeats. A
// path in a merge conflict is listed once per index stage, so without the
// dedupe it would be scanned, and reported, up to three times.
func Parse(out []byte) []string {
	var paths []string
	seen := map[string]bool{}
	for _, rec := range bytes.Split(out, []byte{0}) {
		if len(rec) == 0 {
			continue
		}
		p := string(rec)
		if !seen[p] {
			seen[p] = true
			paths = append(paths, p)
		}
	}
	return paths
}

// Present reports whether path is a regular file in the working tree,
// following symlinks. A tracked file deleted without staging the deletion, one
// outside a sparse checkout, a dangling symlink, and a symlink to a directory,
// FIFO or device are all listed by `git ls-files --cached` but are not present:
// there is nothing to review, and opening a FIFO would block.
//
// Only a path that is absent (see Absent) or not a regular file is left out. A
// path that can't be checked for another reason (a parent directory without
// search permission) is kept, so the scan that opens it reports the error
// rather than silently passing over the file.
func Present(path string) bool {
	info, err := os.Stat(path)
	if err != nil {
		return !Absent(err)
	}
	return info.Mode().IsRegular()
}

// Absent reports whether err from a stat or open says the path isn't there: it
// doesn't exist, or a component of it is no longer a directory (a directory
// replaced by a file).
func Absent(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR)
}

// Printable returns path as it can be printed to a terminal: unchanged, or
// Go-quoted when it holds a control character (an escape sequence in a
// filename would otherwise reach the terminal), as git C-quotes such names.
func Printable(path string) string {
	for _, r := range path {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) {
			return strconv.Quote(path)
		}
	}
	return path
}
