// Package remote holds what the commit.Remote implementations share: the
// names and messages of the branches, commits and pull requests they make.
package remote

import (
	"fmt"
	"strings"

	commit "github.com/giantswarm/gitops-commit/internal/commitmodel"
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
// branch up to date with its base, the same on every Remote.
func UpdateMessage(branch, base string) string {
	return fmt.Sprintf("Merge branch '%s' into %s", base, branch)
}

// StaleBranch is commit.ErrStaleBranch from op naming the branch and, when it has one, its
// open pull request (prURL empty otherwise).
func StaleBranch(op string, repo commit.Repository, branch, base, prURL string) error {
	if prURL == "" {
		return fmt.Errorf("%s: %w: %s@%s behind %s, no open pull request", op, commit.ErrStaleBranch, repo, branch, base)
	}
	return fmt.Errorf("%s: %w: %s@%s behind %s, pull request %s", op, commit.ErrStaleBranch, repo, branch, base, prURL)
}

// RevertBranch, RevertTitle and RevertMessage name what Revert makes, the same
// on every Remote. The "revert:" prefix keeps the title past a semantic pull
// request check.
func RevertBranch(pr commit.PullRequest) string {
	return fmt.Sprintf("revert-%d-%s", pr.Number, pr.Head)
}
func RevertTitle(title string) string { return fmt.Sprintf("revert: Revert %q", title) }
func RevertMessage(pr commit.PullRequest, title, body string) string {
	return fmt.Sprintf("Revert %q (#%d)\n\n%s", title, pr.Number, body)
}

// ErrRevertNotMerged is Revert's refusal of a pull request that is not merged.
var ErrRevertNotMerged = fmt.Errorf("revert refused: %w", commit.ErrNotMerged)
