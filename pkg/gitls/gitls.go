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
	"os"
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
func Present(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}
