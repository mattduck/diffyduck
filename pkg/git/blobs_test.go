package git

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mattduck/diffyduck/pkg/gitcat"
)

// showContent is how file content was read before the batch process: one git
// show each.
func showContent(g *RealGit, ref, path string) (string, error) {
	out, err := g.command("show", ref+":"+path).Output()
	return string(out), err
}

// contentRepo returns a repo with one of each kind of path. Its commit, index
// and working tree all differ.
func contentRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	runGit(t, dir, "init", "-q", "-b", "master")
	runGit(t, dir, "config", "user.email", "test@test.com")
	runGit(t, dir, "config", "user.name", "Test")
	runGit(t, dir, "config", "diff.upper.textconv", "tr a-z A-Z <")
	runGit(t, dir, "config", "filter.rot.smudge", "tr a-m n-z")
	runGit(t, dir, "config", "filter.rot.clean", "tr n-z a-m")

	writeFile(t, dir, ".gitattributes", "*.conv diff=upper\n*.rot filter=rot\n*.crlf text eol=crlf\n")
	writeFile(t, dir, "plain.txt", "committed\n")
	writeFile(t, dir, "no newline", "text")
	writeFile(t, dir, "empty", "")
	writeFile(t, dir, "a b  c.txt", "spaces\n")
	writeFile(t, dir, "ends missing", "named like a reply\n")
	writeFile(t, dir, "héllo.txt", "not ASCII\n")
	writeFile(t, dir, "new\nline.txt", "newline in the name\n")
	writeFile(t, dir, "cr.txt", "without the return\n")
	writeFile(t, dir, "cr.txt\r", "with the return\n")
	writeFile(t, dir, "bin", "a\x00b\nmissing\n\x00")
	writeFile(t, dir, "x.conv", "textconv\n")
	writeFile(t, dir, "x.rot", "nopq\n")
	writeFile(t, dir, "x.crlf", "one\r\ntwo\r\n")
	writeFile(t, dir, "large", strings.Repeat("0123456789abcde\n", (maxBatchBlob/16)+1))
	require.NoError(t, os.Mkdir(filepath.Join(dir, "sub"), 0755))
	writeFile(t, dir, "sub/file.txt", "in a directory\n")
	require.NoError(t, os.Symlink("sub/file.txt", filepath.Join(dir, "link")))
	require.NoError(t, os.Symlink("nowhere", filepath.Join(dir, "broken")))
	runGit(t, dir, "add", ".")
	// A submodule whose commit this repo doesn't have.
	runGit(t, dir, "update-index", "--add", "--cacheinfo", "160000,1234567890123456789012345678901234567890,module")
	runGit(t, dir, "commit", "-q", "-m", "one")

	writeFile(t, dir, "plain.txt", "staged\n")
	writeFile(t, dir, "added.txt", "only staged\n")
	runGit(t, dir, "add", "plain.txt", "added.txt")
	writeFile(t, dir, "plain.txt", "working tree\n")
	writeFile(t, dir, "intent.txt", "not staged yet\n")
	runGit(t, dir, "add", "-N", "intent.txt")
	return dir
}

func TestGetFileContent_SameAsShow(t *testing.T) {
	dir := contentRepo(t)
	g := NewWithDir(dir)
	defer g.Close()

	batched := 0
	for _, ref := range []string{"HEAD", "", "master", "HEAD^", "nosuchref"} {
		for _, path := range []string{
			".gitattributes", "plain.txt", "no newline", "empty", "a b  c.txt", "ends missing",
			"héllo.txt", "new\nline.txt", "cr.txt", "cr.txt\r", "bin", "x.conv", "x.rot", "x.crlf",
			"large", "sub/file.txt", "link", "broken", "added.txt", "intent.txt",
			"sub", "module", "nosuchfile", "./plain.txt",
		} {
			name := fmt.Sprintf("%q:%q", ref, path)
			want, wantErr := showContent(g, ref, path)
			if _, ok := g.readBlob(ref, path); ok {
				batched++
			}

			got, err := g.GetFileContent(ref, path)
			assert.Equal(t, wantErr == nil, err == nil, name)
			assert.Equal(t, want, got, name)

			r, cleanup, err := g.GetFileContentReader(ref, path)
			require.NoError(t, err, name)
			data, err := io.ReadAll(r)
			require.NoError(t, err, name)
			r.Close()
			assert.Equal(t, wantErr == nil, cleanup(false) == nil, name)
			assert.Equal(t, want, string(data), name)
		}
	}
	// Per ref: 17 files, less the two with a line ending in their name and
	// the large one, plus those only in the index.
	assert.Greater(t, batched, 40, "the batch process answers for ordinary files")

	_, err := g.GetFileContent("HEAD", "nosuchfile")
	assert.ErrorContains(t, err, "does not exist", "git show's own error")
}

func TestGetFileContent_SeesChanges(t *testing.T) {
	dir := contentRepo(t)
	g := NewWithDir(dir)
	defer g.Close()
	read := func(ref string) string {
		t.Helper()
		content, err := g.GetFileContent(ref, "plain.txt")
		require.NoError(t, err)
		return content
	}
	assert.Equal(t, "committed\n", read("HEAD"))
	assert.Equal(t, "staged\n", read(""))

	// Same length, so only the index file's identity and time differ.
	for _, text := range []string{"chang1\n", "chang2\n", "chang3\n"} {
		writeFile(t, dir, "plain.txt", text)
		runGit(t, dir, "add", "plain.txt")
		assert.Equal(t, text, read(""))
		assert.Equal(t, "committed\n", read("HEAD"))
	}

	runGit(t, dir, "commit", "-q", "-m", "two")
	assert.Equal(t, "chang3\n", read("HEAD"))
	assert.Equal(t, "committed\n", read("HEAD^"))
	runGit(t, dir, "gc", "-q", "--prune=now")
	assert.Equal(t, "chang3\n", read("HEAD"))
	assert.Equal(t, "chang3\n", read(""))
}

func TestGetFileContent_Concurrent(t *testing.T) {
	dir := contentRepo(t)
	const files = 60
	for i := 0; i < files; i++ {
		writeFile(t, dir, fmt.Sprintf("many%d", i), strings.Repeat(fmt.Sprintf("file %d\n", i), i*50+1))
	}
	runGit(t, dir, "add", ".")
	runGit(t, dir, "commit", "-q", "-m", "many")
	g := NewWithDir(dir)
	defer g.Close()

	var wg sync.WaitGroup
	for i := 0; i < files*3; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ref := []string{"HEAD", "", "master"}[i/files]
			n := i % files
			got, err := g.GetFileContent(ref, fmt.Sprintf("many%d", n))
			assert.NoError(t, err)
			assert.Equal(t, strings.Repeat(fmt.Sprintf("file %d\n", n), n*50+1), got)
			if n%20 == 0 {
				_, err = g.GetFileContent(ref, "nosuchfile")
				assert.Error(t, err)
				g.Close() // under the other reads, which start it again
			}
		}()
	}
	wg.Wait()
}

func TestGetFileContent_ProcessEnds(t *testing.T) {
	g := NewWithDir(contentRepo(t))
	g.blobs.idleTime = time.Hour // only this test stops it
	read := func() *gitcat.Process {
		t.Helper()
		content, err := g.GetFileContent("HEAD", "plain.txt")
		require.NoError(t, err)
		require.Equal(t, "committed\n", content)
		return g.blobs.proc
	}
	first := read()
	require.NotNil(t, first)
	assert.Same(t, first, read(), "one process for both reads")

	first.Kill() // as Ctrl-C in an editor run from dfd could
	assert.NotSame(t, first, read(), "a dead process doesn't fail the read")

	g.blobs.stopIfIdle()
	assert.NotNil(t, read(), "still in use")
	g.blobs.lastUse = time.Now().Add(-time.Hour)
	g.blobs.stopIfIdle()
	assert.Nil(t, g.blobs.proc, "stopped once idle")

	assert.NotNil(t, read())
	g.Close()
	assert.Nil(t, g.blobs.proc)
	g.Close()
	New().Close()
}

// Both ways to read content use the process, not only readBlob.
func TestGetFileContent_BothUseTheProcess(t *testing.T) {
	g := NewWithDir(contentRepo(t))
	g.blobs.idleTime = time.Hour
	defer g.Close()

	_, err := g.GetFileContent("HEAD", "plain.txt")
	require.NoError(t, err)
	assert.NotNil(t, g.blobs.proc)

	g.Close()
	require.Nil(t, g.blobs.proc)
	r, cleanup, err := g.GetFileContentReader("HEAD", "plain.txt")
	require.NoError(t, err)
	r.Close()
	require.NoError(t, cleanup(false))
	assert.NotNil(t, g.blobs.proc)
}

// TestGetFileContent_StuckRead has one read wait for a process that never
// answers, as git does while it downloads an object. The shell's child holds
// the pipe open after the shell is killed, as git's fetch would.
func TestGetFileContent_StuckRead(t *testing.T) {
	g := NewWithDir(contentRepo(t))
	g.blobs.idleTime = time.Hour
	stuck, err := gitcat.Start(exec.Command("sh", "-c", "sleep 30; :"))
	require.NoError(t, err)
	g.blobs.proc = stuck

	read := func() chan string {
		done := make(chan string, 1)
		go func() {
			content, _ := g.GetFileContent("HEAD", "plain.txt")
			done <- content
		}()
		return done
	}
	wait := func(done chan string, what string) {
		t.Helper()
		select {
		case content := <-done:
			assert.Equal(t, "committed\n", content, what)
		case <-time.After(10 * time.Second):
			t.Fatal(what)
		}
	}

	first := read()
	require.Eventually(t, func() bool {
		if g.blobs.takeTurn(0) {
			g.blobs.endTurn()
			return false
		}
		return true
	}, 10*time.Second, time.Millisecond)
	wait(read(), "another read doesn't wait for it")
	assert.Empty(t, first)

	closed := make(chan string, 1)
	go func() {
		g.Close()
		closed <- "committed\n"
	}()
	wait(closed, "nor does Close")
	wait(first, "Close ends the stuck read, which asks git show")
	assert.Nil(t, g.blobs.proc)
}

// git reads the replacement refs once per process.
func TestGetFileContent_CloseSeesReplacements(t *testing.T) {
	dir := contentRepo(t)
	g := NewWithDir(dir)
	defer g.Close()
	_, err := g.GetFileContent("HEAD", "plain.txt")
	require.NoError(t, err)
	runGit(t, dir, "replace", "HEAD:plain.txt", "HEAD:sub/file.txt")
	g.Close()
	content, err := g.GetFileContent("HEAD", "plain.txt")
	require.NoError(t, err)
	assert.Equal(t, "in a directory\n", content)
}
