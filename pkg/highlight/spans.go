package highlight

import (
	"math"
	"sort"
)

// Span represents a highlighted range in source code.
type Span struct {
	Start    int      // byte offset from start of content
	End      int      // byte offset from start of content (exclusive)
	Category Category // semantic category for this span
}

// SpansForLine extracts spans that overlap with a specific line.
// lineStart and lineEnd are byte offsets for the line (including newline if present).
// The returned spans have offsets adjusted to be relative to lineStart.
//
// spans must be in order and not overlap, as Highlight returns them. It doesn't
// read the spans before the line, so a line near the end of a file costs about
// the same as one near the start.
func SpansForLine(spans []Span, lineStart, lineEnd int) []Span {
	first := sort.Search(len(spans), func(i int) bool { return spans[i].End > lineStart })
	var result []Span
	for _, s := range spans[first:] {
		// Stop once we're past this line.
		if s.Start >= lineEnd {
			break
		}
		// Clip span to line boundaries and adjust to line-relative offsets.
		start := max(0, s.Start-lineStart)
		end := min(lineEnd-lineStart, s.End-lineStart)
		result = append(result, Span{
			Start:    start,
			End:      end,
			Category: s.Category,
		})
	}
	return result
}

// MergeSpans makes overlapping spans into spans that don't overlap, in order.
// Each byte gets the category of the last span in the input that covers it.
// Input spans must be sorted by Start; the order of those with the same Start
// decides which wins.
func MergeSpans(spans []Span) []Span {
	if len(spans) == 0 {
		return nil
	}

	result := make([]Span, 0, len(spans))
	// open holds the spans that may still cover bytes from pos on, in input
	// order, so the last one that hasn't ended wins.
	var open []Span
	pos := 0
	emitTo := func(end int) {
		for pos < end && len(open) > 0 {
			top := open[len(open)-1]
			if stop := min(top.End, end); stop > pos {
				result = append(result, Span{Start: pos, End: stop, Category: top.Category})
				pos = stop
			}
			if top.End <= pos {
				open = open[:len(open)-1]
			}
		}
	}
	for _, s := range spans {
		if s.End <= s.Start {
			continue // empty: covers nothing
		}
		emitTo(s.Start)
		pos = s.Start
		// Spans that end within this one will not be seen again.
		for len(open) > 0 && open[len(open)-1].End <= s.End {
			open = open[:len(open)-1]
		}
		open = append(open, s)
	}
	emitTo(math.MaxInt)
	return result
}
