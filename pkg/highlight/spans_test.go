package highlight

import (
	"math/rand"
	"sort"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMergeSpans(t *testing.T) {
	const a, b, c = CategoryKeyword, CategoryString, CategoryConstant
	tests := []struct {
		name     string
		in, want []Span
	}{
		{"none", nil, nil},
		{"apart", []Span{{0, 2, a}, {3, 5, b}}, []Span{{0, 2, a}, {3, 5, b}}},
		{"two for one token", []Span{{0, 3, a}, {0, 3, b}}, []Span{{0, 3, b}}},
		{"three for one token", []Span{{0, 3, a}, {0, 3, b}, {0, 3, c}}, []Span{{0, 3, c}}},
		{"three for one token, then another", []Span{{0, 3, a}, {0, 3, b}, {0, 3, c}, {6, 7, a}}, []Span{{0, 3, c}, {6, 7, a}}},
		{"inside", []Span{{0, 10, a}, {3, 5, b}}, []Span{{0, 3, a}, {3, 5, b}, {5, 10, a}}},
		{"at the start", []Span{{0, 10, a}, {0, 5, b}}, []Span{{0, 5, b}, {5, 10, a}}},
		{"at the end", []Span{{0, 10, a}, {5, 10, b}, {12, 13, c}}, []Span{{0, 5, a}, {5, 10, b}, {12, 13, c}}},
		{"three deep", []Span{{0, 10, a}, {2, 8, b}, {4, 6, c}}, []Span{{0, 2, a}, {2, 4, b}, {4, 6, c}, {6, 8, b}, {8, 10, a}}},
		{"two inside one", []Span{{0, 10, a}, {2, 4, b}, {6, 8, c}}, []Span{{0, 2, a}, {2, 4, b}, {4, 6, a}, {6, 8, c}, {8, 10, a}}},
		{"across an end", []Span{{0, 5, a}, {3, 8, b}}, []Span{{0, 3, a}, {3, 8, b}}},
		{"wider one later", []Span{{0, 3, a}, {0, 8, b}}, []Span{{0, 8, b}}},
		{"empty", []Span{{0, 3, a}, {1, 1, b}}, []Span{{0, 3, a}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, MergeSpans(tt.in))
		})
	}
}

// TestMergeSpans_LastCoveringSpanWins compares random spans with painting them
// one after the other, byte by byte.
func TestMergeSpans_LastCoveringSpanWins(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	const size = 30
	for n := 0; n < 5000; n++ {
		in := make([]Span, rng.Intn(12))
		for i := range in {
			start := rng.Intn(size)
			in[i] = Span{start, start + rng.Intn(size-start+1), Category(1 + rng.Intn(20))}
		}
		sort.SliceStable(in, func(i, j int) bool { return in[i].Start < in[j].Start })
		var want, got [size]Category
		for _, s := range in {
			for b := s.Start; b < s.End; b++ {
				want[b] = s.Category
			}
		}
		end := 0
		for _, s := range MergeSpans(in) {
			require.GreaterOrEqual(t, s.Start, end, "%v overlaps or is out of order", in)
			require.Greater(t, s.End, s.Start, "%v", in)
			end = s.End
			for b := s.Start; b < s.End; b++ {
				got[b] = s.Category
			}
		}
		require.Equal(t, want, got, "%v", in)
	}
}

// TestHighlight_OneSpanPerToken checks real queries against the spans written
// out here, for tokens that several patterns match.
func TestHighlight_OneSpanPerToken(t *testing.T) {
	h := New()
	defer h.Close()
	tests := []struct {
		file, code string
		want       []Span
	}{
		{"a.py", "FOO = 1", []Span{{0, 3, CategoryConstant}, {4, 5, CategoryOperator}, {6, 7, CategoryNumber}}},
		{"a.go", "// x\nvar T = true", []Span{{0, 4, CategoryComment}, {5, 8, CategoryKeyword}, {9, 10, CategoryVariable},
			{11, 12, CategoryOperator}, {13, 17, CategoryConstant}}},
	}
	for _, tt := range tests {
		spans, err := h.Highlight(tt.file, []byte(tt.code))
		require.NoError(t, err)
		assert.Equal(t, tt.want, spans, tt.code)
	}
}
