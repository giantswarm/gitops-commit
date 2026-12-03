package commit

import (
	"net/http"

	"github.com/giantswarm/gitops-commit/commit/committest"
	"github.com/giantswarm/gitops-commit/commit/github"
)

// Deprecated: use github.Remote.
type GitHub = github.Remote

// Deprecated: use github.Option.
type GitHubOption = github.Option

// Deprecated: use committest.Remote.
type Fake = committest.Remote

// Deprecated: use committest.Commit.
type FakeCommit = committest.Commit

// Deprecated: use committest.PullRequest.
type FakePullRequest = committest.PullRequest

// Deprecated: use github.New.
func NewGitHub(token string, options ...GitHubOption) (*GitHub, error) {
	return github.New(token, options...)
}

// Deprecated: use github.NewWithClient.
func NewGitHubWithClient(client *http.Client, options ...GitHubOption) (*GitHub, error) {
	return github.NewWithClient(client, options...)
}

// Deprecated: use github.WithBaseURL.
func WithBaseURL(baseURL string) GitHubOption { return github.WithBaseURL(baseURL) }

// Deprecated: use github.WithHTTPClient.
func WithHTTPClient(client *http.Client) GitHubOption { return github.WithHTTPClient(client) }

// Deprecated: use committest.NewRemote.
func NewFake() *Fake { return committest.NewRemote() }
