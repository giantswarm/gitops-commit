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
	login, err := remote.AuthenticatedLogin(t.Context())
	require.NoError(t, err)
	require.Equal(t, "alice", login)

	accounts, err := remote.UserInstallationAccounts(t.Context())
	require.NoError(t, err)
	require.Equal(t, []Account{{Login: "alice", Type: "User"}}, accounts)

	id, found, err := remote.FindInstallation(t.Context(), login)
	require.NoError(t, err)
	require.True(t, found)
	require.EqualValues(t, 42, id)
	token, expires, err := remote.InstallationToken(t.Context(), id)
	require.NoError(t, err)
	require.Equal(t, "installation-fixture", token)
	require.False(t, expires.IsZero())

	want := forge.Repository{Owner: "alice", Name: "infra"}
	repositories, err := remote.InstallationRepositories(t.Context())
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
