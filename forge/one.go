package forge

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// RepositoryAccess checks whether the remote's identity can read a repository.
type RepositoryAccess interface {
	CanReadRepository(context.Context, Repository) (bool, error)
}

// OneRemote can find competing pull requests as well as open a new one.
type OneRemote interface {
	Remote
	PrefixFinder
}

// ErrPullRequestOpen indicates an open pull request for the branch prefix.
var ErrPullRequestOpen = errors.New("the branch prefix already has an open pull request")

// PullRequestConflictError identifies the existing pull request and any newly
// created competitor. CleanupErr is nonnil if closing the competitor failed.
type PullRequestConflictError struct {
	Existing   PullRequest
	Created    PullRequest
	CleanupErr error
}

func (e *PullRequestConflictError) Error() string {
	if e.CleanupErr != nil {
		return fmt.Sprintf("%v: %s; closing competing pull request %s: %v", ErrPullRequestOpen, e.Existing.URL, e.Created.URL, e.CleanupErr)
	}
	return fmt.Sprintf("%v: %s", ErrPullRequestOpen, e.Existing.URL)
}

func (e *PullRequestConflictError) Unwrap() error { return ErrPullRequestOpen }

// BranchSeparator separates a branch family's stable prefix from the suffix
// OpenOne gives each of its branches: <branchPrefix>_<suffix>.
const BranchSeparator = "_"

// OpenOne checks for open pull requests using branchPrefix before opening one
// on a branch with a unique suffix. branchPrefix must be stable and contain no
// underscores; request.Branch is ignored. Rendered files are never joined into
// an existing pull request because their source revision may differ from its head.
//
// The lookup and creation are not atomic. A second lookup detects competing
// creates and closes this call's pull request when an older one exists.
// Lookup failure after creation returns the created handle with an error so
// the caller can recover without blindly opening another pull request.
func OpenOne(ctx context.Context, remote OneRemote, branchPrefix string, request Request, changes []Change) (PullRequest, error) {
	if branchPrefix == "" || strings.Contains(branchPrefix, BranchSeparator) || request.Title == "" || len(changes) == 0 {
		return PullRequest{}, ErrInvalidRequest
	}
	location := changes[0].Location
	for _, change := range changes {
		if change.Location.Repository != location.Repository {
			return PullRequest{}, fmt.Errorf("%w: one pull request cannot span repositories", ErrInvalidRequest)
		}
		if change.Location.Branch != location.Branch {
			return PullRequest{}, ErrConflictingBase
		}
	}
	open, err := pullRequestsForPrefix(ctx, remote, location.Repository, branchPrefix)
	if err != nil {
		return PullRequest{}, err
	}
	if len(open) > 0 {
		return open[0], &PullRequestConflictError{Existing: open[0]}
	}
	request.Branch = branchPrefix + BranchSeparator + rand.Text()
	created, err := Open(ctx, remote, request, changes)
	if err != nil {
		return PullRequest{}, err
	}
	own := created[0]
	open, err = pullRequestsForPrefix(ctx, remote, location.Repository, branchPrefix)
	if err != nil {
		return own, fmt.Errorf("verify open pull requests after creating %s: %w", own.URL, err)
	}
	for _, existing := range open {
		if existing.Number < own.Number {
			cleanupErr := remote.Close(ctx, own, false)
			return own, &PullRequestConflictError{Existing: existing, Created: own, CleanupErr: cleanupErr}
		}
	}
	return own, nil
}

func pullRequestsForPrefix(ctx context.Context, remote OneRemote, repository Repository, branchPrefix string) ([]PullRequest, error) {
	open, err := remote.FindPullRequestsByPrefix(ctx, repository, branchPrefix+BranchSeparator)
	if err != nil {
		return nil, err
	}
	named, found, err := remote.FindPullRequest(ctx, repository, branchPrefix)
	if err != nil {
		return nil, err
	}
	if found {
		open = append(open, named)
	}
	slices.SortFunc(open, func(a, b PullRequest) int { return cmp.Compare(a.Number, b.Number) })
	return open, nil
}
