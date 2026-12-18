package github

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/giantswarm/gitops-commit/forge"
)

func TestAppInstallationDiscovery(t *testing.T) {
	github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer fixture" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		var body string
		switch r.Method + " " + strings.TrimPrefix(r.URL.Path, "/api/v3") {
		case "GET /user":
			body = `{"login":"alice"}`
		case "GET /user/installations":
			body = `{"installations":[{"account":{"login":"alice","type":"User"}}]}`
		case "GET /users/alice/installation":
			body = `{"id":42}`
		case "GET /installation/repositories":
			body = `{"repositories":[{"name":"infra","owner":{"login":"alice"},"default_branch":"main"}]}`
		case "GET /users/alice/repos":
			body = `[{"name":"infra","owner":{"login":"alice"}}]`
		case "POST /app/installations/42/access_tokens":
			w.WriteHeader(http.StatusCreated)
			body = `{"token":"installation-fixture","expires_at":"2030-01-02T03:04:05Z"}`
		default:
			w.WriteHeader(http.StatusNotFound)
		}
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(github.Close)
	remote, err := New("fixture", WithBaseURL(github.URL), WithHTTPClient(github.Client()))
	require.NoError(t, err)
	login, err := remote.AuthenticatedUserLogin(t.Context())
	require.NoError(t, err)
	require.Equal(t, "alice", login)

	accounts, err := remote.ListUserInstallationAccounts(t.Context())
	require.NoError(t, err)
	require.Equal(t, []InstallationAccount{{Login: "alice", Type: "User"}}, accounts)

	id, found, err := remote.FindInstallationID(t.Context(), login)
	require.NoError(t, err)
	require.True(t, found)
	require.EqualValues(t, 42, id)
	token, expires, err := remote.CreateInstallationAccessToken(t.Context(), id)
	require.NoError(t, err)
	require.Equal(t, "installation-fixture", token)
	require.False(t, expires.IsZero())

	want := forge.Repository{Owner: "alice", Name: "infra"}
	repositories, err := remote.ListInstallationRepositories(t.Context())
	require.NoError(t, err)
	require.Len(t, repositories, 1)
	require.Equal(t, want, repositories[0].Repository)
	require.Equal(t, "main", repositories[0].DefaultBranch)

	repositories, user, err := remote.OwnerRepositories(t.Context(), login)
	require.NoError(t, err)
	require.True(t, user)
	require.Len(t, repositories, 1)
	require.Equal(t, want, repositories[0].Repository)
}

func TestListInstallationRepositoriesResponse(t *testing.T) {
	const missingList = "response has no repository list"
	tests := []struct {
		name        string
		body        string
		paginated   bool
		expectedErr string
	}{
		{name: "empty list", body: `{"repositories":[]}`},
		{name: "empty body", expectedErr: missingList},
		{name: "null response", body: "null", expectedErr: missingList},
		{name: "null entry", body: `{"repositories":[null]}`, expectedErr: "response contains a null repository"},
		{name: "null later page", body: "null", paginated: true, expectedErr: missingList},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
				writer.Header().Set("Content-Type", "application/json")
				if test.paginated && request.URL.Query().Get("page") == "1" {
					writer.Header().Set("Link", `<?page=2>; rel="next", <?page=2>; rel="last"`)
					_, _ = io.WriteString(writer, `{"repositories":[]}`)
					return
				}
				_, _ = io.WriteString(writer, test.body)
			}))
			t.Cleanup(server.Close)
			remote, err := New("fixture", WithBaseURL(server.URL), WithHTTPClient(server.Client()))
			require.NoError(t, err)

			repositories, err := remote.ListInstallationRepositories(t.Context())
			require.Empty(t, repositories)
			if test.expectedErr == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, test.expectedErr)
		})
	}
}
