package forge

import (
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

// ParseRemoteURL parses a git remote URL into a Repo. It accepts the forms
// git does for hosted repos:
//
//	https://github.com/owner/repo.git   (also http, git, ssh, user@ and :port)
//	ssh://git@github.com/owner/repo.git
//	git@github.com:owner/repo.git       (scp-like)
//
// The host is lower-cased; owner and name keep their case.
func ParseRemoteURL(raw string) (Repo, error) {
	s := strings.TrimSpace(raw)
	shown := redactUserinfo(s) // never put credentials in an error
	var host, path string
	if strings.Contains(s, "://") {
		u, err := url.Parse(s)
		if err != nil {
			var ue *url.Error
			if errors.As(err, &ue) {
				err = ue.Err // url.Error repeats the raw URL
			}
			return Repo{}, fmt.Errorf("parse remote URL %q: %w", shown, err)
		}
		switch u.Scheme {
		case "https", "http", "ssh", "git", "git+ssh", "ssh+git":
		default:
			return Repo{}, fmt.Errorf("remote URL %q: unsupported scheme %q", shown, u.Scheme)
		}
		host, path = u.Hostname(), u.Path
	} else if at := strings.Index(s, ":"); at > 0 && !strings.Contains(s[:at], "/") {
		// scp-like: [user@]host:owner/repo
		host, path = s[:at], s[at+1:]
		if i := strings.LastIndex(host, "@"); i >= 0 {
			host = host[i+1:]
		}
	} else {
		return Repo{}, fmt.Errorf("remote URL %q is not a hosted repo URL", shown)
	}

	path = strings.Trim(path, "/")
	path = strings.TrimSuffix(path, ".git")
	parts := strings.Split(path, "/")
	if host == "" || len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return Repo{}, fmt.Errorf("remote URL %q is not of the form host/owner/repo", shown)
	}
	return Repo{Host: strings.ToLower(host), Owner: parts[0], Name: parts[1]}, nil
}

// redactUserinfo drops any user[:password]@ from a scheme://authority URL,
// where a remote URL may carry a token. Other forms are returned unchanged.
func redactUserinfo(s string) string {
	i := strings.Index(s, "://")
	if i < 0 {
		return s
	}
	rest := s[i+3:]
	end := strings.IndexAny(rest, "/?#")
	if end < 0 {
		end = len(rest)
	}
	at := strings.LastIndex(rest[:end], "@")
	if at < 0 {
		return s
	}
	return s[:i+3] + rest[at+1:]
}

// ParsePRURL parses a pull request web URL such as
// https://github.com/owner/repo/pull/123 (trailing path like /files, a query
// or a fragment is allowed).
func ParsePRURL(raw string) (Repo, int, error) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return Repo{}, 0, fmt.Errorf("%q is not a pull request URL", raw)
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) < 4 || parts[2] != "pull" || parts[0] == "" || parts[1] == "" {
		return Repo{}, 0, fmt.Errorf("%q is not a pull request URL", raw)
	}
	n, err := strconv.Atoi(parts[3])
	if err != nil || n <= 0 {
		return Repo{}, 0, fmt.Errorf("%q: invalid pull request number %q", raw, parts[3])
	}
	return Repo{Host: strings.ToLower(u.Hostname()), Owner: parts[0], Name: parts[1]}, n, nil
}

// Spec is a pull request as the user wrote it in place of a ref.
type Spec struct {
	Raw     string
	Number  int  // 0 when Current is set
	Current bool // bare "pr" or "pr:": the current branch's pull request
	URLRepo Repo // set when Raw was a URL; the PR must belong to this repo
}

// SpecPrefix is the prefix that marks a ref as a pull request.
const SpecPrefix = "pr:"

// BareSpec, the exact word "pr", is shorthand for the current branch's pull
// request, like bare "pr:". Resolve and Load refuse it when "pr" is also a
// git ref, so neither meaning silently wins.
const BareSpec = "pr"

// ParseSpec recognises "pr:N", bare "pr" or "pr:", and pull request URLs. ok
// is false when s is none of those (an ordinary ref, including "prfoo"); err
// is set when s looks like a spec but is malformed (e.g. "pr:abc").
func ParseSpec(s string) (spec Spec, ok bool, err error) {
	switch {
	case s == SpecPrefix || s == BareSpec:
		return Spec{Raw: s, Current: true}, true, nil
	case strings.HasPrefix(s, SpecPrefix):
		n, convErr := strconv.Atoi(strings.TrimPrefix(s, SpecPrefix))
		if convErr != nil || n <= 0 {
			return Spec{}, true, fmt.Errorf("%q: expected pr:<number> or bare pr:", s)
		}
		return Spec{Raw: s, Number: n}, true, nil
	case strings.HasPrefix(s, "https://") || strings.HasPrefix(s, "http://"):
		repo, n, parseErr := ParsePRURL(s)
		if parseErr != nil {
			return Spec{}, true, parseErr
		}
		return Spec{Raw: s, Number: n, URLRepo: repo}, true, nil
	}
	return Spec{}, false, nil
}
