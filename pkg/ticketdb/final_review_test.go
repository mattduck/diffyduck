package ticketdb

import (
	"errors"
	"os/exec"
	"strings"
	"testing"
)

// A blank-line comment whose window flattens the same one line up is not an
// exact match there.
func TestFindCommentPositionBlankWindowAtOtherOffset(t *testing.T) {
	lines := []string{"", "", "tail"}
	ctx := ExtractContextForLine(lines, 2)
	c := &Comment{Line: 2, Anchor: ctx.ComputeAnchor(), Context: ctx}
	if got := FindCommentPosition(c, append(lines, "more")); got.Found && got.Exact {
		t.Errorf("got %+v, want no exact match", got)
	}
}

// Clear deletes a symbolic comments ref itself, never the branch it points at.
func TestClearDoesNotFollowSymbolicRef(t *testing.T) {
	dir := setupTestRepo(t)
	runGit(t, dir, nil, "symbolic-ref", RefPath, "refs/heads/keep")
	runGit(t, dir, nil, "branch", "keep")
	if err := NewStore(dir).Clear(); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("git", "for-each-ref", "--format=%(refname)", "refs/heads/keep")
	cmd.Dir = dir
	cmd.Env = cleanGitEnv()
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(out)) != "refs/heads/keep" {
		t.Errorf("refs/heads/keep was deleted (got %q)", out)
	}
}

// DeleteCommentIf keeps the comment when the check refuses.
func TestDeleteCommentIfRefused(t *testing.T) {
	dir := setupTestRepo(t)
	s := NewStore(dir)
	id, err := s.WriteComment(&Comment{Text: "new text"})
	if err != nil {
		t.Fatal(err)
	}
	refuse := errors.New("changed")
	err = s.DeleteCommentIf(id, func(c *Comment) error {
		if c.Text != "old text" {
			return refuse
		}
		return nil
	})
	if !errors.Is(err, refuse) {
		t.Fatalf("err = %v, want the check's error", err)
	}
	if _, err := s.ReadComment(id); err != nil {
		t.Errorf("comment gone after a refused delete: %v", err)
	}
	if err := s.DeleteCommentIf(id, func(*Comment) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReadComment(id); err == nil {
		t.Error("comment still there after an accepted delete")
	}
}
