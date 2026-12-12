package content

import (
	"io"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// stutterReader returns its chunks in turn, with an empty (0, nil) read
// before each one after the first.
type stutterReader struct {
	chunks []string
	empty  bool
}

func (r *stutterReader) Read(p []byte) (int, error) {
	if len(r.chunks) == 0 {
		return 0, io.EOF
	}
	if r.empty {
		r.empty = false
		return 0, nil
	}
	n := copy(p, r.chunks[0])
	r.chunks = r.chunks[1:]
	r.empty = true
	return n, nil
}

// An empty read at the byte cap is not taken for the end of the input.
func TestReadLimitedLines_EmptyReadAtCapIsNotEOF(t *testing.T) {
	_, truncated, err := ReadLimitedLinesWithLimits(&stutterReader{chunks: []string{"abc", "d"}}, 100, 3)
	require.NoError(t, err)
	assert.True(t, truncated)
}
