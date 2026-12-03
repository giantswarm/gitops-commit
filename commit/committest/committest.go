package committest

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/giantswarm/gitops-commit/commit/internal/remote"
	commit "github.com/giantswarm/gitops-commit/internal/commitmodel"
)

// Remote is an in-process Remote for tests — the module's own and its callers':
// branches with commits, pull requests with review and check state, and a way
// to make any operation fail. It never touches the network.
type Remote struct {
	// Fail maps an operation name (OpCreateBranch, OpCommit, ...) to the error
	// that operation returns instead of acting.
	Fail                   map[string]error
	UnreadableRepositories []commit.Repository

	mu      sync.Mutex
	heads   map[string]string // repo#branch → head sha
	commits map[string]Commit // sha → commit
	held    map[string]bool   // repo@sha → the repository has the commit
	prs     []*PullRequest
}

// Commit is one commit the Remote holds; Files is the full tree at that
// commit. MergeParent is set on the merge commit CreateBranch makes when it
// brings an existing branch up to date: the base's head it merged in.
type Commit struct {
	Repository  commit.Repository
	Branch      string
	Message     string
	Parent      string
	MergeParent string
	SHA         string
	Files       map[string][]byte
}

// PullRequest is a pull request the Remote holds, with what the remote knows about it.
type PullRequest struct {
	commit.PullRequest
	Title     string
	Body      string
	Draft     bool
	Merged    bool
	Closed    bool // closed without a merge
	AutoMerge bool
	Review    commit.ReviewState
	// Approvals are the bodies of the approving reviews Approve submitted, in order.
	Approvals []string
	Checks    commit.CheckState

	mergeBase string // head of the base when the pull request was merged
}

// open is what FindPullRequest and OpenPullRequest's reuse look for.
func (p *PullRequest) open() bool { return !p.Merged && !p.Closed }

// NewRemote returns an empty Remote; seed base branches with AddBranch.
func NewRemote() *Remote {
	return &Remote{Fail: map[string]error{}, heads: map[string]string{}, commits: map[string]Commit{}, held: map[string]bool{}}
}

// AddBranch seeds branch in repo with one commit holding files (nil for an empty tree).
func (f *Remote) AddBranch(repo commit.Repository, branch string, files map[string][]byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.write(repo, branch, "seed", "", files)
}

// Commits returns the commits made on branch after its seed, oldest first.
func (f *Remote) Commits(repo commit.Repository, branch string) []Commit {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []Commit
	for sha := f.heads[key(repo, branch)]; sha != ""; {
		c := f.commits[sha]
		if c.Parent == "" {
			break
		}
		c.Files = cloneTree(c.Files)
		out = append(out, c)
		sha = c.Parent
	}
	slices.Reverse(out)
	return out
}

// Files returns the tree at the head of branch.
func (f *Remote) Files(repo commit.Repository, branch string) map[string][]byte {
	f.mu.Lock()
	defer f.mu.Unlock()
	return cloneTree(f.commits[f.heads[key(repo, branch)]].Files)
}

// PullRequests returns every pull request the Remote holds, oldest first.
func (f *Remote) PullRequests() []PullRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]PullRequest, 0, len(f.prs))
	for _, pr := range f.prs {
		out = append(out, *pr)
	}
	return out
}

// SetReview sets the review rollup the Remote reports for pr.
func (f *Remote) SetReview(pr commit.PullRequest, state commit.ReviewState) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if p := f.find(pr); p != nil {
		p.Review = state
	}
}

// SetChecks sets the check rollup the Remote reports for pr.
func (f *Remote) SetChecks(pr commit.PullRequest, state commit.CheckState) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if p := f.find(pr); p != nil {
		p.Checks = state
	}
}

// CreateBranch implements Remote: a new branch starts at base's head; an
// existing one that lacks base's head takes a merge commit with base's
// changes since their common ancestor, or ErrStaleBranch when a path changed
// on both sides differently.
func (f *Remote) CreateBranch(_ context.Context, repo commit.Repository, branch, base string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.Fail[commit.OpCreateBranch]; err != nil {
		return err
	}
	return f.createBranch(commit.OpCreateBranch, repo, branch, base)
}

// createBranch is CreateBranch with its errors named for op. The caller
// holds the lock.
func (f *Remote) createBranch(op string, repo commit.Repository, branch, base string) error {
	baseSHA, ok := f.heads[key(repo, base)]
	if !ok {
		return fmt.Errorf("%s: %s has no branch %q", op, repo, base)
	}
	head, exists := f.heads[key(repo, branch)]
	if !exists {
		f.heads[key(repo, branch)] = baseSHA
		return nil
	}
	if f.contains(head, baseSHA) {
		return nil
	}
	tree, ok := f.merge(head, baseSHA)
	if !ok {
		if pr := f.findOpen(repo, branch); pr != nil {
			return remote.StaleBranch(op, repo, branch, base, pr.URL)
		}
		return remote.StaleBranch(op, repo, branch, base, "")
	}
	f.writeMerge(repo, branch, remote.UpdateMessage(branch, base), head, baseSHA, tree)
	return nil
}

// contains reports whether target is sha or in its history, through both
// parents of a merge commit.
func (f *Remote) contains(sha, target string) bool {
	seen := map[string]bool{}
	for stack := []string{sha}; len(stack) > 0; {
		s := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if s == target {
			return true
		}
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		c := f.commits[s]
		stack = append(stack, c.Parent, c.MergeParent)
	}
	return false
}

// mergeBase is the nearest commit in both histories, "" (the empty tree)
// when they never met.
func (f *Remote) mergeBase(a, b string) string {
	ancestors := map[string]bool{}
	for stack := []string{a}; len(stack) > 0; {
		s := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if s == "" || ancestors[s] {
			continue
		}
		ancestors[s] = true
		c := f.commits[s]
		stack = append(stack, c.Parent, c.MergeParent)
	}
	seen := map[string]bool{}
	for queue := []string{b}; len(queue) > 0; {
		s := queue[0]
		queue = queue[1:]
		if s == "" || seen[s] {
			continue
		}
		if ancestors[s] {
			return s
		}
		seen[s] = true
		c := f.commits[s]
		queue = append(queue, c.Parent, c.MergeParent)
	}
	return ""
}

// merge is the three-way merge of the trees at ours and theirs against their
// common ancestor: a path only theirs changed takes theirs, a path only ours
// changed keeps ours, a path both changed the same way is no conflict; a path
// both changed differently is, and the merge is refused.
func (f *Remote) merge(ours, theirs string) (map[string][]byte, bool) {
	common := f.commits[f.mergeBase(ours, theirs)].Files
	ourTree, theirTree := f.commits[ours].Files, f.commits[theirs].Files
	tree := maps.Clone(ourTree)
	if tree == nil {
		tree = map[string][]byte{}
	}
	paths := map[string]bool{}
	for path := range theirTree {
		paths[path] = true
	}
	for path := range common {
		paths[path] = true
	}
	for path := range paths {
		was, inCommon := common[path]
		their, inTheirs := theirTree[path]
		our, inOurs := ourTree[path]
		if sameEntry(their, inTheirs, was, inCommon) {
			continue
		}
		if !sameEntry(our, inOurs, was, inCommon) && !sameEntry(our, inOurs, their, inTheirs) {
			return nil, false
		}
		if inTheirs {
			tree[path] = their
		} else {
			delete(tree, path)
		}
	}
	return tree, true
}

// sameEntry: two tree entries are the same when both are absent or both carry the same content.
func sameEntry(a []byte, inA bool, b []byte, inB bool) bool {
	return inA == inB && bytes.Equal(a, b)
}

// Commit implements Remote.
func (f *Remote) Commit(_ context.Context, repo commit.Repository, branch, message string, files map[string][]byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.Fail[commit.OpCommit]; err != nil {
		return err
	}
	if len(files) == 0 {
		return commit.ErrNoFiles
	}
	return f.commit(commit.OpCommit, repo, branch, message, files)
}

// commit writes one commit with files on top of branch's head, its errors
// named for op. The caller holds the lock.
func (f *Remote) commit(op string, repo commit.Repository, branch, message string, files map[string][]byte) error {
	parent, ok := f.heads[key(repo, branch)]
	if !ok {
		return fmt.Errorf("%s: %s has no branch %q", op, repo, branch)
	}
	tree := maps.Clone(f.commits[parent].Files)
	if tree == nil {
		tree = map[string][]byte{}
	}
	for path, content := range files {
		if content == nil {
			delete(tree, path)
			continue
		}
		tree[path] = content
	}
	f.write(repo, branch, message, parent, tree)
	return nil
}

// Head implements HeadReader.
func (f *Remote) Head(_ context.Context, repo commit.Repository, branch string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.Fail[commit.OpHead]; err != nil {
		return "", err
	}
	sha, ok := f.heads[key(repo, branch)]
	if !ok {
		return "", fmt.Errorf("%s: %s has no branch %q", commit.OpHead, repo, branch)
	}
	return sha, nil
}

// resolve is the commit ref names: a branch's head, or a commit of repo. A
// ref shaped like a commit SHA that names neither is ErrFileNotFound, as on
// GitHub; any other unknown ref names a missing branch. The caller holds the
// lock.
func (f *Remote) resolve(op string, repo commit.Repository, ref string) (string, error) {
	if sha, ok := f.heads[key(repo, ref)]; ok {
		return sha, nil
	}
	if f.held[repo.String()+"@"+ref] {
		return ref, nil
	}
	if remote.IsCommitSHA(ref) {
		return "", fmt.Errorf("%s %s@%s: no such commit: %w", op, repo, ref, commit.ErrFileNotFound)
	}
	return "", fmt.Errorf("%s: %s has no branch %q", op, repo, ref)
}

// ReadFile implements Reader.
func (f *Remote) ReadFile(_ context.Context, repo commit.Repository, ref, path string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.Fail[commit.OpReadFile]; err != nil {
		return nil, err
	}
	sha, err := f.resolve(commit.OpReadFile, repo, ref)
	if err != nil {
		return nil, err
	}
	content, ok := f.commits[sha].Files[path]
	if !ok {
		return nil, fmt.Errorf("%s %s/%s@%s: %w", commit.OpReadFile, repo, path, ref, commit.ErrFileNotFound)
	}
	return slices.Clone(content), nil
}

// ListFiles implements Lister.
func (f *Remote) ListFiles(_ context.Context, repo commit.Repository, ref, dir string) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.Fail[commit.OpListFiles]; err != nil {
		return nil, err
	}
	sha, err := f.resolve(commit.OpListFiles, repo, ref)
	if err != nil {
		return nil, err
	}
	var out []string
	for p := range f.commits[sha].Files {
		if strings.HasPrefix(p, dir+"/") {
			out = append(out, p)
		}
	}
	slices.Sort(out)
	return out, nil
}

// OpenPullRequest implements Remote.
func (f *Remote) OpenPullRequest(_ context.Context, repo commit.Repository, head, base, title, body string) (commit.PullRequest, error) {
	return f.openPullRequest(repo, head, base, title, body, false)
}

// OpenDraftPullRequest implements Remote.
func (f *Remote) OpenDraftPullRequest(_ context.Context, repo commit.Repository, head, base, title, body string) (commit.PullRequest, error) {
	return f.openPullRequest(repo, head, base, title, body, true)
}

func (f *Remote) openPullRequest(repo commit.Repository, head, base, title, body string, draft bool) (commit.PullRequest, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.openLocked(repo, head, base, title, body, draft)
}

// openLocked is openPullRequest for a caller that holds the lock.
func (f *Remote) openLocked(repo commit.Repository, head, base, title, body string, draft bool) (commit.PullRequest, error) {
	if err := f.Fail[commit.OpOpenPullRequest]; err != nil {
		return commit.PullRequest{}, err
	}
	headSHA, ok := f.heads[key(repo, head)]
	if !ok {
		return commit.PullRequest{}, fmt.Errorf("%s: %s has no branch %q", commit.OpOpenPullRequest, repo, head)
	}
	if pr := f.findOpen(repo, head); pr != nil {
		pr.HeadSHA = headSHA
		return pr.PullRequest, nil
	}
	pr := &PullRequest{
		PullRequest: commit.PullRequest{
			Repository: repo,
			Number:     len(f.prs) + 1,
			URL:        fmt.Sprintf("https://github.example/%s/pull/%d", repo, len(f.prs)+1),
			Head:       head,
			Base:       base,
			HeadSHA:    headSHA,
		},
		Title:  title,
		Body:   body,
		Draft:  draft,
		Review: commit.ReviewNone,
		Checks: commit.ChecksNone,
	}
	f.prs = append(f.prs, pr)
	return pr.PullRequest, nil
}

// FindPullRequest implements Remote.
func (f *Remote) FindPullRequest(_ context.Context, repo commit.Repository, head string) (commit.PullRequest, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.Fail[commit.OpFindPullRequest]; err != nil {
		return commit.PullRequest{}, false, err
	}
	pr := f.findOpen(repo, head)
	if pr == nil {
		return commit.PullRequest{}, false, nil
	}
	pr.HeadSHA = f.heads[key(repo, head)]
	return pr.PullRequest, true, nil
}

// FindPullRequestsByPrefix implements PrefixFinder. Every branch of the Remote
// is in its repository: the Remote holds no forks.
func (f *Remote) FindPullRequestsByPrefix(_ context.Context, repo commit.Repository, prefix string) ([]commit.PullRequest, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.Fail[commit.OpFindByPrefix]; err != nil {
		return nil, err
	}
	if prefix == "" {
		return nil, fmt.Errorf("%s: empty prefix: %w", commit.OpFindByPrefix, commit.ErrInvalidRequest)
	}
	var out []commit.PullRequest
	for _, p := range f.prs {
		if p.Repository == repo && p.open() && strings.HasPrefix(p.Head, prefix) {
			pr := p.PullRequest
			pr.HeadSHA = f.heads[key(repo, p.Head)]
			out = append(out, pr)
		}
	}
	slices.SortFunc(out, func(a, b commit.PullRequest) int { return cmp.Compare(a.Number, b.Number) })
	return out, nil
}

// EnableAutoMerge implements Remote: the pull request is marked, nothing merges by itself.
func (f *Remote) EnableAutoMerge(_ context.Context, pr commit.PullRequest) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.Fail[commit.OpEnableAutoMerge]; err != nil {
		return err
	}
	p := f.find(pr)
	if p == nil {
		return fmt.Errorf("%s: %s has no pull request %d", commit.OpEnableAutoMerge, pr.Repository, pr.Number)
	}
	if !p.open() {
		return fmt.Errorf("%s: pull request %d is not open", commit.OpEnableAutoMerge, pr.Number)
	}
	p.AutoMerge = true
	return nil
}

// Close implements Remote.
func (f *Remote) Close(_ context.Context, pr commit.PullRequest, deleteBranch bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.Fail[commit.OpClose]; err != nil {
		return err
	}
	p := f.find(pr)
	if p == nil {
		return fmt.Errorf("%s: %s has no pull request %d", commit.OpClose, pr.Repository, pr.Number)
	}
	if !p.open() {
		return nil
	}
	p.Closed = true
	if deleteBranch {
		delete(f.heads, key(p.Repository, p.Head))
	}
	return nil
}

// Revert implements Remote: the merged pull request's files, inverted against
// the base as it was at the merge, in one commit on the head of the revert
// branch, created at the base's tip or brought up to date with it as
// CreateBranch does.
func (f *Remote) Revert(_ context.Context, pr commit.PullRequest, body string, overrides map[string][]byte) (commit.PullRequest, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.Fail[commit.OpRevert]; err != nil {
		return commit.PullRequest{}, err
	}
	p := f.find(pr)
	if p == nil {
		return commit.PullRequest{}, fmt.Errorf("%s: %s has no pull request %d", commit.OpRevert, pr.Repository, pr.Number)
	}
	if !p.Merged {
		return commit.PullRequest{}, remote.ErrRevertNotMerged
	}
	before := f.commits[p.mergeBase].Files
	changed := changedPaths(before, f.commits[p.HeadSHA].Files)
	if len(changed) == 0 {
		return commit.PullRequest{}, commit.ErrNothingToRevert
	}
	files := make(map[string][]byte, len(changed))
	for path := range changed {
		switch content, was := before[path]; {
		case overrides[path] != nil:
			files[path] = overrides[path]
		case was:
			files[path] = content
		default:
			files[path] = nil
		}
	}
	branch := remote.RevertBranch(p.PullRequest)
	if err := f.createBranch(commit.OpRevert, p.Repository, branch, p.Base); err != nil {
		return commit.PullRequest{}, err
	}
	if err := f.commit(commit.OpRevert, p.Repository, branch, remote.RevertMessage(p.PullRequest, p.Title, body), files); err != nil {
		return commit.PullRequest{}, err
	}
	return f.openLocked(p.Repository, branch, p.Base, remote.RevertTitle(p.Title), body, false)
}

// changedPaths are the paths whose entry differs between the trees before
// and after.
func changedPaths(before, after map[string][]byte) map[string]bool {
	changed := map[string]bool{}
	for path, content := range after {
		if was, ok := before[path]; !ok || !bytes.Equal(was, content) {
			changed[path] = true
		}
	}
	for path := range before {
		if _, kept := after[path]; !kept {
			changed[path] = true
		}
	}
	return changed
}

// MergedFiles implements MergedFilesLister the way GitHub's pull request
// files endpoint answers: the merged head's tree against the tree at the
// merge base of the head and the base as it was at the merge, so another
// pull request merged into the base after this branch was cut is not listed.
// Results are sorted by path. A removed path whose exact, non-empty content
// an added path carries is reported as that path's rename; removed and added
// paths pair in path order. GitHub also detects a rename whose content
// changed, which the Remote reports as a removal and an addition.
func (f *Remote) MergedFiles(_ context.Context, pr commit.PullRequest) ([]commit.FileChange, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.Fail[commit.OpMergedFiles]; err != nil {
		return nil, err
	}
	p := f.find(pr)
	if p == nil {
		return nil, fmt.Errorf("%s: %s has no pull request %d", commit.OpMergedFiles, pr.Repository, pr.Number)
	}
	if !p.Merged {
		return nil, fmt.Errorf("%s %s#%d: %w", commit.OpMergedFiles, pr.Repository, pr.Number, commit.ErrNotMerged)
	}
	before := f.commits[f.mergeBase(p.HeadSHA, p.mergeBase)].Files
	after := f.commits[p.HeadSHA].Files
	var added, removed []string
	changes := map[string]commit.FileChange{}
	for _, path := range slices.Sorted(maps.Keys(changedPaths(before, after))) {
		_, was := before[path]
		_, is := after[path]
		switch {
		case !was:
			added = append(added, path)
		case !is:
			removed = append(removed, path)
		default:
			changes[path] = commit.FileChange{Path: path, Kind: commit.FileModified}
		}
	}
	renamed := map[string]bool{}
	for _, old := range removed {
		i := slices.IndexFunc(added, func(path string) bool {
			return !renamed[path] && len(after[path]) > 0 && bytes.Equal(before[old], after[path])
		})
		if i < 0 {
			changes[old] = commit.FileChange{Path: old, Kind: commit.FileRemoved}
			continue
		}
		renamed[added[i]] = true
		changes[added[i]] = commit.FileChange{Path: added[i], Kind: commit.FileRenamed, PreviousPath: old}
	}
	for _, path := range added {
		if !renamed[path] {
			changes[path] = commit.FileChange{Path: path, Kind: commit.FileAdded}
		}
	}
	out := make([]commit.FileChange, 0, len(changes))
	for _, path := range slices.Sorted(maps.Keys(changes)) {
		out = append(out, changes[path])
	}
	return out, nil
}

// Status implements Remote.
func (f *Remote) Status(_ context.Context, pr commit.PullRequest) (commit.Status, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.Fail[commit.OpStatus]; err != nil {
		return commit.Status{}, err
	}
	p := f.find(pr)
	if p == nil {
		return commit.Status{}, fmt.Errorf("%s: %s has no pull request %d", commit.OpStatus, pr.Repository, pr.Number)
	}
	return commit.Status{HeadSHA: f.heads[key(p.Repository, p.Head)], Merged: p.Merged, Review: p.Review, Checks: p.Checks}, nil
}

// Merge implements Remote: the base fast-forwards to the head.
func (f *Remote) Merge(_ context.Context, pr commit.PullRequest) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.Fail[commit.OpMerge]; err != nil {
		return err
	}
	p := f.find(pr)
	if p == nil {
		return fmt.Errorf("%s: %s has no pull request %d", commit.OpMerge, pr.Repository, pr.Number)
	}
	if p.Closed {
		return fmt.Errorf("%s: pull request %d is closed", commit.OpMerge, pr.Number)
	}
	if head := f.heads[key(p.Repository, p.Head)]; head != pr.HeadSHA {
		return fmt.Errorf("%s: head is %s, not %s", commit.OpMerge, head, pr.HeadSHA)
	}
	p.Merged = true
	p.HeadSHA = pr.HeadSHA
	p.mergeBase = f.heads[key(p.Repository, p.Base)]
	f.heads[key(p.Repository, p.Base)] = pr.HeadSHA
	return nil
}

func (f *Remote) findOpen(repo commit.Repository, head string) *PullRequest {
	for _, p := range f.prs {
		if p.Repository == repo && p.Head == head && p.open() {
			return p
		}
	}
	return nil
}

func (f *Remote) find(pr commit.PullRequest) *PullRequest {
	for _, p := range f.prs {
		if p.Repository == pr.Repository && p.Number == pr.Number {
			return p
		}
	}
	return nil
}

// write stores a commit whose sha is derived from its parent, message and tree,
// and moves the branch head to it. The caller holds the lock.
func (f *Remote) write(repo commit.Repository, branch, message, parent string, tree map[string][]byte) {
	f.writeMerge(repo, branch, message, parent, "", tree)
}

// writeMerge is write for a commit with a second parent, the base head a
// merge brought in; "" for an ordinary commit.
func (f *Remote) writeMerge(repo commit.Repository, branch, message, parent, mergeParent string, tree map[string][]byte) {
	h := sha256.New()
	h.Write([]byte(parent + "\n" + mergeParent + "\n" + message + "\n"))
	for _, path := range slices.Sorted(maps.Keys(tree)) {
		h.Write([]byte(path + "\n"))
		h.Write(tree[path])
	}
	sha := hex.EncodeToString(h.Sum(nil))[:40]
	f.commits[sha] = Commit{Repository: repo, Branch: branch, Message: message, Parent: parent, MergeParent: mergeParent, SHA: sha, Files: cloneTree(tree)}
	f.held[repo.String()+"@"+sha] = true
	f.heads[key(repo, branch)] = sha
}

// cloneTree copies a tree and every file's content, so a commit the Remote
// holds never shares a buffer with its caller: a buffer the caller changes
// later does not change what a commit SHA reads.
func cloneTree(tree map[string][]byte) map[string][]byte {
	if tree == nil {
		return nil
	}
	out := make(map[string][]byte, len(tree))
	for path, content := range tree {
		out[path] = slices.Clone(content)
	}
	return out
}

func key(repo commit.Repository, branch string) string { return repo.String() + "#" + branch }

// Approve implements Remote: the approval is recorded on the pull request and
// the review rollup becomes approved unless changes are requested. An unknown
// or closed pull request is an error.
func (f *Remote) Approve(_ context.Context, pr commit.PullRequest, body string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.Fail[commit.OpApprove]; err != nil {
		return err
	}
	p := f.find(pr)
	if p == nil {
		return fmt.Errorf("%s: %s has no pull request #%d", commit.OpApprove, pr.Repository, pr.Number)
	}
	if !p.open() {
		return fmt.Errorf("%s: %s#%d is not open", commit.OpApprove, pr.Repository, pr.Number)
	}
	p.Approvals = append(p.Approvals, body)
	if p.Review != commit.ReviewChangesRequested {
		p.Review = commit.ReviewApproved
	}
	return nil
}

// CanReadRepository implements commit.RepositoryAccess: false for the repositories in
// UnreadableRepositories.
func (f *Remote) CanReadRepository(_ context.Context, repo commit.Repository) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.Fail[commit.OpReadRepository]; err != nil {
		return false, err
	}
	return !slices.Contains(f.UnreadableRepositories, repo), nil
}
