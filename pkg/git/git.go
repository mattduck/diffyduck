package git

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mattduck/diffyduck/pkg/gitenv"
	"github.com/mattduck/diffyduck/pkg/gitls"
)

// DefaultContext is the number of context lines to include around changes.
// With 8 lines on each side, hunks within ~16 lines of each other get merged.
const DefaultContext = 8

// RealGit implements Git by executing actual git commands.
type RealGit struct {
	// Dir is the working directory for git commands.
	// If empty, uses the current directory. It must not change once the
	// RealGit is in use: the repository root and a git process are kept.
	Dir string

	// topMu guards top, the repository root cached by repoRoot.
	topMu sync.Mutex
	top   string

	// blobs reads file content (GetFileContent, GetFileContentReader).
	blobs blobReader
}

// New creates a new RealGit instance.
func New() *RealGit {
	return &RealGit{}
}

// NewWithDir creates a new RealGit instance with a specific directory.
func NewWithDir(dir string) *RealGit {
	return &RealGit{Dir: dir}
}

// command creates an exec.Cmd for a git invocation, configured for this
// RealGit's Dir. When Dir is set, gitenv strips the repo-location GIT_*
// variables so that inherited contexts (e.g. pre-commit hooks) cannot
// redirect commands to a different repo.
func (g *RealGit) command(args ...string) *exec.Cmd {
	cmd := exec.Command("git", args...)
	if g.Dir != "" {
		cmd.Dir = g.Dir
	}
	cmd.Env = gitenv.For(g.Dir, literalPathspecEnv(args)...)
	return cmd
}

// literalPathspecEnv returns GIT_LITERAL_PATHSPECS=0 when args carry a
// pathspec from LiteralPathspecs or the repo-root pathspec ":/": an inherited
// GIT_LITERAL_PATHSPECS=1 turns off magic parsing, so ":(top,literal)a.go"
// would name a file of that name, and ":/" a file named ":/".
func literalPathspecEnv(args []string) []string {
	for _, a := range args {
		if strings.HasPrefix(a, literalPathspecMagic) || a == ":/" {
			return []string{"GIT_LITERAL_PATHSPECS=0"}
		}
	}
	return nil
}

// commandWithEnv is like command but adds extra env vars on top of the
// inherited environment. Used by CreateSnapshot which needs GIT_INDEX_FILE set.
func (g *RealGit) commandWithEnv(env []string, args ...string) *exec.Cmd {
	cmd := g.command(args...)
	cmd.Env = gitenv.For(g.Dir, append(env, literalPathspecEnv(args)...)...)
	return cmd
}

// CommitMeta contains metadata about a git commit.
type CommitMeta struct {
	SHA     string // full commit hash
	Author  string // author name
	Email   string // author email
	Date    string // author date in ISO 8601 format
	Subject string // first line of commit message
	Body    string // rest of commit message
	Refs    string // raw ref decorations from %D (e.g., "HEAD -> main, origin/main")
	Parents string // space-separated parent SHAs from %P (empty for root commits)
}

// ParentCount returns the number of parent commits.
// 0 = root commit, 1 = normal commit, 2+ = merge commit.
func (c *CommitMeta) ParentCount() int {
	if c == nil || c.Parents == "" {
		return 0
	}
	return len(strings.Fields(c.Parents))
}

// ParentSHAs returns the parent commit SHAs as a slice.
func (c *CommitMeta) ParentSHAs() []string {
	if c == nil || c.Parents == "" {
		return nil
	}
	return strings.Fields(c.Parents)
}

// Show returns the diff output for a given commit reference.
// Args are passed through to git show (e.g., ref, paths).
func (g *RealGit) Show(args ...string) (string, error) {
	gitArgs := append([]string{"show", "--format="}, prependContextFlag(args)...)
	cmd := g.command(gitArgs...)

	out, err := cmd.Output()
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			return "", &GitError{
				Command: "git show",
				Stderr:  strings.TrimSpace(string(exitErr.Stderr)),
			}
		}
		return "", err
	}

	return string(out), nil
}

// MergeConflictFiles returns files from the combined diff of a merge commit.
// These are files modified relative to all parents (typically conflict resolutions).
// For non-merge commits this returns the same files as a normal show.
// pathspec, when given (with its leading "--"), limits the files to it.
// The paths are repo-relative and unquoted (read with -z and --no-relative,
// so core.quotePath and diff.relative don't change them); pass them back to
// git through LiteralPathspecs.
func (g *RealGit) MergeConflictFiles(sha string, pathspec ...string) ([]string, error) {
	args := append([]string{"show", "--name-only", "--no-relative", "-z", "--format=", sha}, pathspec...)
	cmd := g.command(args...)
	out, err := cmd.Output()
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			return nil, &GitError{
				Command: "git show --name-only",
				Stderr:  strings.TrimSpace(string(exitErr.Stderr)),
			}
		}
		return nil, err
	}
	return gitls.Parse(out), nil
}

// LiteralPathspecs turns repo-relative paths, as git listed them, into
// pathspecs that name exactly those paths: rooted at the top of the work
// tree whatever the current directory, with glob characters taken literally.
// RealGit runs a command given one with GIT_LITERAL_PATHSPECS=0, so an
// inherited GIT_LITERAL_PATHSPECS=1 can't disable the magic.
func LiteralPathspecs(paths []string) []string {
	out := make([]string, len(paths))
	for i, p := range paths {
		out[i] = literalPathspecMagic + p
	}
	return out
}

const literalPathspecMagic = ":(top,literal)"

// ShowWithMeta returns both commit metadata and diff output for a given commit.
// The first return value is the parsed commit metadata.
// The second return value is the diff output (starting from "diff --git").
func (g *RealGit) ShowWithMeta(args ...string) (*CommitMeta, string, error) {
	gitArgs := append([]string{"show", "-z", "--format=" + metaFormat}, prependContextFlag(args)...)
	cmd := g.command(gitArgs...)

	out, err := cmd.Output()
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			return nil, "", &GitError{
				Command: "git show",
				Stderr:  strings.TrimSpace(string(exitErr.Stderr)),
			}
		}
		return nil, "", err
	}

	meta, diff := parseShowOutput(string(out))
	return meta, diff, nil
}

// LogWithMeta returns commit metadata and diff output for multiple commits.
// The n parameter limits the number of commits returned.
// Returns a slice of (CommitMeta, diff string) pairs.
func (g *RealGit) LogWithMeta(n int, args ...string) ([]CommitWithDiff, error) {
	gitArgs := []string{
		"log",
		"-p", // include patches
		"-z",
		fmt.Sprintf("-n%d", n),
		"--format=" + metaFormat,
	}
	gitArgs = append(gitArgs, args...)
	cmd := g.command(gitArgs...)

	out, err := cmd.Output()
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			return nil, &GitError{
				Command: "git log",
				Stderr:  strings.TrimSpace(string(exitErr.Stderr)),
			}
		}
		return nil, err
	}

	return parseLogOutput(string(out)), nil
}

// LogMetaOnly returns commit metadata with per-file stats (no patches).
// Much faster than LogWithMeta for large histories since it doesn't fetch diff content.
func (g *RealGit) LogMetaOnly(n int, args ...string) ([]CommitWithStats, error) {
	return g.LogMetaOnlyRange(0, n, args...)
}

// LogMetaOnlyRange returns commit metadata with per-file stats for a range of commits.
// skip is the number of commits to skip from the start, limit is the max number to return.
func (g *RealGit) LogMetaOnlyRange(skip, limit int, args ...string) ([]CommitWithStats, error) {
	gitArgs := []string{
		"log",
		"--numstat", // gives "added<tab>removed<tab>path" per file
		"-z",
		fmt.Sprintf("-n%d", limit),
		"--format=" + metaFormat,
	}
	if skip > 0 {
		gitArgs = append(gitArgs, fmt.Sprintf("--skip=%d", skip))
	}
	gitArgs = append(gitArgs, args...)
	cmd := g.command(gitArgs...)

	out, err := cmd.Output()
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			return nil, &GitError{
				Command: "git log",
				Stderr:  strings.TrimSpace(string(exitErr.Stderr)),
			}
		}
		return nil, err
	}

	return parseLogMetaOnly(string(out)), nil
}

// LogStatsForCommits returns metadata and per-file stats for exactly the
// commits named by shas, in that order, limited to pathspec (with its leading
// "--"). Unlike LogMetaOnlyRange it does not walk history, so a ref that
// moved since the SHAs were read can't change which commits are counted. The
// SHAs go to git on stdin, so any number fits.
func (g *RealGit) LogStatsForCommits(shas []string, pathspec ...string) ([]CommitWithStats, error) {
	if len(shas) == 0 {
		return nil, nil
	}
	gitArgs := []string{"log", "--no-walk=unsorted", "--stdin", "--numstat", "-z", "--format=" + metaFormat}
	if len(pathspec) == 0 {
		pathspec = []string{"--"}
	}
	gitArgs = append(gitArgs, pathspec...)
	cmd := g.command(gitArgs...)
	cmd.Stdin = strings.NewReader(strings.Join(shas, "\n") + "\n")

	out, err := cmd.Output()
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			return nil, &GitError{
				Command: "git log --no-walk",
				Stderr:  strings.TrimSpace(string(exitErr.Stderr)),
			}
		}
		return nil, err
	}
	return parseLogMetaOnly(string(out)), nil
}

// LogPathsOnly returns commit metadata with file paths only (no stats or patches).
// This is the fastest option for large histories since git only needs to list files.
// Use LogMetaOnly or fetch stats separately when per-file stats are needed.
func (g *RealGit) LogPathsOnly(n int, args ...string) ([]CommitWithPaths, error) {
	gitArgs := []string{
		"log",
		"--name-only", // gives just file paths, no stats
		"-z",
		fmt.Sprintf("-n%d", n),
		"--format=" + metaFormat,
	}
	gitArgs = append(gitArgs, args...)
	cmd := g.command(gitArgs...)

	out, err := cmd.Output()
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			return nil, &GitError{
				Command: "git log",
				Stderr:  strings.TrimSpace(string(exitErr.Stderr)),
			}
		}
		return nil, err
	}

	return parseLogPathsOnly(string(out)), nil
}

// LogPathsOnlyRange returns commit metadata with file paths for a range of commits.
// skip is the number of commits to skip from the start, limit is the max number to return.
func (g *RealGit) LogPathsOnlyRange(skip, limit int, args ...string) ([]CommitWithPaths, error) {
	gitArgs := []string{
		"log",
		"--name-only",
		"-z",
		fmt.Sprintf("-n%d", limit),
		"--format=" + metaFormat,
	}
	if skip > 0 {
		gitArgs = append(gitArgs, fmt.Sprintf("--skip=%d", skip))
	}
	gitArgs = append(gitArgs, args...)
	cmd := g.command(gitArgs...)

	out, err := cmd.Output()
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			return nil, &GitError{
				Command: "git log",
				Stderr:  strings.TrimSpace(string(exitErr.Stderr)),
			}
		}
		return nil, err
	}

	return parseLogPathsOnly(string(out)), nil
}

// CommitCount returns the total number of commits matching the given args.
// Uses git rev-list --count which is fast even on large repos.
// Extra args are appended (e.g. ref ranges, pathspecs like "--", "file.go").
// HEAD is counted only when args name no revision (--default), as git log
// does: "main..topic" counts that range alone, not HEAD's commits as well.
func (g *RealGit) CommitCount(args ...string) (int, error) {
	cmdArgs := []string{"rev-list", "--count", "--default", "HEAD"}
	cmdArgs = append(cmdArgs, args...)
	cmd := g.command(cmdArgs...)

	out, err := cmd.Output()
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			return -1, &GitError{
				Command: "git rev-list --count",
				Stderr:  strings.TrimSpace(string(exitErr.Stderr)),
			}
		}
		return -1, err
	}

	count := 0
	_, err = fmt.Sscanf(strings.TrimSpace(string(out)), "%d", &count)
	if err != nil {
		return -1, err
	}
	return count, nil
}

// The log and show formats write each commit as a NUL-delimited record:
// two NULs and recordMarker, then the metadata fields, each ending in a NUL.
// The commands run with -z, so the file list that follows is NUL-delimited
// too. A patch is not, but can hold a NUL (a file git diffs as text by
// attribute), so it is taken from the record's raw text. Neither a commit message nor a filename can
// hold a NUL, so no text in them can be read as a field or a record start:
// a filename is never empty, so the empty field that precedes recordMarker
// can't come from a file list, and the metadata fields are read by position.
const recordMarker = "DIFFYDUCK_COMMIT"

// recordFieldCount is the number of metadata fields after recordMarker.
const recordFieldCount = 8

// metaFormat is the git format string for one commit record. Its fields, in
// order, are read by parseRecords.
var metaFormat = "%x00%x00" + recordMarker + "%x00" + strings.Join([]string{
	"%H", "%an", "%ae", "%aI", "%s", "%b", "%D", "%P",
}, "%x00") + "%x00"

// logRecord is one commit's metadata and the NUL-delimited fields git wrote
// after it (file paths, numstat rows or a patch), with empty fields dropped
// and the newline git writes before the first one removed. raw is the same
// text unsplit, without the NULs that separate it from the metadata and the
// next record, so a patch keeps any NULs of its own.
type logRecord struct {
	meta   *CommitMeta
	fields []string
	raw    string
}

// parseRecords splits output written with metaFormat and -z into commit
// records. Text before the first record (the header git show prints for an
// annotated tag) is skipped.
func parseRecords(output string) []logRecord {
	tokens := strings.Split(output, "\x00")
	isStart := func(i int) bool {
		return i >= 1 && i < len(tokens) && tokens[i] == recordMarker && tokens[i-1] == ""
	}
	var records []logRecord
	i := 1
	for i < len(tokens) && !isStart(i) {
		i++
	}
	for i < len(tokens) {
		if i+recordFieldCount >= len(tokens) {
			break // a truncated record
		}
		f := tokens[i+1 : i+1+recordFieldCount]
		rec := logRecord{meta: &CommitMeta{
			SHA:     f[0],
			Author:  f[1],
			Email:   f[2],
			Date:    f[3],
			Subject: f[4],
			Body:    strings.TrimSpace(f[5]),
			Refs:    f[6],
			Parents: f[7],
		}}
		j := i + 1 + recordFieldCount
		for ; j < len(tokens) && !isStart(j); j++ {
			if tokens[j] == "" {
				continue
			}
			field := tokens[j]
			if len(rec.fields) == 0 {
				field = strings.TrimPrefix(field, "\n")
			}
			rec.fields = append(rec.fields, field)
		}
		end := j
		if end < len(tokens) {
			end-- // the empty field that starts the next record
		}
		if end < i+1+recordFieldCount {
			// The next record starts right after this one's last metadata
			// field (only a NUL inside a patch can do that): no raw text.
			end = i + 1 + recordFieldCount
		}
		rec.raw = strings.Trim(strings.Join(tokens[i+1+recordFieldCount:end], "\x00"), "\x00")
		if rec.meta.SHA != "" {
			records = append(records, rec)
		}
		i = j
	}
	return records
}

// parseLogPathsOnly parses git log --name-only -z output into commits with
// paths.
func parseLogPathsOnly(output string) []CommitWithPaths {
	var results []CommitWithPaths
	for _, rec := range parseRecords(output) {
		var files []FilePath
		for _, p := range rec.fields {
			files = append(files, FilePath{Path: p})
		}
		results = append(results, CommitWithPaths{Meta: rec.meta, Files: files})
	}
	return results
}

// parseLogMetaOnly parses git log --numstat -z output into commits with
// stats.
func parseLogMetaOnly(output string) []CommitWithStats {
	var results []CommitWithStats
	for _, rec := range parseRecords(output) {
		results = append(results, CommitWithStats{Meta: rec.meta, Files: parseNumstatFields(rec.fields)})
	}
	return results
}

// parseNumstatFields parses the -z numstat fields of one commit. A row is
// "added<tab>removed<tab>path"; a rename or copy is "added<tab>removed<tab>"
// followed by the old and new paths as two more fields, and is reported
// under the new path (the one --name-only lists). Binary files report -1.
func parseNumstatFields(fields []string) []FileStats {
	var files []FileStats
	for i := 0; i < len(fields); i++ {
		parts := strings.SplitN(fields[i], "\t", 3)
		if len(parts) != 3 {
			continue
		}
		path := parts[2]
		if path == "" {
			if i+2 >= len(fields) {
				break
			}
			path = fields[i+2]
			i += 2
		}
		added, removed := -1, -1 // -1 indicates binary
		if parts[0] != "-" {
			fmt.Sscanf(parts[0], "%d", &added)
		}
		if parts[1] != "-" {
			fmt.Sscanf(parts[1], "%d", &removed)
		}
		files = append(files, FileStats{Path: path, Added: added, Removed: removed})
	}
	return files
}

// CommitWithDiff holds a commit's metadata and its diff output.
type CommitWithDiff struct {
	Meta *CommitMeta
	Diff string
}

// FileStats holds per-file statistics from git log --numstat.
type FileStats struct {
	Path    string
	Added   int // -1 for binary files
	Removed int // -1 for binary files
}

// CommitWithStats holds a commit's metadata and per-file stats (no patch content).
type CommitWithStats struct {
	Meta  *CommitMeta
	Files []FileStats
}

// FilePath holds just a file path from git log --name-only.
type FilePath struct {
	Path string
}

// CommitWithPaths holds a commit's metadata and file paths (no stats or patch content).
// This is faster to fetch than CommitWithStats since git doesn't need to compute diffs.
type CommitWithPaths struct {
	Meta  *CommitMeta
	Files []FilePath
}

// parseLogOutput parses git log -p -z output into commits with their diffs.
func parseLogOutput(output string) []CommitWithDiff {
	var results []CommitWithDiff
	for _, rec := range parseRecords(output) {
		results = append(results, CommitWithDiff{Meta: rec.meta, Diff: recordDiff(rec)})
	}
	return results
}

// parseShowOutput parses git show -z output into the first commit's
// metadata and diff. With no commit record (a blob, say) the metadata is
// empty.
func parseShowOutput(output string) (*CommitMeta, string) {
	records := parseRecords(output)
	if len(records) == 0 {
		return &CommitMeta{}, ""
	}
	return records[0].meta, recordDiff(records[0])
}

// recordDiff returns a record's patch from its first "diff --git" line, or
// "" when it has none (a combined merge diff, say). The patch follows the
// metadata, so a patch quoted in the commit message is never taken for it.
func recordDiff(rec logRecord) string {
	patch := strings.TrimPrefix(rec.raw, "\n")
	if strings.HasPrefix(patch, "diff --git") {
		return patch
	}
	if i := strings.Index(patch, "\ndiff --git"); i >= 0 {
		return patch[i+1:]
	}
	return ""
}

// Diff returns the diff output.
// Args are passed through to git diff (e.g., --cached, refs, paths).
func (g *RealGit) Diff(args ...string) (string, error) {
	gitArgs := append([]string{"diff"}, prependContextFlag(args)...)
	cmd := g.command(gitArgs...)

	out, err := cmd.Output()
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			return "", &GitError{
				Command: "git diff",
				Stderr:  strings.TrimSpace(string(exitErr.Stderr)),
			}
		}
		return "", err
	}

	return string(out), nil
}

// HasConflicts returns true if the repo is in a merge, rebase, or cherry-pick
// state by checking for sentinel files in the git directory.
func (g *RealGit) HasConflicts() bool {
	op, _ := g.RepoState()
	return op != ""
}

// repoRoot returns TopLevel, cached after the first successful call.
func (g *RealGit) repoRoot() (string, error) {
	g.topMu.Lock()
	defer g.topMu.Unlock()
	if g.top != "" {
		return g.top, nil
	}
	top, err := g.TopLevel()
	if err != nil {
		return "", err
	}
	g.top = top
	return top, nil
}

// TopLevel returns the absolute path of the repository root.
func (g *RealGit) TopLevel() (string, error) {
	out, err := g.command("rev-parse", "--show-toplevel").Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// resolveGitDir returns the absolute path to the .git directory.
func (g *RealGit) resolveGitDir() string {
	out, err := g.command("rev-parse", "--git-dir").Output()
	if err != nil {
		return ""
	}
	gitDir := strings.TrimSpace(string(out))
	if !filepath.IsAbs(gitDir) && g.Dir != "" {
		gitDir = filepath.Join(g.Dir, gitDir)
	}
	return gitDir
}

// RepoState returns the current in-progress operation and contextual detail.
// Returns ("", "") when the working tree is in a normal state.
func (g *RealGit) RepoState() (operation, detail string) {
	gitDir := g.resolveGitDir()
	if gitDir == "" {
		return "", ""
	}

	// Interactive rebase: .git/rebase-merge/
	if _, err := os.Stat(filepath.Join(gitDir, "rebase-merge")); err == nil {
		return "Rebasing", g.rebaseDetail(filepath.Join(gitDir, "rebase-merge"))
	}

	// Non-interactive rebase: .git/rebase-apply/
	if _, err := os.Stat(filepath.Join(gitDir, "rebase-apply")); err == nil {
		return "Rebasing", g.rebaseDetail(filepath.Join(gitDir, "rebase-apply"))
	}

	// Merge
	if _, err := os.Stat(filepath.Join(gitDir, "MERGE_HEAD")); err == nil {
		return "Merging", g.mergeDetail(gitDir)
	}

	// Cherry-pick
	if _, err := os.Stat(filepath.Join(gitDir, "CHERRY_PICK_HEAD")); err == nil {
		return "Cherry-picking", ""
	}

	// Revert
	if _, err := os.Stat(filepath.Join(gitDir, "REVERT_HEAD")); err == nil {
		return "Reverting", ""
	}

	// Bisect
	if _, err := os.Stat(filepath.Join(gitDir, "BISECT_LOG")); err == nil {
		return "Bisecting", ""
	}

	return "", ""
}

// rebaseDetail reads step progress and branch names from a rebase state directory.
// Returns e.g. "feature onto main (3/5)" or "3/5" if branch names aren't available.
func (g *RealGit) rebaseDetail(dir string) string {
	var parts []string

	// Branch being rebased: head-name contains e.g. "refs/heads/feature"
	if data, err := os.ReadFile(filepath.Join(dir, "head-name")); err == nil {
		name := strings.TrimSpace(string(data))
		name = strings.TrimPrefix(name, "refs/heads/")
		if name != "" {
			parts = append(parts, name)
		}
	}

	// Target: onto_name contains e.g. "main"
	if data, err := os.ReadFile(filepath.Join(dir, "onto_name")); err == nil {
		onto := strings.TrimSpace(string(data))
		if onto != "" {
			parts = append(parts, "onto "+onto)
		}
	}

	// Step progress: msgnum/end e.g. "3/5"
	msgnum, err1 := os.ReadFile(filepath.Join(dir, "msgnum"))
	end, err2 := os.ReadFile(filepath.Join(dir, "end"))
	if err1 == nil && err2 == nil {
		step := strings.TrimSpace(string(msgnum))
		total := strings.TrimSpace(string(end))
		if step != "" && total != "" {
			parts = append(parts, "("+step+"/"+total+")")
		}
	}

	return strings.Join(parts, " ")
}

// mergeDetail reads MERGE_MSG to extract the branch being merged.
func (g *RealGit) mergeDetail(gitDir string) string {
	data, err := os.ReadFile(filepath.Join(gitDir, "MERGE_MSG"))
	if err != nil {
		return ""
	}
	// MERGE_MSG first line is typically: "Merge branch 'foo'" or "Merge branch 'foo' into bar"
	firstLine := strings.SplitN(string(data), "\n", 2)[0]
	if strings.HasPrefix(firstLine, "Merge ") {
		return strings.TrimPrefix(firstLine, "Merge ")
	}
	return ""
}

// ObjectType returns the type of the object at ref:path ("blob", "tree",
// "commit" for a submodule), from git cat-file -t.
func (g *RealGit) ObjectType(ref, path string) (string, error) {
	specifier := ref + ":" + path
	out, err := g.command("cat-file", "-t", specifier).Output()
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			return "", &GitError{
				Command: "git cat-file -t " + specifier,
				Stderr:  strings.TrimSpace(string(exitErr.Stderr)),
			}
		}
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// GetFileContent returns the content of a file at a given ref, as git show
// <ref>:<path> prints it. If ref is empty, retrieves from the index (staged
// content). It reads through the shared batch process where that can answer
// (see blobReader), and runs git show otherwise.
func (g *RealGit) GetFileContent(ref, path string) (string, error) {
	if data, ok := g.readBlob(ref, path); ok {
		return string(data), nil
	}

	// Build the ref:path specifier
	specifier := ref + ":" + path

	cmd := g.command("show", specifier)

	out, err := cmd.Output()
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			return "", &GitError{
				Command: "git show " + specifier,
				Stderr:  strings.TrimSpace(string(exitErr.Stderr)),
			}
		}
		return "", err
	}

	return string(out), nil
}

// GetFileContentReader returns a reader for streaming file content at a given ref.
// The caller must close the returned ReadCloser when done.
// The cleanup function must be called after closing the reader. Pass true when
// the caller stopped reading before EOF, so the git process can be killed.
// Like GetFileContent, it runs git show only for what the batch process can't
// answer.
func (g *RealGit) GetFileContentReader(ref, path string) (io.ReadCloser, func(earlyStop bool) error, error) {
	if data, ok := g.readBlob(ref, path); ok {
		return io.NopCloser(bytes.NewReader(data)), func(bool) error { return nil }, nil
	}

	specifier := ref + ":" + path

	cmd := g.command("show", specifier)

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, nil, err
	}

	if err := cmd.Start(); err != nil {
		return nil, nil, err
	}

	cleanup := func(earlyStop bool) error {
		if earlyStop {
			_ = stdout.Close()
			if cmd.Process != nil {
				_ = cmd.Process.Kill()
			}
			_ = cmd.Wait()
			return nil
		}
		return cmd.Wait()
	}

	return stdout, cleanup, nil
}

// ListUntrackedFiles returns a list of untracked files (excluding ignored files).
//
// Paths are repo-relative and cover the whole repo regardless of the caller's
// working directory: `git ls-files` otherwise restricts output to the cwd's
// subtree and prints cwd-relative paths, so a caller below the repo root would
// silently see only part of the repo. `--full-name` fixes the paths and the
// `:/` pathspec (repo root) lifts the restriction. The listing is read with -z,
// so a path git would quote comes back as its real name.
func (g *RealGit) ListUntrackedFiles() ([]string, error) {
	cmd := g.command("ls-files", "-z", "--others", "--exclude-standard", "--full-name", "--", ":/")

	out, err := cmd.Output()
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			return nil, &GitError{
				Command: "git ls-files",
				Stderr:  strings.TrimSpace(string(exitErr.Stderr)),
			}
		}
		return nil, err
	}

	return gitls.Parse(out), nil
}

// ListFiles returns the repo-relative paths of every file git tracks or would
// track — cached (tracked) plus untracked files, with ignored files excluded
// via the standard ignore rules (.gitignore, .git/info/exclude, global excludes).
// This is the set a repo-aware tool should scan; gitignored trees like virtualenvs
// and node_modules are omitted.
//
// As with ListUntrackedFiles, `--full-name` and the `:/` pathspec keep the
// listing whole-repo and repo-relative no matter which directory the caller
// runs from.
//
// The listing is read with -z, so a path git would quote (non-ASCII, quotes,
// control characters) comes back as its real name, and a path in a merge
// conflict is listed once rather than once per index stage. Paths are not
// checked against the working tree: a tracked file deleted without staging is
// still listed (the scanner skips files that aren't there).
func (g *RealGit) ListFiles() ([]string, error) {
	cmd := g.command("ls-files", "-z", "--cached", "--others", "--exclude-standard", "--full-name", "--", ":/")

	out, err := cmd.Output()
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			return nil, &GitError{
				Command: "git ls-files",
				Stderr:  strings.TrimSpace(string(exitErr.Stderr)),
			}
		}
		return nil, err
	}

	return gitls.Parse(out), nil
}

// DiffNewFile generates a diff showing a file as entirely new.
// Uses git diff --no-index to compare /dev/null against the file.
//
// A relative path is repo-relative, as ListUntrackedFiles returns it: the
// diff runs from the repository root, so a caller in a subdirectory finds the
// file and the diff header names it from the root.
func (g *RealGit) DiffNewFile(path string) (string, error) {
	cmd := g.command("diff", "--no-index", "--", "/dev/null", path)
	dir := ""
	if !filepath.IsAbs(path) {
		root, err := g.repoRoot()
		if err != nil {
			return "", err
		}
		cmd.Dir = root
		dir = root
	}
	// git diff --no-index stats through a symlink and reads a FIFO target
	// as a pipe, which blocks; diff a symlink as its link text instead, as
	// git diffs a tracked one.
	if fi, err := os.Lstat(filepath.Join(dir, path)); err == nil && fi.Mode()&os.ModeSymlink != 0 {
		return g.diffNewSymlink(filepath.Join(dir, path), path)
	}
	// git reads a path of "-" as stdin, even after "--", so a file named
	// "-" is passed on stdin, keeping its name in the diff header.
	if path == "-" {
		f, err := os.Open(filepath.Join(dir, path))
		if err != nil {
			return "", err
		}
		defer f.Close()
		cmd.Stdin = f
	}

	out, err := cmd.Output()
	// git diff --no-index returns exit code 1 when files differ, which is expected
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			// Exit code 1 is normal for diffs with changes
			if exitErr.ExitCode() == 1 {
				return string(out), nil
			}
			return "", &GitError{
				Command: "git diff --no-index",
				Stderr:  strings.TrimSpace(string(exitErr.Stderr)),
			}
		}
		return "", err
	}

	return string(out), nil
}

// diffNewSymlink returns the diff git prints for a new symlink at full (named
// name in the header): mode 120000 and the link text as the file's content.
// It reads the link, never its target.
func (g *RealGit) diffNewSymlink(full, name string) (string, error) {
	target, err := os.Readlink(full)
	if err != nil {
		return "", err
	}
	cmd := g.command("hash-object", "--stdin")
	cmd.Stdin = strings.NewReader(target)
	out, err := cmd.Output()
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			return "", &GitError{Command: "git hash-object", Stderr: strings.TrimSpace(string(exitErr.Stderr))}
		}
		return "", err
	}
	oid := strings.TrimSpace(string(out))
	zero := strings.Repeat("0", 7)
	if len(oid) > 7 {
		oid = oid[:7]
	}
	name = strings.TrimPrefix(filepath.ToSlash(name), "/")
	a, b := cQuote("a/"+name), cQuote("b/"+name)
	tab := "" // git ends a ---/+++ name holding a space with a tab
	if strings.Contains(name, " ") {
		tab = "\t"
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "diff --git %s %s\nnew file mode 120000\nindex %s..%s\n--- /dev/null\n+++ %s%s\n", a, b, zero, oid, b, tab)
	// The link text is the blob: one line per newline in it, and git's
	// marker when it does not end in one.
	lines := strings.SplitAfter(target, "\n")
	if lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	if len(lines) == 1 {
		sb.WriteString("@@ -0,0 +1 @@\n")
	} else {
		fmt.Fprintf(&sb, "@@ -0,0 +1,%d @@\n", len(lines))
	}
	for _, l := range lines {
		sb.WriteString("+" + l)
	}
	if !strings.HasSuffix(target, "\n") {
		sb.WriteString("\n\\ No newline at end of file\n")
	}
	return sb.String(), nil
}

// cQuote quotes a path as git does with core.quotePath on (its default):
// unchanged unless it holds a control character, a double quote, a
// backslash or a non-ASCII byte, else double-quoted with C escapes.
func cQuote(s string) string {
	needs := false
	for i := 0; i < len(s); i++ {
		if c := s[i]; c < 0x20 || c == '"' || c == '\\' || c >= 0x7f {
			needs = true
			break
		}
	}
	if !needs {
		return s
	}
	var sb strings.Builder
	sb.WriteByte('"')
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch c {
		case '\a':
			sb.WriteString(`\a`)
		case '\b':
			sb.WriteString(`\b`)
		case '\t':
			sb.WriteString(`\t`)
		case '\n':
			sb.WriteString(`\n`)
		case '\v':
			sb.WriteString(`\v`)
		case '\f':
			sb.WriteString(`\f`)
		case '\r':
			sb.WriteString(`\r`)
		case '"':
			sb.WriteString(`\"`)
		case '\\':
			sb.WriteString(`\\`)
		default:
			if c < 0x20 || c >= 0x7f {
				fmt.Fprintf(&sb, "\\%03o", c)
			} else {
				sb.WriteByte(c)
			}
		}
	}
	sb.WriteByte('"')
	return sb.String()
}

// prependContextFlag adds -U<DefaultContext> to args unless the user already specified a -U flag.
func prependContextFlag(args []string) []string {
	for _, arg := range args {
		if strings.HasPrefix(arg, "-U") || strings.HasPrefix(arg, "--unified") {
			return args
		}
	}
	return append([]string{fmt.Sprintf("-U%d", DefaultContext)}, args...)
}

// CreateSnapshot creates a commit representing the current working tree state.
// Uses a temporary index file to avoid affecting the real index.
// Always includes all files (tracked + untracked) via git add -A.
// If parentSHA is non-empty, the commit will have that as its parent, forming a chain.
// The message is used as the commit message.
func (g *RealGit) CreateSnapshot(parentSHA string, message string) (string, error) {
	// A private directory per call holds the temporary index and its lock:
	// one TUI can take two snapshots at once (S batches the history build's
	// temporary snapshot with the new one), so a per-process name would let
	// them share an index and remove it from under each other.
	tmpDir, err := os.MkdirTemp("", "dfd-snapshot-")
	if err != nil {
		return "", fmt.Errorf("temp index dir: %w", err)
	}
	defer os.RemoveAll(tmpDir)
	tmpIndex := filepath.Join(tmpDir, "index")

	// Seed the temporary index from the current one, so the snapshot starts
	// from the staged state.
	if err := g.seedIndex(tmpIndex); err != nil {
		return "", err
	}

	// Add all files (tracked + untracked) to the temporary index
	cmd := g.commandWithEnv([]string{"GIT_INDEX_FILE=" + tmpIndex}, "add", "-A")
	if out, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("git add -A: %s", strings.TrimSpace(string(out)))
	}

	// Write the tree
	cmd = g.commandWithEnv([]string{"GIT_INDEX_FILE=" + tmpIndex}, "write-tree")
	treeOut, err := cmd.Output()
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			return "", fmt.Errorf("git write-tree: %s", strings.TrimSpace(string(exitErr.Stderr)))
		}
		return "", fmt.Errorf("git write-tree: %w", err)
	}
	treeSHA := strings.TrimSpace(string(treeOut))

	// Create the commit, optionally with a parent
	args := []string{"commit-tree", treeSHA, "-m", message}
	if parentSHA != "" {
		args = []string{"commit-tree", treeSHA, "-p", parentSHA, "-m", message}
	}
	cmd = g.command(args...)
	commitOut, err := cmd.Output()
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			return "", fmt.Errorf("git commit-tree: %s", strings.TrimSpace(string(exitErr.Stderr)))
		}
		return "", fmt.Errorf("git commit-tree: %w", err)
	}

	return strings.TrimSpace(string(commitOut)), nil
}

// indexPath returns the path of the index git would use. --git-path index
// names it: an inherited GIT_INDEX_FILE when unpinned (an alternate index the
// caller selected), else the repository's (or linked worktree's) own.
func (g *RealGit) indexPath() (string, error) {
	out, err := g.command("rev-parse", "--git-path", "index").Output()
	if err != nil {
		return "", fmt.Errorf("get index path: %w", err)
	}
	// Only the trailing newline: a path may itself end in a space.
	path := strings.TrimSuffix(string(out), "\n")
	if !filepath.IsAbs(path) && g.Dir != "" {
		path = filepath.Join(g.Dir, path) // it is relative to the command's directory
	}
	return path, nil
}

// seedIndex copies the index git would use to path, if there is one yet.
func (g *RealGit) seedIndex(path string) error {
	realIndex, err := g.indexPath()
	if err != nil {
		return err
	}
	data, err := os.ReadFile(realIndex)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("read index: %w", err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		return fmt.Errorf("copy index: %w", err)
	}
	return nil
}

// DiffWithUntracked returns `git diff <baseRef> [pathspec]` as if every
// untracked file (ignored files excluded) were tracked: each is marked
// intent-to-add in a temporary copy of the index, so git itself diffs it
// against baseRef. An untracked file absent from baseRef shows as a new file;
// one that baseRef tracks (deleted from the index here, then recreated) shows
// as one change from baseRef's content, not a deletion plus an addition. The
// pathspec (with its leading "--") is applied by git to tracked and untracked
// files alike, relative to the command's directory, and a symlink is diffed
// as its link text. The real index is not touched.
func (g *RealGit) DiffWithUntracked(baseRef string, pathspec ...string) (string, error) {
	untracked, err := g.ListUntrackedFiles()
	if err != nil {
		return "", fmt.Errorf("list untracked files: %w", err)
	}

	tmpDir, err := os.MkdirTemp("", "dfd-diff-all-")
	if err != nil {
		return "", fmt.Errorf("temp index dir: %w", err)
	}
	defer os.RemoveAll(tmpDir)
	tmpIndex := filepath.Join(tmpDir, "index")
	if err := g.seedIndex(tmpIndex); err != nil {
		return "", err
	}
	env := []string{"GIT_INDEX_FILE=" + tmpIndex}

	if len(untracked) > 0 {
		var specs bytes.Buffer
		for _, p := range LiteralPathspecs(untracked) {
			specs.WriteString(p)
			specs.WriteByte(0)
		}
		addArgs := []string{"add", "--intent-to-add", "--pathspec-from-file=-", "--pathspec-file-nul"}
		// In a sparse checkout, git add refuses an untracked file outside
		// the cone unless told --sparse (git 2.34+, needed only here).
		if sparse, _ := g.command("config", "--type=bool", "core.sparseCheckout").Output(); strings.TrimSpace(string(sparse)) == "true" {
			addArgs = append(addArgs, "--sparse")
		}
		// The specs on stdin carry pathspec magic, which an inherited
		// GIT_LITERAL_PATHSPECS=1 would read as part of the name.
		cmd := g.commandWithEnv(append(env, "GIT_LITERAL_PATHSPECS=0"), addArgs...)
		cmd.Stdin = &specs
		if out, err := cmd.CombinedOutput(); err != nil {
			return "", fmt.Errorf("git add --intent-to-add: %s", strings.TrimSpace(string(out)))
		}
	}

	args := append([]string{"diff"}, prependContextFlag(append([]string{baseRef}, pathspec...))...)
	out, err := g.commandWithEnv(env, args...).Output()
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			return "", &GitError{
				Command: "git diff",
				Stderr:  strings.TrimSpace(string(exitErr.Stderr)),
			}
		}
		return "", err
	}
	return string(out), nil
}

// DiffSnapshots returns the diff between two snapshot commits.
func (g *RealGit) DiffSnapshots(sha1, sha2 string, args ...string) (string, error) {
	// --no-relative: snapshot paths are matched against repo-relative
	// listings, which diff.relative=true would shorten from a subdirectory.
	allArgs := []string{"--no-relative", sha1, sha2}
	allArgs = append(allArgs, args...)
	return g.Diff(allArgs...)
}

// snapshotRefPrefix is the prefix for persisted snapshot refs.
const snapshotRefPrefix = "refs/dfd/snapshots/"

// snapshotRefName returns the full ref name for a branch and base SHA.
// Format: refs/dfd/snapshots/<branch>/<baseSHA>
func snapshotRefName(branch, baseSHA string) string {
	return fmt.Sprintf("%s%s/%s", snapshotRefPrefix, branch, baseSHA)
}

// RevParse resolves a ref (branch, tag, short SHA, etc.) to a full commit SHA.
func (g *RealGit) RevParse(ref string) (string, error) {
	cmd := g.command("rev-parse", "--verify", ref)
	out, err := cmd.Output()
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			return "", &GitError{
				Command: "git rev-parse --verify " + ref,
				Stderr:  strings.TrimSpace(string(exitErr.Stderr)),
			}
		}
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// IsAncestor returns true if ancestor is an ancestor of descendant.
func (g *RealGit) IsAncestor(ancestor, descendant string) (bool, error) {
	cmd := g.command("merge-base", "--is-ancestor", ancestor, descendant)
	err := cmd.Run()
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			// Exit code 1 means not an ancestor
			if exitErr.ExitCode() == 1 {
				return false, nil
			}
			return false, &GitError{
				Command: "git merge-base --is-ancestor",
				Stderr:  strings.TrimSpace(string(exitErr.Stderr)),
			}
		}
		return false, err
	}
	return true, nil
}

// CurrentBranch returns the short name of the current branch (e.g. "main").
// Returns "HEAD" if in detached HEAD state.
func (g *RealGit) CurrentBranch() (string, error) {
	cmd := g.command("symbolic-ref", "--short", "HEAD")
	out, err := cmd.Output()
	if err != nil {
		// Detached HEAD — symbolic-ref fails
		return "HEAD", nil
	}
	return strings.TrimSpace(string(out)), nil
}

// ErrSnapshotRefMoved is returned by UpdateSnapshotRef when the snapshot ref
// no longer holds the value the caller expected: another dfd session saved a
// snapshot for the same branch and base since this one last read the ref.
var ErrSnapshotRefMoved = errors.New("snapshot ref was moved by another session")

// UpdateSnapshotRef moves refs/dfd/snapshots/<branch>/<baseSHA> from oldSHA
// to sha. oldSHA "" means the ref must not exist yet. When the ref holds
// anything else the ref is left alone and the error wraps
// ErrSnapshotRefMoved, so two sessions can't silently drop each other's
// chain. The ref itself is updated even if it is symbolic (--no-deref), so a
// symbolic ref under refs/dfd/snapshots can never move the ref it points at.
func (g *RealGit) UpdateSnapshotRef(branch, baseSHA, sha, oldSHA string) error {
	refName := snapshotRefName(branch, baseSHA)
	cmd := g.command("update-ref", "--no-deref", refName, sha, oldSHA)
	out, err := cmd.CombinedOutput()
	if err == nil {
		return nil
	}
	msg := strings.TrimSpace(string(out))
	// An expected ref that is gone counts as moved too: git 2.44 reports it
	// as "unable to resolve reference", later versions as "reference is
	// missing but expected".
	if isRefConflict(msg) || (oldSHA != "" && strings.Contains(msg, "unable to resolve reference")) {
		return fmt.Errorf("%w: %s", ErrSnapshotRefMoved, msg)
	}
	return fmt.Errorf("git update-ref %s: %s", refName, msg)
}

// SnapshotRefTip returns the object the snapshot ref for branch and baseSHA
// points at, or "" with a nil error when the ref doesn't exist.
func (g *RealGit) SnapshotRefTip(branch, baseSHA string) (string, error) {
	return g.snapshotRefTip(snapshotRefName(branch, baseSHA))
}

// snapshotRefTip returns the object refName points at, or "" with a nil
// error when the ref doesn't exist. for-each-ref exits 0 with no output for
// a missing ref, so any failure is a real one (a killed or broken git), never
// taken for an empty history.
func (g *RealGit) snapshotRefTip(refName string) (string, error) {
	cmd := g.command("for-each-ref", "--format=%(refname) %(objectname)", refName)
	out, err := cmd.Output()
	if err != nil {
		stderr := ""
		if exitErr, ok := err.(*exec.ExitError); ok {
			stderr = strings.TrimSpace(string(exitErr.Stderr))
		}
		return "", &GitError{Command: "git for-each-ref " + refName, Stderr: stderr}
	}
	for _, line := range strings.Split(string(out), "\n") {
		name, oid, ok := strings.Cut(line, " ")
		if ok && name == refName {
			return oid, nil
		}
	}
	return "", nil
}

// ListSnapshotRefs returns snapshot info for all snapshots for a branch and base SHA.
// Uses git log to traverse the parent chain from refs/dfd/snapshots/<branch>/<baseSHA>.
// Returns oldest first (chronological order).
func (g *RealGit) ListSnapshotRefs(branch, baseSHA string) ([]SnapshotInfo, error) {
	refName := snapshotRefName(branch, baseSHA)

	// A missing ref is an empty history; failing to read it is an error, so
	// a caller never starts a new chain over one it couldn't see.
	tip, err := g.snapshotRefTip(refName)
	if err != nil {
		return nil, err
	}
	if tip == "" {
		return nil, nil
	}

	// Use git log to traverse parent chain, stopping at baseSHA
	// --ancestry-path ensures we only follow the direct line
	// Format: SHA<NUL>subject<NUL>date, one record per line
	cmd := g.command("log", "--format=%H%x00%s%x00%ci", "--ancestry-path", baseSHA+".."+tip)

	out, err := cmd.Output()
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			return nil, &GitError{
				Command: "git log",
				Stderr:  strings.TrimSpace(string(exitErr.Stderr)),
			}
		}
		return nil, err
	}

	output := strings.TrimSpace(string(out))
	if output == "" {
		return nil, nil
	}

	// Split into lines - git log returns newest first
	lines := strings.Split(output, "\n")

	// Parse each line and reverse to get oldest first
	result := make([]SnapshotInfo, len(lines))
	for i, line := range lines {
		parts := strings.SplitN(line, "\x00", 3)
		info := SnapshotInfo{}
		if len(parts) >= 1 {
			info.SHA = parts[0]
		}
		if len(parts) >= 2 {
			info.Subject = parts[1]
		}
		if len(parts) >= 3 {
			// Parse and reformat date to compact form
			dateStr := parts[2]
			if t, err := time.Parse("2006-01-02 15:04:05 -0700", dateStr); err == nil {
				info.Date = t.Format("Jan 2 15:04")
			} else {
				info.Date = dateStr
			}
		}
		// Reverse order: oldest first
		result[len(lines)-1-i] = info
	}

	return result, nil
}

// DeleteSnapshotRefs deletes snapshot refs under refs/dfd/snapshots/.
// If branch and baseSHA are non-empty, only deletes that specific ref; otherwise deletes all.
// A symbolic ref is deleted itself (--no-deref), never the ref it points at.
func (g *RealGit) DeleteSnapshotRefs(branch, baseSHA string) error {
	if branch != "" && baseSHA != "" {
		// Delete single ref for this branch+base
		refName := snapshotRefName(branch, baseSHA)
		// Deleting a ref that doesn't exist succeeds, so a failure (a held
		// lock, a permissions error) leaves the ref in place.
		cmd := g.command("update-ref", "--no-deref", "-d", refName)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		if err := cmd.Run(); err != nil {
			return &GitError{Command: "git update-ref -d " + refName, Stderr: strings.TrimSpace(stderr.String())}
		}
		return nil
	}

	// Delete all refs under the prefix
	cmd := g.command("for-each-ref", "--format=%(refname)", snapshotRefPrefix)

	out, err := cmd.Output()
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			return &GitError{
				Command: "git for-each-ref",
				Stderr:  strings.TrimSpace(string(exitErr.Stderr)),
			}
		}
		return err
	}

	output := strings.TrimSpace(string(out))
	if output == "" {
		return nil // nothing to delete
	}

	// Delete each ref
	refs := strings.Split(output, "\n")
	for _, ref := range refs {
		if ref == "" {
			continue
		}
		delCmd := g.command("update-ref", "--no-deref", "-d", ref)
		if out, err := delCmd.CombinedOutput(); err != nil {
			return fmt.Errorf("git update-ref -d %s: %s", ref, strings.TrimSpace(string(out)))
		}
	}

	return nil
}

// ExpireOldSnapshotRefs deletes snapshot refs older than maxAgeDays.
// Returns the number of deleted refs. Each ref is deleted only if it still
// points where it did when it was judged old, so a snapshot another session
// saved since survives; a symbolic ref is deleted itself, never its target.
func (g *RealGit) ExpireOldSnapshotRefs(maxAgeDays int) (int, error) {
	expired, err := g.expiredSnapshotRefs(time.Now().AddDate(0, 0, -maxAgeDays))
	if err != nil {
		return 0, err
	}
	return g.deleteRefTips(expired), nil
}

// refTip is a ref and the object it pointed at when it was read.
type refTip struct {
	ref string
	oid string
}

// expiredSnapshotRefs returns the snapshot refs whose tip was committed
// before cutoff, with the tip each pointed at.
func (g *RealGit) expiredSnapshotRefs(cutoff time.Time) ([]refTip, error) {
	cmd := g.command("for-each-ref",
		"--format=%(refname) %(objectname) %(committerdate:unix)",
		snapshotRefPrefix)

	out, err := cmd.Output()
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			return nil, &GitError{
				Command: "git for-each-ref",
				Stderr:  strings.TrimSpace(string(exitErr.Stderr)),
			}
		}
		return nil, err
	}

	var expired []refTip
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		// Split on ASCII space only: neither field before the date can hold
		// one, while a branch name can hold other Unicode spaces.
		fields := strings.Split(line, " ")
		if len(fields) != 3 {
			continue
		}
		timestamp, err := strconv.ParseInt(fields[2], 10, 64)
		if err != nil {
			continue
		}
		if timestamp < cutoff.Unix() {
			expired = append(expired, refTip{ref: fields[0], oid: fields[1]})
		}
	}
	return expired, nil
}

// deleteRefTips deletes each ref only if it still points at its recorded
// object, and never through a symbolic ref. Returns how many were deleted;
// a ref that moved since it was read is kept.
func (g *RealGit) deleteRefTips(tips []refTip) int {
	deleted := 0
	for _, t := range tips {
		cmd := g.command("update-ref", "--no-deref", "-d", t.ref, t.oid)
		if _, err := cmd.CombinedOutput(); err == nil {
			deleted++
		}
	}
	return deleted
}

// LocalBranches returns all local branches with tip commit metadata.
func (g *RealGit) LocalBranches() ([]BranchInfo, error) {
	// NUL-delimited fields for reliable parsing
	format := "%(refname:short)%00%(objectname)%00%(subject)%00%(authordate:iso-strict)%00%(authorname)%00%(HEAD)%00%(upstream:short)%00%(upstream:track)"
	cmd := g.command("for-each-ref", "--format="+format, "--sort=-authordate", "refs/heads/")

	out, err := cmd.Output()
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			return nil, &GitError{
				Command: "git for-each-ref",
				Stderr:  strings.TrimSpace(string(exitErr.Stderr)),
			}
		}
		return nil, err
	}

	output := strings.TrimSpace(string(out))
	if output == "" {
		return nil, nil
	}

	var branches []BranchInfo
	for _, line := range strings.Split(output, "\n") {
		parts := strings.SplitN(line, "\x00", 8)
		if len(parts) < 6 {
			continue
		}
		b := BranchInfo{
			Name:    parts[0],
			SHA:     parts[1],
			Subject: parts[2],
			Date:    parts[3],
			Author:  parts[4],
			IsHead:  strings.TrimSpace(parts[5]) == "*",
		}
		if len(parts) >= 8 {
			b.Upstream = parts[6]
			b.UpstreamAhead, b.UpstreamBehind, b.UpstreamGone = parseUpstreamTrack(parts[7])
		}
		branches = append(branches, b)
	}

	// For branches without an explicit upstream, infer from matching remote refs.
	g.inferUpstreams(branches)

	return branches, nil
}

// inferUpstreams finds remote branches matching local branch names and fills in
// upstream info for any local branch that doesn't have explicit tracking set up.
func (g *RealGit) inferUpstreams(branches []BranchInfo) {
	// Collect branches that need inference.
	var need []int
	for i, b := range branches {
		if b.Upstream == "" {
			need = append(need, i)
		}
	}
	if len(need) == 0 {
		return
	}

	// Fetch remote refs: map "branchName" -> "remote/branchName" (first match wins).
	remotes := g.remoteBranchMap()
	if len(remotes) == 0 {
		return
	}

	for _, i := range need {
		b := &branches[i]
		match, ok := remotes[b.Name]
		if !ok {
			continue
		}
		b.Upstream = match.name
		if match.sha == b.SHA {
			// Same commit — synced.
			continue
		}
		ahead, behind, err := g.AheadBehind(b.Name, match.name)
		if err == nil {
			b.UpstreamAhead = ahead
			b.UpstreamBehind = behind
		}
	}
}

type remoteRef struct {
	name string // e.g. "origin/main"
	sha  string
}

// remoteBranchMap returns a map from bare branch name to the first matching
// remote ref. For example, "main" -> {name: "origin/main", sha: "abc..."}.
// Skips symbolic refs like origin/HEAD.
func (g *RealGit) remoteBranchMap() map[string]remoteRef {
	format := "%(refname:short)%00%(objectname)%00%(symref)"
	cmd := g.command("for-each-ref", "--format="+format, "refs/remotes/")
	out, err := cmd.Output()
	if err != nil {
		return nil
	}
	output := strings.TrimSpace(string(out))
	if output == "" {
		return nil
	}

	result := make(map[string]remoteRef)
	for _, line := range strings.Split(output, "\n") {
		parts := strings.SplitN(line, "\x00", 3)
		if len(parts) < 3 {
			continue
		}
		// Skip symbolic refs (e.g. origin/HEAD).
		if parts[2] != "" {
			continue
		}
		refName := parts[0] // e.g. "origin/main"
		sha := parts[1]
		// Extract bare branch name after the remote prefix.
		slashIdx := strings.IndexByte(refName, '/')
		if slashIdx < 0 {
			continue
		}
		branchName := refName[slashIdx+1:]
		// First match wins (typically origin).
		if _, exists := result[branchName]; !exists {
			result[branchName] = remoteRef{name: refName, sha: sha}
		}
	}
	return result
}

// parseUpstreamTrack parses the %(upstream:track) field from git for-each-ref.
// Examples: "[ahead 2]", "[behind 3]", "[ahead 2, behind 3]", "[gone]", "".
func parseUpstreamTrack(track string) (ahead, behind int, gone bool) {
	track = strings.TrimPrefix(track, "[")
	track = strings.TrimSuffix(track, "]")
	if track == "" {
		return 0, 0, false
	}
	if track == "gone" {
		return 0, 0, true
	}
	for _, part := range strings.Split(track, ",") {
		part = strings.TrimSpace(part)
		if strings.HasPrefix(part, "ahead ") {
			fmt.Sscanf(part, "ahead %d", &ahead)
		} else if strings.HasPrefix(part, "behind ") {
			fmt.Sscanf(part, "behind %d", &behind)
		}
	}
	return ahead, behind, false
}

// MergeBase returns the best common ancestor SHA of two refs.
// Returns empty string and no error if there is no common ancestor.
func (g *RealGit) MergeBase(a, b string) (string, error) {
	cmd := g.command("merge-base", a, b)

	out, err := cmd.Output()
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			// Exit code 1 means no common ancestor
			if exitErr.ExitCode() == 1 {
				return "", nil
			}
			return "", &GitError{
				Command: "git merge-base",
				Stderr:  strings.TrimSpace(string(exitErr.Stderr)),
			}
		}
		return "", err
	}

	return strings.TrimSpace(string(out)), nil
}

// AheadBehind returns how many commits a is ahead of and behind b.
func (g *RealGit) AheadBehind(a, b string) (ahead, behind int, err error) {
	cmd := g.command("rev-list", "--left-right", "--count", a+"..."+b)

	out, err := cmd.Output()
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			return 0, 0, &GitError{
				Command: "git rev-list --left-right --count",
				Stderr:  strings.TrimSpace(string(exitErr.Stderr)),
			}
		}
		return 0, 0, err
	}

	_, scanErr := fmt.Sscanf(strings.TrimSpace(string(out)), "%d\t%d", &ahead, &behind)
	if scanErr != nil {
		return 0, 0, fmt.Errorf("parse rev-list output: %w", scanErr)
	}

	return ahead, behind, nil
}

// DefaultBranch returns the name of the repo's default branch.
// Tries origin/HEAD first, then falls back to checking for main/master.
func (g *RealGit) DefaultBranch() (string, error) {
	// Try symbolic-ref first (set by git clone)
	cmd := g.command("symbolic-ref", "refs/remotes/origin/HEAD")
	out, err := cmd.Output()
	if err == nil {
		// Strip the remote's prefix only: a default branch may itself
		// contain slashes (refs/remotes/origin/release/main).
		ref := strings.TrimSpace(string(out))
		if name, ok := strings.CutPrefix(ref, "refs/remotes/origin/"); ok && name != "" {
			return name, nil
		}
	}
	// Fallback: check if main or master branch exists
	for _, name := range []string{"main", "master"} {
		cmd = g.command("rev-parse", "--verify", "--quiet", "refs/heads/"+name)
		if err := cmd.Run(); err == nil {
			return name, nil
		}
	}
	return "", fmt.Errorf("cannot determine default branch")
}

// WorktreeBranches returns branch names that have associated worktrees.
func (g *RealGit) WorktreeBranches() ([]string, error) {
	cmd := g.command("worktree", "list", "--porcelain")
	out, err := cmd.Output()
	if err != nil {
		return nil, err
	}
	var branches []string
	for _, line := range strings.Split(string(out), "\n") {
		if strings.HasPrefix(line, "branch refs/heads/") {
			name := strings.TrimPrefix(line, "branch refs/heads/")
			branches = append(branches, name)
		}
	}
	return branches, nil
}

// WorktreeDetails returns path and branch info for all worktrees.
func (g *RealGit) WorktreeDetails() ([]WorktreeInfo, error) {
	cmd := g.command("worktree", "list", "--porcelain")
	out, err := cmd.Output()
	if err != nil {
		return nil, err
	}
	var result []WorktreeInfo
	var current WorktreeInfo
	for _, line := range strings.Split(string(out), "\n") {
		switch {
		case strings.HasPrefix(line, "worktree "):
			if current.Path != "" {
				result = append(result, current)
			}
			current = WorktreeInfo{Path: strings.TrimPrefix(line, "worktree ")}
		case strings.HasPrefix(line, "branch refs/heads/"):
			current.Branch = strings.TrimPrefix(line, "branch refs/heads/")
		}
	}
	if current.Path != "" {
		result = append(result, current)
	}
	return result, nil
}

// IsWorktreeDirty returns true if the worktree at the given path has
// uncommitted changes (staged, unstaged, or untracked files).
func (g *RealGit) IsWorktreeDirty(path string) (bool, error) {
	wt := NewWithDir(path)
	cmd := wt.command("status", "--porcelain")
	out, err := cmd.Output()
	if err != nil {
		return false, err
	}
	return len(strings.TrimSpace(string(out))) > 0, nil
}

// Tags returns all tag names.
func (g *RealGit) Tags() ([]string, error) {
	cmd := g.command("tag", "--list")
	out, err := cmd.Output()
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			return nil, &GitError{
				Command: "git tag",
				Stderr:  strings.TrimSpace(string(exitErr.Stderr)),
			}
		}
		return nil, err
	}
	output := strings.TrimSpace(string(out))
	if output == "" {
		return nil, nil
	}
	return strings.Split(output, "\n"), nil
}

// GitError represents an error from a git command.
type GitError struct {
	Command string
	Stderr  string
}

func (e *GitError) Error() string {
	if e.Stderr != "" {
		return e.Command + ": " + e.Stderr
	}
	return e.Command + " failed"
}

// RemoteURLs returns the fetch URL of every configured remote, keyed by
// remote name. URLs are as git would use them (url.<base>.insteadOf applied).
func (g *RealGit) RemoteURLs() (map[string]string, error) {
	out, err := g.command("remote").Output()
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			return nil, &GitError{Command: "git remote", Stderr: strings.TrimSpace(string(exitErr.Stderr))}
		}
		return nil, err
	}
	urls := make(map[string]string)
	for _, name := range strings.Fields(string(out)) {
		u, err := g.command("remote", "get-url", name).Output()
		if err != nil {
			continue
		}
		urls[name] = strings.TrimSpace(string(u))
	}
	return urls, nil
}

// BranchUpstream returns the upstream configured for a local branch: the
// remote name and the merge ref on it (e.g. "origin", "refs/heads/feature").
// Both are empty when the branch has no upstream.
func (g *RealGit) BranchUpstream(branch string) (remote, merge string, err error) {
	get := func(key string) string {
		out, err := g.command("config", "--get", key).Output()
		if err != nil {
			return ""
		}
		return strings.TrimSpace(string(out))
	}
	return get("branch." + branch + ".remote"), get("branch." + branch + ".merge"), nil
}

// Fetch runs `git fetch --no-tags --no-write-fetch-head <remote> <refspec>...`.
// A refspec may be a full src:dst mapping or a bare object ID. FETCH_HEAD is
// left alone: it is the user's, from their own last fetch. The fetch is
// killed when ctx ends.
func (g *RealGit) Fetch(ctx context.Context, remote string, refspecs ...string) error {
	return g.fetch(ctx, remote, nil, refspecs)
}

// FetchDeepen is Fetch with --deepen=<depth>: in a shallow repository it
// moves the shallow boundary of the fetched commits' history depth commits
// further back.
func (g *RealGit) FetchDeepen(ctx context.Context, remote string, depth int, refspecs ...string) error {
	return g.fetch(ctx, remote, []string{"--deepen=" + strconv.Itoa(depth)}, refspecs)
}

// IsShallow reports whether the repository is a shallow clone.
func (g *RealGit) IsShallow() bool {
	out, err := g.command("rev-parse", "--is-shallow-repository").Output()
	return err == nil && strings.TrimSpace(string(out)) == "true"
}

func (g *RealGit) fetch(ctx context.Context, remote string, opts, refspecs []string) error {
	args := append([]string{"fetch", "--quiet", "--no-tags", "--no-write-fetch-head"}, opts...)
	args = append(append(args, remote), refspecs...)
	cmd := exec.CommandContext(ctx, "git", args...)
	if g.Dir != "" {
		cmd.Dir = g.Dir
	}
	cmd.Env = gitenv.For(g.Dir)
	// git fetch spawns helpers (remote-https, credential helpers) that can
	// hold the output pipe open after git itself is killed.
	cmd.WaitDelay = 5 * time.Second
	if out, err := cmd.CombinedOutput(); err != nil {
		if ctx.Err() != nil {
			return &GitError{Command: "git fetch " + remote, Stderr: ctx.Err().Error()}
		}
		return &GitError{Command: "git fetch " + remote, Stderr: strings.TrimSpace(string(out))}
	}
	return nil
}

// HasCommit reports whether oid names a commit present in the local object
// store.
func (g *RealGit) HasCommit(oid string) bool {
	return g.command("cat-file", "-e", oid+"^{commit}").Run() == nil
}

// ReadRefBlob reads the blob ref points at with one `git cat-file --batch`.
// It returns oid "" and no error when ref does not exist. When ref points at
// something other than a blob, it returns that object's oid and nil data, so
// a caller doing compare-and-swap can still replace it.
func (g *RealGit) ReadRefBlob(ref string) (oid string, data []byte, err error) {
	cmd := g.command("cat-file", "--batch")
	cmd.Stdin = strings.NewReader(ref + "\n")
	out, err := cmd.Output()
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			return "", nil, &GitError{Command: "git cat-file --batch", Stderr: strings.TrimSpace(string(exitErr.Stderr))}
		}
		return "", nil, err
	}
	header, body, _ := strings.Cut(string(out), "\n")
	fields := strings.Fields(header)
	if len(fields) == 2 && fields[1] == "missing" {
		return "", nil, nil
	}
	if len(fields) != 3 {
		return "", nil, &GitError{Command: "git cat-file --batch", Stderr: "unexpected output: " + header}
	}
	if fields[1] != "blob" {
		return fields[0], nil, nil
	}
	// The body is followed by a newline that is not part of the blob.
	return fields[0], []byte(strings.TrimSuffix(body, "\n")), nil
}

// WriteBlob stores data as a blob and returns its oid.
func (g *RealGit) WriteBlob(data []byte) (string, error) {
	cmd := g.command("hash-object", "-w", "--stdin")
	cmd.Stdin = strings.NewReader(string(data))
	out, err := cmd.Output()
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			return "", &GitError{Command: "git hash-object", Stderr: strings.TrimSpace(string(exitErr.Stderr))}
		}
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// UpdateRef points ref at oid, creating it if needed.
func (g *RealGit) UpdateRef(ref, oid string) error {
	if out, err := g.command("update-ref", ref, oid).CombinedOutput(); err != nil {
		return &GitError{Command: "git update-ref " + ref, Stderr: strings.TrimSpace(string(out))}
	}
	return nil
}

// CompareAndSwapRef points ref at newOID only if it currently points at
// oldOID ("" means ref must not exist), recording reason in the ref's reflog
// (--create-reflog: refs outside refs/heads etc. are not logged by default).
// swapped is false with a nil error when ref did not match oldOID or another
// process held its lock: the caller should re-read and retry. Any other
// failure is an error.
func (g *RealGit) CompareAndSwapRef(ref, newOID, oldOID, reason string) (swapped bool, err error) {
	cmd := g.command("update-ref", "--create-reflog", "-m", reason, ref, newOID, oldOID)
	out, err := cmd.CombinedOutput()
	if err == nil {
		return true, nil
	}
	msg := strings.TrimSpace(string(out))
	if isRefConflict(msg) {
		return false, nil
	}
	return false, &GitError{Command: "git update-ref " + ref, Stderr: msg}
}

// isRefConflict reports whether update-ref's stderr is a compare-and-swap
// conflict (the ref exists, or is at another value, or another process holds
// its lock) rather than a real failure. Same signatures as pkg/ticketdb.
func isRefConflict(stderr string) bool {
	if strings.Contains(stderr, "reference already exists") ||
		strings.Contains(stderr, "but expected") {
		return true
	}
	return strings.Contains(stderr, "cannot lock ref") &&
		strings.Contains(stderr, "File exists")
}
