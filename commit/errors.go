package commit

import (
	"errors"
	"fmt"
	"net/http"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/giantswarm/gitops-commit/dryrun"
	"github.com/giantswarm/gitops-commit/forge"
)

// The reasons of the refusals Commit returns besides the API server's own
// (metav1.StatusReasonForbidden, StatusReasonInvalid, ...) and
// metav1.StatusReasonUnauthorized, StatusReasonForbidden for a Git host that
// refuses the caller's identity, StatusReasonAlreadyExists for a file that
// landed on the base since it was read, and StatusReasonInvalid for a
// request that cannot be committed as it is.
const (
	// ReasonNotGitOpsApplied: no GitOps controller applies the object from a
	// file, or none can confirm that it does, and the request names no
	// location.
	ReasonNotGitOpsApplied metav1.StatusReason = "NotGitOpsApplied"
	// ReasonLocationConflict: the location the request names is not the one
	// the object's controller applies, or the parts land in two repositories
	// or branches.
	ReasonLocationConflict metav1.StatusReason = "LocationConflict"
	// ReasonOutsideDirectory: the object is applied from a file outside the
	// writer's directory, or its file does not hold one explicitly matching object.
	ReasonOutsideDirectory metav1.StatusReason = "OutsideDirectory"
	// ReasonKeptByController: the object's file left Git and its controller
	// does not prune it; no commit removes it from the cluster.
	ReasonKeptByController metav1.StatusReason = "KeptByController"
	// ReasonRepositoryUnreachable: the caller's identity cannot read the
	// repository on the Git host.
	ReasonRepositoryUnreachable metav1.StatusReason = "RepositoryUnreachable"
	// ReasonPullRequestOpen: the object already has an open pull request;
	// nothing was written.
	ReasonPullRequestOpen metav1.StatusReason = "PullRequestOpen"
	// ReasonPullRequestClosed: a pull request for the object opened while
	// this one was, so this one was closed again.
	ReasonPullRequestClosed metav1.StatusReason = "PullRequestClosed"
)

// Error is a refusal of Commit, as a Kubernetes API status:
// apierrors.ReasonForError and apierrors.IsForbidden read it. It unwraps to
// its cause: forge.AuthError for a Git host's refusal, dryrun.ErrRefused for
// the cluster's.
type Error struct {
	ErrStatus metav1.Status
	// PullRequest is the object's open pull request, for
	// ReasonPullRequestOpen and ReasonPullRequestClosed.
	PullRequest forge.PullRequest
	Err         error
}

var _ apierrors.APIStatus = (*Error)(nil)

func (e *Error) Error() string { return e.ErrStatus.Message }

// Status implements apierrors.APIStatus.
func (e *Error) Status() metav1.Status { return e.ErrStatus }

func (e *Error) Unwrap() error { return e.Err }

// refuse is an Error with reason, code and a message, wrapping cause.
func refuse(reason metav1.StatusReason, code int32, cause error, format string, args ...any) *Error {
	return &Error{
		ErrStatus: metav1.Status{Status: metav1.StatusFailure, Reason: reason, Code: code, Message: fmt.Sprintf(format, args...)},
		Err:       cause,
	}
}

func invalid(format string, args ...any) *Error {
	return refuse(metav1.StatusReasonInvalid, http.StatusUnprocessableEntity, nil, "commit: "+format, args...)
}

// fromDryRun turns the cluster's refusal into an Error carrying the status
// of the first refused object and a message naming every one; other errors
// stay as they are.
func fromDryRun(err error) error {
	var status apierrors.APIStatus
	if !errors.Is(err, dryrun.ErrRefused) || !errors.As(err, &status) {
		return err
	}
	s := status.Status()
	s.Message = err.Error()
	return &Error{ErrStatus: s, Err: err}
}

// fromForge turns the Git host's refusals into an Error; other errors stay as
// they are.
func fromForge(err error) error {
	var auth *forge.AuthError
	var conflict *forge.PullRequestConflictError
	switch {
	case errors.As(err, &auth):
		access := "read"
		if auth.Write() {
			access = "write"
		}
		reason, code := metav1.StatusReasonForbidden, int32(http.StatusForbidden)
		if auth.Status == http.StatusUnauthorized {
			reason, code = metav1.StatusReasonUnauthorized, http.StatusUnauthorized
		}
		return refuse(reason, code, err, "the Git host refused the caller's identity a %s (%s): %v", access, auth.Op, err)
	case errors.As(err, &conflict) && conflict.Created.Number != 0:
		e := refuse(ReasonPullRequestClosed, http.StatusConflict, err, "pull request %s was opened for the object while this call opened %s, which was closed again: %v", conflict.Existing.URL, conflict.Created.URL, err)
		e.PullRequest = conflict.Existing
		return e
	case errors.As(err, &conflict):
		e := refuse(ReasonPullRequestOpen, http.StatusConflict, err, "pull request %s is open for the object: merge or close it first; nothing was written", conflict.Existing.URL)
		e.PullRequest = conflict.Existing
		return e
	case errors.Is(err, forge.ErrFileExists):
		return refuse(metav1.StatusReasonAlreadyExists, http.StatusConflict, err, "%v: a create cannot replace an existing file; nothing was written", err)
	}
	return err
}
