package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"syscall"
	"testing"

	"github.com/mattduck/diffyduck/pkg/gitenv"
	"github.com/mattduck/diffyduck/pkg/gitls"
	"github.com/mattduck/diffyduck/pkg/rpconfig"
)

// clearRepoVars unsets the inherited repo-location variables for the test, so
// a GIT_DIR from a hook running the tests can't reach the real repository.
func clearRepoVars(t *testing.T) {
	t.Helper()
	for _, v := range gitenv.RepoVars {
		if _, ok := os.LookupEnv(v); ok {
			t.Setenv(v, "")
			os.Unsetenv(v)
		}
	}
}

func rptGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(gitenv.Strip(os.Environ()),
		"GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@test.com",
		"GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@test.com")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func writeTree(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for name, body := range files {
		p := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// newRptRepo creates a repo with core.quotePath on and, if files is non-empty,
// one commit holding them.
func newRptRepo(t *testing.T, files map[string]string) string {
	t.Helper()
	clearRepoVars(t)
	root := t.TempDir()
	if r, err := filepath.EvalSymlinks(root); err == nil {
		root = r
	}
	rptGit(t, root, "init", "-q", "-b", "main")
	rptGit(t, root, "config", "core.quotePath", "true")
	if len(files) > 0 {
		writeTree(t, root, files)
		rptGit(t, root, "add", "-A")
		rptGit(t, root, "commit", "-q", "--no-verify", "-m", "initial")
	}
	return root
}

func rels(t *testing.T, root string, abs []string) []string {
	t.Helper()
	var out []string
	for _, p := range abs {
		r, err := filepath.Rel(root, p)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, filepath.ToSlash(r))
	}
	slices.Sort(out)
	return out
}

// rpt show on the root commit lists its files (RVW 427).
func TestDiffedFilesShowRootCommit(t *testing.T) {
	root := newRptRepo(t, map[string]string{"a.go": "package a\n", "café.go": "package a\n"})
	got, err := diffedFiles(root, nil, true, false, false)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"a.go", "café.go"}; !slices.Equal(rels(t, root, got), want) {
		t.Errorf("show HEAD = %q, want %q", rels(t, root, got), want)
	}
}

// rpt diff -a in a repo with no commit lists staged and untracked files
// rather than failing on the missing HEAD (RVW 961).
func TestDiffedFilesUnbornHead(t *testing.T) {
	root := newRptRepo(t, nil)
	writeTree(t, root, map[string]string{"staged.go": "x\n", "untracked.go": "x\n"})
	rptGit(t, root, "add", "staged.go")
	got, err := diffedFiles(root, nil, false, false, true)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"staged.go", "untracked.go"}; !slices.Equal(rels(t, root, got), want) {
		t.Errorf("diff -a = %q, want %q", rels(t, root, got), want)
	}
}

// A path git quotes under core.quotePath keeps its real name in the diff
// listing (RVW 211).
func TestDiffedFilesQuotedPath(t *testing.T) {
	root := newRptRepo(t, map[string]string{"café.go": "package a\n"})
	writeTree(t, root, map[string]string{"café.go": "package b\n"})
	got, err := diffedFiles(root, nil, false, false, false)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"café.go"}; !slices.Equal(rels(t, root, got), want) {
		t.Errorf("diff = %q, want %q", rels(t, root, got), want)
	}
}

// The scan/ls file list keeps quoted paths' real names, lists a conflicted
// path once, and leaves out tracked paths missing from the working tree and
// paths that aren't regular files (RVW 211, 149, 507, 455, 872).
func TestGitFilesUnder(t *testing.T) {
	root := newRptRepo(t, map[string]string{
		"café.go": "package a\n", "conflict.go": "base\n", "deleted.go": "package a\n",
	})
	rptGit(t, root, "checkout", "-q", "-b", "other")
	writeTree(t, root, map[string]string{"conflict.go": "other\n"})
	rptGit(t, root, "commit", "-q", "--no-verify", "-am", "other")
	rptGit(t, root, "checkout", "-q", "main")
	writeTree(t, root, map[string]string{"conflict.go": "main\n"})
	rptGit(t, root, "commit", "-q", "--no-verify", "-am", "main")
	// --no-ff overrides a merge.ff=only in the user's git config, which would
	// refuse the merge before it wrote any conflict stages.
	merge := exec.Command("git", "merge", "--no-ff", "other")
	merge.Dir = root
	merge.Env = append(gitenv.Strip(os.Environ()), "GIT_COMMITTER_NAME=T", "GIT_COMMITTER_EMAIL=t@t", "GIT_AUTHOR_NAME=T", "GIT_AUTHOR_EMAIL=t@t")
	_ = merge.Run() // conflicts, by design
	if out, err := exec.Command("git", "-C", root, "ls-files", "-u").Output(); err != nil || len(out) == 0 {
		t.Fatalf("merge left no conflict stages (err %v)", err)
	}

	if err := os.Remove(filepath.Join(root, "deleted.go")); err != nil {
		t.Fatal(err)
	}
	fifo := filepath.Join(t.TempDir(), "fifo")
	if err := syscall.Mkfifo(fifo, 0o644); err != nil {
		t.Skip("mkfifo:", err)
	}
	if err := os.Symlink(fifo, filepath.Join(root, "stream.go")); err != nil {
		t.Fatal(err)
	}

	got, ok := newScanTargetCache().gitFilesUnder(root)
	if !ok {
		t.Fatal("gitFilesUnder: not a git repo")
	}
	if want := []string{"café.go", "conflict.go"}; !slices.Equal(rels(t, root, got), want) {
		t.Errorf("gitFilesUnder = %q, want %q", rels(t, root, got), want)
	}
}

// rpt's git calls pinned to a directory (gitCmd with a dir: the scan listing
// of a directory the user named) ignore an inherited GIT_COMMON_DIR, which
// would otherwise read objects from another repository. diffedFiles is not
// one of them: it keeps the caller's environment (decision D1, see
// TestDiffedFilesHonoursUserGitDirAndWorkTree).
func TestRptGitIgnoresInheritedCommonDir(t *testing.T) {
	root := newRptRepo(t, map[string]string{"a.go": "package a\n"})
	other := newRptRepo(t, map[string]string{"b.go": "package b\n"})
	t.Setenv("GIT_COMMON_DIR", filepath.Join(other, ".git"))

	out, err := gitCmd(root, "diff-tree", "--no-commit-id", "-r", "--root", "--name-only", "-z", "HEAD").Output()
	if err != nil {
		t.Fatal(err)
	}
	if got, want := gitls.Parse(out), []string{"a.go"}; !slices.Equal(got, want) {
		t.Errorf("diff-tree HEAD = %q, want %q", got, want)
	}
}

// A relative -config path still scopes files by its include globs, so a
// malformed annotation in scope is reported (RVW 417).
func TestCheckRelativeConfig(t *testing.T) {
	dir := t.TempDir()
	writeTree(t, dir, map[string]string{
		"revparrot.toml": "[revparrot]\ninclude = [\"src/**\"]\n",
		"src/a.go":       "package a\n// RPT malformed\n",
	})
	t.Chdir(dir)
	if got := cmdCheck([]string{"-config", "revparrot.toml", "-select", "rpt-syntax"}); got != 1 {
		t.Errorf("cmdCheck(-config revparrot.toml) = %d, want 1", got)
	}
}

// A well-formed annotation does not hide a malformed one on the same line
// (RVW 831).
func TestCheckValidAndMalformedOnOneLine(t *testing.T) {
	dir := t.TempDir()
	writeTree(t, dir, map[string]string{
		"a.go":    "package a\n\nvar x = 1 /* RPT fix(x): ok */ /* RPT malformed */\n",
		"good.go": "package a\n\nvar y = 1 /* RPT fix(x): ok */\n",
	})
	if got := cmdCheck([]string{"-select", "rpt-syntax", filepath.Join(dir, "a.go")}); got != 1 {
		t.Errorf("cmdCheck(a.go) = %d, want 1", got)
	}
	if got := cmdCheck([]string{"-select", "rpt-syntax", filepath.Join(dir, "good.go")}); got != 0 {
		t.Errorf("cmdCheck(good.go) = %d, want 0", got)
	}
}

// rpt check -select completes only the built-in check codes, which are all it
// accepts; other commands still offer the config's rule codes (RVW 753).
func TestSelectCompletionForCheckOffersBuiltinsOnly(t *testing.T) {
	codes := func() []string { return []string{"use-x", "rpt-syntax"} }
	got := generateCompletions(parseCompletionContext([]string{"check", "-select", ""}), codes)
	want := []string{"rpt-syntax", "rpt-unknown-scope", "rpt-type-mismatch"}
	if !slices.Equal(got, want) {
		t.Errorf("check -select completions = %q, want %q", got, want)
	}
	got = generateCompletions(parseCompletionContext([]string{"diff", "-select", "use"}), codes)
	if !slices.Equal(got, []string{"use-x"}) {
		t.Errorf("diff -select completions = %q, want [use-x]", got)
	}
}

// A relative -config path through a directory symlink still scopes files by
// its include globs (RVW 1797092724222).
func TestCheckRelativeConfigThroughSymlink(t *testing.T) {
	dir := t.TempDir()
	writeTree(t, dir, map[string]string{
		"revparrot.toml": "[revparrot]\ninclude = [\"src/**\"]\n",
		"src/a.go":       "package a\n// RPT malformed\n",
	})
	if err := os.Symlink(".", filepath.Join(dir, "alias")); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	if got := cmdCheck([]string{"-config", "alias/revparrot.toml", "-select", "rpt-syntax"}); got != 1 {
		t.Errorf("cmdCheck(-config alias/revparrot.toml) = %d, want 1", got)
	}
}

// rpt diff --cached reads the index the caller selected with GIT_INDEX_FILE,
// as a pre-commit hook for `git commit -a` does (RVW 1797092723926).
func TestDiffCachedHonoursCallerIndex(t *testing.T) {
	root := newRptRepo(t, map[string]string{"a.go": "package a\n"})
	writeTree(t, root, map[string]string{"b.go": "package a\n"})
	alt := filepath.Join(t.TempDir(), "alt-index")
	data, err := os.ReadFile(filepath.Join(root, ".git", "index"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(alt, data, 0o644); err != nil {
		t.Fatal(err)
	}
	add := exec.Command("git", "add", "b.go")
	add.Dir = root
	add.Env = append(gitenv.Strip(os.Environ()), "GIT_INDEX_FILE="+alt)
	if out, err := add.CombinedOutput(); err != nil {
		t.Fatalf("git add: %v\n%s", err, out)
	}
	t.Setenv("GIT_INDEX_FILE", alt)

	got, err := diffedFiles(root, nil, false, true, false)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"b.go"}; !slices.Equal(rels(t, root, got), want) {
		t.Errorf("diff --cached = %q, want %q", rels(t, root, got), want)
	}
}

// With GIT_DIR at repo A and GIT_WORK_TREE at checkout B (which has its own
// .git), rpt reads A's history over B's files, as git does, not B's own
// history (RVW 1797098284885). A relative GIT_DIR keeps naming the same
// repository after the listing's -C.
func TestDiffedFilesHonoursUserGitDirAndWorkTree(t *testing.T) {
	a := newRptRepo(t, map[string]string{"from_a.go": "package a\n"})
	b := newRptRepo(t, map[string]string{"from_b.go": "package b\n"})
	writeTree(t, b, map[string]string{"untracked_in_a.go": "package b\n"})

	for _, gitDir := range []string{filepath.Join(a, ".git"), "relative"} {
		t.Run(gitDir, func(t *testing.T) {
			if gitDir == "relative" {
				t.Chdir(a)
				gitDir = ".git"
			}
			t.Setenv("GIT_DIR", gitDir)
			t.Setenv("GIT_WORK_TREE", b)

			root, err := gitTopLevel()
			if err != nil {
				t.Fatal(err)
			}
			if root != b {
				t.Fatalf("gitTopLevel = %q, want %q", root, b)
			}
			got, err := diffedFiles(root, nil, true, false, false)
			if err != nil {
				t.Fatal(err)
			}
			if want := []string{"from_a.go"}; !slices.Equal(rels(t, root, got), want) {
				t.Errorf("show HEAD = %q, want %q (A's commit)", rels(t, root, got), want)
			}
		})
	}
}

// A config directory reached through a symlink (alias -> .) still scopes a
// path from history whose directory the checkout no longer has: the missing
// directory resolves through its deepest existing ancestor (RVW 1797098285191).
func TestRelToThroughSymlinkWithMissingDirectory(t *testing.T) {
	dir := t.TempDir()
	if r, err := filepath.EvalSymlinks(dir); err == nil {
		dir = r
	}
	if err := os.Symlink(".", filepath.Join(dir, "alias")); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(dir, "alias")
	if got := relTo(alias, filepath.Join(dir, "src", "deep", "a.go")); got != "src/deep/a.go" {
		t.Errorf("relTo(alias, missing src/deep/a.go) = %q, want src/deep/a.go", got)
	}
	if got := relTo(alias, filepath.Join(dir, "a.go")); got != "a.go" {
		t.Errorf("relTo(alias, a.go) = %q, want a.go", got)
	}
}

// A path holding a newline prints quoted on one line, not as two entries
// (RVW 1797092725570).
func TestPrintRuleFileGroupsQuotesControlCharacters(t *testing.T) {
	groups := []ruleFileGroup{{
		rule:  rpconfig.Rule{Code: "x", Description: "d"},
		files: []string{"draft\n  review.go", "ok.go"},
	}}
	var buf bytes.Buffer
	printRuleFileGroups(&buf, groups, defaultViolationStyles(colorNever))
	want := "Rule: x\nFiles:\n  \"draft\\n  review.go\"\n  ok.go\nCheck: d\n"
	if buf.String() != want {
		t.Errorf("got %q, want %q", buf.String(), want)
	}
}

// With only GIT_WORK_TREE set, git uses the repository found from the current
// directory; diffedFiles lists that one's commit, not the work tree's own
// repository's (RVW 1797153439556).
func TestDiffedFilesHonoursWorkTreeWithoutGitDir(t *testing.T) {
	a := newRptRepo(t, map[string]string{"from_a.go": "package a\n"})
	b := newRptRepo(t, map[string]string{"from_b.go": "package b\n"})
	t.Chdir(a)
	t.Setenv("GIT_WORK_TREE", b)

	root, err := gitTopLevel()
	if err != nil {
		t.Fatal(err)
	}
	got, err := diffedFiles(root, nil, true, false, false)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"from_a.go"}; !slices.Equal(rels(t, root, got), want) {
		t.Errorf("show HEAD = %q, want %q (A's commit)", rels(t, root, got), want)
	}
}
