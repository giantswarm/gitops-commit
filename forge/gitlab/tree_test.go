package gitlab_test

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/giantswarm/gitops-commit/forge"
	"github.com/giantswarm/gitops-commit/forge/gitlab"
)

const repositoryPath = "/api/v4/projects/group%2Fteam%2Frepo/repository/"

func newReader(t *testing.T, handler http.HandlerFunc) *gitlab.Reader {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	reader, err := gitlab.New(server.URL, server.Client())
	require.NoError(t, err)
	return reader
}

// treePages serves three files on two pages below dir "skills".
func treePages(t *testing.T, sizes *[]string) http.HandlerFunc {
	return func(writer http.ResponseWriter, request *http.Request) {
		query := request.URL.Query()
		if request.URL.EscapedPath() != repositoryPath+"tree" || query.Get("ref") != commit || query.Get("path") != "skills" {
			t.Errorf("unexpected request: %s", request.URL)
		}
		*sizes = append(*sizes, query.Get("per_page"))
		switch query.Get("page_token") {
		case "":
			writer.Header().Set("Link", `<https://elsewhere.invalid/?page_token=next>; rel="next"`)
			_, _ = fmt.Fprint(writer, `[{"id":"b2","type":"blob","path":"skills/b"},{"id":"t1","type":"tree","path":"skills/sub"}]`)
		case "next":
			_, _ = fmt.Fprint(writer, `[{"id":"c3","type":"blob","path":"skills/sub/c"},{"id":"a1","type":"blob","path":"skills/a"},{"id":"m1","type":"commit","path":"skills/module"}]`)
		default:
			t.Errorf("unexpected page token: %s", query.Get("page_token"))
		}
	}
}

func TestListBlobs(t *testing.T) {
	var sizes []string
	reader := newReader(t, treePages(t, &sizes))
	tree, err := reader.ListBlobs(t.Context(), project, commit, "skills", 0)
	require.NoError(t, err)
	require.Equal(t, gitlab.Tree{Blobs: []gitlab.Blob{
		{Path: "skills/a", ID: "a1"}, {Path: "skills/b", ID: "b2"}, {Path: "skills/sub/c", ID: "c3"},
	}}, tree)
	require.Equal(t, []string{"100", "100"}, sizes)
}

func TestListBlobsStopsAtTheLimit(t *testing.T) {
	var sizes []string
	reader := newReader(t, treePages(t, &sizes))
	tree, err := reader.ListBlobs(t.Context(), project, commit, "skills", 2)
	require.NoError(t, err)
	require.Equal(t, gitlab.Tree{Blobs: []gitlab.Blob{{Path: "skills/b", ID: "b2"}}, Truncated: true}, tree)
	require.Equal(t, []string{"2"}, sizes)
}

func TestListBlobsRefusesInvalidRequests(t *testing.T) {
	reader := newReader(t, func(_ http.ResponseWriter, request *http.Request) {
		t.Errorf("unexpected request: %s", request.URL)
	})
	for name, call := range map[string]struct {
		commit, dir string
		limit       int
	}{
		"branch":        {commit: "main"},
		"dot segment":   {commit: commit, dir: "a/../b"},
		"empty segment": {commit: commit, dir: "a//b"},
		"limit":         {commit: commit, limit: -1},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := reader.ListBlobs(t.Context(), project, call.commit, call.dir, call.limit)
			require.ErrorIs(t, err, forge.ErrInvalidRequest)
		})
	}
	_, err := reader.StatFile(t.Context(), project, commit, "../secret")
	require.ErrorIs(t, err, forge.ErrInvalidRequest)
}

func TestMissingTree(t *testing.T) {
	reader := newReader(t, http.NotFound)
	_, err := reader.ListBlobs(t.Context(), project, commit, "skills", 0)
	require.ErrorIs(t, err, forge.ErrFileNotFound)
}

func TestMissingLaterTreePageIsNotAnEmptyDirectory(t *testing.T) {
	reader := newReader(t, func(writer http.ResponseWriter, request *http.Request) {
		switch {
		case request.URL.EscapedPath() == repositoryPath+"commits/"+commit:
			_, _ = fmt.Fprintf(writer, `{"id":%q}`, commit)
		case request.URL.Query().Get("page_token") == "":
			writer.Header().Set("Link", `<https://elsewhere.invalid/?page_token=next>; rel="next"`)
			_, _ = fmt.Fprint(writer, `[{"id":"a1","type":"blob","path":"skills/a"}]`)
		default:
			http.NotFound(writer, request)
		}
	})
	_, err := reader.ListFiles(t.Context(), project, commit, "skills")
	require.Error(t, err)
	_, err = reader.ListBlobs(t.Context(), project, commit, "skills", 0)
	require.Error(t, err)
	require.NotErrorIs(t, err, forge.ErrFileNotFound)
}

func TestStatFile(t *testing.T) {
	reader := newReader(t, func(writer http.ResponseWriter, request *http.Request) {
		if request.Method != http.MethodHead || request.URL.Query().Get("ref") != commit {
			t.Errorf("unexpected request: %s %s", request.Method, request.URL)
		}
		switch request.URL.EscapedPath() {
		case repositoryPath + "files/dir%2Fmy%20file":
			writer.Header().Set("X-Gitlab-Size", "42")
			writer.Header().Set("X-Gitlab-Blob-Id", "b1")
		case repositoryPath + "files/no-size":
		default:
			http.NotFound(writer, request)
		}
	})
	info, err := reader.StatFile(t.Context(), project, commit, "dir/my file")
	require.NoError(t, err)
	require.Equal(t, gitlab.FileInfo{Size: 42, BlobID: "b1"}, info)
	_, err = reader.StatFile(t.Context(), project, commit, "missing")
	require.ErrorIs(t, err, forge.ErrFileNotFound)
	_, err = reader.StatFile(t.Context(), project, commit, "no-size")
	require.ErrorContains(t, err, "no file size")
}

func TestStatusErrorCarriesTheStatus(t *testing.T) {
	reader := newReader(t, func(writer http.ResponseWriter, _ *http.Request) {
		writer.WriteHeader(http.StatusTooManyRequests)
	})
	_, err := reader.ReadCommit(t.Context(), "group/team/repo", "main")
	status, ok := errors.AsType[*gitlab.StatusError](err)
	require.True(t, ok, "%v", err)
	require.Equal(t, http.StatusTooManyRequests, status.Status)
}
