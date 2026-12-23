package status

import (
	"strings"
	"testing"
)

// An untracked filename holding a control character is printed quoted, so
// an escape sequence in it can't reach the terminal.
func TestRender_UntrackedControlCharacterQuoted(t *testing.T) {
	out := Render("", "", "", nil, nil, []string{"a\x1b[2Jb"}, nil, nil)
	if strings.Contains(out, "a\x1b[2Jb") {
		t.Fatalf("raw escape sequence in output: %q", out)
	}
	if !strings.Contains(out, `"a\x1b[2Jb"`) {
		t.Errorf("quoted name missing: %q", out)
	}
}
