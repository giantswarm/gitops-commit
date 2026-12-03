package commit_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/giantswarm/gitops-commit/commit"
	"github.com/giantswarm/gitops-commit/commit/committest"
)

const objectKey = "models/team-model"

func objectChange(t *testing.T, branch, name, resources string) []commit.Change {
	t.Helper()
	return []commit.Change{{Location: location(t, repoA, branch, ""), Files: map[string][]byte{
		name: []byte(name), "kustomization.yaml": []byte(resources),
	}}}
}

func TestOpenOneRefusesPendingChangesBeforeWriting(t *testing.T) {
	for _, base := range []string{mainBranch, "release"} {
		t.Run(base, func(t *testing.T) {
			remote, request, _ := fixture(t)
			remote.AddBranch(repoA, "release", nil)
			first, err := commit.OpenOne(t.Context(), remote, objectKey, request, objectChange(t, mainBranch, "a.yaml", "resources: [a.yaml]"))
			if err != nil {
				t.Fatal(err)
			}
			second, err := commit.OpenOne(t.Context(), remote, objectKey, request, objectChange(t, base, "b.yaml", "resources: [b.yaml]"))
			if !errors.Is(err, commit.ErrPullRequestOpen) || second.Number != first.Number {
				t.Fatalf("OpenOne = %+v, %v", second, err)
			}
			if len(remote.Commits(repoA, first.Head)) != 1 || string(remote.Files(repoA, first.Head)["kustomization.yaml"]) != "resources: [a.yaml]" {
				t.Fatal("existing pull request was modified")
			}
		})
	}
}

type competingRemote struct {
	*committest.Remote
	testing          *testing.T
	request          commit.Request
	calls            int
	failVerification bool
}

func (r *competingRemote) FindPullRequestsByPrefix(ctx context.Context, repository commit.Repository, prefix string) ([]commit.PullRequest, error) {
	r.calls++
	open, err := r.Remote.FindPullRequestsByPrefix(ctx, repository, prefix)
	if r.calls == 1 {
		request := r.request
		request.Branch = prefix + "competitor"
		if _, err := commit.Open(ctx, r.Remote, request, objectChange(r.testing, mainBranch, "theirs.yaml", "resources: [theirs.yaml]")); err != nil {
			r.testing.Fatal(err)
		}
	}
	if r.calls == 2 && r.failVerification {
		return nil, errors.New("lookup unavailable")
	}
	return open, err
}

func TestOpenOneReportsCompetingCreatesAndLookupFailure(t *testing.T) {
	for _, failVerification := range []bool{false, true} {
		remote, request, _ := fixture(t)
		competing := &competingRemote{Remote: remote, testing: t, request: request, failVerification: failVerification}
		created, err := commit.OpenOne(t.Context(), competing, objectKey, request, objectChange(t, mainBranch, "ours.yaml", "resources: [ours.yaml]"))
		if err == nil || created.Number == 0 {
			t.Fatalf("OpenOne = %+v, %v; want a recoverable handle and error", created, err)
		}
		if !failVerification && !errors.Is(err, commit.ErrPullRequestOpen) {
			t.Fatalf("OpenOne = %v, want competing pull request", err)
		}
		for _, pullRequest := range remote.PullRequests() {
			if pullRequest.Number == created.Number && pullRequest.Closed == failVerification {
				t.Fatalf("competitor cleanup: %+v", pullRequest)
			}
		}
	}
}

func TestAuthErrorClassifiesEveryOperation(t *testing.T) {
	writes := []string{commit.OpCreateBranch, commit.OpCommit, commit.OpOpenPullRequest, commit.OpMerge, commit.OpApprove, commit.OpEnableAutoMerge, commit.OpClose, commit.OpRevert}
	reads := []string{commit.OpStatus, commit.OpFindPullRequest, commit.OpFindByPrefix, commit.OpReadFile, commit.OpListFiles, commit.OpHead, commit.OpMergedFiles, commit.OpReadRepository, "unknown"}
	for _, operation := range append(slices.Clone(writes), reads...) {
		err := &commit.AuthError{Op: operation}
		if err.Write() != slices.Contains(writes, operation) {
			t.Errorf("Write(%s) = %v", operation, err.Write())
		}
	}
}
