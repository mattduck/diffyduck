package main

import (
	"testing"

	"github.com/mattduck/diffyduck/internal/completiontest"
)

// Ref names, rule codes and comment IDs come from the repo, so the bash
// script must offer them verbatim, never expand them.
func TestBashCompletionDoesNotExpandCandidates(t *testing.T) {
	completiontest.AssertBashLiteral(t, bashCompletionScript, "tdb", "_tdb_completions")
}

// Tab after the escaped common prefix a first Tab inserted still completes
// (RVW 1797092725275).
func TestBashCompletionEscapedPrefix(t *testing.T) {
	completiontest.AssertBashEscapedPrefix(t, bashCompletionScript, "tdb", "_tdb_completions")
}
