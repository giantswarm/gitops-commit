package commit_test

import (
	"errors"
	"testing"

	"github.com/giantswarm/gitops-commit/commit"
)

func TestReleasedConstructorsRemainCompatible(t *testing.T) {
	remote := commit.NewFake()
	remote.AddBranch(repoA, mainBranch, nil)
	request := commit.Request{Branch: "compat", Title: "compat"}
	changes := []commit.Change{{Location: location(t, repoA, mainBranch, ""), Files: map[string][]byte{"a.yaml": []byte("a")}}}
	pullRequests, err := commit.Open(t.Context(), remote, request, changes)
	if err != nil || len(pullRequests) != 1 {
		t.Fatalf("Open = %v, %v", pullRequests, err)
	}
	if _, err := commit.NewGitHub(""); !errors.Is(err, commit.ErrAuth) {
		t.Fatalf("NewGitHub = %v, want ErrAuth", err)
	}
}
