package tui

import (
	"fmt"
	"sort"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/mattduck/diffyduck/pkg/content"
	"github.com/mattduck/diffyduck/pkg/git"
	"github.com/mattduck/diffyduck/pkg/sidebyside"
)

// Benchmarks for the row cache on a synthetic large diff. Run them with:
//
//	go test ./internal/tui -run '^$' -bench 'Rows|Keys|Fold|Load' -benchmem
//
// The diff has benchFiles files and about 73k line pairs, which is one row
// per file with every file folded and about 80k rows with every hunk shown.
const (
	benchFiles     = 379
	benchHunks     = 5
	benchHunkPairs = 39
	benchHunkGap   = 60 // file lines from the start of one hunk to the next
	benchFileLines = benchHunks*benchHunkGap + 40
)

// benchFile returns one modified Go file: its diff and both full contents.
func benchFile(i int) (fp sidebyside.FilePair, oldText, newText string) {
	path := fmt.Sprintf("pkg/area%02d/file%03d.go", i%20, i)
	oldLines := make([]string, benchFileLines)
	newLines := make([]string, benchFileLines)
	for n := range oldLines {
		var line string
		switch n % 20 {
		case 0:
			line = fmt.Sprintf("func handler%d(ctx context.Context, id int) error {", n)
		case 18:
			line = "}"
		case 19:
			line = ""
		default:
			line = fmt.Sprintf("\tvalue%d := lookup(ctx, id, %q)", n, path)
		}
		oldLines[n], newLines[n] = line, line
	}
	fp = sidebyside.FilePair{OldPath: "a/" + path, NewPath: "b/" + path, Similarity: -1}
	for h := 0; h < benchHunks; h++ {
		start := h*benchHunkGap + 10
		for p := 0; p < benchHunkPairs; p++ {
			n := start + p
			oldType, newType := sidebyside.Context, sidebyside.Context
			if p >= 5 && p < benchHunkPairs-5 && n%20 != 18 && n%20 != 19 && n%20 != 0 {
				newLines[n] += " // changed"
				oldType, newType = sidebyside.Removed, sidebyside.Added
				fp.TotalAdded++
				fp.TotalRemoved++
			}
			fp.Pairs = append(fp.Pairs, sidebyside.LinePair{
				Old: sidebyside.Line{Num: n + 1, Content: oldLines[n], Type: oldType},
				New: sidebyside.Line{Num: n + 1, Content: newLines[n], Type: newType},
			})
		}
	}
	return fp, strings.Join(oldLines, "\n") + "\n", strings.Join(newLines, "\n") + "\n"
}

// benchModel returns a sized model over the synthetic diff, at the given fold
// level, with the command its first window size returned (which loads the
// files when load is set).
func benchModel(tb testing.TB, level sidebyside.CommitFoldLevel, load bool) (Model, tea.Cmd) {
	tb.Helper()
	files := make([]sidebyside.FilePair, benchFiles)
	contents := make(map[string]string, 2*benchFiles)
	for i := range files {
		var oldText, newText string
		files[i], oldText, newText = benchFile(i)
		contents["base:"+files[i].OldPath[2:]] = oldText
		contents["head:"+files[i].NewPath[2:]] = newText
	}
	var opts []Option
	if load {
		mock := &git.MockGit{FileContents: contents}
		opts = append(opts, WithFetcher(content.NewFetcher(mock, content.ModeDiffRefs, "base", "head")))
	}
	m := New(files, opts...)
	m.clipboard = &MemoryClipboard{}
	nm, cmd := m.Update(tea.WindowSizeMsg{Width: 200, Height: 60})
	m = nm.(Model)
	m.setCommitsToLevel(0, len(m.commits), level)
	m.calculateTotalLines()
	return m, cmd
}

// benchLevels are the two layouts the plan measures: every file folded to its
// header, and every hunk shown.
var benchLevels = []struct {
	name  string
	level sidebyside.CommitFoldLevel
}{
	{"folded", sidebyside.CommitFileHeaders},
	{"hunks", sidebyside.CommitFileHunks},
}

// benchPress sends one key and draws the result, as Bubble Tea does.
func benchPress(tb testing.TB, m Model, key string) Model {
	tb.Helper()
	nm, _ := m.Update(keyMsg(tb, key))
	m = nm.(Model)
	_ = m.View()
	return m
}

func BenchmarkBuildRows(b *testing.B) {
	for _, l := range benchLevels {
		b.Run(l.name, func(b *testing.B) {
			m, _ := benchModel(b, l.level, false)
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				m.rebuildRowsCache()
			}
			b.ReportMetric(float64(m.w().totalLines), "rows")
		})
	}
}

// BenchmarkKeys times j with View: on a valid cache, after the cache was made
// invalid, and after r (only the j is timed there).
func BenchmarkKeys(b *testing.B) {
	for _, l := range benchLevels {
		b.Run("j_valid/"+l.name, func(b *testing.B) {
			m, _ := benchModel(b, l.level, false)
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				m = benchPress(b, m, "j")
			}
		})
		b.Run("j_invalid/"+l.name, func(b *testing.B) {
			m, _ := benchModel(b, l.level, false)
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				m.invalidateAllRowCaches()
				m = benchPress(b, m, "j")
			}
		})
		b.Run("r/"+l.name, func(b *testing.B) {
			m, _ := benchModel(b, l.level, false)
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				m = benchPress(b, m, "r")
			}
		})
		b.Run("j_after_r/"+l.name, func(b *testing.B) {
			m, _ := benchModel(b, l.level, false)
			m = benchPress(b, m, "r")
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				m = benchPress(b, m, "j")
			}
		})
		b.Run("fold_file/"+l.name, func(b *testing.B) {
			m, _ := benchModel(b, l.level, false)
			if !m.isOnFileHeader() {
				b.Fatal("the cursor does not start on the first file")
			}
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				m = benchPress(b, m, "tab")
			}
		})
	}
}

// BenchmarkFoldAll times Shift-Tab with View when no file is loaded: from file
// headers to structure, and on to hunks. Use -benchtime 3x.
func BenchmarkFoldAll(b *testing.B) {
	for _, l := range []struct {
		name string
		from sidebyside.CommitFoldLevel
	}{
		{"to_structure", sidebyside.CommitFileHeaders},
		{"to_hunks", sidebyside.CommitFileStructure},
	} {
		b.Run(l.name, func(b *testing.B) {
			for i := 0; i < b.N; i++ {
				b.StopTimer()
				m, _ := benchModel(b, l.from, true)
				b.StartTimer()
				benchPress(b, m, "shift+tab")
			}
		})
	}
}

// BenchmarkLoadKeyLatency loads every file (fetch, parse, highlight) while j
// is pressed every 50ms, handling one message at a time from an unbuffered
// channel as Bubble Tea does. It reports how long a press waits until its
// frame is drawn, and how long the whole load takes. Use -benchtime 1x.
func BenchmarkLoadKeyLatency(b *testing.B) {
	for _, l := range benchLevels {
		b.Run(l.name, func(b *testing.B) {
			var lat []time.Duration
			for i := 0; i < b.N; i++ {
				b.StopTimer()
				m, cmd := benchModel(b, l.level, true)
				b.StartTimer()
				lat = append(lat, benchLoad(b, m, cmd)...)
			}
			sort.Slice(lat, func(i, j int) bool { return lat[i] < lat[j] })
			ms := func(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }
			b.ReportMetric(ms(lat[len(lat)/2]), "p50-ms")
			b.ReportMetric(ms(lat[len(lat)*9/10]), "p90-ms")
			b.ReportMetric(ms(lat[len(lat)-1]), "max-ms")
			b.ReportMetric(float64(len(lat)), "presses")
		})
	}
}

// benchLoad runs cmd and everything it leads to, and returns the latency of
// each key pressed meanwhile.
func benchLoad(b *testing.B, m Model, cmd tea.Cmd) []time.Duration {
	type keyAt struct{ at time.Time }
	ch := make(chan any)
	stop := make(chan struct{})
	inflight := 0
	run := func(c tea.Cmd) {
		if c != nil {
			inflight++
			go func() { ch <- c() }()
		}
	}
	run(cmd)
	go func() {
		for {
			select {
			case <-stop:
				return
			case <-time.After(50 * time.Millisecond):
			}
			select {
			case ch <- keyAt{time.Now()}:
			case <-stop:
				return
			}
		}
	}()
	var lat []time.Duration
	loaded := 0
	for inflight > 0 {
		msg := <-ch
		if k, ok := msg.(keyAt); ok {
			// time.Now is taken before the send blocks, so the wait for
			// earlier messages counts.
			m = benchPress(b, m, "j")
			lat = append(lat, time.Since(k.at))
			continue
		}
		inflight--
		switch msg := msg.(type) {
		case nil:
			continue
		case tea.BatchMsg:
			for _, c := range msg {
				run(c)
			}
			continue
		case HighlightReadyMsg:
			loaded++
		}
		nm, c := m.Update(msg)
		m = nm.(Model)
		_ = m.View()
		run(c)
	}
	close(stop)
	if loaded != benchFiles {
		b.Fatalf("loaded %d files, want %d", loaded, benchFiles)
	}
	return lat
}
