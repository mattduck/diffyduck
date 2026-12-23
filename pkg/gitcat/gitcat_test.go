package gitcat

import (
	"os/exec"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// replies starts a process that answers each name with the next reply, in
// place of git: which replies git gives depends on its version.
func replies(t *testing.T, replies ...string) *Process {
	t.Helper()
	p, err := Start(exec.Command("sh", append([]string{"-c", `for r; do read -r _; printf '%s' "$r"; done`, "sh"}, replies...)...))
	require.NoError(t, err)
	t.Cleanup(p.Close)
	return p
}

func TestGet_Replies(t *testing.T) {
	p := replies(t,
		"abc blob 14\nends missing\n\n\n",
		"HEAD:a b missing\n",
		"abc ambiguous\n",
		"abc submodule\n",
		"def tree 0\n\n",
	)
	objs, err := p.Get([]string{"1", "2", "3", "4", "5"})
	require.NoError(t, err)
	assert.Equal(t, []Object{
		{SHA: "abc", Type: "blob", Data: []byte("ends missing\n\n")},
		{Missing: true},
		{Missing: true},
		{Missing: true},
		{SHA: "def", Type: "tree", Data: []byte{}},
	}, objs)
}

func TestGet_BadReplies(t *testing.T) {
	for _, reply := range []string{"", "nonsense\n", "abc blob -1\n", "abc blob x\n", "abc blob 9\nshort\n", "abc blob 1\nab\n"} {
		_, err := replies(t, reply).Get([]string{"name"})
		assert.Error(t, err, "%q", reply)
	}
}

func TestGetLimited(t *testing.T) {
	p := replies(t, "abc blob 5\n12345\n", "abc blob 6\n"+strings.Repeat("x", 6)+"\n")
	obj, err := p.GetLimited("name", 5)
	require.NoError(t, err)
	assert.Equal(t, "12345", string(obj.Data))
	_, err = p.GetLimited("name", 5)
	assert.ErrorIs(t, err, ErrTooLarge)
}
