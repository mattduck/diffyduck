package ticketcli

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mattduck/diffyduck/pkg/git"
	"github.com/mattduck/diffyduck/pkg/gitenv"
	"github.com/mattduck/diffyduck/pkg/ticketdb"
)

// setupCwdRepo creates a git repository, makes it the working directory, and
// clears inherited repo-location variables: the commands under test use
// ticketdb.NewStore("") and git.New(), which run in the cwd and inherit the
// environment, so a GIT_DIR from a hook would otherwise reach a real repo.
func setupCwdRepo(t *testing.T) string {
	t.Helper()
	for _, v := range gitenv.RepoVars {
		if _, ok := os.LookupEnv(v); ok {
			t.Setenv(v, "")
			os.Unsetenv(v)
		}
	}
	dir := t.TempDir()
	cliGit(t, dir, "init", "-q")
	t.Chdir(dir)
	return dir
}

func cliGit(t *testing.T, dir string, args ...string) {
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

func seedComment(t *testing.T, dir string) string {
	t.Helper()
	now := time.Now()
	id, err := ticketdb.NewStore(dir).WriteComment(&ticketdb.Comment{
		Text: "original", File: "a.go", Line: 1, Created: now, Updated: now,
		Status: ticketdb.StatusInProgress, Context: ticketdb.LineContext{Line: "x"},
	})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func stubEditor(t *testing.T, fn func(path string) error) {
	t.Helper()
	prev := runEditor
	runEditor = fn
	t.Cleanup(func() { runEditor = prev })
}

// An editor that saves an empty buffer must not wipe the comment.
func TestRunCommentEditEmptyBufferLeavesCommentUnchanged(t *testing.T) {
	dir := setupCwdRepo(t)
	id := seedComment(t, dir)
	stubEditor(t, func(path string) error { return os.WriteFile(path, nil, 0644) })

	if err := runCommentEdit(id, nil); err == nil {
		t.Fatal("runCommentEdit accepted an empty buffer")
	}
	c, err := ticketdb.NewStore(dir).ReadComment(id)
	if err != nil {
		t.Fatal(err)
	}
	if c.Text != "original" || c.File != "a.go" {
		t.Errorf("comment changed to text %q file %q", c.Text, c.File)
	}
}

// A resolve made while the editor is open must survive the editor's save.
func TestRunCommentEditStaleBufferIsNotSaved(t *testing.T) {
	dir := setupCwdRepo(t)
	id := seedComment(t, dir)
	var kept string
	stubEditor(t, func(path string) error {
		kept = path
		if _, err := ticketdb.NewStore(dir).UpdateComment(id, func(c *ticketdb.Comment) error {
			c.SetResolved(true)
			return nil
		}); err != nil {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(path, []byte(strings.Replace(string(data), "#| original", "#| edited", 1)), 0644)
	})

	err := runCommentEdit(id, nil)
	if err == nil {
		t.Fatal("runCommentEdit saved a buffer opened before a concurrent resolve")
	}
	defer os.Remove(kept)
	if !strings.Contains(err.Error(), kept) {
		t.Errorf("error %q does not name the kept buffer %s", err, kept)
	}
	if _, statErr := os.Stat(kept); statErr != nil {
		t.Errorf("rejected buffer was removed: %v", statErr)
	}
	c, _ := ticketdb.NewStore(dir).ReadComment(id)
	if !c.Resolved || c.Text != "original" {
		t.Errorf("stored comment: resolved %v text %q, want the resolve kept", c.Resolved, c.Text)
	}
}

// Resolving an in-progress entry must not leave its status in progress.
func TestRunCommentResolveReconcilesStatus(t *testing.T) {
	dir := setupCwdRepo(t)
	id := seedComment(t, dir)
	resolved := true
	if err := runCommentEdit(id, &resolved); err != nil {
		t.Fatal(err)
	}
	c, _ := ticketdb.NewStore(dir).ReadComment(id)
	if !c.Resolved || c.EffectiveStatus() != ticketdb.StatusClosed {
		t.Errorf("resolved %v status %q, want resolved and closed", c.Resolved, c.EffectiveStatus())
	}
}

// With --commit, the path names the file at that commit: it must not be
// resolved against a checkout where it is now deleted or a symlink.
func TestNormalizeFilePathAtCommit(t *testing.T) {
	dir := setupCwdRepo(t)
	for _, f := range []string{"gone.go", "link.go", "other.go"} {
		if err := os.WriteFile(filepath.Join(dir, f), []byte(f+"\n"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	cliGit(t, dir, "add", ".")
	cliGit(t, dir, "commit", "-q", "--no-verify", "-m", "one")
	if err := os.Remove(filepath.Join(dir, "gone.go")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, "link.go")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("other.go", filepath.Join(dir, "link.go")); err != nil {
		t.Fatal(err)
	}

	g := git.New()
	for _, path := range []string{"gone.go", "link.go", filepath.Join(dir, "gone.go"), filepath.Join(dir, "link.go")} {
		rel, _, err := normalizeFilePathAtCommit(g, path)
		if err != nil {
			t.Errorf("%s: %v", path, err)
			continue
		}
		if want := filepath.Base(path); rel != want {
			t.Errorf("%s: got %q, want %q", path, rel, want)
		}
	}
	if _, _, err := normalizeFilePathAtCommit(g, filepath.Join(filepath.Dir(dir), "elsewhere.go")); err == nil {
		t.Error("a path outside the repository was accepted")
	}
}

// An absolute path that reaches the repository through a symlinked directory
// outside it is resolved only up to the repository: a symlink inside the
// repository is not followed, and directories since deleted keep their order.
func TestNormalizeFilePathAtCommitThroughAlias(t *testing.T) {
	dir := setupCwdRepo(t)
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "other"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("other", filepath.Join(dir, "old")); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(real, alias); err != nil {
		t.Fatal(err)
	}

	g := git.New()
	for path, want := range map[string]string{
		filepath.Join(alias, "old", "file.go"):               filepath.Join("old", "file.go"),
		filepath.Join(alias, "gone", "a", "b", "file.go"):    filepath.Join("gone", "a", "b", "file.go"),
		filepath.Join(alias, "other", "x", "y", "z", "f.go"): filepath.Join("other", "x", "y", "z", "f.go"),
	} {
		rel, _, err := normalizeFilePathAtCommit(g, path)
		if err != nil {
			t.Errorf("%s: %v", path, err)
			continue
		}
		if rel != want {
			t.Errorf("%s: got %q, want %q", path, rel, want)
		}
	}
}

// With --commit, a path naming a directory at that commit is refused rather
// than read as git's tree listing.
func TestRunCommentAddAtCommitRejectsDirectory(t *testing.T) {
	dir := setupCwdRepo(t)
	if err := os.MkdirAll(filepath.Join(dir, "pkg"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "pkg", "a.go"), []byte("a\n"), 0644); err != nil {
		t.Fatal(err)
	}
	cliGit(t, dir, "add", ".")
	cliGit(t, dir, "commit", "-q", "--no-verify", "-m", "one")
	if err := os.RemoveAll(filepath.Join(dir, "pkg")); err != nil {
		t.Fatal(err)
	}

	err := runCommentAdd(Options{AddTarget: "pkg:1", AddCommit: "HEAD", AddMessage: "note"})
	if err == nil || !strings.Contains(err.Error(), "not a file") {
		t.Fatalf("err = %v, want a not-a-file error", err)
	}
}

// seedTagged writes a standalone db entry with the given prefix and ticket.
func seedTagged(t *testing.T, dir, prefix, ticket string, created time.Time) {
	t.Helper()
	if _, err := ticketdb.NewStore(dir).WriteComment(&ticketdb.Comment{
		Text: "entry", Prefix: prefix, Ticket: ticket, Created: created, Updated: created,
	}); err != nil {
		t.Fatal(err)
	}
}

// The plain db listing and the merged/JSON listing must apply the same
// filters, so --exit-code gives the same answer on both (RVW 804).
func TestDBListingsHonourTicketAndExcludePrefix(t *testing.T) {
	dir := setupCwdRepo(t)
	seedTagged(t, dir, "RPT", "ABC-1", time.Now())

	for _, tc := range []struct {
		name string
		o    ListOptions
		want error // nil: filtered out; ErrExitCode: still listed
	}{
		{"ticket", ListOptions{Ticket: "ABC-2"}, nil},
		{"exclude-prefix", ListOptions{ExcludePrefixes: []string{"RPT"}}, nil},
		{"ticket-match", ListOptions{Ticket: "abc-1"}, ErrExitCode},
		{"exclude-other-prefix", ListOptions{ExcludePrefixes: []string{"XYZ"}}, ErrExitCode},
	} {
		for _, json := range []bool{false, true} {
			o := tc.o
			o.Store, o.AllBranches, o.ExitCode, o.JSON = StoreDB, true, true, json
			if err := runList(o); err != tc.want {
				t.Errorf("%s json=%v: got %v, want %v", tc.name, json, err, tc.want)
			}
		}
	}
	// The entry itself is listed when no filter excludes it.
	if err := runList(ListOptions{Store: StoreDB, AllBranches: true, ExitCode: true}); err != ErrExitCode {
		t.Errorf("unfiltered: got %v, want ErrExitCode", err)
	}
}

// An invalid --since is an error on every db listing path, not a silently
// absent filter (RVW 097).
func TestDBListingsRejectInvalidSince(t *testing.T) {
	dir := setupCwdRepo(t)
	seedTagged(t, dir, "", "", time.Now().Add(-1000*time.Hour))
	for _, o := range []ListOptions{
		{Store: StoreDB, AllBranches: true, Since: "1q"},
		{Store: StoreDB, AllBranches: true, Since: "1q", JSON: true},
		{Store: StoreDB, AllBranches: true, Since: "1q", Stats: true},
	} {
		err := runList(o)
		if err == nil || !strings.Contains(err.Error(), "--since") {
			t.Errorf("json=%v stats=%v: got %v, want an invalid --since error", o.JSON, o.Stats, err)
		}
	}
}

// A --since past time.Duration's range is refused rather than wrapping round
// to a much shorter cutoff.
func TestParseSinceDurationOverflow(t *testing.T) {
	if _, err := parseSinceDuration("586y"); err == nil || !strings.Contains(err.Error(), "too large") {
		t.Fatalf("586y: want a too-large error, got %v", err)
	}
	d, err := parseSinceDuration("290y")
	if err != nil || d != 290*365*24*time.Hour {
		t.Fatalf("290y: got %v, %v", d, err)
	}
	if _, err := newTicketFilter(ListOptions{Since: "586y"}, time.Now()); err == nil {
		t.Fatal("newTicketFilter accepted an overflowing --since")
	}
}
