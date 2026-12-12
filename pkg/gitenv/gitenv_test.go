package gitenv

import (
	"slices"
	"testing"
)

func TestStripRemovesEveryRepoVar(t *testing.T) {
	var in []string
	for _, v := range RepoVars {
		in = append(in, v+"=/elsewhere")
	}
	in = append(in, "HOME=/home/u", "GIT_DIRX=keep", "GIT_CONFIG_GLOBAL=/g")
	got := Strip(in)
	want := []string{"HOME=/home/u", "GIT_DIRX=keep", "GIT_CONFIG_GLOBAL=/g"}
	if !slices.Equal(got, want) {
		t.Errorf("Strip = %q, want %q", got, want)
	}
}

func TestForWithDirStripsAndInherits(t *testing.T) {
	t.Setenv("GITENV_SENTINEL", "1")
	t.Setenv("GIT_COMMON_DIR", "/elsewhere/.git")
	env := For("/repo", "GIT_INDEX_FILE=/tmp/idx")
	if !slices.Contains(env, "GITENV_SENTINEL=1") {
		t.Error("For dropped an inherited variable")
	}
	if slices.Contains(env, "GIT_COMMON_DIR=/elsewhere/.git") {
		t.Error("For kept GIT_COMMON_DIR for a pinned directory")
	}
	if env[len(env)-1] != "GIT_INDEX_FILE=/tmp/idx" {
		t.Errorf("extra not appended last: %q", env[len(env)-1])
	}
}

// Without a directory, an override must add to the inherited environment,
// not replace it: an Env of just GIT_INDEX_FILE would lose HOME and with it
// the user's global excludes.
func TestForWithoutDirInheritsEverything(t *testing.T) {
	t.Setenv("GITENV_SENTINEL", "1")
	t.Setenv("GIT_DIR", "/user/chose/.git")
	if env := For(""); env != nil {
		t.Errorf("For(\"\") = %d entries, want nil (inherit)", len(env))
	}
	env := For("", "GIT_INDEX_FILE=/tmp/idx")
	if !slices.Contains(env, "GITENV_SENTINEL=1") {
		t.Error("For dropped an inherited variable")
	}
	if !slices.Contains(env, "GIT_DIR=/user/chose/.git") {
		t.Error("For stripped GIT_DIR without a directory")
	}
}
