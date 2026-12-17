package gitlab_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/giantswarm/gitops-commit/forge"
	"github.com/giantswarm/gitops-commit/forge/gitlab"
)

const commit = "1234567890abcdef1234567890abcdef12345678"

var project = forge.Repository{Owner: "group/team", Name: "repo"}

func TestReadCommitFromConfiguredAPI(t *testing.T) {
	const committedAt = "2026-12-17T01:02:03Z"
	api := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.EscapedPath() != "/proxy/projects/42/repository/commits/feature%2Fbranch" {
			t.Errorf("unexpected path: %s", request.URL.EscapedPath())
			writer.WriteHeader(http.StatusBadRequest)
			return
		}
		_, _ = fmt.Fprintf(writer, `{"id":%q,"committed_date":%q}`, commit, committedAt)
	}))
	t.Cleanup(api.Close)
	reader, err := gitlab.NewWithAPI("https://gitlab.example", api.URL+"/proxy", api.Client())
	require.NoError(t, err)
	revision, err := reader.ReadCommit(t.Context(), "42", "feature/branch")
	require.NoError(t, err)
	require.Equal(t, commit, revision.ID)
	require.Equal(t, committedAt, revision.CommittedAt.Format(time.RFC3339))
	require.Equal(t, "https://gitlab.example/group/team/repo/-/commit/"+commit, reader.CommitURL(project, revision.ID))
}

func TestReadPinnedRevision(t *testing.T) {
	const projectPath = "/gitlab/api/v4/projects/group%2Fteam%2Frepo/repository/"
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		switch request.URL.EscapedPath() {
		case projectPath + "branches/feature%2Fbranch":
			_, _ = fmt.Fprintf(writer, `{"commit":{"id":%q}}`, commit)
		case projectPath + "commits/" + commit:
			_, _ = fmt.Fprintf(writer, `{"id":%q}`, commit)
		case projectPath + "files/dir%2Fmy%20file/raw":
			if request.URL.Query().Get("ref") != commit {
				t.Error("file request changed the pinned commit")
			}
			_, _ = writer.Write([]byte{0, 0xff})
		case projectPath + "tree":
			query := request.URL.Query()
			if query.Get("ref") != commit || query.Get("path") != "dir" || query.Get("recursive") != trueQueryValue || query.Get("pagination") != "keyset" {
				t.Errorf("unexpected tree query: %v", query)
			}
			switch query.Get("page_token") {
			case "":
				writer.Header().Set("Link", `<https://somewhere-else.invalid/?page_token=abc>; rel="next"`)
				_, _ = fmt.Fprint(writer, `[{"type":"blob","path":"dir/z"},{"type":"tree","path":"dir/sub"}]`)
			case "abc":
				_, _ = fmt.Fprint(writer, `[{"type":"blob","path":"dir/sub/a"},{"type":"commit","path":"dir/submodule"}]`)
			default:
				t.Error("unexpected tree page token")
				writer.WriteHeader(http.StatusBadRequest)
			}
		default:
			t.Errorf("unexpected path: %s", request.URL.EscapedPath())
			writer.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)

	reader, err := gitlab.New(server.URL+"/gitlab", server.Client())
	require.NoError(t, err)
	head, err := reader.Head(t.Context(), project, "feature/branch")
	require.NoError(t, err)
	require.Equal(t, commit, head)

	files, err := reader.ListFiles(t.Context(), project, head, "dir")
	require.NoError(t, err)
	require.Equal(t, []string{"dir/sub/a", "dir/z"}, files)

	content, err := reader.ReadFile(t.Context(), project, head, "dir/my file")
	require.NoError(t, err)
	require.Equal(t, []byte{0, 0xff}, content)
	require.Equal(t, server.URL+"/gitlab/group/team/repo/-/commit/"+commit, reader.CommitURL(project, head))
	require.Equal(t, server.URL+"/gitlab/group/team/repo/-/blob/"+commit+"/dir/my%20file", reader.FileURL(project, head, "dir/my file"))
}

func TestMissingFileDirectoryAndRevision(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Query().Get("stats") == falseQueryValue && request.URL.Query().Get("ref") == "" &&
			request.URL.EscapedPath() == "/api/v4/projects/group%2Fteam%2Frepo/repository/commits/main" {
			_, _ = fmt.Fprintf(writer, `{"id":%q}`, commit)
			return
		}
		writer.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(server.Close)
	reader, err := gitlab.New(server.URL, server.Client())
	require.NoError(t, err)

	files, err := reader.ListFiles(t.Context(), project, "main", "missing")
	require.NoError(t, err)
	require.Empty(t, files)
	_, err = reader.ListFiles(t.Context(), project, commit, "missing")
	require.ErrorIs(t, err, forge.ErrFileNotFound)
	_, err = reader.ReadFile(t.Context(), project, "main", "missing")
	require.ErrorIs(t, err, forge.ErrFileNotFound)
}

func TestRedirectAndAuthorizationFailures(t *testing.T) {
	otherHost := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		t.Error("followed a redirect with the caller's HTTP client")
	}))
	t.Cleanup(otherHost.Close)

	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Query().Get("ref") == "redirect" {
			http.Redirect(writer, request, otherHost.URL, http.StatusFound)
			return
		}
		http.Error(writer, "sensitive response content", http.StatusForbidden)
	}))
	t.Cleanup(server.Close)
	reader, err := gitlab.New(server.URL, server.Client())
	require.NoError(t, err)
	_, err = reader.ReadFile(t.Context(), project, "redirect", "file")
	require.ErrorContains(t, err, "HTTP 302")
	_, err = reader.ReadFile(t.Context(), project, "main", "file")
	var authError *forge.AuthError
	require.ErrorAs(t, err, &authError)
	require.Equal(t, http.StatusForbidden, authError.Status)
	require.NotContains(t, err.Error(), "sensitive response content")
}

func TestRejectsDotSegments(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		t.Error("invalid input reached GitLab")
	}))
	t.Cleanup(server.Close)
	reader, err := gitlab.New(server.URL, server.Client())
	require.NoError(t, err)

	invalidProject := forge.Repository{Owner: "a/..", Name: "b"}
	_, err = reader.Head(t.Context(), invalidProject, "main")
	require.ErrorIs(t, err, forge.ErrInvalidRequest)
	_, err = reader.Head(t.Context(), project, "..")
	require.ErrorIs(t, err, forge.ErrInvalidRequest)
	_, err = reader.ReadFile(t.Context(), project, "main", "../file")
	require.ErrorIs(t, err, forge.ErrInvalidRequest)
	_, err = reader.ListFiles(t.Context(), project, "main", ".")
	require.ErrorIs(t, err, forge.ErrInvalidRequest)
	require.Empty(t, reader.FileURL(project, "..", "file"))
}
