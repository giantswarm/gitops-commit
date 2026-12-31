// Package provenance holds where GitOps files live: the Repository and the
// Location (repository, branch and directory), parsed from a repository URL
// or named by the caller. Each GitOps tool's resolver builds a Location from
// that tool's objects (target/flux for Flux). The package talks to no
// cluster.
package provenance

import (
	"errors"
	"fmt"
	"net/url"
	"path"
	"strings"
)

const (
	gitHubHost = "github.com"
	// gitHubSSHOver443Host is GitHub's SSH endpoint on port 443, for networks
	// that block port 22 (ssh://git@ssh.github.com:443/owner/name.git).
	gitHubSSHOver443Host = "ssh.github.com"
)

var (
	// ErrNoBranch is returned for a location without a branch: a GitOps
	// source that follows a tag, semver range or commit cannot receive a
	// commit.
	ErrNoBranch = errors.New("git repository follows no branch")
	// ErrNotGitHub is returned for a repository URL that is not a GitHub
	// owner/name repository.
	ErrNotGitHub = errors.New("not a GitHub repository URL")
	// ErrInvalidPath is returned for a directory or file name that is absolute
	// or leaves the location's directory.
	ErrInvalidPath = errors.New("path leaves the repository directory")
)

// Repository is a GitHub repository.
type Repository struct {
	Owner string
	Name  string
}

// String returns owner/name.
func (r Repository) String() string { return r.Owner + "/" + r.Name }

// Location is where a target's files live: a directory on a branch of a
// repository.
type Location struct {
	Repository Repository
	Branch     string
	// Directory is repository-relative without a leading "./" or trailing "/";
	// the empty string is the repository root.
	Directory string
}

// Path returns the repository-relative path of a file in the location. A name
// that is absolute or climbs out of the directory is refused.
func (l Location) Path(name string) (string, error) {
	if name == "" || strings.HasPrefix(name, "/") {
		return "", fmt.Errorf("%w: %q", ErrInvalidPath, name)
	}
	joined := path.Join(l.Directory, name)
	if l.Directory == "" {
		if joined == "." || joined == ".." || strings.HasPrefix(joined, "../") {
			return "", fmt.Errorf("%w: %q", ErrInvalidPath, name)
		}
		return joined, nil
	}
	if !strings.HasPrefix(joined, l.Directory+"/") {
		return "", fmt.Errorf("%w: %q", ErrInvalidPath, name)
	}
	return joined, nil
}

// Explicit returns the location the caller names: repository as owner/name,
// the branch, and a repository-relative directory ("" or "." for the root).
func Explicit(repository, branch, directory string) (Location, error) {
	owner, name, ok := strings.Cut(repository, "/")
	if !ok || owner == "" || name == "" || strings.Contains(name, "/") {
		return Location{}, fmt.Errorf("%w: repository %q is not owner/name", ErrNotGitHub, withoutUserinfo(repository))
	}
	if branch == "" {
		return Location{}, fmt.Errorf("%w: %s", ErrNoBranch, withoutUserinfo(repository))
	}
	dir, err := normalizeDirectory(directory)
	if err != nil {
		return Location{}, err
	}
	return Location{Repository: Repository{Owner: owner, Name: name}, Branch: branch, Directory: dir}, nil
}

// ParseRepositoryURL returns the GitHub repository a Flux GitRepository URL
// names, in its https, ssh:// or scp-like git@ form, with or without ".git",
// on github.com or on GitHub's SSH endpoint on port 443, ssh.github.com. An
// error quotes the URL without its userinfo, which can carry a credential.
func ParseRepositoryURL(raw string) (Repository, error) {
	host, repoPath, err := splitURL(raw)
	if err != nil {
		return Repository{}, err
	}
	if !strings.EqualFold(host, gitHubHost) && !strings.EqualFold(host, gitHubSSHOver443Host) {
		safe := withoutUserinfo(raw)
		if safeHost, _, err := splitURL(safe); err == nil && safeHost == host {
			return Repository{}, fmt.Errorf("%w: host %q in %q", ErrNotGitHub, host, safe)
		}
		// The host is not the host of the URL without its userinfo, so it can
		// be a part of the userinfo: a password with an unescaped "/", "?" or
		// "#" ends the parser's host early.
		return Repository{}, fmt.Errorf("%w: %q: host not quoted, the text before the last \"@\" can be userinfo", ErrNotGitHub, safe)
	}
	repoPath = strings.TrimSuffix(strings.Trim(repoPath, "/"), ".git")
	owner, name, ok := strings.Cut(repoPath, "/")
	if !ok || owner == "" || name == "" || strings.Contains(name, "/") {
		return Repository{}, fmt.Errorf("%w: %q", ErrNotGitHub, withoutUserinfo(raw))
	}
	return Repository{Owner: owner, Name: name}, nil
}

func splitURL(raw string) (host, repoPath string, err error) {
	if !strings.Contains(raw, "://") {
		// scp-like: git@github.com:owner/name.git
		hostPart, pathPart, ok := strings.Cut(raw, ":")
		if !ok {
			return "", "", fmt.Errorf("%w: %q", ErrNotGitHub, withoutUserinfo(raw))
		}
		if _, h, hasUser := strings.Cut(hostPart, "@"); hasUser {
			hostPart = h
		}
		return hostPart, pathPart, nil
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", "", fmt.Errorf("%w: %q: %w", ErrNotGitHub, withoutUserinfo(raw), parseError(raw))
	}
	return u.Hostname(), u.Path, nil
}

// withoutUserinfo returns s without the user[:password]@ part in front of
// its host, so that an error can quote a repository URL that carries a
// credential. Everything before the last "@" goes, except a "scheme://" in
// front of it: a password with an unescaped "/", "?" or "#" in it does not
// end where a URL parser ends the userinfo, so only the last "@" is a safe
// bound. An "@" after the host is rare in a repository URL; there the error
// quotes less of the URL, never the credential.
func withoutUserinfo(s string) string {
	at := strings.LastIndex(s, "@")
	if at < 0 {
		return s
	}
	if scheme, _, ok := strings.Cut(s[:at], "://"); ok && isScheme(scheme) {
		return scheme + "://" + s[at+1:]
	}
	return s[at+1:]
}

// isScheme reports whether s is a URL scheme (RFC 3986): a letter, then
// letters, digits, "+", "-" or ".". A "://" in a password does not make the
// text in front of it a scheme.
func isScheme(s string) bool {
	for i, c := range s {
		switch {
		case 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z':
		case i > 0 && ('0' <= c && c <= '9' || c == '+' || c == '-' || c == '.'):
		default:
			return false
		}
	}
	return s != ""
}

// parseError is url.Parse's error for raw, for a URL that does not parse,
// without the URL's userinfo: the parser's own error quotes raw and can quote
// a part of the password. When the URL parses once its userinfo is gone, the
// userinfo was what did not parse.
func parseError(raw string) error {
	safe := withoutUserinfo(raw)
	if _, err := url.Parse(safe); err != nil {
		return err
	}
	return &url.Error{Op: "parse", URL: safe, Err: errors.New("invalid userinfo")}
}

// normalizeDirectory turns a Flux spec.path into a repository-relative
// directory: "./x/" and "x" become "x"; "", "." and "./" become "".
func normalizeDirectory(p string) (string, error) {
	if p == "" {
		return "", nil
	}
	if strings.HasPrefix(p, "/") {
		return "", fmt.Errorf("%w: %q", ErrInvalidPath, p)
	}
	cleaned := path.Clean(p)
	if cleaned == "." {
		return "", nil
	}
	if cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return "", fmt.Errorf("%w: %q", ErrInvalidPath, p)
	}
	return cleaned, nil
}
