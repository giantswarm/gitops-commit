// Package forge is the Git host the module writes to. It lands rendered
// files with the caller's identity: a branch, one commit per repository, the
// pull request carrying the caller's text, and the merge once the caller says
// approved and the checks are green.
// It holds what every host shares; each host's Remote lives in its own
// package (forge/github), and forge/forgetest is the in-process Remote for
// tests.
//
// A Remote uses the Git host credential supplied by the caller. The package
// does not obtain credentials or manage sign-in. Authentication and permission
// refusals surface as ErrAuth carrying the HTTP status; the caller decides how
// to respond. Nothing is retried with another identity, nothing is logged, and
// no error carries file content.
//
// # Reading one revision
//
// ReadFile and ListFiles take a branch name or a commit SHA. With a branch
// name each call reads the branch's head when it runs, so a list and the
// reads after it can see two revisions when a commit lands between them: a
// file the commit moved reads as ErrFileNotFound, and its new path is not in
// the list. To read one consistent revision, resolve the head once and pass
// the SHA to every call. gh is a value that implements HeadReader, Lister and
// Reader, such as *github.Remote or *forgetest.Remote (Remote has none of
// the three):
//
//	sha, err := gh.Head(ctx, repo, "main")
//	paths, err := gh.ListFiles(ctx, repo, sha, dir)
//	files, err := ReadFilesAt(ctx, gh, repo, sha, paths, 8)
package forge

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/giantswarm/gitops-commit/provenance"
)

// Repository is the GitHub repository a change lands in.
type Repository = provenance.Repository

// RepositoryMetadata describes a repository as seen by the caller's credential.
type RepositoryMetadata struct {
	Repository    Repository
	DefaultBranch string
	CloneURL      string
	PushedAt      time.Time
	// SizeKiB is the repository size reported by the host.
	SizeKiB  int64
	Language string
	Topics   []string
	Archived bool
	Fork     bool
}

// RepositoryReader reads metadata for a single repository.
type RepositoryReader interface {
	// ReadRepository returns false for a repository the host reports as missing.
	// An authentication or permission refusal is returned as ErrAuth.
	ReadRepository(ctx context.Context, repo Repository) (RepositoryMetadata, bool, error)
}

// Change is the set of files for one location: the repository, the base
// branch and the repository-relative paths the files land at.
// Changes for one repository become one commit.
// A path whose content is nil is removed from the repository.
type Change struct {
	Location provenance.Location
	Files    map[string][]byte
	// BaseSHA pins the commit used to compose these files. The new branch
	// starts there; Location.Branch remains the pull request's target.
	// Empty starts at the base branch's head when Open runs.
	BaseSHA string
	// Added are the paths of Files the change adds: absent from the base
	// when the files were composed. Open reads the base's head once, refuses
	// with ErrFileExists before it writes anything when that commit carries
	// one with other content, and cuts the branch at BaseSHA when set, or
	// at that checked commit otherwise, so a file
	// that lands on the base later is a conflict in the pull request, never
	// overwritten. Open then needs a remote that implements Reader and
	// HeadReader.
	Added []string
}

// Request names one run: its head branch, its commit message and pull request
// title, and the pull request body — the caller's text, carried verbatim.
type Request struct {
	Branch string
	Title  string
	Body   string
}

// PullRequest identifies a pull request the module opened or found open.
// HeadSHA is the commit the caller saw; Merge refuses when the head has moved.
type PullRequest struct {
	Repository Repository
	Number     int
	URL        string
	Head       string
	Base       string
	HeadSHA    string
}

// ReviewState is the pull request's review rollup: the latest stance of every
// reviewer, approved when at least one approves and none requests changes.
type ReviewState string

// CheckState is the rollup of the commit statuses and check runs on the head.
type CheckState string

const (
	ReviewNone             ReviewState = "none"
	ReviewApproved         ReviewState = "approved"
	ReviewChangesRequested ReviewState = "changes_requested"

	// ChecksNone: the head carries no statuses and no check runs; nothing to wait for.
	ChecksNone    CheckState = "none"
	ChecksPending CheckState = "pending"
	ChecksSuccess CheckState = "success"
	ChecksFailure CheckState = "failure"
)

// Status is the pull request's state as the remote reports it.
type Status struct {
	HeadSHA string
	Merged  bool
	Review  ReviewState
	Checks  CheckState
}

// Remote is the Git host the package talks to: github.Remote in production,
// forgetest.Remote in tests. Every operation acts with the token the Remote
// was built from.
type Remote interface {
	// CreateBranch creates branch from base: a branch name, cut at its head,
	// or a full commit SHA, cut at that commit. A branch that exists is
	// brought up to date: base is merged into it when it is behind (a merge
	// commit, history never rewritten), or ErrStaleBranch names the branch
	// and its open pull request when base does not merge into it. The
	// branch's head contains base when CreateBranch returns nil.
	CreateBranch(ctx context.Context, repo Repository, branch, base string) error
	// Commit adds one commit with files to branch; a path whose content is
	// nil is removed.
	Commit(ctx context.Context, repo Repository, branch, message string, files map[string][]byte) error
	// OpenPullRequest opens head against base, or returns the open pull request head already has.
	OpenPullRequest(ctx context.Context, repo Repository, head, base, title, body string) (PullRequest, error)
	// Status reads the pull request's head, merged flag, review and check state.
	Status(ctx context.Context, pr PullRequest) (Status, error)
	// Approve submits an approving review on the pull request with the caller's identity —
	// the identity the remote was built with. GitHub refuses a review by the
	// pull request's own author; callers check the author before the call.
	Approve(ctx context.Context, pr PullRequest, body string) error
	// Merge merges the pull request with the caller's identity, refusing when the head is not pr.HeadSHA.
	Merge(ctx context.Context, pr PullRequest) error
	// FindPullRequest returns the open pull request whose head is head, and whether there is one.
	FindPullRequest(ctx context.Context, repo Repository, head string) (PullRequest, bool, error)
	// OpenDraftPullRequest is OpenPullRequest with the pull request opened as a draft.
	OpenDraftPullRequest(ctx context.Context, repo Repository, head, base, title, body string) (PullRequest, error)
	// EnableAutoMerge arms the remote's auto-merge on the pull request with the
	// repository's merge method, so it lands once its reviews and checks pass.
	// The caller's choice, never the module's default.
	EnableAutoMerge(ctx context.Context, pr PullRequest) error
	// Close closes the pull request without merging and, when asked, deletes
	// its head branch; a closed pull request is left as it is.
	Close(ctx context.Context, pr PullRequest, deleteBranch bool) error
	// Revert opens a pull request undoing a merged one: the merged change's
	// files are inverted in one commit — added files removed, changed and
	// removed files restored — except the paths in overrides, which take the
	// given content. The commit lands on the head of the revert branch, which
	// is created at the base's tip or brought up to date with it as
	// CreateBranch does (ErrStaleBranch naming the branch and its pull request
	// when the base does not merge in); a second revert adds a commit to the
	// open revert pull request. History is never rewritten.
	Revert(ctx context.Context, pr PullRequest, body string, overrides map[string][]byte) (PullRequest, error)
}

// Reader reads a repository's files at a branch or a commit: what a caller
// renders against before it lands a change — the kustomization.yaml it
// extends, the .sops.yaml it encrypts for, whether a file it would remove
// exists. github.Remote and forgetest.Remote implement it.
//
// ref is a branch name, read at the branch's head when the call runs, or a
// full commit SHA (from HeadReader.Head), read at that commit. Two calls with
// a branch name can see two revisions when a commit lands between them; a
// caller that lists a directory and reads its files resolves the head once
// with Head and passes the SHA to every call.
type Reader interface {
	// ReadFile returns the content of path at ref, or ErrFileNotFound: no
	// file at path, or ref a commit SHA the repository does not have.
	ReadFile(ctx context.Context, repo Repository, ref, path string) ([]byte, error)
}

// Lister lists a directory of a repository at a branch or a commit: what a
// caller removes as a whole (a workload cluster's directory) or checks is
// there before it writes into it. github.Remote and forgetest.Remote implement it. ref is read
// as Reader reads it.
type Lister interface {
	// ListFiles returns the repository-relative paths of every file under
	// dir at ref, recursively and sorted; none when ref carries no such
	// directory. An empty dir lists the repository root. A commit SHA the
	// repository does not have is ErrFileNotFound.
	ListFiles(ctx context.Context, repo Repository, ref, dir string) ([]string, error)
}

// HeadReader resolves a branch's head to its commit SHA, so that a caller
// reads one revision: Head once, then every ListFiles and ReadFile at the SHA
// it returns. A commit that lands on the branch after Head changes nothing
// those calls read. github.Remote and forgetest.Remote implement it.
type HeadReader interface {
	// Head returns the SHA of the commit at the head of branch.
	Head(ctx context.Context, repo Repository, branch string) (string, error)
}

// Linker links to a repository's commits and files on the Git host's web
// interface: what a caller shows next to a revision a GitOps controller
// applied. github.Remote and forgetest.Remote implement it.
type Linker interface {
	// CommitURL is the web page of the commit sha.
	CommitURL(repo Repository, sha string) string
	// FileURL is the web page of the file at path, at ref: a commit SHA for
	// a link that never changes.
	FileURL(repo Repository, ref, path string) string
}

// ChangeKind is what a merged pull request did to one file.
type ChangeKind string

const (
	FileAdded    ChangeKind = "added"
	FileModified ChangeKind = "modified"
	FileRemoved  ChangeKind = "removed"
	// FileRenamed: the file moved from FileChange.PreviousPath to
	// FileChange.Path; on GitHub its content may have changed too. The
	// previous path is gone from the base after the merge although no
	// FileRemoved names it: Removes counts it.
	FileRenamed ChangeKind = "renamed"
)

// FileChange is one file a merged pull request changed: its repository-relative
// path, the kind of change and, for FileRenamed only, the path it had before.
type FileChange struct {
	Path         string
	Kind         ChangeKind
	PreviousPath string
}

// Removes reports whether changes take path away: a removal of path, or a
// rename from it.
func Removes(changes []FileChange, path string) bool {
	return slices.ContainsFunc(changes, func(c FileChange) bool {
		return (c.Kind == FileRemoved && c.Path == path) || (c.Kind == FileRenamed && c.PreviousPath == path)
	})
}

// MergedFilesLister lists what a merged pull request changed: what a caller
// checks before it acts on a merge — that this merge, and not another one,
// removed a given file. github.Remote and forgetest.Remote implement it.
type MergedFilesLister interface {
	// MergedFiles returns the files the merged pull request added, modified,
	// removed or renamed, sorted by path; ErrNotMerged when the pull request
	// is open or closed without a merge. Only pr.Repository and pr.Number are
	// read.
	MergedFiles(ctx context.Context, pr PullRequest) ([]FileChange, error)
}

// PrefixFinder finds the open pull requests of a family of branches: what a
// caller checks before it writes when each write gets its own branch, a
// stable prefix and a suffix of its own, and a second write must wait while
// a pull request of the family is open. github.Remote and forgetest.Remote implement it.
type PrefixFinder interface {
	// FindPullRequestsByPrefix returns every open pull request of repo whose
	// head branch is in repo itself (never a fork's branch of that name) and
	// starts with prefix, sorted by number; none when there is no such pull
	// request. An empty prefix is ErrInvalidRequest.
	//
	// A prefix matches every branch that starts with it: end it with a
	// separator that the family's own name cannot carry, so that "org-a-"
	// does not also find the branches of a family "org-a-prod-". The result
	// is not a snapshot: on GitHub, past one page of open pull requests, one
	// that closes during the read can hide another one from it.
	FindPullRequestsByPrefix(ctx context.Context, repo Repository, prefix string) ([]PullRequest, error)
}

// PullRequestState is where a pull request stands: open, closed without a
// merge, or merged (GitHub's state and merged; GitLab's opened, closed and
// merged).
type PullRequestState string

const (
	PullRequestStateOpen   PullRequestState = "open"
	PullRequestStateClosed PullRequestState = "closed"
	PullRequestStateMerged PullRequestState = "merged"
)

// PullRequestRecord is a pull request of any state: its handle, where it
// stands and, merged, the commit its merge put on the base. HeadSHA is the
// head the pull request had last.
type PullRequestRecord struct {
	PullRequest
	State PullRequestState
	// MergeCommitSHA is the commit the merge put on the base; empty unless
	// State is PullRequestStateMerged.
	MergeCommitSHA string
}

// PrefixHistoryFinder finds the pull requests of a family of branches in
// every state: what a caller reads to report on the family's latest write,
// merged or closed included. github.Remote and forgetest.Remote implement it.
type PrefixHistoryFinder interface {
	// FindAllPullRequestsByPrefix returns the pull requests of repo, open,
	// closed and merged, whose head branch is in repo itself (never a fork's
	// branch of that name) and starts with prefix, newest first; none when
	// there is no such pull request. An empty prefix is ErrInvalidRequest.
	//
	// It reads only the repository's most recently created pull requests,
	// a bound each Remote documents, so a family's older pull requests may
	// be left out. As for FindPullRequestsByPrefix, end prefix with a
	// separator the family's own name cannot carry, such as BranchSeparator
	// after OpenOne's branchPrefix.
	FindAllPullRequestsByPrefix(ctx context.Context, repo Repository, prefix string) ([]PullRequestRecord, error)
}

// Operation names of the remote calls, carried by AuthError and by forgetest.Remote.Fail.
const (
	OpCreateBranch    = "create branch"
	OpCommit          = "commit"
	OpOpenPullRequest = "open pull request"
	OpStatus          = "pull request status"
	OpMerge           = "merge"
	OpApprove         = "approve pull request"
	OpFindPullRequest = "find pull request"
	OpFindByPrefix    = "find pull requests by prefix"
	OpFindAllByPrefix = "find all pull requests by prefix"
	OpEnableAutoMerge = "enable auto-merge"
	OpClose           = "close pull request"
	OpRevert          = "revert pull request"
	OpReadFile        = "read file"
	OpListFiles       = "list files"
	OpHead            = "read branch head"
	OpMergedFiles     = "list merged files"
	OpReadRepository  = "read repository"
)

var (
	// ErrAuth: the remote refused authentication or permission (401 or 403).
	// The module neither retries nor substitutes an identity.
	ErrAuth = errors.New("authentication or permission refused by Git host")
	// ErrInvalidRequest: a request parameter or change is invalid.
	ErrInvalidRequest = errors.New("invalid forge request")
	// ErrNoFiles: a change carries no files.
	ErrNoFiles = errors.New("no files to commit")
	// ErrConflictingBase: changes for one repository disagree on the base
	// branch or pinned commit.
	ErrConflictingBase = errors.New("one repository, conflicting base branches or commits")
	// ErrDuplicatePath: two changes for one repository write the same path.
	ErrDuplicatePath = errors.New("one path in two changes")
	// ErrStaleBranch: the existing branch is behind its base and base does not
	// merge into it; nothing is committed onto a head that lacks the base.
	ErrStaleBranch = errors.New("branch behind its base and the base does not merge into it")
	// ErrNotApproved: the caller has not said approved.
	ErrNotApproved = errors.New("merge refused: not approved")
	// ErrChecksPending: a status or check run on the head has not finished.
	ErrChecksPending = errors.New("merge refused: checks pending")
	// ErrChecksFailed: a status or check run on the head failed.
	ErrChecksFailed = errors.New("merge refused: checks failed")
	// ErrHeadMoved: the head is no longer the commit the caller saw.
	ErrHeadMoved = errors.New("merge refused: the head moved since the pull request was seen")
	// ErrNotMerged: the pull request is not merged; only a merged pull request
	// can be reverted or have its merged files listed.
	ErrNotMerged = errors.New("the pull request is not merged")
	// ErrNothingToRevert: the merged pull request changed no files.
	ErrNothingToRevert = errors.New("revert refused: the pull request changed no files")
	// ErrFileNotFound: the branch or commit carries no file at the path, or
	// the commit SHA a read or a list names is not in the repository.
	ErrFileNotFound = errors.New("no such file")
	// ErrFileExists: a path a change adds is already on its base.
	ErrFileExists = errors.New("an added file is already in the repository")
)

// AuthError is ErrAuth with the status the remote answered and the operation
// it refused. errors.Is(err, ErrAuth) matches it.
type AuthError struct {
	Op     string
	Status int
}

func (e *AuthError) Error() string {
	return fmt.Sprintf("%s: %v (HTTP status %d)", e.Op, ErrAuth, e.Status)
}

// Unwrap makes errors.Is(err, ErrAuth) true.
func (e *AuthError) Unwrap() error { return ErrAuth }

// Open lands the changes: for every repository one branch from its base, one
// commit with all of that repository's files, one pull request with the
// caller's title and body. A branch an earlier run left behind is brought up
// to date with its base first, so files composed from the base's current
// content never land on a head that lacks it (ErrStaleBranch when the base
// does not merge in). When a change sets Added, the branch is cut at the
// base's head as Open read it unless BaseSHA pins the branch cut. A path of
// Added that the current base carries
// with other content refuses the repository with ErrFileExists before
// anything is written to it. Repositories are
// handled in name order; on an error the pull requests opened so far are
// returned with it.
func Open(ctx context.Context, remote Remote, request Request, changes []Change) ([]PullRequest, error) {
	if request.Branch == "" || request.Title == "" {
		return nil, ErrInvalidRequest
	}
	groups, err := groupByRepository(changes)
	if err != nil {
		return nil, err
	}
	prs := make([]PullRequest, 0, len(groups))
	for _, g := range groups {
		from, err := cutPoint(ctx, remote, g)
		if err != nil {
			return prs, err
		}
		if err := remote.CreateBranch(ctx, g.repo, request.Branch, from); err != nil {
			return prs, err
		}
		if err := remote.Commit(ctx, g.repo, request.Branch, request.Title, g.files); err != nil {
			return prs, err
		}
		pr, err := remote.OpenPullRequest(ctx, g.repo, request.Branch, g.base, request.Title, request.Body)
		if err != nil {
			return prs, err
		}
		prs = append(prs, pr)
	}
	return prs, nil
}

// Merge merges the pull request with the caller's identity. It is refused before the caller
// says approved (ErrNotApproved, no remote call), before every check on the
// head is green (ErrChecksPending, ErrChecksFailed; a head without checks has
// nothing to wait for) and when the head is not the commit the caller saw
// (ErrHeadMoved). A merged pull request is left as it is. GitHub's own rules —
// the approving review that satisfies enforce_admins and rulesets — apply at
// the merge call; no administrative path exists.
func Merge(ctx context.Context, remote Remote, pr PullRequest, approved bool) error {
	if !approved {
		return ErrNotApproved
	}
	st, err := remote.Status(ctx, pr)
	if err != nil {
		return err
	}
	if st.Merged {
		return nil
	}
	if st.HeadSHA != pr.HeadSHA {
		return fmt.Errorf("%w: head is %s, seen %s", ErrHeadMoved, st.HeadSHA, pr.HeadSHA)
	}
	switch st.Checks {
	case ChecksPending:
		return ErrChecksPending
	case ChecksFailure:
		return ErrChecksFailed
	}
	return remote.Merge(ctx, pr)
}

type group struct {
	repo    Repository
	base    string
	files   map[string][]byte
	added   []string
	baseSHA string
}

// cutPoint checks added paths at the current base head. BaseSHA pins the
// branch cut; otherwise an addition branches at the checked head, and an
// update branches at the base branch's head when CreateBranch runs.
func cutPoint(ctx context.Context, remote Remote, g group) (string, error) {
	if len(g.added) == 0 {
		if g.baseSHA != "" {
			return g.baseSHA, nil
		}
		return g.base, nil
	}
	reader, ok := remote.(interface {
		Reader
		HeadReader
	})
	if !ok {
		return "", errors.New("forge: the remote cannot read the base to check the added files")
	}
	sha, err := reader.Head(ctx, g.repo, g.base)
	if err != nil {
		return "", err
	}
	for _, p := range g.added {
		content, err := reader.ReadFile(ctx, g.repo, sha, p)
		switch {
		case err == nil && bytes.Equal(content, g.files[p]):
		case err == nil:
			return "", fmt.Errorf("%w: %s %s on %s at %s", ErrFileExists, g.repo, p, g.base, sha)
		case !errors.Is(err, ErrFileNotFound):
			return "", err
		}
	}
	if g.baseSHA != "" {
		return g.baseSHA, nil
	}
	return sha, nil
}

// groupByRepository folds the changes into one commit per repository, in
// repository name order, refusing conflicting bases and colliding paths.
func groupByRepository(changes []Change) ([]group, error) {
	byRepo := map[Repository]*group{}
	for _, c := range changes {
		if len(c.Files) == 0 {
			return nil, fmt.Errorf("%w: %s", ErrNoFiles, c.Location.Repository)
		}
		g, ok := byRepo[c.Location.Repository]
		if !ok {
			g = &group{repo: c.Location.Repository, base: c.Location.Branch, baseSHA: c.BaseSHA, files: map[string][]byte{}}
			byRepo[c.Location.Repository] = g
		}
		if g.base != c.Location.Branch || g.baseSHA != c.BaseSHA {
			return nil, fmt.Errorf("%w: %s has %q at %q and %q at %q", ErrConflictingBase, g.repo, g.base, g.baseSHA, c.Location.Branch, c.BaseSHA)
		}
		if c.BaseSHA != "" {
			if decoded, err := hex.DecodeString(c.BaseSHA); err != nil || len(decoded) != 20 {
				return nil, fmt.Errorf("%w: %s is not a full commit SHA", ErrInvalidRequest, c.BaseSHA)
			}
		}
		for path, content := range c.Files {
			if _, dup := g.files[path]; dup {
				return nil, fmt.Errorf("%w: %s %s", ErrDuplicatePath, g.repo, path)
			}
			g.files[path] = content
		}
		for _, path := range c.Added {
			if c.Files[path] == nil {
				return nil, fmt.Errorf("%w: %s %s is added but carries no content", ErrInvalidRequest, g.repo, path)
			}
			g.added = append(g.added, path)
		}
	}
	groups := make([]group, 0, len(byRepo))
	for _, g := range byRepo {
		groups = append(groups, *g)
	}
	slices.SortFunc(groups, func(a, b group) int {
		return strings.Compare(a.repo.String(), b.repo.String())
	})
	return groups, nil
}

// Write reports whether the operation is a recognized repository write.
// Unknown operations return false, which does not establish read access.
func (e *AuthError) Write() bool {
	switch e.Op {
	case OpCreateBranch, OpCommit, OpOpenPullRequest, OpMerge, OpApprove, OpEnableAutoMerge, OpClose, OpRevert:
		return true
	default:
		return false
	}
}
