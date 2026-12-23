package git

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// An inherited GIT_LITERAL_PATHSPECS=1 doesn't turn LiteralPathspecs into
// filenames that don't exist (RVW 1797153374174).
func TestRealGit_LiteralPathspecsUnderLiteralEnv(t *testing.T) {
	dir := initRepo(t)
	commitFile(t, dir, "a.go", "a\n", "A")
	writeFile(t, dir, "a.go", "a\nb\n")
	t.Setenv("GIT_LITERAL_PATHSPECS", "1")

	out, err := NewWithDir(dir).Diff(append([]string{"HEAD", "--"}, LiteralPathspecs([]string{"a.go"})...)...)
	require.NoError(t, err)
	assert.Contains(t, out, "+b")
}

// In a sparse checkout, an untracked file outside the cone doesn't abort
// DiffWithUntracked (RVW 1797153373624).
func TestRealGit_DiffWithUntracked_SparseCheckout(t *testing.T) {
	dir := initRepo(t)
	for _, d := range []string{"src", "scratch"} {
		require.NoError(t, os.Mkdir(filepath.Join(dir, d), 0o755))
	}
	commitFile(t, dir, "src/a.go", "a\n", "src")
	commitFile(t, dir, "scratch/x.go", "x\n", "scratch")
	runGit(t, dir, "sparse-checkout", "set", "src")
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "scratch"), 0o755))
	writeFile(t, dir, "scratch/new.go", "n\n")
	writeFile(t, dir, "src/a.go", "a\nb\n")

	out, err := diffAll(NewWithDir(dir), "HEAD", "--", "src/")
	require.NoError(t, err)
	assert.Contains(t, out, "src/a.go")
	assert.NotContains(t, out, "scratch/new.go")

	// With no pathspec the file outside the cone, and a repository there,
	// reach the temporary index.
	nested := filepath.Join(dir, "scratch", "nested")
	require.NoError(t, os.Mkdir(nested, 0o755))
	runGit(t, nested, "init", "-q")
	runGit(t, nested, "-c", "user.email=t@t.com", "-c", "user.name=T", "-c", "commit.gpgsign=false", "commit", "-q", "--allow-empty", "-m", "N")
	out, err = diffAll(NewWithDir(dir), "HEAD")
	require.NoError(t, err)
	assert.Contains(t, out, "+++ b/scratch/new.go")
	assert.Contains(t, out, "+++ b/scratch/nested")
}

// A GIT_INDEX_FILE whose name ends in a space is still the index seeded into
// a snapshot (RVW 1797153374544).
func TestRealGit_SeedIndexKeepsTrailingSpace(t *testing.T) {
	dir := initRepo(t)
	commitFile(t, dir, "a.go", "a\n", "A")
	idx := filepath.Join(dir, "alt index ")
	runGit(t, dir, "read-tree", "--index-output="+idx, "HEAD")
	want, err := os.ReadFile(idx)
	require.NoError(t, err)
	t.Chdir(dir)
	t.Setenv("GIT_INDEX_FILE", idx)

	dst := filepath.Join(t.TempDir(), "index")
	_, err = (&RealGit{}).seedIndex(dst)
	require.NoError(t, err)
	got, err := os.ReadFile(dst)
	require.NoError(t, err)
	assert.Equal(t, want, got)
}
