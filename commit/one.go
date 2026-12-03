package commit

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

// ErrPullRequestOpen indicates that an object already has an open pull request.
var ErrPullRequestOpen = errors.New("the object already has an open pull request")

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

const branchSeparator = "_"

// OpenOne opens a pull request only when object has no open pull request in
// the repository. object is a stable branch-name prefix without underscores;
// request.Branch is ignored. Rendered files are never joined into an existing
// pull request because their source revision may differ from its head.
//
// The lookup and creation are not atomic. A second lookup detects competing
// creates and closes this call's pull request when an older one exists.
// Lookup failure after creation returns the created handle with an error so
// the caller can recover without blindly opening another pull request.
func OpenOne(ctx context.Context, remote OneRemote, object string, request Request, changes []Change) (PullRequest, error) {
	if object == "" || strings.Contains(object, branchSeparator) || request.Title == "" || len(changes) == 0 {
		return PullRequest{}, ErrInvalidRequest
	}
	location := changes[0].Location
	for _, change := range changes {
		if change.Location.Repository != location.Repository {
			return PullRequest{}, fmt.Errorf("%w: one object cannot span repositories", ErrInvalidRequest)
		}
		if change.Location.Branch != location.Branch {
			return PullRequest{}, ErrConflictingBase
		}
	}
	open, err := objectPullRequests(ctx, remote, location.Repository, object)
	if err != nil {
		return PullRequest{}, err
	}
	if len(open) > 0 {
		return open[0], &PullRequestConflictError{Existing: open[0]}
	}
	request.Branch = object + branchSeparator + rand.Text()
	created, err := Open(ctx, remote, request, changes)
	if err != nil {
		return PullRequest{}, err
	}
	own := created[0]
	open, err = objectPullRequests(ctx, remote, location.Repository, object)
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

func objectPullRequests(ctx context.Context, remote OneRemote, repository Repository, object string) ([]PullRequest, error) {
	open, err := remote.FindPullRequestsByPrefix(ctx, repository, object+branchSeparator)
	if err != nil {
		return nil, err
	}
	named, found, err := remote.FindPullRequest(ctx, repository, object)
	if err != nil {
		return nil, err
	}
	if found {
		open = append(open, named)
	}
	slices.SortFunc(open, func(a, b PullRequest) int { return cmp.Compare(a.Number, b.Number) })
	return open, nil
}
