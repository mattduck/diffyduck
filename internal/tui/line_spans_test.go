package tui

import (
	"fmt"
	"strings"
	"testing"

	"github.com/mattduck/diffyduck/pkg/highlight"
	"github.com/mattduck/diffyduck/pkg/sidebyside"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// slowLineSpans finds a line's spans by reading the content and every span from
// the start, as a reference for getLineSpans.
func slowLineSpans(content []string, spans []highlight.Span, lineNum int) []highlight.Span {
	start := 0
	for _, line := range content[:lineNum-1] {
		start += len(line) + 1
	}
	end := start + len(content[lineNum-1])
	var out []highlight.Span
	for _, s := range spans {
		if s.End > start && s.Start < end {
			out = append(out, highlight.Span{Start: max(s.Start, start) - start, End: min(s.End, end) - start, Category: s.Category})
		}
	}
	return out
}

func TestGetLineSpans_EveryLine(t *testing.T) {
	code := "package main\n\n/* one\n\ttwo\n\n three */\nfunc f(a int) string {\n\tx := `raw\nstill raw\n`\n\treturn x + \"é世\" // \x01 done\n}"
	contents := map[string]string{
		"plain":            code,
		"final newline":    code + "\n",
		"two at the end":   code + "\n\n",
		"CRLF":             strings.ReplaceAll(code, "\n", "\r\n"),
		"one line":         "package main",
		"one empty line":   "",
		"starts with none": "\n\n" + code,
	}
	for name, text := range contents {
		t.Run(name, func(t *testing.T) {
			newLines := strings.Split(text, "\n")
			oldLines := append([]string{"// only in the old side"}, newLines...)
			m := New([]sidebyside.FilePair{{OldPath: "a/x.go", NewPath: "b/x.go", OldContent: oldLines, NewContent: newLines}})
			defer m.highlighter.Close()
			m.highlightFileSync(0)
			fh := m.highlightSpans[0]
			require.NotEmpty(t, fh.OldSpans)
			require.Equal(t, text == "", len(fh.NewSpans) == 0, "new side has spans unless it is empty")
			for n := range newLines {
				assert.Equal(t, slowLineSpans(newLines, fh.NewSpans, n+1), m.getLineSpans(0, n+1, false), "new line %d", n+1)
			}
			for n := range oldLines {
				assert.Equal(t, slowLineSpans(oldLines, fh.OldSpans, n+1), m.getLineSpans(0, n+1, true), "old line %d", n+1)
			}
			for _, n := range []int{-1, 0, len(newLines) + 1, len(newLines) + 2} {
				assert.Nil(t, m.getLineSpans(0, n, false), "line %d", n)
			}
		})
	}
}

// BenchmarkLineSpans finds the spans of a line near the start and near the end
// of a long file, as drawing it does.
func BenchmarkLineSpans(b *testing.B) {
	const lines = 15000
	text := make([]string, lines)
	for i := range text {
		text[i] = fmt.Sprintf("\tvalue%d := lookup(ctx, id, %q)", i, "name")
	}
	m := New([]sidebyside.FilePair{{OldPath: "a/x.go", NewPath: "b/x.go", NewContent: text}})
	defer m.highlighter.Close()
	m.highlightFileSync(0)
	for _, line := range []int{10, lines - 10} {
		b.Run(fmt.Sprintf("line=%d", line), func(b *testing.B) {
			for i := 0; i < b.N; i++ {
				if len(m.getLineSpans(0, line, false)) == 0 {
					b.Fatal("no spans")
				}
			}
		})
	}
}
