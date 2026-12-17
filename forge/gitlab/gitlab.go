// Package gitlab reads repository revisions through the GitLab REST API.
package gitlab

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/giantswarm/gitops-commit/forge"
	"github.com/giantswarm/gitops-commit/forge/internal/remote"
)

// Reader reads repositories on one GitLab instance using the caller's HTTP client.
type Reader struct {
	web    *url.URL
	client http.Client
}

var (
	_ forge.Reader     = (*Reader)(nil)
	_ forge.Lister     = (*Reader)(nil)
	_ forge.HeadReader = (*Reader)(nil)
	_ forge.Linker     = (*Reader)(nil)
)

// New builds a reader for a configured GitLab web URL. The client supplies
// credentials scoped to that instance. A nil client reads public repositories.
func New(webURL string, client *http.Client) (*Reader, error) {
	if webURL == "" {
		webURL = "https://gitlab.com"
	}
	web, err := url.Parse(webURL)
	if err != nil || (web.Scheme != "http" && web.Scheme != "https") || web.Hostname() == "" ||
		web.User != nil || web.RawQuery != "" || web.ForceQuery || web.Fragment != "" {
		return nil, fmt.Errorf("%w: expected an absolute GitLab web URL", forge.ErrInvalidRequest)
	}
	if client == nil {
		client = http.DefaultClient
	}
	scoped := *client
	// A credential-bearing transport can add the token back after net/http drops it.
	scoped.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	return &Reader{web: web, client: scoped}, nil
}

// Head returns the commit at the head of branch.
func (g *Reader) Head(ctx context.Context, repo forge.Repository, branch string) (string, error) {
	const operation = forge.OpHead
	if err := validateRepository(repo); err != nil {
		return "", err
	}
	if !validPath(branch) {
		return "", fmt.Errorf("%s: %w: invalid branch", operation, forge.ErrInvalidRequest)
	}
	endpoint := g.endpoint(repo, "branches", url.PathEscape(branch))
	var result struct {
		Commit struct {
			ID string `json:"id"`
		} `json:"commit"`
	}
	if _, err := g.readJSON(ctx, operation, endpoint, &result); err != nil {
		return "", err
	}
	return commitID(operation, result.Commit.ID)
}

// ReadFile returns the raw content of path at ref.
func (g *Reader) ReadFile(ctx context.Context, repo forge.Repository, ref, path string) ([]byte, error) {
	const operation = forge.OpReadFile
	if err := validateRepository(repo); err != nil {
		return nil, err
	}
	if !validPath(path) || !validPath(ref) {
		return nil, fmt.Errorf("%s: %w: invalid ref or file path", operation, forge.ErrInvalidRequest)
	}
	endpoint := g.endpoint(repo, "files", url.PathEscape(path), "raw")
	endpoint.RawQuery = url.Values{"ref": {ref}}.Encode()
	response, err := g.get(ctx, operation, endpoint)
	var status *statusError
	if errors.As(err, &status) && status.code == http.StatusNotFound {
		return nil, fmt.Errorf("%s: %w", operation, forge.ErrFileNotFound)
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = response.Body.Close() }()
	var content bytes.Buffer
	if _, err := content.ReadFrom(response.Body); err != nil {
		return nil, fmt.Errorf("%s: read response: %w", operation, err)
	}
	return content.Bytes(), nil
}

// ListFiles returns the sorted repository-relative paths under dir.
func (g *Reader) ListFiles(ctx context.Context, repo forge.Repository, ref, dir string) ([]string, error) {
	const operation = forge.OpListFiles
	if err := validateRepository(repo); err != nil {
		return nil, err
	}
	if !validPath(ref) || (dir != "" && !validPath(dir)) {
		return nil, fmt.Errorf("%s: %w: invalid ref or directory", operation, forge.ErrInvalidRequest)
	}
	sha, err := g.resolve(ctx, repo, ref)
	if err != nil {
		return nil, err
	}
	endpoint := g.endpoint(repo, "tree")
	parameters := url.Values{
		"ref": {sha}, "recursive": {"true"}, "pagination": {"keyset"}, "per_page": {"100"},
	}
	if dir != "" {
		parameters.Set("path", dir)
	}
	var files []string
	seenCursors := make(map[string]struct{})
	for {
		endpoint.RawQuery = parameters.Encode()
		var entries []struct {
			Type string `json:"type"`
			Path string `json:"path"`
		}
		headers, err := g.readJSON(ctx, operation, endpoint, &entries)
		var status *statusError
		if dir != "" && len(seenCursors) == 0 && errors.As(err, &status) && status.code == http.StatusNotFound {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		for _, entry := range entries {
			if entry.Type == "blob" {
				files = append(files, entry.Path)
			}
		}

		cursor, err := nextCursor(headers)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", operation, err)
		}
		if cursor == "" {
			slices.Sort(files)
			return files, nil
		}
		if _, repeated := seenCursors[cursor]; repeated {
			return nil, fmt.Errorf("%s: repeated page token", operation)
		}
		seenCursors[cursor] = struct{}{}
		parameters.Set("page_token", cursor)
	}
}

func (g *Reader) resolve(ctx context.Context, repo forge.Repository, ref string) (string, error) {
	const operation = forge.OpListFiles
	endpoint := g.endpoint(repo, "commits", url.PathEscape(ref))
	endpoint.RawQuery = "stats=false"
	var result struct {
		ID string `json:"id"`
	}
	_, err := g.readJSON(ctx, operation, endpoint, &result)
	var status *statusError
	if remote.IsCommitSHA(ref) && errors.As(err, &status) && status.code == http.StatusNotFound {
		return "", fmt.Errorf("%s: %w", operation, forge.ErrFileNotFound)
	}
	if err != nil {
		return "", err
	}
	return commitID(operation, result.ID)
}

func commitID(operation, value string) (string, error) {
	if !remote.IsCommitSHA(value) {
		return "", fmt.Errorf("%s: GitLab returned an invalid commit ID", operation)
	}
	return value, nil
}

var nextLink = regexp.MustCompile(`<([^>]+)>;[ \t]*rel="next"`)

func nextCursor(headers http.Header) (string, error) {
	for _, header := range headers.Values("Link") {
		match := nextLink.FindStringSubmatch(header)
		if match == nil {
			continue
		}
		link, err := url.Parse(match[1])
		if err != nil {
			return "", errors.New("invalid GitLab pagination link")
		}
		// Keep the credential, endpoint, revision, and path bound to the original request.
		cursor := link.Query().Get("page_token")
		if cursor == "" {
			return "", errors.New("GitLab pagination link has no page token")
		}
		return cursor, nil
	}
	return "", nil
}

// CommitURL links to a commit on the GitLab web interface.
func (g *Reader) CommitURL(repo forge.Repository, sha string) string {
	if validateRepository(repo) != nil || !remote.IsCommitSHA(sha) {
		return ""
	}
	return g.withEscapedPath(escapePath(repo.String()), "-", "commit", url.PathEscape(sha)).String()
}

// FileURL links to a file at ref on the GitLab web interface.
func (g *Reader) FileURL(repo forge.Repository, ref, path string) string {
	if validateRepository(repo) != nil || !validPath(ref) || !validPath(path) {
		return ""
	}
	return g.withEscapedPath(escapePath(repo.String()), "-", "blob", url.PathEscape(ref), escapePath(path)).String()
}

func escapePath(path string) string {
	segments := strings.Split(path, "/")
	for index := range segments {
		segments[index] = url.PathEscape(segments[index])
	}
	return strings.Join(segments, "/")
}

func validateRepository(repo forge.Repository) error {
	if !validPath(repo.Owner) || !validPath(repo.Name) || strings.Contains(repo.Name, "/") {
		return fmt.Errorf("%w: invalid project namespace or name", forge.ErrInvalidRequest)
	}
	return nil
}

func validPath(path string) bool {
	for segment := range strings.SplitSeq(path, "/") {
		if segment == "" || segment == "." || segment == ".." {
			return false
		}
	}
	return true
}

func (g *Reader) endpoint(repo forge.Repository, segments ...string) *url.URL {
	path := []string{"api", "v4", "projects", url.PathEscape(repo.String()), "repository"}
	return g.withEscapedPath(append(path, segments...)...)
}

func (g *Reader) withEscapedPath(segments ...string) *url.URL {
	target := *g.web
	target.RawPath = strings.TrimRight(target.EscapedPath(), "/") + "/" + strings.Join(segments, "/")
	// EscapedPath and each caller-supplied segment already have valid percent encoding.
	target.Path, _ = url.PathUnescape(target.RawPath)
	return &target
}

type statusError struct {
	operation string
	code      int
}

func (e *statusError) Error() string {
	return fmt.Sprintf("%s: GitLab returned HTTP %d", e.operation, e.code)
}

func (g *Reader) get(ctx context.Context, operation string, endpoint *url.URL) (*http.Response, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
	if err != nil {
		return nil, fmt.Errorf("%s: build request: %w", operation, err)
	}
	response, err := g.client.Do(request)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", operation, err)
	}
	if response.StatusCode == http.StatusOK {
		return response, nil
	}
	_ = response.Body.Close()
	switch response.StatusCode {
	case http.StatusUnauthorized, http.StatusForbidden:
		return nil, &forge.AuthError{Op: operation, Status: response.StatusCode}
	default:
		return nil, &statusError{operation: operation, code: response.StatusCode}
	}
}

func (g *Reader) readJSON(ctx context.Context, operation string, endpoint *url.URL, result any) (http.Header, error) {
	response, err := g.get(ctx, operation, endpoint)
	if err != nil {
		return nil, err
	}
	defer func() { _ = response.Body.Close() }()
	if err := json.NewDecoder(response.Body).Decode(result); err != nil {
		return nil, fmt.Errorf("%s: decode GitLab response: %w", operation, err)
	}
	return response.Header, nil
}
