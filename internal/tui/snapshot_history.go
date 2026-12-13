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
// now are left out of every diff. An entry with no files is left out.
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
		files, truncated, err = snapshotDiffFiles(g, lastSnapshot, tempSnapshot, pathspec, untracked)
		if err == nil && len(files) > 0 {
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
		files, truncated, err := snapshotDiffFiles(g, oldRef, info.SHA, pathspec, untracked)
		if err != nil {
			failed++
			if firstFailure == nil {
				firstFailure = err
			}
			continue
		}
		if len(files) == 0 {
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

// untrackedSet returns the repo-relative paths git doesn't track now, or nil
// in allMode (snapshots hold every file, via git add -A, and outside --all
// the untracked ones are left out of the snapshot diffs). A failed listing
// is an error: going on without it would show untracked files outside --all.
func untrackedSet(g git.Git, allMode bool) (map[string]bool, error) {
	if allMode {
		return nil, nil
	}
	files, err := g.ListUntrackedFiles()
	if err != nil {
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
// Files in untracked are left out of the diff git produces, not filtered
// after parsing: a list of names (-z, so real names under core.quotePath, and
// without rename detection, so a tracked file renamed to an untracked path
// still shows as deleted) picks the paths to keep, and the diff is limited
// to them. Filtering after parsing would let untracked files fill the
// diff.MaxFiles cap and push tracked edits out. When more than diff.MaxFiles
// paths remain, or their names would make a long command line
// (maxKeptPathspecBytes), the diff is taken whole and filtered after parsing.
func snapshotDiffFiles(g git.Git, oldRef, newRef string, pathspec []string, untracked map[string]bool) ([]sidebyside.FilePair, int, error) {
	args := pathspec
	if len(untracked) > 0 {
		nameArgs := append([]string{"--name-only", "-z", "--no-renames"}, pathspec...)
		names, err := g.DiffSnapshots(oldRef, newRef, nameArgs...)
		if err != nil {
			return nil, 0, err
		}
		var kept []string
		keptBytes := 0
		dropped := false
		for _, p := range strings.Split(names, "\x00") {
			if p == "" {
				continue
			}
			if untracked[p] {
				dropped = true
				continue
			}
			kept = append(kept, p)
			keptBytes += len(p) + len(":(top,literal)") + 1
		}
		if dropped {
			if len(kept) == 0 {
				return nil, 0, nil
			}
			if len(kept) <= diff.MaxFiles && keptBytes <= maxKeptPathspecBytes {
				// The names are repo-relative and taken as written, so the
				// pathspec must be too, wherever dfd runs from.
				args = []string{"--"}
				for _, p := range kept {
					args = append(args, ":(top,literal)"+p)
				}
			}
		}
	}

	out, err := g.DiffSnapshots(oldRef, newRef, args...)
	if err != nil {
		return nil, 0, err
	}
	if out == "" {
		return nil, 0, nil
	}
	d, err := diff.Parse(out)
	if err != nil {
		return nil, 0, err
	}
	files, truncated := sidebyside.TransformDiff(d)
	return FilterUntrackedFiles(files, untracked), truncated, nil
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
