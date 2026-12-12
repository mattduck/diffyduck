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
// rather than offering it verbatim.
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
	driver := `source "$1"
` + bin + `() { printf '%s\n' 'main' 'm$(touch${IFS}PWNED)' 'm*'; }
COMP_WORDS=(` + bin + ` m)
COMP_CWORD=1
` + fn + `
printf '%s\n' "${COMPREPLY[@]}"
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
	want := []string{"main", "m$(touch${IFS}PWNED)", "m*"}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("COMPREPLY = %q, want %q", got, want)
	}
}
