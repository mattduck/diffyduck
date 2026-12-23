package status

import (
	"regexp"
	"strings"
	"testing"

	"github.com/mattduck/diffyduck/pkg/diff"
	"github.com/stretchr/testify/assert"
)

// stripANSI removes ANSI escape codes for test assertions.
var ansiRegex = regexp.MustCompile(`\x1b\[[0-9;]*m`)

func stripANSI(s string) string {
	return ansiRegex.ReplaceAllString(s, "")
}

func TestRender_EmptyStatus(t *testing.T) {
	out := Render("", "", "", nil, nil, nil, nil, nil)
	stripped := stripANSI(out)
	assert.Contains(t, stripped, "No changes")
}

func TestRender_BranchTreeOnly(t *testing.T) {
	out := Render("  main\n  └─ feature (HEAD)\n", "", "", nil, nil, nil, nil, nil)
	stripped := stripANSI(out)
	assert.Contains(t, stripped, "main")
	assert.Contains(t, stripped, "feature (HEAD)")
	assert.Contains(t, stripped, "No changes")
}

func TestRender_StagedSection(t *testing.T) {
	staged := []FileChange{
		{Path: "pkg/foo.go", Status: "+", Added: 42},
		{Path: "pkg/bar.go", Status: "~", Added: 5, Removed: 3},
	}

	out := Render("", "", "", staged, nil, nil, nil, nil)
	stripped := stripANSI(out)

	assert.Contains(t, stripped, "Staged:")
	assert.Contains(t, stripped, "+ pkg/foo.go +42")
	assert.Contains(t, stripped, "~ pkg/bar.go +5 -3")
	assert.NotContains(t, stripped, "Unstaged:")
	assert.NotContains(t, stripped, "Untracked:")
}

func TestRender_UnstagedSection(t *testing.T) {
	unstaged := []FileChange{
		{Path: "main.go", Status: "~", Added: 10, Removed: 2},
	}

	out := Render("", "", "", nil, unstaged, nil, nil, nil)
	stripped := stripANSI(out)

	assert.Contains(t, stripped, "Unstaged:")
	assert.Contains(t, stripped, "~ main.go +10 -2")
	assert.NotContains(t, stripped, "Staged:")
}

func TestRender_UntrackedSection(t *testing.T) {
	untracked := []string{"new_file.go", "another.go"}

	out := Render("", "", "", nil, nil, untracked, nil, nil)
	stripped := stripANSI(out)

	assert.Contains(t, stripped, "Untracked:")
	assert.Contains(t, stripped, "new_file.go")
	assert.Contains(t, stripped, "another.go")
}

func TestRender_AllSections(t *testing.T) {
	staged := []FileChange{{Path: "staged.go", Status: "+", Added: 10}}
	unstaged := []FileChange{{Path: "unstaged.go", Status: "~", Added: 5, Removed: 2}}
	untracked := []string{"new.go"}

	out := Render("  main\n", "", "", staged, unstaged, untracked, nil, nil)
	stripped := stripANSI(out)

	// Verify section order
	stagedIdx := strings.Index(stripped, "Staged:")
	unstagedIdx := strings.Index(stripped, "Unstaged:")
	untrackedIdx := strings.Index(stripped, "Untracked:")

	assert.Greater(t, stagedIdx, 0)
	assert.Greater(t, unstagedIdx, stagedIdx)
	assert.Greater(t, untrackedIdx, unstagedIdx)
}

func TestRender_FileStatusIndicators(t *testing.T) {
	changes := []FileChange{
		{Path: "added.go", Status: "+", Added: 10},
		{Path: "deleted.go", Status: "-", Removed: 5},
		{Path: "modified.go", Status: "~", Added: 3, Removed: 1},
		{Path: "new.go", OldPath: "old.go", Status: "→"},
	}

	out := Render("", "", "", changes, nil, nil, nil, nil)
	stripped := stripANSI(out)

	assert.Contains(t, stripped, "+ added.go")
	assert.Contains(t, stripped, "- deleted.go")
	assert.Contains(t, stripped, "~ modified.go")
	assert.Contains(t, stripped, "→ old.go → new.go")
}

func TestRender_WithSymbols(t *testing.T) {
	changes := []FileChange{
		{
			Path: "main.go", Status: "~", Added: 20, Removed: 5,
			Symbols: []SymbolLine{
				{Kind: "func", Signature: "Foo(...)", Added: 15, Removed: 3},
				{Kind: "func", Signature: "Bar()", Added: 5, Removed: 2, IsChild: true},
			},
		},
	}

	out := Render("", "", "", changes, nil, nil, nil, nil)
	stripped := stripANSI(out)

	assert.Contains(t, stripped, "func Foo(...) +15 -3")
	assert.Contains(t, stripped, "func Bar() +5 -2")
}

func TestRender_TruncationMarker(t *testing.T) {
	changes := []FileChange{
		{
			Path: "big.go", Status: "~", Added: 100,
			Symbols: []SymbolLine{
				{Kind: "func", Signature: "A()", Added: 50},
				{Kind: "...(3 more)", Signature: ""},
			},
		},
	}

	out := Render("", "", "", changes, nil, nil, nil, nil)
	stripped := stripANSI(out)

	assert.Contains(t, stripped, "...(3 more)")
}

func TestRender_DeletedFileNoStats(t *testing.T) {
	changes := []FileChange{
		{Path: "gone.go", Status: "-", Removed: 100},
	}

	out := Render("", "", "", changes, nil, nil, nil, nil)
	stripped := stripANSI(out)

	assert.Contains(t, stripped, "- gone.go -100")
}

func TestRender_UntrackedExpanded(t *testing.T) {
	expanded := []FileChange{
		{Path: "new_file.go", Status: "+", Added: 30},
		{Path: "another.go", Status: "+", Added: 15},
	}

	out := Render("", "", "", nil, nil, nil, expanded, nil)
	stripped := stripANSI(out)

	assert.Contains(t, stripped, "Untracked:")
	assert.Contains(t, stripped, "+ new_file.go +30")
	assert.Contains(t, stripped, "+ another.go +15")
}

func TestRender_UntrackedExpandedOverridesPlain(t *testing.T) {
	plain := []string{"should_not_appear.go"}
	expanded := []FileChange{
		{Path: "expanded.go", Status: "+", Added: 10},
	}

	// When both are provided, expanded wins
	out := Render("", "", "", nil, nil, plain, expanded, nil)
	stripped := stripANSI(out)

	assert.Contains(t, stripped, "Untracked:")
	assert.Contains(t, stripped, "+ expanded.go +10")
	assert.NotContains(t, stripped, "should_not_appear.go")
}

func TestRender_SummaryLine(t *testing.T) {
	staged := []FileChange{
		{Path: "a.go", Status: "+", Added: 10},
		{Path: "b.go", Status: "~", Added: 5, Removed: 3},
	}
	unstaged := []FileChange{
		{Path: "c.go", Status: "~", Added: 2, Removed: 1},
	}

	out := Render("", "", "", staged, unstaged, nil, nil, nil)
	stripped := stripANSI(out)

	assert.Contains(t, stripped, "3 files +17 -4")
}

func TestRender_SummaryLineNoRemoved(t *testing.T) {
	staged := []FileChange{
		{Path: "a.go", Status: "+", Added: 10},
	}

	out := Render("", "", "", staged, nil, nil, nil, nil)
	stripped := stripANSI(out)

	assert.Contains(t, stripped, "1 files +10")
	assert.NotContains(t, stripped, "-")
}

func TestRender_NoSummaryForPlainUntracked(t *testing.T) {
	// Plain untracked listing (no FileChanges) should not show summary
	out := Render("", "", "", nil, nil, []string{"new.go"}, nil, nil)
	stripped := stripANSI(out)

	assert.NotContains(t, stripped, "files")
	assert.NotContains(t, stripped, "No changes")
}

func TestRender_RepoStateOpOnly(t *testing.T) {
	out := Render("", "Cherry-picking", "", nil, nil, nil, nil, nil)
	stripped := stripANSI(out)

	assert.Contains(t, stripped, "Cherry-picking")
	assert.Contains(t, stripped, "No changes")
}

func TestRender_RepoStateWithDetail(t *testing.T) {
	out := Render("", "Rebasing", "3/5", nil, nil, nil, nil, nil)
	stripped := stripANSI(out)

	assert.Contains(t, stripped, "Rebasing: 3/5")
}

func TestRender_RepoStateMergeWithBranch(t *testing.T) {
	out := Render("  main\n", "Merging", "branch 'foo' into bar", nil, nil, nil, nil, nil)
	stripped := stripANSI(out)

	assert.Contains(t, stripped, "Merging: branch 'foo' into bar")
	assert.Contains(t, stripped, "main")
}

func TestRender_RepoStateBeforeSections(t *testing.T) {
	staged := []FileChange{{Path: "a.go", Status: "+", Added: 5}}
	out := Render("", "Rebasing", "2/3", staged, nil, nil, nil, nil)
	stripped := stripANSI(out)

	rebasingIdx := strings.Index(stripped, "Rebasing")
	stagedIdx := strings.Index(stripped, "Staged:")
	assert.Greater(t, rebasingIdx, -1)
	assert.Greater(t, stagedIdx, rebasingIdx)
}

func TestFormatStats(t *testing.T) {
	tests := []struct {
		added, removed int
		want           string
	}{
		{0, 0, ""},
		{5, 0, "+5"},
		{0, 3, "-3"},
		{5, 3, "+5 -3"},
	}

	for _, tt := range tests {
		stripped := stripANSI(formatStats(tt.added, tt.removed))
		assert.Equal(t, tt.want, stripped)
	}
}

// A tracked name git C-quotes in the diff header (here, one holding a
// newline, whose ---/+++ lines also end in a tab) is its real name, not a
// rename between two quoted strings, and prints quoted on one line
// (RVW 1797092725570).
func TestBuildFileChanges_QuotedHeaderPath(t *testing.T) {
	raw := "diff --git \"a/draft\\n  review.go\" \"b/draft\\n  review.go\"\n" +
		"index 2a93cde..1920cdb 100644\n" +
		"--- \"a/draft\\n  review.go\"\t\n" +
		"+++ \"b/draft\\n  review.go\"\t\n" +
		"@@ -1 +1,2 @@\n package a\n+// x\n"
	parsed, err := diff.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	changes := BuildFileChanges(parsed, nil, nil, nil, false, 0)
	if assert.Len(t, changes, 1) {
		assert.Equal(t, "draft\n  review.go", changes[0].Path)
		assert.Equal(t, "~", changes[0].Status)
		assert.Empty(t, changes[0].OldPath)
	}
	out := stripANSI(Render("", "", "", nil, changes, nil, nil, nil))
	assert.Contains(t, out, `"draft\n  review.go"`)
	assert.NotContains(t, out, "\n  review.go")
}

// A pure rename of C-quoted names has only rename metadata, and a mode-only
// change only the diff --git header; both give the real names
// (RVW 1797153374878, RVW 1797153375209).
func TestBuildFileChanges_QuotedRenameAndModeChange(t *testing.T) {
	raw := "diff --git \"a/old\\nname.go\" \"b/new\\nname.go\"\n" +
		"similarity index 100%\n" +
		"rename from \"old\\nname.go\"\n" +
		"rename to \"new\\nname.go\"\n" +
		"diff --git \"a/draft\\nreview.sh\" \"b/draft\\nreview.sh\"\n" +
		"old mode 100644\n" +
		"new mode 100755\n"
	parsed, err := diff.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	changes := BuildFileChanges(parsed, nil, nil, nil, false, 0)
	if assert.Len(t, changes, 2) {
		assert.Equal(t, "new\nname.go", changes[0].Path)
		assert.Equal(t, "old\nname.go", changes[0].OldPath)
		assert.Equal(t, "draft\nreview.sh", changes[1].Path)
	}
}
