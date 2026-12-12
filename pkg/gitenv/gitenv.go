// Package gitenv builds the environment for git subprocesses.
//
// Every git invocation in dfd, tdb and rpt's shared packages should take its
// environment from here, so that the list of variables stripped and the rule
// for when they are stripped live in one place.
package gitenv

import (
	"os"
	"strings"
)

// RepoVars are the variables that point git at a repository, its object
// store, its index or a part of its ref namespace, plus GIT_QUARANTINE_PATH. When a command is pinned
// to a directory, an inherited value (a pre-commit hook sets GIT_DIR and
// GIT_INDEX_FILE, a linked worktree may carry GIT_COMMON_DIR) would send it
// to a different repository, so they are all stripped together.
var RepoVars = []string{
	"GIT_DIR",
	"GIT_WORK_TREE",
	"GIT_COMMON_DIR",
	"GIT_INDEX_FILE",
	"GIT_OBJECT_DIRECTORY",
	"GIT_ALTERNATE_OBJECT_DIRECTORIES",
	"GIT_IMPLICIT_WORK_TREE",
	"GIT_GRAFT_FILE",
	"GIT_SHALLOW_FILE",
	"GIT_NAMESPACE",
	"GIT_PREFIX",
	// Not a location, but git refuses every ref update while it is set (a
	// pre-receive hook exports it), even in a different repository.
	"GIT_QUARANTINE_PATH",
}

// Strip returns environ without any of RepoVars. Every other variable
// (HOME, XDG_CONFIG_HOME, GIT_CONFIG_*, ...) is kept.
func Strip(environ []string) []string {
	clean := make([]string, 0, len(environ))
	for _, e := range environ {
		if !isRepoVar(e) {
			clean = append(clean, e)
		}
	}
	return clean
}

func isRepoVar(e string) bool {
	name, _, _ := strings.Cut(e, "=")
	for _, v := range RepoVars {
		if name == v {
			return true
		}
	}
	return false
}

// For returns the environment for a git command run in dir, with extra
// appended (later entries win, as in os/exec).
//
// The process environment is always inherited. RepoVars are stripped only
// when dir is set: a command pinned to a directory must reach that repository,
// while a command run in the current directory must honour a GIT_DIR or
// GIT_WORK_TREE the user set, the same way the git CLI would.
//
// It returns nil when there is nothing to change, which exec.Cmd reads as
// "inherit the process environment".
func For(dir string, extra ...string) []string {
	if dir == "" && len(extra) == 0 {
		return nil
	}
	env := os.Environ()
	if dir != "" {
		env = Strip(env)
	}
	return append(env, extra...)
}
