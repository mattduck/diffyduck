package highlight

import (
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mattduck/diffyduck/pkg/structure"
)

type poolResult struct {
	spans     []Span
	structure *structure.Map
}

// TestHighlighter_ConcurrentMatchesSequential compares the results of many
// files at once with those of one file at a time, each by a highlighter that
// has done nothing else. The race detector can't see into tree-sitter's C
// code, so a parser shared by mistake shows only in the results.
func TestHighlighter_ConcurrentMatchesSequential(t *testing.T) {
	files := poolFiles(90)
	want := make([]poolResult, len(files))
	for i, f := range files {
		h := New()
		want[i].spans, want[i].structure, _ = h.HighlightWithStructure(f.name, f.content)
		h.Close()
		require.NotEmpty(t, want[i].spans, f.name)
	}

	h := New()
	defer h.Close()
	for round := 0; round < 3; round++ {
		got := make([]poolResult, len(files))
		var wg sync.WaitGroup
		for i, f := range files {
			wg.Add(1)
			go func() {
				defer wg.Done()
				switch (i + round) % 3 {
				case 0:
					got[i].spans, got[i].structure, _ = h.HighlightWithStructure(f.name, f.content)
				case 1:
					got[i].spans, got[i].structure, _ = h.HighlightWithStructureNow(f.name, f.content)
				default:
					got[i].spans, _ = h.Highlight(f.name, f.content)
					got[i].structure = h.ExtractStructure(f.name, f.content)
				}
			}()
		}
		wg.Wait()
		for i, f := range files {
			assert.Equal(t, want[i], got[i], f.name)
		}
	}
	assert.Empty(t, h.slots)
}

func TestMaxJobs_HalfTheCores(t *testing.T) {
	was := runtime.GOMAXPROCS(0)
	defer runtime.GOMAXPROCS(was)
	for cores, want := range map[int]int{1: 1, 2: 1, 3: 1, 4: 2, 8: 4} {
		runtime.GOMAXPROCS(cores)
		assert.Equal(t, want, MaxJobs(), "%d cores", cores)
		assert.Equal(t, want, cap(New().slots), "%d cores", cores)
	}
}

// fillSlots takes every place in h, as MaxJobs running jobs do, and returns a
// function that ends them.
func fillSlots(t *testing.T, h *Highlighter) (release func()) {
	t.Helper()
	for i := 0; i < cap(h.slots); i++ {
		require.True(t, h.begin(false))
	}
	return func() {
		for i := 0; i < cap(h.slots); i++ {
			h.end(false)
		}
	}
}

func isDone(done chan struct{}, wait time.Duration) bool {
	select {
	case <-done:
		return true
	case <-time.After(wait):
		return false
	}
}

func TestHighlighter_LimitCoversEveryLanguage(t *testing.T) {
	h := New()
	defer h.Close()
	release := fillSlots(t, h)

	var waiting []chan struct{}
	for _, f := range poolFiles(6) {
		done := make(chan struct{})
		waiting = append(waiting, done)
		go func() {
			defer close(done)
			spans, _, _ := h.HighlightWithStructure(f.name, f.content)
			assert.NotEmpty(t, spans, f.name)
		}()
	}
	for _, done := range waiting {
		assert.False(t, isDone(done, 10*time.Millisecond), "waits for a running job to end")
	}

	// A file the user is waiting for doesn't, whatever its language.
	for _, f := range poolFiles(6) {
		spans, _, _ := h.HighlightWithStructureNow(f.name, f.content)
		assert.NotEmpty(t, spans, f.name)
	}

	release()
	for _, done := range waiting {
		assert.True(t, isDone(done, 10*time.Second))
	}
}

func TestHighlighter_CloseWaitsForJobs(t *testing.T) {
	h := New()
	f := poolFiles(1)[0]
	release := fillSlots(t, h)
	queued := make(chan struct{})
	go func() {
		defer close(queued)
		spans, structMap, err := h.HighlightWithStructure(f.name, f.content)
		assert.Empty(t, spans)
		assert.Nil(t, structMap)
		assert.NoError(t, err)
	}()
	time.Sleep(10 * time.Millisecond) // most likely waiting for its turn by now

	closed := make(chan struct{})
	go func() {
		defer close(closed)
		h.Close()
	}()
	assert.True(t, isDone(queued, 10*time.Second), "a waiting job gives up")
	assert.False(t, isDone(closed, 20*time.Millisecond), "Close waits for the running jobs")
	release()
	assert.True(t, isDone(closed, 10*time.Second))
}

// A slot can come free as Close is called, before a waiting job has noticed
// either.
func TestHighlighter_ClosingBeatsAFreeSlot(t *testing.T) {
	h := New()
	close(h.closing)
	for i := 0; i < 100; i++ {
		require.False(t, h.begin(false))
	}
	assert.Empty(t, h.slots)
	h.jobs.Wait()
}

func TestHighlighter_AfterClose(t *testing.T) {
	h := New()
	f := poolFiles(1)[0]
	_, _, _ = h.HighlightWithStructure(f.name, f.content)
	h.Close()
	h.Close()

	spans, structMap, err := h.HighlightWithStructure(f.name, f.content)
	assert.Empty(t, spans)
	assert.Nil(t, structMap)
	assert.NoError(t, err)
	spans, _, _ = h.HighlightWithStructureNow(f.name, f.content)
	assert.Empty(t, spans)
	spans, _ = h.Highlight(f.name, f.content)
	assert.Empty(t, spans)
	assert.Nil(t, h.ExtractStructure(f.name, f.content))
	assert.True(t, h.SupportsFile(f.name))
}

// TestHighlighter_CloseDuringJobs closes a highlighter that is in use. Every
// call returns either its whole result or nothing.
func TestHighlighter_CloseDuringJobs(t *testing.T) {
	files := poolFiles(24)
	for round := 0; round < 5; round++ {
		h := New()
		var wg sync.WaitGroup
		for i, f := range files {
			wg.Add(1)
			go func() {
				defer wg.Done()
				run := h.HighlightWithStructure
				if i%4 == 0 {
					run = h.HighlightWithStructureNow
				}
				spans, structMap, _ := run(f.name, f.content)
				if i%6 != 1 && i%6 != 2 { // Go and Python have structure
					assert.Equal(t, len(spans) > 0, structMap != nil, f.name)
				}
			}()
		}
		for i := 0; i < 2; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				time.Sleep(time.Duration(round) * 2 * time.Millisecond)
				h.Close()
			}()
		}
		wg.Wait()
	}
}

// TestHighlight_LastCaptureWins checks that each byte has the category of the
// last capture that covers it, in files where many start at the same byte.
func TestHighlight_LastCaptureWins(t *testing.T) {
	h := New()
	defer h.Close()
	for _, f := range poolFiles(6) {
		cfg := h.registry.ForFile(f.name)
		parser := h.borrowParser(cfg)
		tree := parser.Parse(f.content, nil)
		captures := h.runQuery(tree.RootNode(), h.query(cfg), f.content)
		tree.Close()
		h.returnParser(cfg, parser)

		spans, err := h.Highlight(f.name, f.content)
		require.NoError(t, err)
		want, got := make([]Category, len(f.content)), make([]Category, len(f.content))
		for _, s := range captures {
			for b := s.Start; b < s.End; b++ {
				want[b] = s.Category
			}
		}
		end := 0
		for _, s := range spans {
			require.GreaterOrEqual(t, s.Start, end, "%s: overlapping spans", f.name)
			end = s.End
			for b := s.Start; b < s.End; b++ {
				got[b] = s.Category
			}
		}
		assert.Equal(t, want, got, f.name)
	}
}
