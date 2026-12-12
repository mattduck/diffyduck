package forge

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseRemoteURL(t *testing.T) {
	want := Repo{Host: "github.com", Owner: "Owner", Name: "repo"}
	for _, u := range []string{
		"https://github.com/Owner/repo.git",
		"https://github.com/Owner/repo",
		"https://github.com/Owner/repo/",
		"https://user@GitHub.com/Owner/repo.git",
		"http://github.com/Owner/repo.git",
		"ssh://git@github.com/Owner/repo.git",
		"ssh://git@github.com:22/Owner/repo.git",
		"git://github.com/Owner/repo.git",
		"git@github.com:Owner/repo.git",
		"github.com:Owner/repo",
	} {
		got, err := ParseRemoteURL(u)
		require.NoError(t, err, u)
		assert.Equal(t, want, got, u)
	}

	for _, u := range []string{
		"",
		"/tmp/remote.git",
		"../remote.git",
		"file:///tmp/remote.git",
		"https://github.com/owner",
		"https://github.com/a/b/c",
		"git@github.com:owner",
	} {
		_, err := ParseRemoteURL(u)
		assert.Error(t, err, u)
	}
}

func TestParsePRURL(t *testing.T) {
	for _, u := range []string{
		"https://github.com/o/r/pull/12",
		"https://github.com/o/r/pull/12/",
		"https://github.com/o/r/pull/12/files",
		"https://github.com/o/r/pull/12#discussion_r1",
		"https://github.com/o/r/pull/12?w=1",
	} {
		repo, n, err := ParsePRURL(u)
		require.NoError(t, err, u)
		assert.Equal(t, Repo{Host: "github.com", Owner: "o", Name: "r"}, repo, u)
		assert.Equal(t, 12, n, u)
	}
	for _, u := range []string{
		"https://github.com/o/r",
		"https://github.com/o/r/issues/12",
		"https://github.com/o/r/pull/abc",
		"https://github.com/o/r/pull/0",
		"ftp://github.com/o/r/pull/12",
	} {
		_, _, err := ParsePRURL(u)
		assert.Error(t, err, u)
	}
}

func TestParseSpec(t *testing.T) {
	s, ok, err := ParseSpec("pr:")
	require.NoError(t, err)
	assert.True(t, ok)
	assert.True(t, s.Current)

	s, ok, err = ParseSpec("pr")
	require.NoError(t, err)
	assert.True(t, ok, "bare pr is the current branch's PR")
	assert.True(t, s.Current)

	s, ok, err = ParseSpec("pr:123")
	require.NoError(t, err)
	assert.True(t, ok)
	assert.Equal(t, 123, s.Number)
	assert.True(t, s.URLRepo.IsZero())

	s, ok, err = ParseSpec("https://github.com/o/r/pull/7/files")
	require.NoError(t, err)
	assert.True(t, ok)
	assert.Equal(t, 7, s.Number)
	assert.Equal(t, "github.com/o/r", s.URLRepo.String())

	for _, bad := range []string{"pr:abc", "pr:-1", "pr:0", "https://github.com/o/r"} {
		_, ok, err = ParseSpec(bad)
		assert.True(t, ok, bad)
		assert.Error(t, err, bad)
	}

	for _, ref := range []string{"main", "HEAD~2", "abc123", "origin/pr", "prfoo", "PR", "HEAD:pr:1"} {
		_, ok, err = ParseSpec(ref)
		assert.False(t, ok, ref)
		assert.NoError(t, err, ref)
	}
}

func TestRepoSame(t *testing.T) {
	a := Repo{Host: "github.com", Owner: "Owner", Name: "Repo"}
	assert.True(t, a.Same(Repo{Host: "GitHub.com", Owner: "owner", Name: "repo"}))
	assert.False(t, a.Same(Repo{Host: "github.com", Owner: "owner", Name: "other"}))
}

func TestParseRemoteURLRedactsCredentials(t *testing.T) {
	for _, u := range []string{
		"https://user:s3cret@github.com/o/r/extra",
		"https://s3cret@github.com/o/r/extra",
		"ftp://user:s3cret@github.com/o/r",
		"https://user:s3cret@github.com/o/r%zz",
	} {
		_, err := ParseRemoteURL(u)
		require.Error(t, err, u)
		assert.NotContains(t, err.Error(), "s3cret", u)
	}
	assert.Equal(t, "https://github.com/o/r", redactUserinfo("https://u:p@github.com/o/r"))
	assert.Equal(t, "git@github.com:o/r.git", redactUserinfo("git@github.com:o/r.git"))
}
