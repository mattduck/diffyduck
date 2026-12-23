package highlight

import (
	"fmt"
	"strings"
	"sync"
	"testing"
)

// poolFile is one file for the tests that highlight many at once.
type poolFile struct {
	name    string
	content []byte
}

// poolFiles returns n files over several languages, no two alike. Most are
// Python, whose scanner keeps state.
func poolFiles(n int) []poolFile {
	files := make([]poolFile, n)
	for i := range files {
		var b strings.Builder
		name := fmt.Sprintf("file%d", i)
		for j := 0; j < 60+i%7*10; j++ {
			switch i % 6 {
			case 0:
				name = fmt.Sprintf("file%d.go", i)
				if j == 0 {
					b.WriteString("package main\n")
				}
				fmt.Fprintf(&b, "// F%d_%d returns a value.\nfunc F%d_%d(a, b int) string {\n\tif a > %d {\n\t\treturn fmt.Sprintf(\"%%d\", b)\n\t}\n\treturn `raw`\n}\n\n", i, j, i, j, j)
			case 1:
				name = fmt.Sprintf("file%d.md", i)
				fmt.Fprintf(&b, "# Heading %d %d\n\nSome *text* with `code`.\n\n- item\n  - nested\n\n```go\nx := %d\n```\n\n", i, j, j)
			case 2:
				name = fmt.Sprintf("file%d.yaml", i)
				fmt.Fprintf(&b, "key_%d_%d:\n  - name: \"value\"\n    count: %d\n    text: |\n      block %d\n", i, j, j, i)
			default:
				name = fmt.Sprintf("file%d.py", i)
				fmt.Fprintf(&b, "class C%d_%d(Base):\n    \"\"\"Doc %d.\"\"\"\n\n    @property\n    def method(self, x: int = %d) -> str:\n        if x:\n            return f\"{x!r} and {self.y + %d}\"\n        return None  # done\n\n", i, j, j, j, i)
			}
		}
		files[i] = poolFile{name: name, content: []byte(b.String())}
	}
	return files
}

// BenchmarkHighlightMany highlights 200 files from 8 goroutines at once, as
// the loads of a large diff do.
func BenchmarkHighlightMany(b *testing.B) {
	files := poolFiles(200)
	h := New()
	defer h.Close()
	b.ResetTimer()
	for n := 0; n < b.N; n++ {
		work := make(chan poolFile)
		var wg sync.WaitGroup
		for w := 0; w < 8; w++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for f := range work {
					if spans, _, _ := h.HighlightWithStructure(f.name, f.content); len(spans) == 0 {
						b.Errorf("%s: no spans", f.name)
					}
				}
			}()
		}
		for _, f := range files {
			work <- f
		}
		close(work)
		wg.Wait()
	}
}
