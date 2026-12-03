// Package commit writes file changes and pull requests through the caller's Git host identity.
package commit

import (
	"context"

	"github.com/giantswarm/gitops-commit/internal/commitmodel"
)

type Repository = commitmodel.Repository
type Change = commitmodel.Change
type Request = commitmodel.Request
type PullRequest = commitmodel.PullRequest
type ReviewState = commitmodel.ReviewState
type CheckState = commitmodel.CheckState
type Status = commitmodel.Status
type Remote = commitmodel.Remote
type Reader = commitmodel.Reader
type Lister = commitmodel.Lister
type HeadReader = commitmodel.HeadReader
type ChangeKind = commitmodel.ChangeKind
type FileChange = commitmodel.FileChange
type MergedFilesLister = commitmodel.MergedFilesLister
type PrefixFinder = commitmodel.PrefixFinder
type AuthError = commitmodel.AuthError

const (
	ReviewNone             = commitmodel.ReviewNone
	ReviewApproved         = commitmodel.ReviewApproved
	ReviewChangesRequested = commitmodel.ReviewChangesRequested
	ChecksNone             = commitmodel.ChecksNone
	ChecksPending          = commitmodel.ChecksPending
	ChecksSuccess          = commitmodel.ChecksSuccess
	ChecksFailure          = commitmodel.ChecksFailure
	FileAdded              = commitmodel.FileAdded
	FileModified           = commitmodel.FileModified
	FileRemoved            = commitmodel.FileRemoved
	FileRenamed            = commitmodel.FileRenamed
	OpCreateBranch         = commitmodel.OpCreateBranch
	OpCommit               = commitmodel.OpCommit
	OpOpenPullRequest      = commitmodel.OpOpenPullRequest
	OpStatus               = commitmodel.OpStatus
	OpMerge                = commitmodel.OpMerge
	OpApprove              = commitmodel.OpApprove
	OpFindPullRequest      = commitmodel.OpFindPullRequest
	OpFindByPrefix         = commitmodel.OpFindByPrefix
	OpEnableAutoMerge      = commitmodel.OpEnableAutoMerge
	OpClose                = commitmodel.OpClose
	OpRevert               = commitmodel.OpRevert
	OpReadFile             = commitmodel.OpReadFile
	OpListFiles            = commitmodel.OpListFiles
	OpHead                 = commitmodel.OpHead
	OpMergedFiles          = commitmodel.OpMergedFiles
	OpReadRepository       = commitmodel.OpReadRepository
)

var (
	ErrAuth            = commitmodel.ErrAuth
	ErrInvalidRequest  = commitmodel.ErrInvalidRequest
	ErrNoFiles         = commitmodel.ErrNoFiles
	ErrConflictingBase = commitmodel.ErrConflictingBase
	ErrDuplicatePath   = commitmodel.ErrDuplicatePath
	ErrStaleBranch     = commitmodel.ErrStaleBranch
	ErrNotApproved     = commitmodel.ErrNotApproved
	ErrChecksPending   = commitmodel.ErrChecksPending
	ErrChecksFailed    = commitmodel.ErrChecksFailed
	ErrHeadMoved       = commitmodel.ErrHeadMoved
	ErrNotMerged       = commitmodel.ErrNotMerged
	ErrNothingToRevert = commitmodel.ErrNothingToRevert
	ErrFileNotFound    = commitmodel.ErrFileNotFound
)

func Open(ctx context.Context, remote Remote, request Request, changes []Change) ([]PullRequest, error) {
	return commitmodel.Open(ctx, remote, request, changes)
}
func Merge(ctx context.Context, remote Remote, pullRequest PullRequest, approved bool) error {
	return commitmodel.Merge(ctx, remote, pullRequest, approved)
}
func Removes(changes []FileChange, path string) bool { return commitmodel.Removes(changes, path) }
