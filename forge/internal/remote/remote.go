// Package remote holds what the forge.Remote implementations share: the
// names and messages of the branches, commits and pull requests they make.
package remote

import (
	"fmt"
	"strings"

	"github.com/giantswarm/gitops-commit/forge"
)

// IsCommitSHA reports whether ref has the shape of a full commit SHA: 40
// hexadecimal digits. A ref of that shape that names no branch and no commit
// is a missing commit, ErrFileNotFound.
func IsCommitSHA(ref string) bool {
	if len(ref) != 40 {
		return false
	}
	for _, c := range ref {
		if !strings.ContainsRune("0123456789abcdefABCDEF", c) {
			return false
		}
	}
	return true
}

// UpdateMessage is the message of the merge commit that brings an existing
// branch up to date with its base, a branch or a commit, the same on every
// Remote and in git merge's wording.
func UpdateMessage(branch, base string) string {
	if IsCommitSHA(base) {
		return fmt.Sprintf("Merge commit '%s' into %s", base, branch)
	}
	return fmt.Sprintf("Merge branch '%s' into %s", base, branch)
}

// StaleBranch is forge.ErrStaleBranch from op naming the branch and, when it has one, its
// open pull request (prURL empty otherwise).
func StaleBranch(op string, repo forge.Repository, branch, base, prURL string) error {
	if prURL == "" {
		return fmt.Errorf("%s: %w: %s@%s behind %s, no open pull request", op, forge.ErrStaleBranch, repo, branch, base)
	}
	return fmt.Errorf("%s: %w: %s@%s behind %s, pull request %s", op, forge.ErrStaleBranch, repo, branch, base, prURL)
}

// RevertBranch, RevertTitle and RevertMessage name what Revert makes, the same
// on every Remote. The "revert:" prefix keeps the title past a semantic pull
// request check.
func RevertBranch(pr forge.PullRequest) string {
	return fmt.Sprintf("revert-%d-%s", pr.Number, pr.Head)
}
func RevertTitle(title string) string { return fmt.Sprintf("revert: Revert %q", title) }
func RevertMessage(pr forge.PullRequest, title, body string) string {
	return fmt.Sprintf("Revert %q (#%d)\n\n%s", title, pr.Number, body)
}

// ErrRevertNotMerged is Revert's refusal of a pull request that is not merged.
var ErrRevertNotMerged = fmt.Errorf("revert refused: %w", forge.ErrNotMerged)
