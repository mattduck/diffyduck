package tui

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/mattduck/diffyduck/pkg/diff"
	"github.com/mattduck/diffyduck/pkg/git"
	"github.com/mattduck/diffyduck/pkg/sidebyside"
)

// BuildSnapshotHistory builds the snapshot timeline for a chain of snapshots
// (infos, oldest first) taken against baseSHA. Startup (--snapshots) and the
// in-app toggle both use it, so the two build the same view.
//
// Commits come back in display order: [lastSnapshot→WT, S(n-1)→S(n), ...,
// base→S0]. The working tree is snapshotted to a temporary commit and diffed
// tree to tree, since a snapshot holds untracked files that `git diff
// <snapshot>` would show as deleted. Every diff is limited to pathspec (the
// CLI's paths, with its leading "--"), and outside allMode files untracked
// now are left out of every diff. An entry with no files is left out, unless
// files were left out of it by diff.MaxFiles: it stays, so the timeline's
// truncation notice counts them.
//
// The returned error is non-nil when the working-tree entry or a historical
// entry couldn't be built: the other entries are still returned, and the
// caller shows the error, since the timeline is then missing changes.
func BuildSnapshotHistory(g git.Git, infos []git.SnapshotInfo, baseSHA string, pathspec []string, allMode bool) ([]sidebyside.CommitSet, error) {
	if len(infos) == 0 {
		return nil, nil
	}
	untracked, err := untrackedSet(g, allMode)
	if err != nil {
		return nil, fmt.Errorf("snapshot history not shown: %w", err)
	}

	var commits []sidebyside.CommitSet
	var wtErr error

	lastSnapshot := infos[len(infos)-1].SHA
	tempSnapshot, err := g.CreateSnapshot(lastSnapshot, "dfd: temp WT snapshot")
	if err == nil {
		var files []sidebyside.FilePair
		var truncated int
		files, truncated, err = snapshotDiffFiles(g, lastSnapshot, tempSnapshot, pathspec, untracked, allMode)
		if err == nil && (len(files) > 0 || truncated > 0) {
			commits = append(commits, snapshotCommit(sidebyside.CommitInfo{Subject: workingTreeSubject},
				files, truncated, sidebyside.CommitFileHeaders, lastSnapshot, tempSnapshot))
		}
	}
	if err != nil {
		wtErr = fmt.Errorf("working tree changes not shown: %w", err)
	}

	// S(n-1)→S(n), newest first, then base→S0. A diff that fails is left
	// out, as the history is still useful without it, and reported, so it
	// isn't taken for an entry with no changes.
	failed := 0
	var firstFailure error
	for i := len(infos) - 1; i >= 0; i-- {
		oldRef := baseSHA
		if i > 0 {
			oldRef = infos[i-1].SHA
		}
		info := infos[i]
		files, truncated, err := snapshotDiffFiles(g, oldRef, info.SHA, pathspec, untracked, allMode)
		if err != nil {
			failed++
			if firstFailure == nil {
				firstFailure = err
			}
			continue
		}
		if len(files) == 0 && truncated == 0 {
			continue
		}
		short := info.SHA
		if len(short) > 7 {
			short = short[:7]
		}
		commits = append(commits, snapshotCommit(sidebyside.CommitInfo{SHA: short, Date: info.Date, Subject: info.Subject},
			files, truncated, sidebyside.CommitFolded, oldRef, info.SHA))
	}
	if failed > 0 {
		wtErr = errors.Join(wtErr, fmt.Errorf("%d snapshot entries not shown: %w", failed, firstFailure))
	}

	return commits, wtErr
}

// workingTreeSubject is the subject of the timeline's working-tree entry.
const workingTreeSubject = "Working tree changes"

// isWorkingTreeEntry reports whether c is the timeline's working-tree entry
// (last snapshot to a temporary snapshot of the working tree).
func isWorkingTreeEntry(c sidebyside.CommitSet) bool {
	return c.IsSnapshot && c.Info.SHA == "" && c.Info.Subject == workingTreeSubject
}

// maxKeptPathspecBytes bounds the literal pathspec snapshotDiffFiles passes
// to git, well below the OS argument limit.
const maxKeptPathspecBytes = 128 << 10

// snapshotCommit returns a snapshot timeline entry for files diffed from
// oldRef to newRef.
func snapshotCommit(info sidebyside.CommitInfo, files []sidebyside.FilePair, truncated int, fold sidebyside.CommitFoldLevel, oldRef, newRef string) sidebyside.CommitSet {
	c := sidebyside.CommitSet{
		Info:               info,
		Files:              files,
		FoldLevel:          fold,
		FilesLoaded:        true,
		StatsLoaded:        true,
		IsSnapshot:         true,
		SnapshotOldRef:     oldRef,
		SnapshotNewRef:     newRef,
		TruncatedFileCount: truncated,
	}
	for _, f := range files {
		added, removed := countFileStats(f)
		c.TotalAdded += added
		c.TotalRemoved += removed
	}
	return c
}

// untrackedSet returns the repo-relative paths git doesn't track now. Outside
// allMode they are left out of the snapshot diffs, and a failed listing is an
// error: going on without it would show untracked files. In allMode
// (snapshots hold every file, via git add -A) the set only decides which
// files a diff over diff.MaxFiles keeps, tracked first, so a failed listing
// leaves it nil and the diff keeps git's first files.
func untrackedSet(g git.Git, allMode bool) (map[string]bool, error) {
	files, err := g.ListUntrackedFiles()
	if err != nil {
		if allMode {
			return nil, nil
		}
		return nil, fmt.Errorf("listing untracked files: %w", err)
	}
	if len(files) == 0 {
		return nil, nil
	}
	set := make(map[string]bool, len(files))
	for _, f := range files {
		set[f] = true
	}
	return set, nil
}

// snapshotDiffFiles diffs two snapshot trees, limited to pathspec, and
// returns the file pairs and the number of files left out by diff.MaxFiles.
//
// untracked holds the paths git doesn't track now (untrackedSet). Outside
// allMode they are left out of the diff git produces, not filtered after
// parsing: a list of names (-z, so real names under core.quotePath, and
// without rename detection, so a tracked file renamed to an untracked path
// still shows as deleted) picks the paths to keep, and the diff is limited
// to them. In allMode they stay in, but a diff over diff.MaxFiles keeps the
// tracked paths first and fills the rest of the cap with untracked ones, so
// untracked files can't push every tracked edit out. Either way the paths
// past the cap are counted as truncated. A long list of names is diffed in
// several calls (maxKeptPathspecBytes each).
func snapshotDiffFiles(g git.Git, oldRef, newRef string, pathspec []string, untracked map[string]bool, allMode bool) ([]sidebyside.FilePair, int, error) {
	if len(untracked) == 0 || allMode {
		// Nothing to leave out. Over the cap with untracked files around,
		// the diff is taken again below, tracked files first.
		files, truncated, err := diffSnapshotPaths(g, oldRef, newRef, [][]string{pathspec})
		if err != nil || truncated == 0 || len(untracked) == 0 {
			return files, truncated, err
		}
	}

	nameArgs := append([]string{"--name-only", "-z", "--no-renames"}, pathspec...)
	names, err := g.DiffSnapshots(oldRef, newRef, nameArgs...)
	if err != nil {
		return nil, 0, err
	}
	var all []string
	trackedCount, untrackedCount := 0, 0
	for _, p := range strings.Split(names, "\x00") {
		if p == "" {
			continue
		}
		all = append(all, p)
		if untracked[p] {
			untrackedCount++
		} else {
			trackedCount++
		}
	}
	if untrackedCount == 0 {
		// No untracked files in this diff: git's own order and the
		// parser's cap already keep tracked files.
		files, truncated, err := diffSnapshotPaths(g, oldRef, newRef, [][]string{pathspec})
		return FilterUntrackedFiles(files, untracked), truncated, err
	}

	// Keep tracked paths up to the cap, then (in allMode) untracked ones,
	// in git's order.
	keepTracked := min(trackedCount, diff.MaxFiles)
	keepUntracked := 0
	if allMode {
		keepUntracked = min(untrackedCount, diff.MaxFiles-keepTracked)
	}
	candidates := trackedCount
	if allMode {
		candidates += untrackedCount
	}
	truncated := candidates - keepTracked - keepUntracked
	var kept []string
	for _, p := range all {
		if untracked[p] {
			if keepUntracked > 0 {
				kept = append(kept, p)
				keepUntracked--
			}
		} else if keepTracked > 0 {
			kept = append(kept, p)
			keepTracked--
		}
	}
	if len(kept) == 0 {
		return nil, truncated, nil
	}

	// The names are repo-relative and taken as written, so the pathspec
	// must be too, wherever dfd runs from.
	var batches [][]string
	batch := []string{"--"}
	batchBytes := 0
	for _, p := range kept {
		spec := ":(top,literal)" + p
		if len(batch) > 1 && batchBytes+len(spec)+1 > maxKeptPathspecBytes {
			batches = append(batches, batch)
			batch, batchBytes = []string{"--"}, 0
		}
		batch = append(batch, spec)
		batchBytes += len(spec) + 1
	}
	batches = append(batches, batch)

	files, parsedTruncated, err := diffSnapshotPaths(g, oldRef, newRef, batches)
	if err != nil {
		return nil, 0, err
	}
	if !allMode {
		files = FilterUntrackedFiles(files, untracked)
	}
	return files, truncated + parsedTruncated, nil
}

// diffSnapshotPaths diffs oldRef to newRef once per argument list in
// batches, and parses the outputs together, as one diff.
func diffSnapshotPaths(g git.Git, oldRef, newRef string, batches [][]string) ([]sidebyside.FilePair, int, error) {
	var out strings.Builder
	for _, args := range batches {
		o, err := g.DiffSnapshots(oldRef, newRef, args...)
		if err != nil {
			return nil, 0, err
		}
		if o != "" && out.Len() > 0 && !strings.HasSuffix(out.String(), "\n") {
			out.WriteString("\n")
		}
		out.WriteString(o)
	}
	if out.Len() == 0 {
		return nil, 0, nil
	}
	d, err := diff.Parse(out.String())
	if err != nil {
		return nil, 0, err
	}
	files, truncated := sidebyside.TransformDiff(d)
	return files, truncated, nil
}

// FilterUntrackedFiles removes files from the list whose paths match
// currently-untracked files. Returns the original slice unchanged if
// untrackedSet is nil (allMode=true). A path git quoted in the diff header
// (core.quotePath) is unquoted first, since untrackedSet holds real names.
func FilterUntrackedFiles(files []sidebyside.FilePair, untrackedSet map[string]bool) []sidebyside.FilePair {
	if len(untrackedSet) == 0 {
		return files
	}
	filtered := make([]sidebyside.FilePair, 0, len(files))
	for _, f := range files {
		path := stripPathPrefix(unquoteDiffPath(f.NewPath))
		if path == "/dev/null" {
			path = stripPathPrefix(unquoteDiffPath(f.OldPath))
		}
		if !untrackedSet[path] {
			filtered = append(filtered, f)
		}
	}
	return filtered
}

// unquoteDiffPath returns the real name of a path git C-quoted in a diff
// header ("b/caf\303\251.txt"), or the path unchanged when it isn't quoted.
// Git's quoting (backslash escapes, octal bytes) is a subset of Go's.
func unquoteDiffPath(p string) string {
	if len(p) >= 2 && p[0] == '"' {
		if s, err := strconv.Unquote(p); err == nil {
			return s
		}
	}
	return p
}
