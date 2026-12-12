package content

import (
	"bufio"
	"io"

	"github.com/mattduck/diffyduck/pkg/diff"
)

// ReadLimitedLines reads lines from a reader with limits applied.
// It stops reading when any of these limits is reached:
// - MaxLinesPerFile (10000 lines)
// - MaxContentBytes (1MB total bytes read)
//
// Returns the lines, whether truncation occurred, and any error.
// Truncation is true if we hit any limit (bytes or lines).
func ReadLimitedLines(r io.Reader) ([]string, bool, error) {
	return ReadLimitedLinesWithLimits(r, diff.MaxLinesPerFile, diff.MaxContentBytes)
}

// ReadLimitedLinesWithLimits reads lines with custom limits.
// This is useful for testing with smaller limits.
func ReadLimitedLinesWithLimits(r io.Reader, maxLines, maxBytes int) ([]string, bool, error) {
	var lines []string
	truncated := false

	// Use a limited reader to cap total bytes.
	limitedReader := &limitedReader{r: r, remaining: maxBytes}
	scanner := bufio.NewScanner(limitedReader)

	// Set a large buffer for scanning (to handle long lines).
	buf := make([]byte, 64*1024) // 64KB buffer
	// One byte over the cap, so a line filling the whole cap still fits and
	// the scanner reads on to the cap's EOF rather than failing ErrTooLong.
	scanner.Buffer(buf, maxBytes+1)

	// Every line the scanner returns lies within the byte cap, so all are
	// kept: the cap ends the input, and the scanner returns what it had read.
	for scanner.Scan() {
		if len(lines) >= maxLines {
			truncated = true
			break
		}
		lines = append(lines, scanner.Text())
	}
	if limitedReader.hitLimit {
		truncated = true
	}

	if err := scanner.Err(); err != nil {
		// If we hit the byte limit, that's not an error condition.
		if limitedReader.hitLimit {
			truncated = true
			return lines, truncated, nil
		}
		return lines, truncated, err
	}

	return lines, truncated, nil
}

// limitedReader wraps an io.Reader and stops after reading maxBytes.
// hitLimit is set once the cap is reached and the source holds more: input
// of exactly maxBytes is not truncated.
type limitedReader struct {
	r         io.Reader
	remaining int
	hitLimit  bool
}

func (lr *limitedReader) Read(p []byte) (n int, err error) {
	if lr.remaining <= 0 {
		if !lr.hitLimit {
			// io.Reader allows (0, nil), which is neither data nor
			// EOF, so the probe reads until it gets one or the other.
			var probe [1]byte
			pn, perr := 0, error(nil)
			for tries := 0; pn == 0 && perr == nil && tries < 100; tries++ {
				pn, perr = lr.r.Read(probe[:])
			}
			if pn == 0 && perr == nil {
				return 0, io.ErrNoProgress
			}
			if pn > 0 {
				lr.hitLimit = true
			} else if perr != nil && perr != io.EOF {
				return 0, perr // a failed read is not a complete file
			}
		}
		return 0, io.EOF
	}

	if len(p) > lr.remaining {
		p = p[:lr.remaining]
	}

	n, err = lr.r.Read(p)
	lr.remaining -= n
	return n, err
}
