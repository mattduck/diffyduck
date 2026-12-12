package main

import (
	"testing"

	"github.com/mattduck/diffyduck/internal/completiontest"
)

// Ref names, rule codes and comment IDs come from the repo, so the bash
// script must offer them verbatim, never expand them.
func TestBashCompletionDoesNotExpandCandidates(t *testing.T) {
	completiontest.AssertBashLiteral(t, bashCompletionScript, "rpt", "_rpt_completions")
}
