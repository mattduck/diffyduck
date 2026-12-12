package tui

import (
	"errors"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/mattduck/diffyduck/pkg/git"
	"github.com/mattduck/diffyduck/pkg/sidebyside"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// backgroundCheckMsg runs the commands Init returns and picks out the
// background check's message.
func backgroundCheckMsg(t *testing.T, m Model) BackgroundCheckMsg {
	t.Helper()
	var find func(tea.Cmd) *BackgroundCheckMsg
	find = func(cmd tea.Cmd) *BackgroundCheckMsg {
		if cmd == nil {
			return nil
		}
		switch msg := cmd().(type) {
		case BackgroundCheckMsg:
			return &msg
		case tea.BatchMsg:
			for _, c := range msg {
				if found := find(c); found != nil {
					return found
				}
			}
		}
		return nil
	}
	msg := find(m.Init())
	require.NotNil(t, msg, "Init should run the background check")
	return *msg
}

func TestBackgroundCheckShowsMessage(t *testing.T) {
	m := makeTestModel(5)
	m = New(m.files, WithBackgroundCheck(func() (string, error) {
		return "PR #7 has new commits: press R to load", nil
	}))
	msg := backgroundCheckMsg(t, m)
	assert.Equal(t, "PR #7 has new commits: press R to load", msg.Text)

	newM, _ := m.Update(msg)
	got := newM.(Model)
	assert.Equal(t, "PR #7 has new commits: press R to load", got.statusMessage)
	assert.NotEqual(t, got.statusMessage, got.statusError, "not shown as an error")
}

func TestBackgroundCheckErrorDoesNotFailLoad(t *testing.T) {
	m := makeTestModel(5)
	m = New(m.files, WithBackgroundCheck(func() (string, error) {
		return "", errors.New("checking PR #7 for updates: gh is not authenticated")
	}))
	msg := backgroundCheckMsg(t, m)

	newM, cmd := m.Update(msg)
	got := newM.(Model)
	assert.Nil(t, cmd)
	assert.Equal(t, "checking PR #7 for updates: gh is not authenticated", got.statusMessage)
	assert.Equal(t, got.statusMessage, got.statusError, "shown as an error")
	assert.Len(t, got.files, len(m.files), "the view is unchanged")

	// A later ordinary message is not styled as an error.
	got.statusMessage = "Refreshed"
	assert.NotEqual(t, got.statusMessage, got.statusError)
}

func TestBackgroundCheckNothingToSay(t *testing.T) {
	m := New(makeTestModel(5).files, WithBackgroundCheck(func() (string, error) { return "", nil }))
	newM, _ := m.Update(backgroundCheckMsg(t, m))
	assert.Empty(t, newM.(Model).statusMessage)
}

func TestBackgroundCheckDroppedAfterReload(t *testing.T) {
	m := New(makeTestModel(5).files, WithBackgroundCheck(func() (string, error) {
		return "PR #7 has new commits: press R to load", nil
	}))
	msg := backgroundCheckMsg(t, m)
	m.reloadGen++ // R ran before the check came back
	newM, _ := m.Update(msg)
	assert.Empty(t, newM.(Model).statusMessage)
}

func TestNoBackgroundCheckByDefault(t *testing.T) {
	m := makeTestModel(5)
	assert.Nil(t, m.runBackgroundCheck())
}

func TestMoreCommitsLoadedStaleAfterReloadDropped(t *testing.T) {
	commits := []sidebyside.CommitSet{makeCommitSet("aaa", "one")}
	m := NewWithCommits(commits, WithPagination(1, 1), WithGit(&git.MockGit{}))
	m.width, m.height = 80, 40
	oldGen := m.reloadGen
	m.reloadGen++ // a reload happened after the page was requested
	m.loadingMoreCommits = true

	newM, _ := m.Update(MoreCommitsLoadedMsg{Commits: []sidebyside.CommitSet{makeCommitSet("old", "stale page")}, Gen: oldGen})
	got := newM.(Model)
	assert.Len(t, got.commits, 1, "a page from before the reload is not appended")
	assert.True(t, got.loadingMoreCommits, "a request for the new view may still be in flight")

	newM, _ = got.Update(TotalCommitCountMsg{Count: 99, Gen: oldGen})
	assert.NotEqual(t, 99, newM.(Model).totalCommitCount)

	newM, _ = got.Update(MoreCommitsLoadedMsg{Commits: []sidebyside.CommitSet{makeCommitSet("bbb", "two")}, Gen: got.reloadGen})
	assert.Len(t, newM.(Model).commits, 2, "a current page is appended")
}
