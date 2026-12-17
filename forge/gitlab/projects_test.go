package gitlab_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/giantswarm/gitops-commit/forge"
	"github.com/giantswarm/gitops-commit/forge/gitlab"
)

const (
	trueQueryValue  = "true"
	falseQueryValue = "false"
)

func TestReadProjectMetadataFromConfiguredAPI(t *testing.T) {
	const projectJSON = `{
		"id":42,"path":"repo","path_with_namespace":"group/sub/repo","default_branch":"main",
		"http_url_to_repo":"https://gitlab.example/group/sub/repo.git","last_activity_at":"2026-12-17T01:02:03Z",
		"topics":["fleet"],"statistics":{"repository_size":1030},"forked_from_project":{"id":12},"archived":true
	}`
	api := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		switch request.URL.EscapedPath() {
		case "/proxy/projects/42", "/proxy/projects/group%2Fsub%2Frepo":
			if request.URL.Query().Get("statistics") != trueQueryValue {
				t.Error("statistics was not requested")
			}
			_, _ = fmt.Fprint(writer, projectJSON)
		case "/proxy/projects/hidden":
			writer.WriteHeader(http.StatusNotFound)
		case "/proxy/projects/denied":
			writer.WriteHeader(http.StatusForbidden)
		default:
			t.Errorf("unexpected GitLab request: %s", request.URL.EscapedPath())
			writer.WriteHeader(http.StatusBadRequest)
		}
	}))
	t.Cleanup(api.Close)
	reader, err := gitlab.NewWithAPI("https://gitlab.example", api.URL+"/proxy", api.Client())
	require.NoError(t, err)
	for _, id := range []string{"42", "group/sub/repo"} {
		value, found, err := reader.ReadProject(t.Context(), id, true)
		require.NoError(t, err)
		require.True(t, found)
		require.Equal(t, gitlab.Project{
			ID: 42, Path: "repo", PathWithNamespace: "group/sub/repo", DefaultBranch: "main",
			CloneURL: "https://gitlab.example/group/sub/repo.git", Topics: []string{"fleet"},
			LastActivityAt: time.Date(2026, 12, 17, 1, 2, 3, 0, time.UTC), Archived: true,
			Statistics: &gitlab.ProjectStatistics{RepositorySize: 1030}, ForkedFrom: &gitlab.ProjectReference{ID: 12},
		}, value)
	}
	_, found, err := reader.ReadProject(t.Context(), "hidden", false)
	require.NoError(t, err)
	require.False(t, found)
	_, _, err = reader.ReadProject(t.Context(), "denied", false)
	require.ErrorIs(t, err, forge.ErrAuth)
}

func TestGitLabProjectDiscovery(t *testing.T) {
	const groupPath = "/api/v4/groups/group%2Fsub/projects"
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		query := request.URL.Query()
		switch request.URL.EscapedPath() {
		case groupPath:
			if query.Get("include_subgroups") != trueQueryValue || query.Get("with_shared") != falseQueryValue ||
				query.Get("statistics") != trueQueryValue || query.Get("order_by") != "id" {
				t.Errorf("project listing changed filters: %v", query)
			}
			switch query.Get("page") {
			case "1":
				writer.Header().Set("Link", `<https://elsewhere.invalid/unrelated?page=2&with_shared=true>; rel="next"`)
				_, _ = fmt.Fprint(writer, `[{"id":1}]`)
			case "2":
				writer.Header().Set("X-Next-Page", "3")
				_, _ = fmt.Fprint(writer, `[{"id":2}]`)
			case "3":
				_, _ = fmt.Fprint(writer, `[{"id":3}]`)
			default:
				t.Errorf("unexpected page: %v", query)
				writer.WriteHeader(http.StatusBadRequest)
			}
		case "/api/v4/groups/missing/projects":
			writer.WriteHeader(http.StatusNotFound)
		case "/api/v4/groups/repeat/projects":
			writer.Header().Set("X-Next-Page", "1")
			_, _ = fmt.Fprint(writer, `[{"id":1}]`)
		case "/api/v4/users/user/projects":
			_, _ = fmt.Fprint(writer, `[{"id":4}]`)
		case "/api/v4/groups":
			if query.Get("top_level_only") != trueQueryValue || query.Get("min_access_level") != "10" {
				t.Errorf("unexpected group filters: %v", query)
			}
			_, _ = fmt.Fprint(writer, `[{"id":5,"full_path":"group"}]`)
		case "/api/v4/user":
			_, _ = fmt.Fprint(writer, `{"id":6,"username":"user"}`)
		case "/api/v4/projects/4/languages":
			_, _ = fmt.Fprint(writer, `{"Go":80,"Shell":20}`)
		default:
			t.Errorf("unexpected GitLab request: %s", request.URL.EscapedPath())
			writer.WriteHeader(http.StatusBadRequest)
		}
	}))
	t.Cleanup(server.Close)
	reader, err := gitlab.New(server.URL, server.Client())
	require.NoError(t, err)
	projects, found, err := reader.ListGroupProjects(t.Context(), "group/sub", gitlab.GroupProjectOptions{IncludeSubgroups: true, Statistics: true})
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, []gitlab.Project{{ID: 1}, {ID: 2}, {ID: 3}}, projects)
	_, found, err = reader.ListGroupProjects(t.Context(), "missing", gitlab.GroupProjectOptions{})
	require.NoError(t, err)
	require.False(t, found)
	_, _, err = reader.ListGroupProjects(t.Context(), "repeat", gitlab.GroupProjectOptions{})
	require.ErrorContains(t, err, "invalid next GitLab page")

	projects, found, err = reader.ListUserProjects(t.Context(), "user", false)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, []gitlab.Project{{ID: 4}}, projects)
	groups, err := reader.ListGroups(t.Context(), gitlab.GroupOptions{TopLevelOnly: true, MinAccessLevel: 10})
	require.NoError(t, err)
	require.Equal(t, []gitlab.Group{{ID: 5, FullPath: "group"}}, groups)
	user, err := reader.CurrentUser(t.Context())
	require.NoError(t, err)
	require.Equal(t, gitlab.User{ID: 6, Username: "user"}, user)
	languages, err := reader.ProjectLanguages(t.Context(), "4")
	require.NoError(t, err)
	require.Equal(t, map[string]float64{"Go": 80, "Shell": 20}, languages)
}

func TestProjectPagesUseTheLastPageToReadConcurrently(t *testing.T) {
	thirdPageStarted := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		query := request.URL.Query()
		if request.URL.Path != "/api/v4/groups/group/projects" || query.Get("with_shared") != falseQueryValue {
			t.Errorf("pagination changed the endpoint or filters: %s", request.URL)
			writer.WriteHeader(http.StatusBadRequest)
			return
		}
		switch query.Get("page") {
		case "1":
			writer.Header().Set("Link", `<https://elsewhere.invalid/other?page=2>; rel="next", <https://elsewhere.invalid/other?page=3&with_shared=true>; rel="last"`)
			_, _ = fmt.Fprint(writer, `[{"id":1}]`)
		case "2":
			select {
			case <-thirdPageStarted:
			case <-request.Context().Done():
				return
			}
			_, _ = fmt.Fprint(writer, `[{"id":2}]`)
		case "3":
			close(thirdPageStarted)
			_, _ = fmt.Fprint(writer, `[{"id":3}]`)
		default:
			t.Errorf("unexpected page: %v", query)
			writer.WriteHeader(http.StatusBadRequest)
			return
		}
	}))
	t.Cleanup(server.Close)
	reader, err := gitlab.New(server.URL, server.Client())
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	projects, found, err := reader.ListGroupProjects(ctx, "group", gitlab.GroupProjectOptions{})
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, []gitlab.Project{{ID: 1}, {ID: 2}, {ID: 3}}, projects)
}
