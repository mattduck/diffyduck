package ticketdb

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mattduck/diffyduck/pkg/gitenv"
)

func envTestComment() *Comment {
	now := time.Now()
	return &Comment{Text: "test", File: "foo.go", Line: 1, Created: now, Updated: now, Context: LineContext{Line: "a"}}
}

// An inherited GIT_COMMON_DIR must not redirect a store pinned to a
// directory: git takes the object store from it, so the comment blobs would
// land in the other repository and the ref here would point at objects this
// repository doesn't have.
func TestStoreWithDirIgnoresInheritedCommonDir(t *testing.T) {
	other := setupTestRepo(t)
	dir := setupTestRepo(t)

	t.Setenv("GIT_COMMON_DIR", filepath.Join(other, ".git"))
	if _, err := NewStore(dir).WriteComment(envTestComment()); err != nil {
		t.Fatalf("WriteComment: %v", err)
	}
	os.Unsetenv("GIT_COMMON_DIR")

	idx, err := NewStore(dir).ReadIndex()
	if err != nil {
		t.Fatalf("comments written under GIT_COMMON_DIR are unreadable in their own repo: %v", err)
	}
	if len(idx.All()) != 1 {
		t.Fatalf("entries = %d, want 1", len(idx.All()))
	}
}

// A store with no dir must honour GIT_DIR/GIT_WORK_TREE as pkg/git does, so
// `tdb add --commit HEAD` resolves the commit and writes the comment in the
// same repository.
func TestStoreWithoutDirHonoursGitDir(t *testing.T) {
	cwdRepo := setupTestRepo(t)
	target := setupTestRepo(t)
	t.Chdir(cwdRepo)
	// The store inherits the environment here, so clear any other inherited
	// repo override (e.g. GIT_OBJECT_DIRECTORY) that would send the fixture's
	// writes to a real repository.
	for _, v := range gitenv.RepoVars {
		if _, ok := os.LookupEnv(v); ok {
			t.Setenv(v, "")
			os.Unsetenv(v)
		}
	}
	t.Setenv("GIT_DIR", filepath.Join(target, ".git"))
	t.Setenv("GIT_WORK_TREE", target)

	if _, err := NewStore("").WriteComment(envTestComment()); err != nil {
		t.Fatalf("WriteComment: %v", err)
	}
	os.Unsetenv("GIT_DIR")
	os.Unsetenv("GIT_WORK_TREE")

	for name, repo := range map[string]string{"GIT_DIR repo": target, "cwd repo": cwdRepo} {
		idx, err := NewStore(repo).ReadIndex()
		if err != nil {
			t.Fatal(err)
		}
		want := 0
		if repo == target {
			want = 1
		}
		if got := len(idx.All()); got != want {
			t.Errorf("%s has %d comments, want %d", name, got, want)
		}
	}
}
