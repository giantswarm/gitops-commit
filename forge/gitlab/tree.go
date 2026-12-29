package gitlab

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/giantswarm/gitops-commit/forge"
	"github.com/giantswarm/gitops-commit/forge/internal/remote"
)

// treePageSize is the largest page GitLab serves of a repository tree.
const treePageSize = 100

// Blob is one file of a repository tree.
type Blob struct {
	// Path is repository-relative.
	Path string
	// ID is the Git object ID of the content.
	ID string
}

// Tree holds the files below one directory at one commit.
type Tree struct {
	// Blobs are sorted by path.
	Blobs []Blob
	// Truncated reports that the directory has entries past the limit.
	Truncated bool
}

// ListBlobs returns the files below dir, or of the whole repository when dir
// is empty, at a full commit SHA. GitLab serves a tree in pages of 100
// entries, files and directories alike; limit bounds the entries read, and 0
// reads them all. A commit or directory that does not exist is
// [forge.ErrFileNotFound].
func (g *Reader) ListBlobs(ctx context.Context, repo forge.Repository, commit, dir string, limit int) (Tree, error) {
	const operation = "list blobs"
	if err := validateRepository(repo); err != nil {
		return Tree{}, err
	}
	if !remote.IsCommitSHA(commit) || (dir != "" && !validPath(dir)) || limit < 0 {
		return Tree{}, fmt.Errorf("%s: %w: invalid commit, directory or limit", operation, forge.ErrInvalidRequest)
	}
	var tree Tree
	truncated, err := g.walkTree(ctx, operation, repo, commit, dir, limit, func(entry treeEntry) {
		tree.Blobs = append(tree.Blobs, Blob{Path: entry.Path, ID: entry.ID})
	})
	if isNotFound(err) {
		return Tree{}, fmt.Errorf("%s: %w", operation, forge.ErrFileNotFound)
	}
	if err != nil {
		return Tree{}, err
	}
	tree.Truncated = truncated
	slices.SortFunc(tree.Blobs, func(a, b Blob) int { return strings.Compare(a.Path, b.Path) })
	return tree, nil
}

// FileInfo describes a file without its content.
type FileInfo struct {
	// Size is in bytes.
	Size int64
	// BlobID is the Git object ID of the content.
	BlobID string
}

// StatFile reads the size and blob ID of the file at path at ref without
// transferring its content. A file that does not exist, and a directory, is
// [forge.ErrFileNotFound].
func (g *Reader) StatFile(ctx context.Context, repo forge.Repository, ref, path string) (FileInfo, error) {
	const operation = "stat file"
	if err := validateRepository(repo); err != nil {
		return FileInfo{}, err
	}
	if !validPath(path) || !validPath(ref) {
		return FileInfo{}, fmt.Errorf("%s: %w: invalid ref or file path", operation, forge.ErrInvalidRequest)
	}
	response, err := g.do(ctx, operation, http.MethodHead, g.fileEndpoint(repo, ref, path))
	if isNotFound(err) {
		return FileInfo{}, fmt.Errorf("%s: %w", operation, forge.ErrFileNotFound)
	}
	if err != nil {
		return FileInfo{}, err
	}
	_ = response.Body.Close()
	size, err := strconv.ParseInt(response.Header.Get("X-Gitlab-Size"), 10, 64)
	if err != nil || size < 0 {
		return FileInfo{}, fmt.Errorf("%s: GitLab returned no file size", operation)
	}
	return FileInfo{Size: size, BlobID: response.Header.Get("X-Gitlab-Blob-Id")}, nil
}

type treeEntry struct {
	ID   string `json:"id"`
	Type string `json:"type"`
	Path string `json:"path"`
}

// walkTree calls visit for every blob below dir at sha, reading at most limit
// tree entries (0: all), and reports whether entries are left. A 404 is a
// revision or directory that does not exist.
func (g *Reader) walkTree(ctx context.Context, operation string, repo forge.Repository, sha, dir string, limit int, visit func(treeEntry)) (bool, error) {
	endpoint := g.endpoint(repo, "tree")
	parameters := url.Values{"ref": {sha}, "recursive": {"true"}, "pagination": {"keyset"}}
	if dir != "" {
		parameters.Set("path", dir)
	}
	seenCursors := make(map[string]struct{})
	for read := 0; ; {
		size := treePageSize
		if limit > 0 {
			size = min(size, limit-read)
		}
		parameters.Set("per_page", strconv.Itoa(size))
		endpoint.RawQuery = parameters.Encode()
		var entries []treeEntry
		headers, err := g.readJSON(ctx, operation, endpoint, &entries)
		if read > 0 && isNotFound(err) {
			// Only the first page tells whether the directory exists.
			return false, fmt.Errorf("%s: GitLab lost the tree between two pages", operation)
		}
		if err != nil {
			return false, err
		}
		for _, entry := range entries {
			if entry.Type == "blob" {
				visit(entry)
			}
		}
		read += len(entries)

		cursor, err := nextCursor(headers)
		if err != nil {
			return false, fmt.Errorf("%s: %w", operation, err)
		}
		if cursor == "" {
			return false, nil
		}
		if limit > 0 && read >= limit {
			return true, nil
		}
		if _, repeated := seenCursors[cursor]; repeated {
			return false, fmt.Errorf("%s: repeated page token", operation)
		}
		seenCursors[cursor] = struct{}{}
		parameters.Set("page_token", cursor)
	}
}
