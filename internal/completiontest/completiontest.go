// Package completiontest checks the bash completion scripts the dfd, tdb and
// rpt CLIs print.
package completiontest

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// AssertBashLiteral sources a bash completion script, stands in a shell
// function for the binary's `__complete` call that prints hostile
// candidates, and runs the completion function. It fails the test if bash
// expanded any candidate (a command substitution ran, or a glob matched)
// rather than offering it, or if a COMPREPLY entry, inserted on a command line
// as readline would insert it, does not parse back to the candidate: an
// unquoted 'm&x' would be a control operator once the user pressed Enter.
func AssertBashLiteral(t *testing.T, script, bin, fn string) {
	t.Helper()
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash not available")
	}
	dir := t.TempDir()
	scriptPath := filepath.Join(dir, "completion.bash")
	if err := os.WriteFile(scriptPath, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	// A file for the glob candidate to match if bash globbed it.
	if err := os.WriteFile(filepath.Join(dir, "mglobbed"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	want := []string{"main", "m$(touch${IFS}PWNED)", "m*", "m&x", "m y"}
	// Each COMPREPLY entry is parsed as shell words, the way the inserted
	// text would be on Enter, and the words printed one per line.
	driver := `source "$1"
` + bin + `() { printf '%s\n' 'main' 'm$(touch${IFS}PWNED)' 'm*' 'm&x' 'm y'; }
COMP_WORDS=(` + bin + ` m)
COMP_CWORD=1
` + fn + `
for e in "${COMPREPLY[@]}"; do
    eval "set -- $e"
    printf '%s\n' "$#:$1"
done
`
	cmd := exec.Command(bash, "--norc", "--noprofile", "-c", driver, "driver", scriptPath)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("bash: %v\n%s", err, out)
	}
	if _, err := os.Stat(filepath.Join(dir, "PWNED")); err == nil {
		t.Errorf("completion ran a command substitution from a candidate")
	}
	got := strings.Split(strings.TrimRight(string(out), "\n"), "\n")
	wantWords := make([]string, len(want))
	for i, w := range want {
		wantWords[i] = "1:" + w
	}
	if strings.Join(got, "\n") != strings.Join(wantWords, "\n") {
		t.Errorf("COMPREPLY parsed as %q, want %q", got, wantWords)
	}
}

// AssertBashEscapedPrefix runs the completion function twice, as two Tab
// presses would: once on a prefix, and again on the escaped common prefix
// readline inserted from the first reply (release\&). The second run must
// still offer both candidates, and pass __complete the unescaped word.
func AssertBashEscapedPrefix(t *testing.T, script, bin, fn string) {
	t.Helper()
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash not available")
	}
	dir := t.TempDir()
	scriptPath := filepath.Join(dir, "completion.bash")
	if err := os.WriteFile(scriptPath, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	driver := `source "$1"
` + bin + `() { printf '%s\n' "${@: -1}" >> args; printf '%s\n' 'release&one' 'release&two'; }
COMP_WORDS=(` + bin + ` rel)
COMP_CWORD=1
` + fn + `
printf 'first:%s\n' "${COMPREPLY[@]}"
COMP_WORDS=(` + bin + ` 'release\&')
` + fn + `
for e in "${COMPREPLY[@]}"; do
    eval "set -- $e"
    printf 'second:%s\n' "$1"
done
`
	cmd := exec.Command(bash, "--norc", "--noprofile", "-c", driver, "driver", scriptPath)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("bash: %v\n%s", err, out)
	}
	want := `first:release\&one
first:release\&two
second:release&one
second:release&two`
	if got := strings.TrimRight(string(out), "\n"); got != want {
		t.Errorf("completion output:\n%s\nwant:\n%s", got, want)
	}
	args, err := os.ReadFile(filepath.Join(dir, "args"))
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimRight(string(args), "\n"); got != "rel\nrelease&" {
		t.Errorf("__complete got current words %q, want [rel release&]", got)
	}
}
