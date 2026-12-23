package git

import (
	"fmt"
	"io"
	"strings"
	"testing"
)

// BenchmarkFileContent reads 200 files, both sides of a commit, one after
// another as the loads of a large diff do. Run it with:
//
//	go test ./pkg/git -run '^$' -bench FileContent
func BenchmarkFileContent(b *testing.B) {
	const files = 200
	dir := b.TempDir()
	runGit(b, dir, "init", "-q", "-b", "master")
	runGit(b, dir, "config", "user.email", "test@test.com")
	runGit(b, dir, "config", "user.name", "Test")
	for _, side := range []string{"old", "new"} {
		for i := 0; i < files; i++ {
			writeFile(b, dir, fmt.Sprintf("file%03d.txt", i), strings.Repeat(fmt.Sprintf("%s line of file %d\n", side, i), 400))
		}
		runGit(b, dir, "add", ".")
		runGit(b, dir, "commit", "-q", "-m", side)
	}
	b.ResetTimer()
	for n := 0; n < b.N; n++ {
		g := NewWithDir(dir)
		for i := 0; i < files; i++ {
			for _, ref := range []string{"HEAD^", "HEAD"} {
				r, cleanup, err := g.GetFileContentReader(ref, fmt.Sprintf("file%03d.txt", i))
				if err != nil {
					b.Fatal(err)
				}
				if _, err := io.Copy(io.Discard, r); err != nil {
					b.Fatal(err)
				}
				r.Close()
				if err := cleanup(false); err != nil {
					b.Fatal(err)
				}
			}
		}
		g.Close()
	}
}
