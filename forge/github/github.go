package github

import (
	"cmp"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"

	gogithub "github.com/google/go-github/v94/github"

	"github.com/giantswarm/gitops-commit/forge"
	"github.com/giantswarm/gitops-commit/forge/internal/branchfamily"
	"github.com/giantswarm/gitops-commit/forge/internal/remote"
)

const (
	headsPrefix    = "heads/"
	refsHeadPrefix = "refs/heads/"
	blobMode       = "100644"
	blobType       = "blob"
	pageSize       = 100
	// stateAll lists pull requests of every state, open and closed.
	stateAll = "all"
)

// Remote is the Remote for github.com (or a GitHub Enterprise Server) acting
// with the token the caller supplies. It talks REST through google/go-github,
// never a git or sops binary.
type Remote struct {
	gh *gogithub.Client
}

// Option configures New.
type Option = gogithub.ClientOptionsFunc

// WithBaseURL points the client at another API root: a GitHub Enterprise
// Server, or a test server.
func WithBaseURL(baseURL string) Option {
	return gogithub.WithEnterpriseURLs(baseURL, baseURL)
}

// WithHTTPClient sends the requests through c's transport, under c's timeout.
// c's CheckRedirect and Jar are not used.
func WithHTTPClient(c *http.Client) Option {
	if c == nil {
		return gogithub.WithTransport(nil) // New reports the missing transport.
	}
	transport := c.Transport
	if transport == nil {
		transport = http.DefaultTransport
	}
	opts := []Option{gogithub.WithTransport(transport)}
	if c.Timeout > 0 {
		opts = append(opts, gogithub.WithTimeout(c.Timeout))
	}
	return chain(opts...)
}

// chain applies opts as one option. go-github does not export the type the
// options work on, so it is a type parameter.
func chain[T any, F ~func(T) error](opts ...F) F {
	return func(target T) error {
		for _, opt := range opts {
			if err := opt(target); err != nil {
				return err
			}
		}
		return nil
	}
}

// New builds the Remote from the caller's token. The token is the
// caller's; the module keeps none of its own.
func New(token string, opts ...Option) (*Remote, error) {
	if token == "" {
		return nil, &forge.AuthError{Op: "new client", Status: http.StatusUnauthorized}
	}
	opts = append([]Option{gogithub.WithAuthToken(token)}, opts...)
	gh, err := gogithub.NewClient(opts...)
	if err != nil {
		return nil, fmt.Errorf("github client: %w", err)
	}
	return &Remote{gh: gh}, nil
}

// NewWithClient builds the Remote on an HTTP client that already
// carries the caller's identity — a GitHub App installation transport, a
// rotated token file — so no token string changes hands. The module adds no
// credential of its own to it.
func NewWithClient(hc *http.Client, opts ...Option) (*Remote, error) {
	if hc == nil {
		return nil, &forge.AuthError{Op: "new client", Status: http.StatusUnauthorized}
	}
	opts = append([]Option{WithHTTPClient(hc)}, opts...)
	gh, err := gogithub.NewClient(opts...)
	if err != nil {
		return nil, fmt.Errorf("github client: %w", err)
	}
	return &Remote{gh: gh}, nil
}

// CreateBranch creates branch at base's head, or at base when it is a
// commit SHA. An existing branch (GitHub answers 422 to the create) is
// brought up to date with base instead.
func (g *Remote) CreateBranch(ctx context.Context, repo forge.Repository, branch, base string) error {
	return g.createBranch(ctx, forge.OpCreateBranch, repo, branch, base)
}

// createBranch is CreateBranch with its errors named for op, the operation
// that brings the branch into existence or up to date.
func (g *Remote) createBranch(ctx context.Context, op string, repo forge.Repository, branch, base string) error {
	sha := base
	if !remote.IsCommitSHA(base) {
		baseRef, _, err := g.gh.Git.GetRef(ctx, repo.Owner, repo.Name, headsPrefix+base)
		if err != nil {
			return wrap(op, err)
		}
		sha = baseRef.GetObject().GetSHA()
	}
	_, _, err := g.gh.Git.CreateRef(ctx, repo.Owner, repo.Name, gogithub.CreateRef{
		Ref: refsHeadPrefix + branch,
		SHA: sha,
	})
	if err == nil {
		return nil
	}
	if !hasStatus(err, http.StatusUnprocessableEntity) {
		return wrap(op, err)
	}
	return g.updateBranch(ctx, op, repo, branch, base)
}

// updateBranch merges base into the existing branch through GitHub's branch
// merge, with the caller's identity and never a force push: 201 is the merge commit, 204
// a branch that contains base already, 409 a merge that conflicts, which is
// ErrStaleBranch naming the branch and its open pull request.
func (g *Remote) updateBranch(ctx context.Context, op string, repo forge.Repository, branch, base string) error {
	_, _, err := g.gh.Repositories.Merge(ctx, repo.Owner, repo.Name, gogithub.RepositoryMergeRequest{
		Base:          branch,
		Head:          base,
		CommitMessage: new(remote.UpdateMessage(branch, base)),
	})
	if err == nil {
		return nil
	}
	if !hasStatus(err, http.StatusConflict) {
		return wrap(op, err)
	}
	pr, found, err := g.findPullRequest(ctx, repo, branch)
	if err != nil {
		return wrap(op, err)
	}
	if !found {
		return remote.StaleBranch(op, repo, branch, base, "")
	}
	return remote.StaleBranch(op, repo, branch, base, pr.URL)
}

// Commit writes one commit with files on top of branch: blobs, a tree on the
// head's tree, the commit, and a fast-forward of the branch. A nil content
// removes the path from the tree.
func (g *Remote) Commit(ctx context.Context, repo forge.Repository, branch, message string, files map[string][]byte) error {
	if len(files) == 0 {
		return forge.ErrNoFiles
	}
	paths := slices.Sorted(maps.Keys(files))
	entries := make([]*gogithub.TreeEntry, 0, len(paths))
	for _, path := range paths {
		if files[path] == nil {
			entries = append(entries, deletedEntry(path))
			continue
		}
		entry, err := g.blobEntry(ctx, forge.OpCommit, repo, path, files[path])
		if err != nil {
			return err
		}
		entries = append(entries, entry)
	}
	_, err := g.commitEntries(ctx, forge.OpCommit, repo, branch, message, entries)
	return err
}

// commitEntries writes one commit of entries on top of branch's head — a
// tree on the head's tree, the commit, a fast-forward of the branch — with
// its errors named for op. A removal of a path the head lacks is no change.
func (g *Remote) commitEntries(ctx context.Context, op string, repo forge.Repository, branch, message string, entries []*gogithub.TreeEntry) (string, error) {
	ref, _, err := g.gh.Git.GetRef(ctx, repo.Owner, repo.Name, headsPrefix+branch)
	if err != nil {
		return "", wrap(op, err)
	}
	headSHA := ref.GetObject().GetSHA()
	head, _, err := g.gh.Git.GetCommit(ctx, repo.Owner, repo.Name, headSHA)
	if err != nil {
		return "", wrap(op, err)
	}
	entries, err = g.presentRemovals(ctx, op, repo, headSHA, entries)
	if err != nil {
		return "", err
	}
	treeSHA := head.GetTree().GetSHA()
	if len(entries) > 0 {
		tree, _, err := g.gh.Git.CreateTree(ctx, repo.Owner, repo.Name, treeSHA, entries)
		if err != nil {
			return "", wrap(op, err)
		}
		treeSHA = tree.GetSHA()
	}
	commit, _, err := g.gh.Git.CreateCommit(ctx, repo.Owner, repo.Name, gogithub.Commit{
		Message: new(message),
		Tree:    &gogithub.Tree{SHA: new(treeSHA)},
		Parents: []*gogithub.Commit{{SHA: new(headSHA)}},
	}, nil)
	if err != nil {
		return "", wrap(op, err)
	}
	_, _, err = g.gh.Git.UpdateRef(ctx, repo.Owner, repo.Name, refsHeadPrefix+branch, gogithub.UpdateRef{SHA: commit.GetSHA()})
	if err != nil {
		return "", wrap(op, err)
	}
	return commit.GetSHA(), nil
}

// presentRemovals drops the removal of a path the commit at sha does not
// carry: GitHub refuses a tree that removes an absent path, where removing
// nothing is no change — a second revert removes what the first did.
func (g *Remote) presentRemovals(ctx context.Context, op string, repo forge.Repository, sha string, entries []*gogithub.TreeEntry) ([]*gogithub.TreeEntry, error) {
	kept := make([]*gogithub.TreeEntry, 0, len(entries))
	for _, entry := range entries {
		if entry.SHA == nil && entry.Content == nil {
			_, _, _, err := g.gh.Repositories.GetContents(ctx, repo.Owner, repo.Name, entry.GetPath(), &gogithub.RepositoryContentGetOptions{Ref: sha})
			if hasStatus(err, http.StatusNotFound) {
				continue
			}
			if err != nil {
				return nil, wrap(op, err)
			}
		}
		kept = append(kept, entry)
	}
	return kept, nil
}

// OpenPullRequest opens head against base with the caller's title and body.
// When head already has an open pull request, that one is returned.
func (g *Remote) OpenPullRequest(ctx context.Context, repo forge.Repository, head, base, title, body string) (forge.PullRequest, error) {
	return g.openPullRequest(ctx, repo, head, base, title, body, false)
}

// OpenDraftPullRequest is OpenPullRequest as a draft.
func (g *Remote) OpenDraftPullRequest(ctx context.Context, repo forge.Repository, head, base, title, body string) (forge.PullRequest, error) {
	return g.openPullRequest(ctx, repo, head, base, title, body, true)
}

func (g *Remote) openPullRequest(ctx context.Context, repo forge.Repository, head, base, title, body string, draft bool) (forge.PullRequest, error) {
	pr, _, err := g.gh.PullRequests.Create(ctx, repo.Owner, repo.Name, gogithub.CreatePullRequest{
		Title: new(title),
		Head:  head,
		Base:  base,
		Body:  new(body),
		Draft: new(draft),
	})
	if err == nil {
		return toPullRequest(repo, pr), nil
	}
	if !hasStatus(err, http.StatusUnprocessableEntity) {
		return forge.PullRequest{}, wrap(forge.OpOpenPullRequest, err)
	}
	open, found, listErr := g.findPullRequest(ctx, repo, head)
	if listErr != nil {
		return forge.PullRequest{}, wrap(forge.OpOpenPullRequest, listErr)
	}
	if !found {
		return forge.PullRequest{}, wrap(forge.OpOpenPullRequest, err)
	}
	return open, nil
}

// FindPullRequest returns the open pull request of head, if there is one.
func (g *Remote) FindPullRequest(ctx context.Context, repo forge.Repository, head string) (forge.PullRequest, bool, error) {
	pr, found, err := g.findPullRequest(ctx, repo, head)
	if err != nil {
		return forge.PullRequest{}, false, wrap(forge.OpFindPullRequest, err)
	}
	return pr, found, nil
}

func (g *Remote) findPullRequest(ctx context.Context, repo forge.Repository, head string) (forge.PullRequest, bool, error) {
	open, _, err := g.gh.PullRequests.List(ctx, repo.Owner, repo.Name, &gogithub.PullRequestListOptions{
		State:       "open",
		Head:        repo.Owner + ":" + head,
		ListOptions: gogithub.ListOptions{PerPage: 1},
	})
	if err != nil {
		return forge.PullRequest{}, false, err
	}
	if len(open) == 0 {
		return forge.PullRequest{}, false, nil
	}
	return toPullRequest(repo, open[0]), true, nil
}

// FindPullRequestsByPrefix lists the repository's open pull requests page by
// page and keeps those whose head branch starts with prefix and lives in the
// repository itself: GitHub's head filter takes an exact branch name only.
// The head is the repository's own when its repository ID is the base's; a
// fork's pull request, or one whose fork was deleted, is left out. The pages
// are read oldest first, so a pull request opened during the read goes to
// the last page and shifts none of the pages still to read.
func (g *Remote) FindPullRequestsByPrefix(ctx context.Context, repo forge.Repository, prefix string) ([]forge.PullRequest, error) {
	if prefix == "" {
		return nil, fmt.Errorf("%s: empty prefix: %w", forge.OpFindByPrefix, forge.ErrInvalidRequest)
	}
	var out []forge.PullRequest
	opts := &gogithub.PullRequestListOptions{
		State:       "open",
		Sort:        "created",
		Direction:   "asc",
		ListOptions: gogithub.ListOptions{PerPage: pageSize},
	}
	for {
		open, resp, err := g.gh.PullRequests.List(ctx, repo.Owner, repo.Name, opts)
		if err != nil {
			return nil, wrap(forge.OpFindByPrefix, err)
		}
		for _, pr := range open {
			headRepo := pr.GetHead().GetRepo().GetID()
			if headRepo != 0 && headRepo == pr.GetBase().GetRepo().GetID() && strings.HasPrefix(pr.GetHead().GetRef(), prefix) {
				out = append(out, toPullRequest(repo, pr))
			}
		}
		if resp.NextPage == 0 {
			break
		}
		opts.Page = resp.NextPage
	}
	slices.SortFunc(out, func(a, b forge.PullRequest) int { return cmp.Compare(a.Number, b.Number) })
	return out, nil
}

const historyPages = 3

// FindLatestPullRequestForBranchFamily searches at most the 300 most
// recently created pull requests of the repository, in any state.
func (g *Remote) FindLatestPullRequestForBranchFamily(ctx context.Context, repo forge.Repository, branchPrefix string) (forge.PullRequestRecord, bool, error) {
	if !branchfamily.Valid(branchPrefix) {
		return forge.PullRequestRecord{}, false, fmt.Errorf("%s: %w", forge.OpFindLatestPullRequest, forge.ErrInvalidRequest)
	}
	opts := &gogithub.PullRequestListOptions{
		State:       stateAll,
		Sort:        "created",
		Direction:   "desc",
		ListOptions: gogithub.ListOptions{PerPage: pageSize},
	}
	for range historyPages {
		page, resp, err := g.gh.PullRequests.List(ctx, repo.Owner, repo.Name, opts)
		if err != nil {
			return forge.PullRequestRecord{}, false, wrap(forge.OpFindLatestPullRequest, err)
		}
		for _, pr := range page {
			headRepo := pr.GetHead().GetRepo().GetID()
			if headRepo != 0 && headRepo == pr.GetBase().GetRepo().GetID() && branchfamily.Contains(branchPrefix, pr.GetHead().GetRef()) {
				return toPullRequestRecord(repo, pr), true, nil
			}
		}
		if resp.NextPage == 0 {
			return forge.PullRequestRecord{}, false, nil
		}
		opts.Page = resp.NextPage
	}
	return forge.PullRequestRecord{}, false, fmt.Errorf("%s: %w", forge.OpFindLatestPullRequest, forge.ErrPullRequestSearchLimit)
}

func toPullRequestRecord(repo forge.Repository, pr *gogithub.PullRequest) forge.PullRequestRecord {
	record := forge.PullRequestRecord{PullRequest: toPullRequest(repo, pr), State: forge.PullRequestStateOpen}
	switch {
	case pr.GetMerged() || pr.MergedAt != nil:
		record.State, record.MergeCommitSHA = forge.PullRequestStateMerged, pr.GetMergeCommitSHA()
	case pr.GetState() == "closed":
		record.State = forge.PullRequestStateClosed
	}
	return record
}

// Status reads the pull request, its reviews, and the statuses and check runs
// of its head.
func (g *Remote) Status(ctx context.Context, pr forge.PullRequest) (forge.Status, error) {
	got, _, err := g.gh.PullRequests.Get(ctx, pr.Repository.Owner, pr.Repository.Name, pr.Number)
	if err != nil {
		return forge.Status{}, wrap(forge.OpStatus, err)
	}
	st := forge.Status{HeadSHA: got.GetHead().GetSHA(), Merged: got.GetMerged()}
	if st.Review, err = g.reviewState(ctx, pr); err != nil {
		return forge.Status{}, err
	}
	if st.Checks, err = g.checkState(ctx, pr.Repository, st.HeadSHA); err != nil {
		return forge.Status{}, err
	}
	return st, nil
}

// Merge merges the pull request with the repository's merge method (squash
// where allowed, else merge commit, else rebase), only if the head is still
// pr.HeadSHA. GitHub applies its own protection rules to the call.
func (g *Remote) Merge(ctx context.Context, pr forge.PullRequest) error {
	method, err := g.mergeMethod(ctx, pr.Repository)
	if err != nil {
		return wrap(forge.OpMerge, err)
	}
	_, _, err = g.gh.PullRequests.Merge(ctx, pr.Repository.Owner, pr.Repository.Name, pr.Number, "", &gogithub.PullRequestOptions{
		MergeMethod: method,
		SHA:         pr.HeadSHA,
	})
	if err != nil {
		return wrap(forge.OpMerge, err)
	}
	return nil
}

// mergeMethod is the repository's merge method: squash where allowed, else
// merge commit, else rebase.
func (g *Remote) mergeMethod(ctx context.Context, repo forge.Repository) (string, error) {
	settings, _, err := g.gh.Repositories.Get(ctx, repo.Owner, repo.Name)
	if err != nil {
		return "", err
	}
	switch {
	case settings.GetAllowSquashMerge():
		return "squash", nil
	case settings.GetAllowMergeCommit():
		return "merge", nil
	case settings.GetAllowRebaseMerge():
		return "rebase", nil
	}
	return "", fmt.Errorf("%s allows no merge method", repo)
}

// EnableAutoMerge arms GitHub's auto-merge on the pull request with the
// repository's merge method. Auto-merge is GraphQL-only; the mutation goes
// through the same client and identity as every other call.
func (g *Remote) EnableAutoMerge(ctx context.Context, pr forge.PullRequest) error {
	got, _, err := g.gh.PullRequests.Get(ctx, pr.Repository.Owner, pr.Repository.Name, pr.Number)
	if err != nil {
		return wrap(forge.OpEnableAutoMerge, err)
	}
	method, err := g.mergeMethod(ctx, pr.Repository)
	if err != nil {
		return wrap(forge.OpEnableAutoMerge, err)
	}
	req, err := g.gh.NewRequest(ctx, http.MethodPost, graphqlURL(g.gh.BaseURL()), map[string]any{
		"query": `mutation($id: ID!, $method: PullRequestMergeMethod!) { enablePullRequestAutoMerge(input: {pullRequestId: $id, mergeMethod: $method}) { clientMutationId } }`,
		"variables": map[string]any{
			"id":     got.GetNodeID(),
			"method": strings.ToUpper(method),
		},
	})
	if err != nil {
		return wrap(forge.OpEnableAutoMerge, err)
	}
	var result struct {
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if _, err := g.gh.Do(req, &result); err != nil {
		return wrap(forge.OpEnableAutoMerge, err)
	}
	if len(result.Errors) > 0 {
		return fmt.Errorf("%s: %s", forge.OpEnableAutoMerge, result.Errors[0].Message)
	}
	return nil
}

// graphqlURL is the GraphQL endpoint next to the REST root: api.github.com/graphql
// for github.com, <host>/api/graphql for a GitHub Enterprise Server.
func graphqlURL(base string) string {
	u, err := url.Parse(base)
	if err != nil {
		return base
	}
	if u.Host == "api.github.com" {
		u.Path = "/graphql"
		return u.String()
	}
	u.Path = strings.TrimSuffix(u.Path, "api/v3/") + "api/graphql"
	return u.String()
}

// Close closes the pull request and, when asked, deletes its head branch. A
// pull request that is closed already (merged or not) is left as it is.
func (g *Remote) Close(ctx context.Context, pr forge.PullRequest, deleteBranch bool) error {
	got, _, err := g.gh.PullRequests.Get(ctx, pr.Repository.Owner, pr.Repository.Name, pr.Number)
	if err != nil {
		return wrap(forge.OpClose, err)
	}
	if got.GetState() == "closed" {
		return nil
	}
	_, _, err = g.gh.PullRequests.Edit(ctx, pr.Repository.Owner, pr.Repository.Name, pr.Number, &gogithub.PullRequest{State: new("closed")})
	if err != nil {
		return wrap(forge.OpClose, err)
	}
	if deleteBranch && got.GetHead().GetRef() != "" {
		if _, err := g.gh.Git.DeleteRef(ctx, pr.Repository.Owner, pr.Repository.Name, headsPrefix+got.GetHead().GetRef()); err != nil {
			return wrap(forge.OpClose, err)
		}
	}
	return nil
}

// Revert opens a pull request undoing the merged pr: the merge commit's diff
// against its first parent, inverted into one commit on branch
// revert-<number>-<head>. The branch is brought into existence or up to date
// with the pull request's base the way CreateBranch does — ErrStaleBranch
// when the base does not merge into it — and the commit lands on its head, so
// a second revert adds a commit to the open revert pull request.
func (g *Remote) Revert(ctx context.Context, pr forge.PullRequest, body string, overrides map[string][]byte) (forge.PullRequest, error) {
	owner, name := pr.Repository.Owner, pr.Repository.Name
	got, _, err := g.gh.PullRequests.Get(ctx, owner, name, pr.Number)
	if err != nil {
		return forge.PullRequest{}, wrap(forge.OpRevert, err)
	}
	if !got.GetMerged() {
		return forge.PullRequest{}, remote.ErrRevertNotMerged
	}
	mergeSHA := got.GetMergeCommitSHA()
	merge, _, err := g.gh.Git.GetCommit(ctx, owner, name, mergeSHA)
	if err != nil {
		return forge.PullRequest{}, wrap(forge.OpRevert, err)
	}
	if len(merge.Parents) == 0 {
		return forge.PullRequest{}, fmt.Errorf("%s: merge commit %s has no parent", forge.OpRevert, mergeSHA)
	}
	parentSHA := merge.Parents[0].GetSHA()
	compare, _, err := g.gh.Repositories.CompareCommits(ctx, owner, name, parentSHA, mergeSHA, nil)
	if err != nil {
		return forge.PullRequest{}, wrap(forge.OpRevert, err)
	}
	if len(compare.Files) == 0 {
		return forge.PullRequest{}, forge.ErrNothingToRevert
	}
	entries, err := g.revertEntries(ctx, pr.Repository, parentSHA, compare.Files, overrides)
	if err != nil {
		return forge.PullRequest{}, err
	}
	base := got.GetBase().GetRef()
	pr.Head = got.GetHead().GetRef()
	branch := remote.RevertBranch(pr)
	if err := g.createBranch(ctx, forge.OpRevert, pr.Repository, branch, base); err != nil {
		return forge.PullRequest{}, err
	}
	headSHA, err := g.commitEntries(ctx, forge.OpRevert, pr.Repository, branch, remote.RevertMessage(pr, got.GetTitle(), body), entries)
	if err != nil {
		return forge.PullRequest{}, err
	}
	revert, err := g.openPullRequest(ctx, pr.Repository, branch, base, remote.RevertTitle(got.GetTitle()), body, false)
	if err != nil {
		return forge.PullRequest{}, err
	}
	// GitHub updates an open pull request's head after the push; the commit
	// just written is the head.
	revert.HeadSHA = headSHA
	return revert, nil
}

// revertEntries inverts a compare's file list: an added file is deleted, a
// changed or removed file restored from parentSHA, a rename undone on both
// names. A path in overrides takes that content instead.
func (g *Remote) revertEntries(ctx context.Context, repo forge.Repository, parentSHA string, files []*gogithub.CommitFile, overrides map[string][]byte) ([]*gogithub.TreeEntry, error) {
	entries := make([]*gogithub.TreeEntry, 0, len(files))
	for _, f := range files {
		path := f.GetFilename()
		if content, ok := overrides[path]; ok {
			entry, err := g.blobEntry(ctx, forge.OpRevert, repo, path, content)
			if err != nil {
				return nil, err
			}
			entries = append(entries, entry)
			continue
		}
		switch f.GetStatus() {
		case "added":
			entries = append(entries, deletedEntry(path))
		case "removed", "modified", "changed":
			entry, err := g.restoredEntry(ctx, repo, parentSHA, path)
			if err != nil {
				return nil, err
			}
			entries = append(entries, entry)
		case "renamed":
			entry, err := g.restoredEntry(ctx, repo, parentSHA, f.GetPreviousFilename())
			if err != nil {
				return nil, err
			}
			entries = append(entries, deletedEntry(path), entry)
		default:
			return nil, fmt.Errorf("%s: %s has status %q", forge.OpRevert, path, f.GetStatus())
		}
	}
	return entries, nil
}

func (g *Remote) restoredEntry(ctx context.Context, repo forge.Repository, sha, path string) (*gogithub.TreeEntry, error) {
	file, _, _, err := g.gh.Repositories.GetContents(ctx, repo.Owner, repo.Name, path, &gogithub.RepositoryContentGetOptions{Ref: sha})
	if err != nil {
		return nil, wrap(forge.OpRevert, err)
	}
	content, err := file.GetContent()
	if err != nil {
		return nil, fmt.Errorf("%s: %s at %s: %w", forge.OpRevert, path, sha, err)
	}
	return g.blobEntry(ctx, forge.OpRevert, repo, path, []byte(content))
}

func (g *Remote) blobEntry(ctx context.Context, op string, repo forge.Repository, path string, content []byte) (*gogithub.TreeEntry, error) {
	blob, _, err := g.gh.Git.CreateBlob(ctx, repo.Owner, repo.Name, gogithub.Blob{
		Content:  base64.StdEncoding.EncodeToString(content),
		Encoding: new("base64"),
	})
	if err != nil {
		return nil, wrap(op, err)
	}
	return &gogithub.TreeEntry{Path: new(path), Mode: new(blobMode), Type: new(blobType), SHA: new(blob.GetSHA())}, nil
}

// Head returns the SHA of the commit at the head of branch, from the
// branch's ref.
func (g *Remote) Head(ctx context.Context, repo forge.Repository, branch string) (string, error) {
	ref, _, err := g.gh.Git.GetRef(ctx, repo.Owner, repo.Name, headsPrefix+branch)
	if err != nil {
		return "", wrap(forge.OpHead, err)
	}
	return ref.GetObject().GetSHA(), nil
}

// ReadFile returns the content of path at ref — a branch's head or a commit
// — through the Git blob so a file past the contents API's 1 MB inline limit
// reads whole. GitHub answers 404 for a missing path and for a missing
// commit alike.
func (g *Remote) ReadFile(ctx context.Context, repo forge.Repository, ref, path string) ([]byte, error) {
	file, _, _, err := g.gh.Repositories.GetContents(ctx, repo.Owner, repo.Name, path, &gogithub.RepositoryContentGetOptions{Ref: ref})
	if hasStatus(err, http.StatusNotFound) {
		return nil, fmt.Errorf("%s %s/%s@%s: %w", forge.OpReadFile, repo, path, ref, forge.ErrFileNotFound)
	}
	if err != nil {
		return nil, wrap(forge.OpReadFile, err)
	}
	if file == nil || file.GetType() != "file" {
		return nil, fmt.Errorf("%s %s/%s@%s: not a file: %w", forge.OpReadFile, repo, path, ref, forge.ErrFileNotFound)
	}
	raw, _, err := g.gh.Git.GetBlobRaw(ctx, repo.Owner, repo.Name, file.GetSHA())
	if err != nil {
		return nil, wrap(forge.OpReadFile, err)
	}
	return raw, nil
}

// ListFiles returns the files under dir at ref — a branch's head or a
// commit — from its recursive Git tree. A tree GitHub truncates is an error,
// never a partial answer. A commit SHA GitHub does not find is
// ErrFileNotFound; a missing branch stays the error GitHub answers.
func (g *Remote) ListFiles(ctx context.Context, repo forge.Repository, ref, dir string) ([]string, error) {
	tree, _, err := g.gh.Git.GetTree(ctx, repo.Owner, repo.Name, ref, true)
	if hasStatus(err, http.StatusNotFound) && remote.IsCommitSHA(ref) {
		return nil, fmt.Errorf("%s %s/%s@%s: no such commit: %w", forge.OpListFiles, repo, dir, ref, forge.ErrFileNotFound)
	}
	if err != nil {
		return nil, wrap(forge.OpListFiles, err)
	}
	if tree.GetTruncated() {
		return nil, fmt.Errorf("%s %s/%s@%s: the repository's tree is too large for one read", forge.OpListFiles, repo, dir, ref)
	}
	var out []string
	for _, e := range tree.Entries {
		if e.GetType() == blobType && (dir == "" || strings.HasPrefix(e.GetPath(), dir+"/")) {
			out = append(out, e.GetPath())
		}
	}
	slices.Sort(out)
	return out, nil
}

// MergedFiles lists the merged pull request's files through GitHub's pull
// request files endpoint, page by page. GitHub lists at most 3000 files; a
// listing shorter than the pull request's changed-file count is an error,
// never a partial answer.
func (g *Remote) MergedFiles(ctx context.Context, pr forge.PullRequest) ([]forge.FileChange, error) {
	owner, name := pr.Repository.Owner, pr.Repository.Name
	got, _, err := g.gh.PullRequests.Get(ctx, owner, name, pr.Number)
	if err != nil {
		return nil, wrap(forge.OpMergedFiles, err)
	}
	if !got.GetMerged() {
		return nil, fmt.Errorf("%s %s#%d: %w", forge.OpMergedFiles, pr.Repository, pr.Number, forge.ErrNotMerged)
	}
	var listed int
	var out []forge.FileChange
	opts := &gogithub.ListOptions{PerPage: pageSize}
	for {
		files, resp, err := g.gh.PullRequests.ListFiles(ctx, owner, name, pr.Number, opts)
		if err != nil {
			return nil, wrap(forge.OpMergedFiles, err)
		}
		listed += len(files)
		for _, f := range files {
			change, ok, err := toFileChange(f)
			if err != nil {
				return nil, fmt.Errorf("%s %s#%d: %w", forge.OpMergedFiles, pr.Repository, pr.Number, err)
			}
			if ok {
				out = append(out, change)
			}
		}
		if resp.NextPage == 0 {
			break
		}
		opts.Page = resp.NextPage
	}
	if listed < got.GetChangedFiles() {
		return nil, fmt.Errorf("%s %s#%d: GitHub listed %d of %d changed files (it lists at most 3000)", forge.OpMergedFiles, pr.Repository, pr.Number, listed, got.GetChangedFiles())
	}
	slices.SortFunc(out, func(a, b forge.FileChange) int { return strings.Compare(a.Path, b.Path) })
	return out, nil
}

// toFileChange maps a GitHub file status to a FileChange: a copy is a new
// file, a mode or type change a modification, an unchanged file no change
// (ok false). An unknown status is an error.
func toFileChange(f *gogithub.CommitFile) (forge.FileChange, bool, error) {
	change := forge.FileChange{Path: f.GetFilename()}
	switch f.GetStatus() {
	case "added", "copied":
		change.Kind = forge.FileAdded
	case "modified", "changed":
		change.Kind = forge.FileModified
	case "removed":
		change.Kind = forge.FileRemoved
	case "renamed":
		change.Kind = forge.FileRenamed
		change.PreviousPath = f.GetPreviousFilename()
	case "unchanged":
		return forge.FileChange{}, false, nil
	default:
		return forge.FileChange{}, false, fmt.Errorf("%s has status %q", change.Path, f.GetStatus())
	}
	return change, true, nil
}

// deletedEntry removes path from the tree: an entry without sha and content.
func deletedEntry(path string) *gogithub.TreeEntry {
	return &gogithub.TreeEntry{Path: new(path), Mode: new(blobMode), Type: new(blobType)}
}

// reviewState folds the reviews into the latest stance per reviewer.
// Comments do not change a stance; a dismissal clears it.
func (g *Remote) reviewState(ctx context.Context, pr forge.PullRequest) (forge.ReviewState, error) {
	latest := map[string]string{}
	opts := &gogithub.ListOptions{PerPage: pageSize}
	for {
		reviews, resp, err := g.gh.PullRequests.ListReviews(ctx, pr.Repository.Owner, pr.Repository.Name, pr.Number, opts)
		if err != nil {
			return "", wrap(forge.OpStatus, err)
		}
		for _, r := range reviews {
			switch state := r.GetState(); state {
			case "APPROVED", "CHANGES_REQUESTED":
				latest[r.GetUser().GetLogin()] = state
			case "DISMISSED":
				delete(latest, r.GetUser().GetLogin())
			}
		}
		if resp.NextPage == 0 {
			return rollupReviews(latest), nil
		}
		opts.Page = resp.NextPage
	}
}

func rollupReviews(latest map[string]string) forge.ReviewState {
	state := forge.ReviewNone
	for _, s := range latest {
		if s == "CHANGES_REQUESTED" {
			return forge.ReviewChangesRequested
		}
		state = forge.ReviewApproved
	}
	return state
}

// checkState folds the combined commit status and every check run of the
// head into one state: a failure anywhere is failure, anything unfinished is
// pending, nothing at all is none.
func (g *Remote) checkState(ctx context.Context, repo forge.Repository, sha string) (forge.CheckState, error) {
	combined, _, err := g.gh.Repositories.GetCombinedStatus(ctx, repo.Owner, repo.Name, sha, &gogithub.ListOptions{PerPage: pageSize})
	if err != nil {
		return "", wrap(forge.OpStatus, err)
	}
	total := combined.GetTotalCount()
	failed := total > 0 && combined.GetState() == "failure"
	pending := total > 0 && combined.GetState() == "pending"
	opts := &gogithub.ListCheckRunsOptions{ListOptions: gogithub.ListOptions{PerPage: pageSize}}
	for {
		runs, resp, err := g.gh.Checks.ListCheckRunsForRef(ctx, repo.Owner, repo.Name, sha, opts)
		if err != nil {
			return "", wrap(forge.OpStatus, err)
		}
		total += len(runs.CheckRuns)
		for _, run := range runs.CheckRuns {
			if run.GetStatus() != "completed" {
				pending = true
				continue
			}
			switch run.GetConclusion() {
			case "success", "neutral", "skipped":
			default:
				failed = true
			}
		}
		if resp.NextPage == 0 {
			break
		}
		opts.Page = resp.NextPage
	}
	switch {
	case total == 0:
		return forge.ChecksNone, nil
	case failed:
		return forge.ChecksFailure, nil
	case pending:
		return forge.ChecksPending, nil
	}
	return forge.ChecksSuccess, nil
}

func toPullRequest(repo forge.Repository, pr *gogithub.PullRequest) forge.PullRequest {
	return forge.PullRequest{
		Repository: repo,
		Number:     pr.GetNumber(),
		URL:        pr.GetHTMLURL(),
		Head:       pr.GetHead().GetRef(),
		Base:       pr.GetBase().GetRef(),
		HeadSHA:    pr.GetHead().GetSHA(),
	}
}

// wrap names the operation on a GitHub error and turns a refused token —
// 401 or 403 — into AuthError. Rate limits are their own go-github types and
// stay ordinary errors.
func wrap(op string, err error) error {
	var ghErr *gogithub.ErrorResponse
	if errors.As(err, &ghErr) && ghErr.Response != nil {
		switch code := ghErr.Response.StatusCode; code {
		case http.StatusUnauthorized, http.StatusForbidden:
			return &forge.AuthError{Op: op, Status: code}
		}
	}
	return fmt.Errorf("%s: %w", op, err)
}

func hasStatus(err error, code int) bool {
	var ghErr *gogithub.ErrorResponse
	return errors.As(err, &ghErr) && ghErr.Response != nil && ghErr.Response.StatusCode == code
}

// Approve submits an approving review on the pull request with the caller's identity,
// pinned to pr.HeadSHA when the caller names it. GitHub applies its own
// rules to the call: the author of a pull request cannot approve it.
func (g *Remote) Approve(ctx context.Context, pr forge.PullRequest, body string) error {
	review := gogithub.PullRequestReviewRequest{Event: new("APPROVE"), Body: new(body)}
	if pr.HeadSHA != "" {
		review.CommitID = new(pr.HeadSHA)
	}
	if _, _, err := g.gh.PullRequests.CreateReview(ctx, pr.Repository.Owner, pr.Repository.Name, pr.Number, review); err != nil {
		return wrap(forge.OpApprove, err)
	}
	return nil
}

// CommitURL implements forge.Linker.
func (g *Remote) CommitURL(repo forge.Repository, sha string) string {
	return g.webURL(repo.Owner, repo.Name, "commit", sha)
}

// FileURL implements forge.Linker.
func (g *Remote) FileURL(repo forge.Repository, ref, path string) string {
	return g.webURL(append([]string{repo.Owner, repo.Name, "blob", ref}, strings.Split(path, "/")...)...)
}

// webURL is the web page at the escaped segments: github.com for
// api.github.com, the host without /api/v3/ for a GitHub Enterprise Server,
// and the host without its api. label for GitHub Enterprise Cloud with data
// residency.
func (g *Remote) webURL(segments ...string) string {
	web, err := url.Parse(g.gh.BaseURL())
	if err != nil {
		return ""
	}
	switch {
	case web.Host == "api.github.com":
		web.Host = "github.com"
	case strings.HasSuffix(web.Path, "/api/v3/"):
		web.Path = strings.TrimSuffix(web.Path, "api/v3/")
	case strings.HasPrefix(web.Host, "api."):
		web.Host = strings.TrimPrefix(web.Host, "api.")
	}
	escaped := make([]string, len(segments))
	for i, s := range segments {
		escaped[i] = url.PathEscape(s)
	}
	return strings.TrimSuffix(web.String(), "/") + "/" + strings.Join(escaped, "/")
}

// CanReadRepository implements forge.RepositoryAccess with GET /repos/{owner}/{repo}: 404 is
// false, a refused token an AuthError.
func (g *Remote) CanReadRepository(ctx context.Context, repo forge.Repository) (bool, error) {
	_, found, err := g.ReadRepository(ctx, repo)
	return found, err
}

// ReadRepository implements forge.RepositoryReader with a single GitHub API request.
func (g *Remote) ReadRepository(ctx context.Context, repo forge.Repository) (forge.RepositoryMetadata, bool, error) {
	record, _, err := g.gh.Repositories.Get(ctx, repo.Owner, repo.Name)
	switch {
	case err == nil:
		return repositoryMetadata(record), true, nil
	case hasStatus(err, http.StatusNotFound):
		return forge.RepositoryMetadata{}, false, nil
	default:
		return forge.RepositoryMetadata{}, false, wrap(forge.OpReadRepository, err)
	}
}

func repositoryMetadata(record *gogithub.Repository) forge.RepositoryMetadata {
	return forge.RepositoryMetadata{
		Repository:    forge.Repository{Owner: record.GetOwner().GetLogin(), Name: record.GetName()},
		DefaultBranch: record.GetDefaultBranch(),
		CloneURL:      record.GetCloneURL(),
		PushedAt:      record.GetPushedAt().Time,
		SizeKiB:       int64(record.GetSize()),
		Language:      record.GetLanguage(),
		Topics:        record.Topics,
		Archived:      record.GetArchived(),
		Fork:          record.GetFork(),
	}
}
