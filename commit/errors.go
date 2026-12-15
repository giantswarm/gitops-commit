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

// Custom GitOps refusal reasons supplement metav1.StatusReason values.
const (
	// ReasonNotGitOpsApplied: the object's source is unconfirmed or rendered
	// by a release, or no GitOps location was found or supplied.
	ReasonNotGitOpsApplied metav1.StatusReason = "NotGitOpsApplied"
	// ReasonLocationConflict: the location the request names is not the one
	// the object's controller applies, the parts land in two repositories
	// or branches, or several controllers apply into the namespace.
	ReasonLocationConflict metav1.StatusReason = "LocationConflict"
	// ReasonObjectFileMismatch: the object is applied from another file, or
	// the expected file does not hold one explicitly matching object.
	ReasonObjectFileMismatch metav1.StatusReason = "ObjectFileMismatch"
	// ReasonKeptByController: the object's file left Git and its controller
	// does not prune it; no commit removes it from the cluster.
	ReasonKeptByController metav1.StatusReason = "KeptByController"
	// ReasonRepositoryUnreadable: the caller's identity cannot read the
	// repository on the Git host.
	ReasonRepositoryUnreadable metav1.StatusReason = "RepositoryUnreadable"
	// ReasonPullRequestOpen: the branch prefix already has an open pull request;
	// nothing was written.
	ReasonPullRequestOpen metav1.StatusReason = "PullRequestOpen"
	// ReasonPullRequestClosed: an older pull request for the branch prefix
	// competed with this call's pull request, which was successfully closed.
	ReasonPullRequestClosed metav1.StatusReason = "PullRequestClosed"
	// ReasonPullRequestCloseFailed: closing this call's competing pull request
	// failed. Its state must be checked before opening another one.
	ReasonPullRequestCloseFailed metav1.StatusReason = "PullRequestCloseFailed"
)

// Error is a refusal of Commit, as a Kubernetes API status:
// apierrors.ReasonForError and apierrors.IsForbidden read it. It unwraps to
// its cause: forge.AuthError for a Git host's refusal, dryrun.ErrRefused for
// the cluster's.
type Error struct {
	ErrStatus metav1.Status
	// PullRequest is the existing open pull request for ReasonPullRequestOpen,
	// ReasonPullRequestClosed and ReasonPullRequestCloseFailed.
	PullRequest forge.PullRequest
	Err         error
}

var _ apierrors.APIStatus = (*Error)(nil)

func (e *Error) Error() string { return e.ErrStatus.Message }

// Status implements apierrors.APIStatus.
func (e *Error) Status() metav1.Status { return e.ErrStatus }

func (e *Error) Unwrap() error { return e.Err }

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
		reason, outcome := ReasonPullRequestClosed, "was closed"
		if conflict.CleanupErr != nil {
			reason, outcome = ReasonPullRequestCloseFailed, "could not be confirmed closed"
		}
		e := refuse(reason, http.StatusConflict, err, "pull request %s competed with this call's pull request %s, which %s: %v", conflict.Existing.URL, conflict.Created.URL, outcome, err)
		e.PullRequest = conflict.Existing
		return e
	case errors.As(err, &conflict):
		e := refuse(ReasonPullRequestOpen, http.StatusConflict, err, "pull request %s is open for the branch prefix: merge or close it first; nothing was written", conflict.Existing.URL)
		e.PullRequest = conflict.Existing
		return e
	case errors.Is(err, forge.ErrFileExists):
		return refuse(metav1.StatusReasonAlreadyExists, http.StatusConflict, err, "%v: a create cannot replace an existing file; nothing was written", err)
	}
	return err
}
