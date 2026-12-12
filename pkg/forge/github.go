package forge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
)

// GitHub implements Forge by shelling out to the gh CLI, which handles
// authentication (including private repos and GitHub Enterprise hosts).
// Every call passes -R host/owner/repo, so gh never guesses the repo from
// the working directory or prompts to pick one.
type GitHub struct {
	// Run executes gh with args and returns its stdout. Nil runs the real gh.
	// On failure it returns an error carrying gh's stderr.
	Run func(ctx context.Context, args ...string) ([]byte, error)
}

// NewGitHub returns a GitHub that runs the real gh binary.
func NewGitHub() *GitHub { return &GitHub{} }

// prJSONFields are the gh --json fields PR needs.
const prJSONFields = "number,url,baseRefName,baseRefOid,headRefName,headRefOid"

// PR implements Forge.
func (g *GitHub) PR(ctx context.Context, repo Repo, number int) (*PR, error) {
	return g.view(ctx, repo, strconv.Itoa(number))
}

// PRForBranch implements Forge. gh picks the open PR for the branch if there
// is one, else the most recent closed or merged one.
//
// gh reads a numeric selector as a PR number, so for a branch named "123" it
// returns PR #123 whatever its branch. A PR whose head branch is not branch is
// therefore no match.
func (g *GitHub) PRForBranch(ctx context.Context, repo Repo, branch string) (*PR, error) {
	pr, err := g.view(ctx, repo, branch)
	if err != nil && errors.Is(err, ErrNoPR) {
		return nil, fmt.Errorf("%w for branch %q in %s", ErrNoPR, branch, repo)
	}
	if err != nil {
		return nil, err
	}
	if pr.HeadRefName != branch {
		return nil, fmt.Errorf("%w for branch %q in %s (gh returned #%d, whose branch is %q)",
			ErrNoPR, branch, repo, pr.Number, pr.HeadRefName)
	}
	return pr, nil
}

func (g *GitHub) view(ctx context.Context, repo Repo, selector string) (*PR, error) {
	run := g.Run
	if run == nil {
		run = runGH
	}
	out, err := run(ctx, "pr", "view", selector, "-R", repo.String(), "--json", prJSONFields)
	if err != nil {
		return nil, classifyGHError(err, repo)
	}
	var raw struct {
		Number      int    `json:"number"`
		URL         string `json:"url"`
		BaseRefName string `json:"baseRefName"`
		BaseRefOid  string `json:"baseRefOid"`
		HeadRefName string `json:"headRefName"`
		HeadRefOid  string `json:"headRefOid"`
	}
	if err := json.Unmarshal(out, &raw); err != nil {
		return nil, fmt.Errorf("parse gh pr view output: %w", err)
	}
	pr := &PR{
		Repo:          repo,
		Number:        raw.Number,
		URL:           raw.URL,
		BaseRefName:   raw.BaseRefName,
		BaseOID:       raw.BaseRefOid,
		HeadRefName:   raw.HeadRefName,
		HeadOID:       raw.HeadRefOid,
		HeadRemoteRef: fmt.Sprintf("refs/pull/%d/head", raw.Number),
	}
	// Prefer the canonical owner/name from GitHub's URL: it is stable across
	// clones whatever case or redirect the remote URL uses.
	if r, _, err := ParsePRURL(raw.URL); err == nil {
		pr.Repo = r
	}
	if err := pr.validate(); err != nil {
		return nil, err
	}
	return pr, nil
}

// ghError carries gh's stderr.
type ghError struct {
	stderr string
	err    error
}

func (e *ghError) Error() string {
	if e.stderr != "" {
		return "gh: " + e.stderr
	}
	return "gh: " + e.err.Error()
}

func (e *ghError) Unwrap() error { return e.err }

func runGH(ctx context.Context, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "gh", args...)
	cmd.Env = append(os.Environ(), "GH_PROMPT_DISABLED=1", "GH_NO_UPDATE_NOTIFIER=1")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, &ghError{stderr: strings.TrimSpace(stderr.String()), err: err}
	}
	return out, nil
}

// classifyGHError maps gh failures onto the package's sentinel errors so
// callers can print a useful message.
func classifyGHError(err error, repo Repo) error {
	if errors.Is(err, exec.ErrNotFound) {
		return fmt.Errorf("%w: install the GitHub CLI (https://cli.github.com) to view pull requests", ErrNoCLI)
	}
	msg := err.Error()
	lower := strings.ToLower(msg)
	switch {
	case strings.Contains(lower, "gh auth login"), strings.Contains(lower, "authentication"):
		return fmt.Errorf("%w for %s: run 'gh auth login --hostname %s'", ErrNotAuthenticated, repo.Host, repo.Host)
	case strings.Contains(lower, "no pull requests found"),
		strings.Contains(lower, "could not resolve to a pullrequest"),
		strings.Contains(lower, "could not resolve to a pull request"):
		return fmt.Errorf("%w in %s: %s", ErrNoPR, repo, msg)
	}
	return err
}
