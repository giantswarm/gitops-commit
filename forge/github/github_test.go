package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/giantswarm/gitops-commit/forge"
)

// refusing is a GitHub that answers every request with the given status.
func refusing(t *testing.T, status int) *Remote {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{"message":"Bad credentials"}`))
	}))
	t.Cleanup(srv.Close)
	gh, err := New("the-persons-value-never-logged", WithBaseURL(srv.URL))
	if err != nil {
		t.Fatal(err)
	}
	return gh
}

func TestGitHubRefusedTokenIsErrAuthWithTheStatus(t *testing.T) {
	_, req, changes := fixture(t)
	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden} {
		gh := refusing(t, status)
		prs, err := forge.Open(t.Context(), gh, req, changes)
		var auth *forge.AuthError
		if !errors.Is(err, forge.ErrAuth) || !errors.As(err, &auth) {
			t.Fatalf("%d: want ErrAuth, got %v", status, err)
		}
		if auth.Status != status || auth.Op != forge.OpCreateBranch {
			t.Errorf("%d: auth error carries %+v", status, auth)
		}
		if len(prs) != 0 {
			t.Errorf("%d: pull requests despite the refusal: %v", status, prs)
		}
		if strings.Contains(err.Error(), "the-persons-value") {
			t.Errorf("%d: the error carries the token: %v", status, err)
		}
		pr := forge.PullRequest{Repository: repoA, Number: 1, HeadSHA: "abc"}
		if err := forge.Merge(t.Context(), gh, pr, true); !errors.Is(err, forge.ErrAuth) {
			t.Errorf("%d: merge: want ErrAuth, got %v", status, err)
		}
	}
}

func TestGitHubOtherStatusesAreOrdinaryErrors(t *testing.T) {
	_, req, changes := fixture(t)
	gh := refusing(t, http.StatusNotFound)
	_, err := forge.Open(t.Context(), gh, req, changes)
	if err == nil || errors.Is(err, forge.ErrAuth) {
		t.Errorf("404: want an ordinary error naming the operation, got %v", err)
	}
	if !strings.HasPrefix(err.Error(), forge.OpCreateBranch+": ") {
		t.Errorf("404: error does not name the operation: %v", err)
	}
}

func TestNewWithoutTokenIsErrAuth(t *testing.T) {
	if _, err := New(""); !errors.Is(err, forge.ErrAuth) {
		t.Errorf("want ErrAuth, got %v", err)
	}
}

// server is a GitHub API at srv.URL/api/v3 (what WithBaseURL makes of a test
// server) with GraphQL at srv.URL/api/graphql.
func server(t *testing.T) (*http.ServeMux, *Remote) {
	t.Helper()
	mux := http.NewServeMux()
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	gh, err := New("the-persons-value-never-logged", WithBaseURL(srv.URL))
	if err != nil {
		t.Fatal(err)
	}
	return mux, gh
}

func writeJSON(t *testing.T, w http.ResponseWriter, v any) {
	t.Helper()
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(v); err != nil {
		t.Error(err)
	}
}

func TestGitHubRefusedTokenOnEveryPullRequestSeam(t *testing.T) {
	gh := refusing(t, http.StatusForbidden)
	ctx := t.Context()
	pr := forge.PullRequest{Repository: repoA, Number: 7, Head: featureBranch, HeadSHA: "abc"}
	_, _, findErr := gh.FindPullRequest(ctx, repoA, featureBranch)
	_, draftErr := gh.OpenDraftPullRequest(ctx, repoA, featureBranch, mainBranch, "t", "b")
	_, revertErr := gh.Revert(ctx, pr, "b", nil)
	_, mergedFilesErr := gh.MergedFiles(ctx, pr)
	_, prefixErr := gh.FindPullRequestsByPrefix(ctx, repoA, featureBranch)
	for op, err := range map[string]error{
		forge.OpFindPullRequest: findErr,
		forge.OpFindByPrefix:    prefixErr,
		forge.OpOpenPullRequest: draftErr,
		forge.OpEnableAutoMerge: gh.EnableAutoMerge(ctx, pr),
		forge.OpClose:           gh.Close(ctx, pr, true),
		forge.OpRevert:          revertErr,
		forge.OpMergedFiles:     mergedFilesErr,
	} {
		var auth *forge.AuthError
		if !errors.As(err, &auth) || auth.Op != op || auth.Status != http.StatusForbidden {
			t.Errorf("%s: want AuthError for the operation, got %v", op, err)
		}
	}
}

func TestGitHubEnableAutoMergeSendsTheMutationWithTheRepositorysMethod(t *testing.T) {
	mux, gh := server(t)
	mux.HandleFunc("/api/v3/repos/acme/management-clusters/pulls/7", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(t, w, map[string]any{numberKey: 7, "node_id": "PR_node"})
	})
	mux.HandleFunc("/api/v3/repos/acme/management-clusters", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(t, w, map[string]any{"allow_squash_merge": false, "allow_merge_commit": false, "allow_rebase_merge": true})
	})
	var got struct {
		Query     string         `json:"query"`
		Variables map[string]any `json:"variables"`
	}
	graphqlErrors := []map[string]any{}
	mux.HandleFunc("/api/graphql", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.Header.Get("Authorization") != "Bearer the-persons-value-never-logged" {
			t.Errorf("graphql request: %s with authorization %q", r.Method, r.Header.Get("Authorization"))
		}
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Error(err)
		}
		writeJSON(t, w, map[string]any{"data": map[string]any{}, "errors": graphqlErrors})
	})
	pr := forge.PullRequest{Repository: repoA, Number: 7}
	if err := gh.EnableAutoMerge(t.Context(), pr); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got.Query, "enablePullRequestAutoMerge") || got.Variables["id"] != "PR_node" || got.Variables["method"] != "REBASE" {
		t.Errorf("mutation sent: %+v", got)
	}
	graphqlErrors = []map[string]any{{messageKey: "Pull request is not in the correct state"}}
	if err := gh.EnableAutoMerge(t.Context(), pr); err == nil || !strings.Contains(err.Error(), "correct state") {
		t.Errorf("GraphQL errors are not surfaced: %v", err)
	}
}

func TestGitHubCloseLeavesAClosedPullRequestAlone(t *testing.T) {
	mux, gh := server(t)
	edits := 0
	mux.HandleFunc("/api/v3/repos/acme/management-clusters/pulls/7", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPatch {
			edits++
		}
		writeJSON(t, w, map[string]any{numberKey: 7, "state": "closed", headKey: map[string]any{"ref": featureBranch}})
	})
	if err := gh.Close(t.Context(), forge.PullRequest{Repository: repoA, Number: 7}, true); err != nil || edits != 0 {
		t.Errorf("closing a closed pull request: err=%v edits=%d", err, edits)
	}
}

func TestNewGitHubWithClientAddsNoCredentialOfItsOwn(t *testing.T) {
	if _, err := NewWithClient(nil); !errors.Is(err, forge.ErrAuth) {
		t.Errorf("nil client: want ErrAuth, got %v", err)
	}
	var authorization string
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v3/repos/acme/management-clusters/pulls", func(w http.ResponseWriter, r *http.Request) {
		authorization = r.Header.Get("Authorization")
		writeJSON(t, w, []any{})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	hc := &http.Client{Transport: headerTransport{name: "Authorization", value: "Bearer minted-by-the-callers-transport"}}
	gh, err := NewWithClient(hc, WithBaseURL(srv.URL))
	if err != nil {
		t.Fatal(err)
	}
	if _, found, err := gh.FindPullRequest(t.Context(), repoA, featureBranch); err != nil || found {
		t.Fatalf("find: found=%v err=%v", found, err)
	}
	if authorization != "Bearer minted-by-the-callers-transport" {
		t.Errorf("the request carried %q, not the caller's identity", authorization)
	}
}

// headerTransport is the caller's authenticated transport: it sets one header.
type headerTransport struct{ name, value string }

func (h headerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set(h.name, h.value)
	return http.DefaultTransport.RoundTrip(r)
}

func TestGitHubApproveSubmitsAnApprovingReviewOnTheHead(t *testing.T) {
	mux, gh := server(t)
	var got map[string]any
	mux.HandleFunc("/api/v3/repos/acme/management-clusters/pulls/7/reviews", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("method %s", r.Method)
		}
		_ = json.NewDecoder(r.Body).Decode(&got)
		writeJSON(t, w, map[string]any{"id": 1, "state": "APPROVED"})
	})
	if err := gh.Approve(t.Context(), forge.PullRequest{Repository: repoA, Number: 7, HeadSHA: "abc123"}, "approved by the team"); err != nil {
		t.Fatal(err)
	}
	if got["event"] != "APPROVE" || got["body"] != "approved by the team" || got["commit_id"] != "abc123" {
		t.Errorf("review request: %v", got)
	}
}

func TestGitHubApproveRefusedIsAnAuthError(t *testing.T) {
	mux, gh := server(t)
	mux.HandleFunc("/api/v3/repos/acme/management-clusters/pulls/7/reviews", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		writeJSON(t, w, map[string]any{messageKey: "Resource not accessible by integration"})
	})
	err := gh.Approve(t.Context(), forge.PullRequest{Repository: repoA, Number: 7}, "x")
	var auth *forge.AuthError
	if !errors.As(err, &auth) || auth.Op != forge.OpApprove || auth.Status != http.StatusForbidden {
		t.Errorf("want AuthError{%s, 403}, got %v", forge.OpApprove, err)
	}
}

func TestGitHubCommitRemovesAPathWhoseContentIsNil(t *testing.T) {
	mux, gh := server(t)
	mux.HandleFunc("/api/v3/repos/acme/management-clusters/git/ref/heads/remove-pool", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(t, w, map[string]any{refKey: "refs/heads/remove-pool", objectKey: map[string]any{shaKey: headSHA}})
	})
	mux.HandleFunc("/api/v3/repos/acme/management-clusters/git/commits/"+headSHA, func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(t, w, map[string]any{shaKey: headSHA, treeKey: map[string]any{shaKey: headTree}})
	})
	blobs := 0
	mux.HandleFunc("/api/v3/repos/acme/management-clusters/git/blobs", func(w http.ResponseWriter, _ *http.Request) {
		blobs++
		writeJSON(t, w, map[string]any{shaKey: "blob1"})
	})
	var tree struct {
		BaseTree string           `json:"base_tree"`
		Tree     []map[string]any `json:"tree"`
	}
	mux.HandleFunc("/api/v3/repos/acme/management-clusters/git/trees", func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&tree); err != nil {
			t.Error(err)
		}
		writeJSON(t, w, map[string]any{shaKey: treeSHA})
	})
	mux.HandleFunc("/api/v3/repos/acme/management-clusters/git/commits", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(t, w, map[string]any{shaKey: "commit1"})
	})
	mux.HandleFunc("/api/v3/repos/acme/management-clusters/contents/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("ref") != headSHA {
			t.Errorf("contents read at %q, want the head %s", r.URL.Query().Get("ref"), headSHA)
		}
		if r.URL.Path != "/api/v3/repos/acme/management-clusters/contents/"+poolPath {
			w.WriteHeader(http.StatusNotFound)
			writeJSON(t, w, map[string]any{messageKey: "Not Found"})
			return
		}
		writeJSON(t, w, map[string]any{typeKey: fileType, pathKey: poolPath})
	})
	mux.HandleFunc("/api/v3/repos/acme/management-clusters/git/refs/heads/remove-pool", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(t, w, map[string]any{refKey: "refs/heads/remove-pool", objectKey: map[string]any{shaKey: "commit1"}})
	})
	err := gh.Commit(t.Context(), repoA, "remove-pool", "remove the pool", map[string][]byte{
		kustomizationPath: []byte("resources: []"),
		poolPath:          nil,
		"a/gone.yaml":     nil,
	})
	if err != nil {
		t.Fatal(err)
	}
	if blobs != 1 {
		t.Errorf("blobs created = %d, want 1 (none for the removed path)", blobs)
	}
	if len(tree.Tree) != 2 {
		t.Fatalf("tree entries = %v, want the content and the removal of the present path only", tree.Tree)
	}
	removed := tree.Tree[1]
	if removed["path"] != poolPath || removed[shaKey] != nil || removed["content"] != nil {
		t.Errorf("removed entry = %v, want path a/pool.yaml without sha or content", removed)
	}
	if _, ok := removed[shaKey]; !ok {
		t.Errorf("removed entry %v omits sha: GitHub keeps the file unless sha is null", removed)
	}
}

// TestGitHubCreateBranchBringsAnExistingBranchUpToDate: a new branch is one
// ref create and no merge; an existing one (422 on the create) is merged
// with its base through the branch merge — 201 the merge commit, 204 a head
// that contains the base already — and a 409 is ErrStaleBranch naming the
// branch and its open pull request.
func TestGitHubCreateBranchBringsAnExistingBranchUpToDate(t *testing.T) {
	mux, gh := server(t)
	mux.HandleFunc("/api/v3/repos/acme/management-clusters/git/ref/heads/main", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(t, w, map[string]any{refKey: "refs/heads/main", objectKey: map[string]any{shaKey: baseHead}})
	})
	createStatus := http.StatusCreated
	mux.HandleFunc("/api/v3/repos/acme/management-clusters/git/refs", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(createStatus)
		if createStatus == http.StatusCreated {
			writeJSON(t, w, map[string]any{refKey: "refs/heads/feature", objectKey: map[string]any{shaKey: baseHead}})
			return
		}
		writeJSON(t, w, map[string]any{messageKey: "Reference already exists"})
	})
	mergeStatus, merges := http.StatusCreated, 0
	var merge map[string]any
	mux.HandleFunc("/api/v3/repos/acme/management-clusters/merges", func(w http.ResponseWriter, r *http.Request) {
		merges++
		if err := json.NewDecoder(r.Body).Decode(&merge); err != nil {
			t.Error(err)
		}
		w.WriteHeader(mergeStatus)
		switch mergeStatus {
		case http.StatusCreated:
			writeJSON(t, w, map[string]any{shaKey: mergeCommit})
		case http.StatusConflict:
			writeJSON(t, w, map[string]any{messageKey: "Merge conflict"})
		}
	})
	mux.HandleFunc("/api/v3/repos/acme/management-clusters/pulls", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get(headKey) != "acme:feature" || r.URL.Query().Get("state") != "open" {
			t.Errorf("pull request lookup: %s", r.URL.RawQuery)
		}
		writeJSON(t, w, []map[string]any{{numberKey: 7, "html_url": "https://github.example/acme/management-clusters/pull/7", headKey: map[string]any{refKey: featureBranch, shaKey: "old"}, baseKey: map[string]any{refKey: mainBranch}}})
	})
	ctx := t.Context()
	if err := gh.CreateBranch(ctx, repoA, featureBranch, mainBranch); err != nil || merges != 0 {
		t.Fatalf("new branch: err=%v merges=%d", err, merges)
	}
	createStatus = http.StatusUnprocessableEntity
	if err := gh.CreateBranch(ctx, repoA, featureBranch, mainBranch); err != nil {
		t.Fatalf("existing branch behind main: %v", err)
	}
	if merges != 1 || merge[baseKey] != featureBranch || merge[headKey] != mainBranch || merge["commit_message"] != "Merge branch 'main' into feature" {
		t.Errorf("merge request after %d merges: %v", merges, merge)
	}
	mergeStatus = http.StatusNoContent
	if err := gh.CreateBranch(ctx, repoA, featureBranch, mainBranch); err != nil {
		t.Errorf("existing branch that contains main: %v", err)
	}
	mergeStatus = http.StatusConflict
	err := gh.CreateBranch(ctx, repoA, featureBranch, mainBranch)
	if !errors.Is(err, forge.ErrStaleBranch) || !strings.Contains(err.Error(), "acme/management-clusters@feature") || !strings.Contains(err.Error(), "/pull/7") {
		t.Errorf("conflict: want ErrStaleBranch naming the branch and its pull request, got %v", err)
	}
}

// TestGitHubRevertOntoAnExistingRevertBranch: the revert branch exists (422
// on the create), so the pull request's base is merged into it and the
// inverted files are committed on its head, a fast-forward; the open revert
// pull request is returned on the new head. A 409 on the merge is
// ErrStaleBranch naming the branch and the revert pull request, nothing
// committed.
func TestGitHubRevertOntoAnExistingRevertBranch(t *testing.T) {
	const (
		repoPath = "/api/v3/repos/acme/management-clusters"
		branch   = "revert-1-feature"
	)
	mux, gh := server(t)
	mux.HandleFunc("GET "+repoPath+"/pulls/1", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(t, w, map[string]any{numberKey: 1, "title": "Change", "merged": true, "merge_commit_sha": mergeCommit,
			headKey: map[string]any{refKey: featureBranch}, baseKey: map[string]any{refKey: mainBranch}})
	})
	mux.HandleFunc("GET "+repoPath+"/git/commits/merge1", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(t, w, map[string]any{shaKey: mergeCommit, "parents": []map[string]any{{shaKey: "parent1"}}})
	})
	mux.HandleFunc("GET "+repoPath+"/compare/parent1...merge1", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(t, w, map[string]any{"files": []map[string]any{{"filename": oneFile, "status": "added"}}})
	})
	mux.HandleFunc("GET "+repoPath+"/git/ref/heads/main", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(t, w, map[string]any{refKey: "refs/heads/main", objectKey: map[string]any{shaKey: baseHead}})
	})
	mux.HandleFunc("POST "+repoPath+"/git/refs", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnprocessableEntity)
		writeJSON(t, w, map[string]any{messageKey: "Reference already exists"})
	})
	mergeStatus := http.StatusCreated
	var merge map[string]any
	mux.HandleFunc("POST "+repoPath+"/merges", func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&merge); err != nil {
			t.Error(err)
		}
		w.WriteHeader(mergeStatus)
		writeJSON(t, w, map[string]any{shaKey: updatedHead})
	})
	mux.HandleFunc("GET "+repoPath+"/git/ref/heads/"+branch, func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(t, w, map[string]any{refKey: "refs/heads/" + branch, objectKey: map[string]any{shaKey: updatedHead}})
	})
	mux.HandleFunc("GET "+repoPath+"/contents/"+oneFile, func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(t, w, map[string]any{typeKey: fileType, pathKey: oneFile})
	})
	mux.HandleFunc("GET "+repoPath+"/git/commits/updated1", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(t, w, map[string]any{shaKey: updatedHead, treeKey: map[string]any{shaKey: headTree}})
	})
	var tree struct {
		BaseTree string `json:"base_tree"`
	}
	mux.HandleFunc("POST "+repoPath+"/git/trees", func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&tree); err != nil {
			t.Error(err)
		}
		writeJSON(t, w, map[string]any{shaKey: treeSHA})
	})
	var createdCommit struct {
		Parents []string `json:"parents"`
	}
	mux.HandleFunc("POST "+repoPath+"/git/commits", func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&createdCommit); err != nil {
			t.Error(err)
		}
		writeJSON(t, w, map[string]any{shaKey: revertCommit})
	})
	var update map[string]any
	mux.HandleFunc("PATCH "+repoPath+"/git/refs/heads/"+branch, func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&update); err != nil {
			t.Error(err)
		}
		writeJSON(t, w, map[string]any{refKey: "refs/heads/" + branch, objectKey: map[string]any{shaKey: revertCommit}})
	})
	mux.HandleFunc("POST "+repoPath+"/pulls", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnprocessableEntity)
		writeJSON(t, w, map[string]any{messageKey: "A pull request already exists"})
	})
	mux.HandleFunc("GET "+repoPath+"/pulls", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get(headKey) != "acme:"+branch {
			t.Errorf("pull request lookup: %s", r.URL.RawQuery)
		}
		writeJSON(t, w, []map[string]any{{numberKey: 2, "html_url": "https://github.example/acme/management-clusters/pull/2",
			headKey: map[string]any{refKey: branch, shaKey: revertCommit}, baseKey: map[string]any{refKey: mainBranch}}})
	})
	ctx := t.Context()
	pr := forge.PullRequest{Repository: repoA, Number: 1}
	revert, err := gh.Revert(ctx, pr, "again", nil)
	if err != nil {
		t.Fatal(err)
	}
	if merge[baseKey] != branch || merge[headKey] != mainBranch {
		t.Errorf("merge request: %v, want %s merged into %s", merge, mainBranch, branch)
	}
	if tree.BaseTree != headTree || len(createdCommit.Parents) != 1 || createdCommit.Parents[0] != updatedHead || update[shaKey] != revertCommit || update["force"] == true {
		t.Errorf("want the revert committed on the branch head updated1 and fast-forwarded: tree %+v, commit %+v, ref update %v", tree, createdCommit, update)
	}
	if revert.Number != 2 || revert.Head != branch || revert.HeadSHA != revertCommit {
		t.Errorf("revert pull request: %+v", revert)
	}
	mergeStatus, update = http.StatusConflict, nil
	_, err = gh.Revert(ctx, pr, "again", nil)
	if !errors.Is(err, forge.ErrStaleBranch) || !strings.HasPrefix(err.Error(), forge.OpRevert+": ") || !strings.Contains(err.Error(), "acme/management-clusters@"+branch) || !strings.Contains(err.Error(), "/pull/2") {
		t.Errorf("conflict: want ErrStaleBranch naming the revert branch and its pull request, got %v", err)
	}
	if update != nil {
		t.Errorf("a refused revert moved the branch: %v", update)
	}
}

func TestGitHubReadFileReadsTheBlobAndAnswersNotFound(t *testing.T) {
	mux, gh := server(t)
	mux.HandleFunc("/api/v3/repos/acme/management-clusters/contents/a/kustomization.yaml", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get(refKey) != mainBranch {
			t.Errorf("ref = %q", r.URL.Query().Get(refKey))
		}
		writeJSON(t, w, map[string]any{typeKey: fileType, shaKey: "blob9", pathKey: kustomizationPath})
	})
	mux.HandleFunc("/api/v3/repos/acme/management-clusters/git/blobs/blob9", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("resources: [pool.yaml]"))
	})
	mux.HandleFunc("/api/v3/repos/acme/management-clusters/contents/missing.yaml", func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
	})
	ctx := t.Context()
	got, err := gh.ReadFile(ctx, repoA, mainBranch, kustomizationPath)
	if err != nil || string(got) != "resources: [pool.yaml]" {
		t.Fatalf("ReadFile = %q, %v", got, err)
	}
	if _, err := gh.ReadFile(ctx, repoA, mainBranch, "missing.yaml"); !errors.Is(err, forge.ErrFileNotFound) {
		t.Errorf("missing: want ErrFileNotFound, got %v", err)
	}
	if _, err := refusing(t, http.StatusUnauthorized).ReadFile(ctx, repoA, mainBranch, "x"); !errors.Is(err, forge.ErrAuth) {
		t.Errorf("refused: want ErrAuth, got %v", err)
	}
}

func TestGitHubListFilesListsTheDirectoryFromTheRecursiveTree(t *testing.T) {
	mux, gh := server(t)
	mux.HandleFunc("/api/v3/repos/acme/management-clusters/git/trees/main", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("recursive") == "" {
			t.Errorf("tree read without recursive")
		}
		writeJSON(t, w, map[string]any{shaKey: treeSHA, treeKey: []map[string]any{
			{pathKey: "a", typeKey: "tree"},
			{pathKey: "a/x.yaml", typeKey: blobType},
			{pathKey: "a/b", typeKey: "tree"},
			{pathKey: "a/b/y.yaml", typeKey: blobType},
			{pathKey: "ab/z.yaml", typeKey: blobType},
		}})
	})
	ctx := t.Context()
	got, err := gh.ListFiles(ctx, repoA, mainBranch, "a")
	if err != nil || strings.Join(got, ",") != "a/b/y.yaml,a/x.yaml" {
		t.Fatalf("ListFiles = %q, %v", got, err)
	}
	if got, err := gh.ListFiles(ctx, repoA, mainBranch, "missing"); err != nil || len(got) != 0 {
		t.Errorf("missing directory = %q, %v", got, err)
	}
	if _, err := refusing(t, http.StatusForbidden).ListFiles(ctx, repoA, mainBranch, "a"); !errors.Is(err, forge.ErrAuth) {
		t.Errorf("refused: want ErrAuth, got %v", err)
	}
}

func TestGitHubReadsOneRevisionAtTheHeadItResolved(t *testing.T) {
	const (
		repoPath = "/api/v3/repos/acme/management-clusters"
		head     = "0123456789abcdef0123456789abcdef01234567"
		missing  = "fedcba9876543210fedcba9876543210fedcba98"
	)
	mux, gh := server(t)
	var moved atomic.Bool
	mux.HandleFunc("GET "+repoPath+"/git/ref/heads/main", func(w http.ResponseWriter, _ *http.Request) {
		sha := head
		if moved.Load() {
			sha = missing
		}
		writeJSON(t, w, map[string]any{refKey: refsHeadPrefix + mainBranch, objectKey: map[string]any{shaKey: sha}})
	})
	mux.HandleFunc("GET "+repoPath+"/git/trees/"+head, func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(t, w, map[string]any{shaKey: treeSHA, treeKey: []map[string]any{{pathKey: kustomizationPath, typeKey: blobType}}})
	})
	mux.HandleFunc("GET "+repoPath+"/contents/a/kustomization.yaml", func(w http.ResponseWriter, r *http.Request) {
		if ref := r.URL.Query().Get(refKey); ref != head {
			http.Error(w, `{"message":"No commit found for the ref"}`, http.StatusNotFound)
			return
		}
		writeJSON(t, w, map[string]any{typeKey: fileType, shaKey: "blob9", pathKey: kustomizationPath})
	})
	mux.HandleFunc("GET "+repoPath+"/git/blobs/blob9", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("resources: []"))
	})
	mux.HandleFunc("GET "+repoPath+"/git/trees/", func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
	})
	ctx := t.Context()
	sha, err := gh.Head(ctx, repoA, mainBranch)
	if err != nil || sha != head {
		t.Fatalf("Head = %q, %v", sha, err)
	}
	paths, err := gh.ListFiles(ctx, repoA, sha, "a")
	if err != nil || strings.Join(paths, ",") != kustomizationPath {
		t.Fatalf("ListFiles at the SHA = %q, %v", paths, err)
	}
	moved.Store(true)
	current, err := gh.Head(ctx, repoA, mainBranch)
	require.NoError(t, err)
	require.Equal(t, missing, current)

	got, err := forge.ReadFilesAt(ctx, gh, repoA, sha, paths, 2)
	require.NoError(t, err)
	require.Equal(t, [][]byte{[]byte("resources: []")}, got)
	got, err = forge.ReadFilesAt(ctx, gh, repoA, sha, []string{"a/missing.yaml"}, 2)
	require.ErrorIs(t, err, forge.ErrFileNotFound)
	require.ErrorContains(t, err, "a/missing.yaml")
	require.Nil(t, got)
	if _, err := gh.ReadFile(ctx, repoA, missing, kustomizationPath); !errors.Is(err, forge.ErrFileNotFound) {
		t.Errorf("ReadFile at a missing commit: want ErrFileNotFound, got %v", err)
	}
	if _, err := gh.ListFiles(ctx, repoA, missing, "a"); !errors.Is(err, forge.ErrFileNotFound) {
		t.Errorf("ListFiles at a missing commit: want ErrFileNotFound, got %v", err)
	}
	if _, err := gh.ListFiles(ctx, repoA, "gone", "a"); err == nil || errors.Is(err, forge.ErrFileNotFound) {
		t.Errorf("ListFiles at a missing branch: want the error it gave before, got %v", err)
	}
	if _, err := refusing(t, http.StatusUnauthorized).Head(ctx, repoA, mainBranch); !errors.Is(err, forge.ErrAuth) {
		t.Errorf("Head refused: want ErrAuth, got %v", err)
	}
}

func TestGitHubReadFilesAtBoundsAndCancelsReads(t *testing.T) {
	const sha = "0123456789abcdef0123456789abcdef01234567"
	mux, gh := server(t)
	started := make(chan string, 3)
	var requests atomic.Int32
	mux.HandleFunc("GET /api/v3/repos/acme/management-clusters/contents/{file}", func(_ http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		started <- r.PathValue("file")
		<-r.Context().Done()
	})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	type result struct {
		files [][]byte
		err   error
	}
	done := make(chan result, 1)
	go func() {
		files, err := forge.ReadFilesAt(ctx, gh, repoA, sha, []string{"a.yaml", "b.yaml", "queued.yaml"}, 2)
		done <- result{files, err}
	}()
	var inFlight []string
	for range 2 {
		select {
		case path := <-started:
			inFlight = append(inFlight, path)
		case <-ctx.Done():
			t.Fatal("two reads did not start concurrently")
		}
	}
	cancel()
	select {
	case got := <-done:
		require.ElementsMatch(t, []string{"a.yaml", "b.yaml"}, inFlight)
		require.EqualValues(t, 2, requests.Load())
		require.ErrorIs(t, got.err, context.Canceled)
		require.Nil(t, got.files)
	case <-time.After(5 * time.Second):
		t.Fatal("reads did not exit after cancellation")
	}
}

func TestGitHubListFilesRefusesATruncatedTree(t *testing.T) {
	mux, gh := server(t)
	mux.HandleFunc("/api/v3/repos/acme/management-clusters/git/trees/main", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(t, w, map[string]any{shaKey: treeSHA, "truncated": true, treeKey: []map[string]any{{pathKey: "a/x.yaml", typeKey: blobType}}})
	})
	if _, err := gh.ListFiles(t.Context(), repoA, mainBranch, "a"); err == nil {
		t.Fatal("truncated tree: want error")
	}
}

// mergedPullRequest serves pull request 7 as merged (or not) with changed as
// its changed-file count, and its files endpoint as pages linked by rel="next".
func mergedPullRequest(t *testing.T, merged bool, changed int, pages ...[]map[string]any) *Remote {
	t.Helper()
	mux, gh := server(t)
	mux.HandleFunc("/api/v3/repos/acme/management-clusters/pulls/7", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(t, w, map[string]any{numberKey: 7, "merged": merged, "changed_files": changed})
	})
	mux.HandleFunc("/api/v3/repos/acme/management-clusters/pulls/7/files", func(w http.ResponseWriter, r *http.Request) {
		page := 1
		if p := r.URL.Query().Get("page"); p != "" {
			page, _ = strconv.Atoi(p)
		}
		if page < len(pages) {
			w.Header().Set("Link", fmt.Sprintf(`<%s?page=%d>; rel="next"`, r.URL.Path, page+1))
		}
		writeJSON(t, w, pages[page-1])
	})
	return gh
}

func TestGitHubMergedFilesListsEveryPageWithItsKind(t *testing.T) {
	gh := mergedPullRequest(t, true, 7,
		[]map[string]any{
			{filenameKey: "organizations/acme.yaml", statusKey: "removed"},
			{filenameKey: addedFile, statusKey: "added"},
			{filenameKey: "z/moved.yaml", statusKey: "renamed", "previous_filename": "moved.yaml"},
		},
		[]map[string]any{
			{filenameKey: oneFile, statusKey: "modified"},
			{filenameKey: "c.yaml", statusKey: "copied", "previous_filename": addedFile},
			{filenameKey: "d.sh", statusKey: "changed"},
			{filenameKey: "e.yaml", statusKey: "unchanged"},
		},
	)
	var lister forge.MergedFilesLister = gh
	got, err := lister.MergedFiles(t.Context(), forge.PullRequest{Repository: repoA, Number: 7})
	if err != nil {
		t.Fatal(err)
	}
	want := []forge.FileChange{
		{Path: oneFile, Kind: forge.FileModified},
		{Path: addedFile, Kind: forge.FileAdded},
		{Path: "c.yaml", Kind: forge.FileAdded},
		{Path: "d.sh", Kind: forge.FileModified},
		{Path: "organizations/acme.yaml", Kind: forge.FileRemoved},
		{Path: "z/moved.yaml", Kind: forge.FileRenamed, PreviousPath: "moved.yaml"},
	}
	if !slices.Equal(got, want) {
		t.Errorf("MergedFiles = %+v, want %+v", got, want)
	}
}

func TestGitHubMergedFilesRefusesWhatItCannotListWhole(t *testing.T) {
	ctx := t.Context()
	pr := forge.PullRequest{Repository: repoA, Number: 7}
	one := []map[string]any{{filenameKey: oneFile, statusKey: "modified"}}
	if _, err := mergedPullRequest(t, false, 1, one).MergedFiles(ctx, pr); !errors.Is(err, forge.ErrNotMerged) {
		t.Errorf("not merged: want ErrNotMerged, got %v", err)
	}
	if _, err := mergedPullRequest(t, true, 3001, one).MergedFiles(ctx, pr); err == nil || !strings.Contains(err.Error(), "1 of 3001") {
		t.Errorf("short listing: want an error naming the counts, got %v", err)
	}
	strange := []map[string]any{{filenameKey: oneFile, statusKey: "teleported"}}
	if _, err := mergedPullRequest(t, true, 1, strange).MergedFiles(ctx, pr); err == nil || !strings.Contains(err.Error(), "teleported") {
		t.Errorf("unknown status: want an error naming it, got %v", err)
	}
}

func TestGitHubFindPullRequestsByPrefixReadsEveryPageAndKeepsTheRepositorysOwn(t *testing.T) {
	const (
		prefix    = "org-acme-"
		own       = 10 // the repository's ID
		fork      = 20
		stateOpen = "open"
	)
	pull := func(number int, ref string, headRepo any, open bool) map[string]any {
		return map[string]any{
			numberKey: number, "test_open": open,
			headKey: map[string]any{refKey: ref, shaKey: fmt.Sprintf("sha%d", number), repoKey: headRepo},
			baseKey: map[string]any{refKey: mainBranch, repoKey: map[string]any{"id": own}},
		}
	}
	all := []map[string]any{
		pull(9, prefix+"z9", map[string]any{"id": own}, true),
		pull(8, "other-"+prefix+"x8", map[string]any{"id": own}, true),
		pull(7, prefix+"y7", map[string]any{"id": fork}, true),
		pull(6, prefix+"w6", nil, true), // its fork was deleted
		pull(5, prefix+"v5", map[string]any{"id": own}, false),
		pull(4, featureBranch, map[string]any{"id": own}, true),
		pull(3, prefix+"u3", map[string]any{"id": own}, true),
	}
	const perPage = 2
	mux, gh := server(t)
	mux.HandleFunc("GET /api/v3/repos/acme/management-clusters/pulls", func(w http.ResponseWriter, r *http.Request) {
		if q := r.URL.Query(); q.Get("sort") != "created" || q.Get("direction") != "asc" {
			t.Errorf("pages read in order %q %q, want oldest first", q.Get("sort"), q.Get("direction"))
		}
		var listed []map[string]any
		for _, pr := range all {
			if r.URL.Query().Get("state") != stateOpen || pr["test_open"] == true {
				listed = append(listed, pr)
			}
		}
		page := 1
		if p := r.URL.Query().Get("page"); p != "" {
			page, _ = strconv.Atoi(p)
		}
		start, end := (page-1)*perPage, min(page*perPage, len(listed))
		if end < len(listed) {
			w.Header().Set("Link", fmt.Sprintf(`<%s?state=open&sort=created&direction=asc&page=%d>; rel="next"`, r.URL.Path, page+1))
		}
		writeJSON(t, w, listed[start:end])
	})
	var finder forge.PrefixFinder = gh
	got, err := finder.FindPullRequestsByPrefix(t.Context(), repoA, prefix)
	if err != nil {
		t.Fatal(err)
	}
	want := []forge.PullRequest{
		{Repository: repoA, Number: 3, Head: prefix + "u3", Base: mainBranch, HeadSHA: "sha3"},
		{Repository: repoA, Number: 9, Head: prefix + "z9", Base: mainBranch, HeadSHA: "sha9"},
	}
	if !slices.Equal(got, want) {
		t.Errorf("FindPullRequestsByPrefix = %+v, want %+v", got, want)
	}
	if got, err := finder.FindPullRequestsByPrefix(t.Context(), repoA, "nobody-"); err != nil || len(got) != 0 {
		t.Errorf("no match: got %+v err=%v", got, err)
	}
	if _, err := finder.FindPullRequestsByPrefix(t.Context(), repoA, ""); !errors.Is(err, forge.ErrInvalidRequest) {
		t.Errorf("empty prefix: want ErrInvalidRequest, got %v", err)
	}
}

func TestGitHubFindLatestPullRequestForBranchFamily(t *testing.T) {
	const (
		prefix = "toolchain/go"
		own    = 10 // the repository's ID
		fork   = 20
	)
	pull := func(number int, ref string, headRepo any, state forge.PullRequestState) map[string]any {
		pr := map[string]any{
			numberKey: number, stateKey: string(forge.PullRequestStateOpen), "merge_commit_sha": fmt.Sprintf("test-merge%d", number),
			headKey: map[string]any{refKey: ref, shaKey: fmt.Sprintf("sha%d", number), repoKey: headRepo},
			baseKey: map[string]any{refKey: mainBranch, repoKey: map[string]any{"id": own}},
		}
		switch state {
		case forge.PullRequestStateMerged:
			pr[stateKey], pr["merged_at"], pr["merge_commit_sha"] = string(forge.PullRequestStateClosed), "2026-12-01T00:00:00Z", fmt.Sprintf("merge%d", number)
		case forge.PullRequestStateClosed:
			pr[stateKey] = string(forge.PullRequestStateClosed)
		}
		return pr
	}
	newestFirst := []map[string]any{
		pull(9, "toolchain/go-other", map[string]any{"id": own}, forge.PullRequestStateOpen),
		pull(8, "toolchain/golang_x8", map[string]any{"id": own}, forge.PullRequestStateOpen),
		pull(7, prefix+"_y7", map[string]any{"id": fork}, forge.PullRequestStateOpen),
		pull(6, prefix, map[string]any{"id": own}, forge.PullRequestStateMerged),
		pull(5, prefix+"_v5", map[string]any{"id": own}, forge.PullRequestStateClosed),
		pull(4, prefix+"_u4", map[string]any{"id": own}, forge.PullRequestStateOpen),
		pull(3, "toolchain/rust_t3", map[string]any{"id": own}, forge.PullRequestStateMerged),
	}
	const perPage = 2
	pages := 0
	mux, gh := server(t)
	mux.HandleFunc("GET /api/v3/repos/acme/management-clusters/pulls", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get(stateKey) != stateAll || q.Get("sort") != "created" || q.Get("direction") != "desc" {
			t.Errorf("listed %q %q %q, want every state, newest first", q.Get(stateKey), q.Get("sort"), q.Get("direction"))
		}
		pages++
		page := 1
		if p := q.Get("page"); p != "" {
			page, _ = strconv.Atoi(p)
		}
		start, end := (page-1)*perPage, min(page*perPage, len(newestFirst))
		if end < len(newestFirst) {
			w.Header().Set("Link", fmt.Sprintf(`<%s?state=all&sort=created&direction=desc&page=%d>; rel="next"`, r.URL.Path, page+1))
		}
		writeJSON(t, w, newestFirst[start:end])
	})
	var finder forge.BranchFamilyFinder = gh
	got, found, err := finder.FindLatestPullRequestForBranchFamily(t.Context(), repoA, prefix)
	if err != nil {
		t.Fatal(err)
	}
	want := forge.PullRequestRecord{
		PullRequest:    forge.PullRequest{Repository: repoA, Number: 6, Head: prefix, Base: mainBranch, HeadSHA: "sha6"},
		State:          forge.PullRequestStateMerged,
		MergeCommitSHA: "merge6",
	}
	if !found || got != want {
		t.Errorf("FindLatestPullRequestForBranchFamily = %+v, %v; want %+v, true", got, found, want)
	}
	if pages != 2 {
		t.Errorf("read %d pages, want to stop at the match on page 2", pages)
	}
	if _, found, err := finder.FindLatestPullRequestForBranchFamily(t.Context(), repoA, "toolchain/rust"); found || !errors.Is(err, forge.ErrPullRequestSearchLimit) {
		t.Errorf("out of range: got found=%v, err=%v; want ErrPullRequestSearchLimit", found, err)
	}
	if _, _, err := finder.FindLatestPullRequestForBranchFamily(t.Context(), repoA, ""); !errors.Is(err, forge.ErrInvalidRequest) {
		t.Errorf("empty prefix: want ErrInvalidRequest, got %v", err)
	}
	var auth *forge.AuthError
	if _, _, err := refusing(t, http.StatusUnauthorized).FindLatestPullRequestForBranchFamily(t.Context(), repoA, prefix); !errors.As(err, &auth) || auth.Op != forge.OpFindLatestPullRequest {
		t.Errorf("refused token: want AuthError of %q, got %v", forge.OpFindLatestPullRequest, err)
	}
}

// addedFile is the path the MergedFiles fakes add and copy from.
const addedFile = "b.yaml"

// filenameKey and statusKey are a pull request file's path and change kind in the GitHub API.
const (
	filenameKey = "filename"
	statusKey   = "status"
)

// treeSHA is the SHA of the tree the ListFiles fakes answer with, headTree
// the tree of a branch head the Commit and Revert fakes answer with.
const (
	treeSHA  = "tree1"
	headTree = "tree0"
)

// pathKey is a tree entry's or content's path in the GitHub API.
const pathKey = "path"

// treeKey and typeKey are a Git tree's entries and an entry's type in the GitHub API.
const (
	treeKey = "tree"
	typeKey = "type"
)

// numberKey, messageKey and objectKey are a pull request's number, an error's
// message and a ref's object in the GitHub API; headKey and baseKey a pull
// request's or a merge's head and base, fileType a content's type.
const (
	numberKey  = "number"
	messageKey = "message"
	objectKey  = "object"
	headKey    = "head"
	baseKey    = "base"
	fileType   = "file"
)

// baseHead, mergeCommit, updatedHead and revertCommit are the SHAs the
// Revert fakes answer with: the base's head, the merged pull request's merge
// commit, the revert branch's head after the update, the revert commit.
const (
	baseHead     = "base1"
	mergeCommit  = "merge1"
	updatedHead  = "updated1"
	revertCommit = "revert2"
)

func TestCanReadRepository(t *testing.T) {
	mux, gh := server(t)
	mux.HandleFunc("GET /api/v3/repos/acme/fleet", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(t, w, map[string]any{"full_name": "acme/fleet"})
	})
	mux.HandleFunc("GET /api/v3/repos/acme/hidden", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	})
	mux.HandleFunc("GET /api/v3/repos/acme/refused", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	})
	for name, want := range map[string]bool{"fleet": true, "hidden": false} {
		got, err := gh.CanReadRepository(t.Context(), forge.Repository{Owner: repoA.Owner, Name: name})
		if err != nil || got != want {
			t.Errorf("CanReadRepository(acme/%s) = %v, %v; want %v", name, got, err, want)
		}
	}
	_, err := gh.CanReadRepository(t.Context(), forge.Repository{Owner: repoA.Owner, Name: "refused"})
	var auth *forge.AuthError
	if !errors.As(err, &auth) || auth.Op != forge.OpReadRepository || auth.Write() {
		t.Errorf("CanReadRepository(acme/refused) = %v, want an AuthError for reading the repository", err)
	}
}

func TestReadRepository(t *testing.T) {
	mux, remote := server(t)
	var requests atomic.Int32
	pushedAt := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	mux.HandleFunc("GET /api/v3/repos/acme/fleet", func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Header.Get("Authorization") != "Bearer the-persons-value-never-logged" {
			t.Error("repository request did not use the caller's credential")
		}
		writeJSON(t, w, map[string]any{
			"owner": map[string]string{"login": "Acme"}, "name": "Fleet",
			"default_branch": "main", "clone_url": "https://git.example/acme/fleet.git",
			"pushed_at": pushedAt, "size": 42, "language": "Go", "topics": []string{"gitops"},
			"archived": true, "fork": true,
		})
	})
	mux.HandleFunc("GET /api/v3/repos/acme/hidden", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	})
	mux.HandleFunc("GET /api/v3/repos/acme/forbidden", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	})
	var reader forge.RepositoryReader = remote
	got, found, err := reader.ReadRepository(t.Context(), forge.Repository{Owner: repoA.Owner, Name: "fleet"})
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, forge.RepositoryMetadata{
		Repository:    forge.Repository{Owner: "Acme", Name: "Fleet"},
		DefaultBranch: "main", CloneURL: "https://git.example/acme/fleet.git",
		PushedAt: pushedAt, SizeKiB: 42, Language: "Go", Topics: []string{"gitops"},
		Archived: true, Fork: true,
	}, got)
	require.EqualValues(t, 1, requests.Load())

	got, found, err = reader.ReadRepository(t.Context(), forge.Repository{Owner: repoA.Owner, Name: "hidden"})
	require.NoError(t, err)
	require.False(t, found)
	require.Empty(t, got)

	_, found, err = reader.ReadRepository(t.Context(), forge.Repository{Owner: repoA.Owner, Name: "forbidden"})
	require.ErrorIs(t, err, forge.ErrAuth)
	require.False(t, found)
}

func TestGitHubCreateBranchCutsAtACommitSHA(t *testing.T) {
	const commit = "0123456789abcdef0123456789abcdef01234567"
	mux, gh := server(t)
	mux.HandleFunc("/api/v3/repos/acme/management-clusters/git/ref/", func(_ http.ResponseWriter, r *http.Request) {
		t.Errorf("a commit SHA needs no ref lookup: %s", r.URL.Path)
	})
	var created map[string]any
	createStatus := http.StatusCreated
	mux.HandleFunc("/api/v3/repos/acme/management-clusters/git/refs", func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&created); err != nil {
			t.Error(err)
		}
		w.WriteHeader(createStatus)
		writeJSON(t, w, map[string]any{refKey: "refs/heads/feature", objectKey: map[string]any{shaKey: commit}})
	})
	var merge map[string]any
	mux.HandleFunc("/api/v3/repos/acme/management-clusters/merges", func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&merge); err != nil {
			t.Error(err)
		}
		w.WriteHeader(http.StatusNoContent)
	})
	require.NoError(t, gh.CreateBranch(t.Context(), repoA, featureBranch, commit))
	require.Equal(t, commit, created[shaKey])

	createStatus = http.StatusUnprocessableEntity
	require.NoError(t, gh.CreateBranch(t.Context(), repoA, featureBranch, commit))
	require.Equal(t, commit, merge[headKey])
	require.Equal(t, "Merge commit '"+commit+"' into feature", merge["commit_message"])
}

func TestWithHTTPClient(t *testing.T) {
	if _, err := New("fixture", WithHTTPClient(nil)); err == nil {
		t.Error("New accepted a nil HTTP client")
	}
	remote, err := New("fixture", WithHTTPClient(&http.Client{Timeout: time.Second}))
	if err != nil {
		t.Fatal(err)
	}
	if got := remote.gh.Client().Timeout; got != time.Second {
		t.Errorf("timeout = %s, want %s", got, time.Second)
	}
}
