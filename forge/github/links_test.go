package github

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/giantswarm/gitops-commit/forge"
)

func TestLinksPointAtTheWebInterface(t *testing.T) {
	const sha = "0123456789abcdef0123456789abcdef01234567"
	for _, tc := range []struct {
		name    string
		opts    []Option
		webRoot string
	}{
		{name: "github.com", webRoot: "https://github.com/"},
		{name: "GitHub Enterprise Server", opts: []Option{WithBaseURL("https://ghe.example/")}, webRoot: "https://ghe.example/"},
		{name: "GitHub Enterprise Cloud with data residency", opts: []Option{WithBaseURL("https://api.acme.ghe.com/")}, webRoot: "https://acme.ghe.com/"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gh, err := New("token", tc.opts...)
			require.NoError(t, err)
			var _ forge.Linker = gh
			require.Equal(t, tc.webRoot+"acme/management-clusters/commit/"+sha, gh.CommitURL(repoA, sha))
			require.Equal(t, tc.webRoot+"acme/management-clusters/blob/"+sha+"/apps/a%20b/kustomization.yaml", gh.FileURL(repoA, sha, "apps/a b/kustomization.yaml"))
		})
	}
}
