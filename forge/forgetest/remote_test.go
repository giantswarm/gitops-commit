package forgetest

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/giantswarm/gitops-commit/forge"
)

const (
	readme        = "README.md"
	oneFile       = "a.yaml"
	oldFile       = "old.yaml"
	bothFile      = "both.yaml"
	sopsConfig    = ".sops.yaml"
	featureBranch = "feature"
	laterFile     = "later.yaml"
	laterContent  = "later"
)

// opened seeds a branch with one commit off main and opens its pull request.
func opened(t *testing.T, f *Remote, branch string, files map[string][]byte) forge.PullRequest {
	t.Helper()
	ctx := t.Context()
	if err := f.CreateBranch(ctx, repoA, branch, mainBranch); err != nil {
		t.Fatal(err)
	}
	if err := f.Commit(ctx, repoA, branch, "change", files); err != nil {
		t.Fatal(err)
	}
	pr, err := f.OpenPullRequest(ctx, repoA, branch, mainBranch, "Change", actionID)
	if err != nil {
		t.Fatal(err)
	}
	return pr
}

func TestFindPullRequestSeesOnlyTheOpenOne(t *testing.T) {
	f, _, _ := fixture(t)
	ctx := t.Context()
	if _, found, err := f.FindPullRequest(ctx, repoA, featureBranch); err != nil || found {
		t.Fatalf("before opening: found=%v err=%v", found, err)
	}
	pr := opened(t, f, featureBranch, map[string][]byte{oneFile: []byte("a")})
	got, found, err := f.FindPullRequest(ctx, repoA, featureBranch)
	if err != nil || !found || got.Number != pr.Number || got.HeadSHA != pr.HeadSHA {
		t.Fatalf("open: found=%v got=%+v err=%v", found, got, err)
	}
	if err := f.Close(ctx, pr, false); err != nil {
		t.Fatal(err)
	}
	if _, found, _ := f.FindPullRequest(ctx, repoA, featureBranch); found {
		t.Error("a closed pull request is found")
	}
	if _, err := f.OpenPullRequest(ctx, repoA, featureBranch, mainBranch, "Again", actionID); err != nil {
		t.Fatal(err)
	}
	if prs := f.PullRequests(); len(prs) != 2 || !prs[0].Closed || prs[1].Closed {
		t.Errorf("reopening the branch made %+v", prs)
	}
}

func TestOpenDraftPullRequestIsADraftAndReused(t *testing.T) {
	f, _, _ := fixture(t)
	ctx := t.Context()
	if err := f.CreateBranch(ctx, repoA, "draft", mainBranch); err != nil {
		t.Fatal(err)
	}
	pr, err := f.OpenDraftPullRequest(ctx, repoA, "draft", mainBranch, "Draft", actionID)
	if err != nil {
		t.Fatal(err)
	}
	again, err := f.OpenPullRequest(ctx, repoA, "draft", mainBranch, "Draft", actionID)
	if err != nil || again.Number != pr.Number {
		t.Fatalf("second open: %+v %v", again, err)
	}
	if prs := f.PullRequests(); len(prs) != 1 || !prs[0].Draft {
		t.Errorf("want one draft, got %+v", prs)
	}
}

func TestEnableAutoMergeIsTheCallersChoice(t *testing.T) {
	f, _, _ := fixture(t)
	ctx := t.Context()
	pr := opened(t, f, "auto", map[string][]byte{oneFile: []byte("a")})
	if f.PullRequests()[0].AutoMerge {
		t.Fatal("auto-merge armed without being asked")
	}
	if err := f.EnableAutoMerge(ctx, pr); err != nil {
		t.Fatal(err)
	}
	if !f.PullRequests()[0].AutoMerge {
		t.Error("auto-merge not armed")
	}
	if st, _ := f.Status(ctx, pr); st.Merged {
		t.Error("the fake merged by itself")
	}
	if err := f.Close(ctx, pr, false); err != nil {
		t.Fatal(err)
	}
	if err := f.EnableAutoMerge(ctx, pr); err == nil {
		t.Error("auto-merge armed on a closed pull request")
	}
}

func TestCloseIsIdempotentAndDeletesTheBranchOnRequest(t *testing.T) {
	f, _, _ := fixture(t)
	ctx := t.Context()
	kept := opened(t, f, "kept", map[string][]byte{oneFile: []byte("a")})
	gone := opened(t, f, "gone", map[string][]byte{"b.yaml": []byte("b")})
	if err := f.Close(ctx, kept, false); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(ctx, kept, true); err != nil {
		t.Fatalf("closing twice: %v", err)
	}
	if f.Files(repoA, "kept") == nil {
		t.Error("the branch of a pull request closed without deleteBranch is gone")
	}
	if err := f.Close(ctx, gone, true); err != nil {
		t.Fatal(err)
	}
	if f.Files(repoA, "gone") != nil {
		t.Error("the branch survived deleteBranch")
	}
	if err := forge.Merge(ctx, f, kept, true); err == nil {
		t.Error("a closed pull request merged")
	}
	if err := f.Close(ctx, forge.PullRequest{Repository: repoA, Number: 99}, false); err == nil {
		t.Error("closing an unknown pull request succeeded")
	}
}

func TestRevertInvertsTheMergedChangeOnTheTip(t *testing.T) {
	f, _, _ := fixture(t)
	ctx := t.Context()
	f.AddBranch(repoA, mainBranch, map[string][]byte{
		readme:     []byte("hello"),
		sopsConfig: []byte("rules: [a]"),
		oldFile:    []byte("old"),
	})
	pr := opened(t, f, featureBranch, map[string][]byte{
		"new/values.yaml": []byte("new"),
		readme:            []byte("changed"),
		sopsConfig:        []byte("rules: [a, b]"),
	})
	if _, err := f.Revert(ctx, pr, "not yet", nil); !errors.Is(err, forge.ErrNotMerged) {
		t.Fatalf("revert before the merge: %v", err)
	}
	if err := forge.Merge(ctx, f, pr, true); err != nil {
		t.Fatal(err)
	}
	// The tip moves on after the merge; the revert lands on top of it.
	if err := f.Commit(ctx, repoA, mainBranch, laterContent, map[string][]byte{laterFile: []byte(laterContent)}); err != nil {
		t.Fatal(err)
	}
	revert, err := f.Revert(ctx, pr, "Reverts the change.", map[string][]byte{sopsConfig: []byte("rules: [a, c]")})
	if err != nil {
		t.Fatal(err)
	}
	if revert.Head != "revert-1-feature" || revert.Base != mainBranch {
		t.Errorf("revert branch/base: %+v", revert)
	}
	files := f.Files(repoA, revert.Head)
	want := map[string]string{readme: "hello", sopsConfig: "rules: [a, c]", oldFile: "old", laterFile: laterContent}
	if len(files) != len(want) {
		t.Errorf("revert tree has %d files, want %d: %q", len(files), len(want), files)
	}
	for path, content := range want {
		if string(files[path]) != content {
			t.Errorf("%s = %q, want %q", path, files[path], content)
		}
	}
	prs := f.PullRequests()
	if len(prs) != 2 || prs[1].Title != `revert: Revert "Change"` || prs[1].Body != "Reverts the change." || prs[1].Merged {
		t.Errorf("revert pull request: %+v", prs[1])
	}
	commits := f.Commits(repoA, revert.Head)
	if msg := commits[len(commits)-1].Message; !strings.HasPrefix(msg, `Revert "Change" (#1)`) || !strings.HasSuffix(msg, "Reverts the change.") {
		t.Errorf("revert commit message: %q", msg)
	}
}

// mergedAndReverted merges a pull request that adds oneFile and reverts it once.
func mergedAndReverted(t *testing.T, f *Remote) (merged, revert forge.PullRequest) {
	t.Helper()
	ctx := t.Context()
	merged = opened(t, f, featureBranch, map[string][]byte{oneFile: []byte("a")})
	if err := forge.Merge(ctx, f, merged, true); err != nil {
		t.Fatal(err)
	}
	revert, err := f.Revert(ctx, merged, "first", nil)
	if err != nil {
		t.Fatal(err)
	}
	return merged, revert
}

// TestRevertAgainAddsACommitToTheOpenRevertPullRequest: a second revert while
// the revert pull request is open brings the revert branch up to date with
// the base and lands a new commit on its head; the earlier head stays in its
// history and the open revert pull request is returned on the new head.
func TestRevertAgainAddsACommitToTheOpenRevertPullRequest(t *testing.T) {
	f, _, _ := fixture(t)
	ctx := t.Context()
	pr, revert := mergedAndReverted(t, f)
	if err := f.Commit(ctx, repoA, mainBranch, laterContent, map[string][]byte{laterFile: []byte(laterContent)}); err != nil {
		t.Fatal(err)
	}
	again, err := f.Revert(ctx, pr, "again", nil)
	if err != nil {
		t.Fatal(err)
	}
	if again.Number != revert.Number || again.Head != revert.Head || again.HeadSHA == revert.HeadSHA {
		t.Fatalf("second revert: %+v, first %+v: want the same pull request on a new head", again, revert)
	}
	if head := f.heads[key(repoA, revert.Head)]; head != again.HeadSHA {
		t.Errorf("revert branch head %s, returned %s", head, again.HeadSHA)
	}
	tip := f.heads[key(repoA, mainBranch)]
	if !f.contains(again.HeadSHA, revert.HeadSHA) || !f.contains(again.HeadSHA, tip) {
		t.Errorf("new head %s lacks the earlier head %s or the base's tip %s", again.HeadSHA, revert.HeadSHA, tip)
	}
	commits := f.Commits(repoA, revert.Head)
	if last := commits[len(commits)-1]; last.Parent == "" || !strings.HasSuffix(last.Message, "again") || f.commits[last.Parent].MergeParent != tip {
		t.Errorf("want the base merged in and the revert on top, got %+v", last)
	}
	files := f.Files(repoA, revert.Head)
	if _, kept := files[oneFile]; kept || string(files[laterFile]) != laterContent {
		t.Errorf("revert tree: %q", files)
	}
}

// TestRevertRefusesARevertBranchTheBaseDoesNotMergeInto: the base changed the
// file the revert removes, so it does not merge into the revert branch; the
// revert is refused naming the branch and the revert pull request, the head
// unmoved.
func TestRevertRefusesARevertBranchTheBaseDoesNotMergeInto(t *testing.T) {
	f, _, _ := fixture(t)
	ctx := t.Context()
	pr, revert := mergedAndReverted(t, f)
	if err := f.Commit(ctx, repoA, mainBranch, "changed on main", map[string][]byte{oneFile: []byte("b")}); err != nil {
		t.Fatal(err)
	}
	_, err := f.Revert(ctx, pr, "again", nil)
	if !errors.Is(err, forge.ErrStaleBranch) || !strings.Contains(err.Error(), repoA.String()+"@"+revert.Head) || !strings.Contains(err.Error(), revert.URL) {
		t.Errorf("want ErrStaleBranch naming the revert branch and its pull request, got %v", err)
	}
	if !strings.HasPrefix(err.Error(), forge.OpRevert+": ") {
		t.Errorf("error does not name the operation: %v", err)
	}
	if head := f.heads[key(repoA, revert.Head)]; head != revert.HeadSHA {
		t.Errorf("a refused revert moved the head from %s to %s", revert.HeadSHA, head)
	}
}

func TestRevertRefusesAMergeThatChangedNothing(t *testing.T) {
	f, _, _ := fixture(t)
	ctx := t.Context()
	if err := f.CreateBranch(ctx, repoA, "same", mainBranch); err != nil {
		t.Fatal(err)
	}
	if err := f.Commit(ctx, repoA, "same", "same", map[string][]byte{readme: []byte("hello")}); err != nil {
		t.Fatal(err)
	}
	pr, err := f.OpenPullRequest(ctx, repoA, "same", mainBranch, "Same", actionID)
	if err != nil {
		t.Fatal(err)
	}
	if err := forge.Merge(ctx, f, pr, true); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Revert(ctx, pr, "", nil); !errors.Is(err, forge.ErrNothingToRevert) {
		t.Errorf("want ErrNothingToRevert, got %v", err)
	}
}

func TestFindLatestPullRequestForBranchFamily(t *testing.T) {
	f, _, _ := fixture(t)
	ctx := t.Context()
	var finder forge.BranchFamilyFinder = f
	const prefix = "toolchain/go"

	_, found, err := finder.FindLatestPullRequestForBranchFamily(ctx, repoA, prefix)
	require.NoError(t, err)
	require.False(t, found)

	merged := opened(t, f, prefix, map[string][]byte{oneFile: []byte("one")})
	require.NoError(t, f.Merge(ctx, merged))
	opened(t, f, "toolchain/golang_d4", map[string][]byte{oneFile: []byte("other family")})
	got, found, err := finder.FindLatestPullRequestForBranchFamily(ctx, repoA, prefix)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, forge.PullRequestRecord{PullRequest: merged, State: forge.PullRequestStateMerged, MergeCommitSHA: merged.HeadSHA}, got)

	latest := opened(t, f, prefix+"_b2", map[string][]byte{oneFile: []byte("two")})
	got, found, err = finder.FindLatestPullRequestForBranchFamily(ctx, repoA, prefix)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, forge.PullRequestRecord{PullRequest: latest, State: forge.PullRequestStateOpen}, got)
	require.NoError(t, f.Close(ctx, latest, false))
	require.NoError(t, f.Commit(ctx, repoA, latest.Head, "move branch after close", map[string][]byte{oneFile: []byte("three")}))
	got, found, err = finder.FindLatestPullRequestForBranchFamily(ctx, repoA, prefix)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, forge.PullRequestRecord{PullRequest: latest, State: forge.PullRequestStateClosed}, got)

	_, found, err = finder.FindLatestPullRequestForBranchFamily(ctx, repoB, prefix)
	require.NoError(t, err)
	require.False(t, found)
	_, _, err = finder.FindLatestPullRequestForBranchFamily(ctx, repoA, "")
	require.ErrorIs(t, err, forge.ErrInvalidRequest)
	refused := errors.New("refused")
	f.Fail[forge.OpFindLatestPullRequest] = refused
	_, _, err = finder.FindLatestPullRequestForBranchFamily(ctx, repoA, prefix)
	require.ErrorIs(t, err, refused)
}

func TestFindPullRequestsByPrefixFindsEveryOpenOneOfTheFamily(t *testing.T) {
	f, _, _ := fixture(t)
	ctx := t.Context()
	var finder forge.PrefixFinder = f
	const prefix = "org-acme-"
	numbers := func(prs []forge.PullRequest) []int {
		out := []int{}
		for _, pr := range prs {
			out = append(out, pr.Number)
		}
		return out
	}

	if got, err := finder.FindPullRequestsByPrefix(ctx, repoA, prefix); err != nil || len(got) != 0 {
		t.Fatalf("no pull request: got %+v err=%v", got, err)
	}
	opened(t, f, "other-org-acme-x1", map[string][]byte{oneFile: []byte("inside")})
	if got, err := finder.FindPullRequestsByPrefix(ctx, repoA, prefix); err != nil || len(got) != 0 {
		t.Fatalf("prefix inside the name only: got %+v err=%v", got, err)
	}
	first := opened(t, f, prefix+"a1", map[string][]byte{oneFile: []byte("one")})
	got, err := finder.FindPullRequestsByPrefix(ctx, repoA, prefix)
	if err != nil || len(got) != 1 || got[0].Number != first.Number || got[0].Head != prefix+"a1" || got[0].HeadSHA != first.HeadSHA {
		t.Fatalf("one match: got %+v err=%v", got, err)
	}
	second := opened(t, f, prefix+"b2", map[string][]byte{oneFile: []byte("two")})
	closed := opened(t, f, prefix+"c3", map[string][]byte{oneFile: []byte("three")})
	if err := f.Close(ctx, closed, false); err != nil {
		t.Fatal(err)
	}
	got, err = finder.FindPullRequestsByPrefix(ctx, repoA, prefix)
	if err != nil || !slices.Equal(numbers(got), []int{first.Number, second.Number}) {
		t.Fatalf("two open and one closed: got %+v err=%v", got, err)
	}
	if got, err := finder.FindPullRequestsByPrefix(ctx, repoB, prefix); err != nil || len(got) != 0 {
		t.Errorf("another repository: got %+v err=%v", got, err)
	}
	if _, err := finder.FindPullRequestsByPrefix(ctx, repoA, ""); !errors.Is(err, forge.ErrInvalidRequest) {
		t.Errorf("empty prefix: want ErrInvalidRequest, got %v", err)
	}
}

func TestFakeFailCoversTheNewOperations(t *testing.T) {
	f, _, _ := fixture(t)
	ctx := t.Context()
	pr := opened(t, f, "fail", map[string][]byte{oneFile: []byte("a")})
	boom := errors.New("boom")
	f.Fail[forge.OpFindPullRequest], f.Fail[forge.OpEnableAutoMerge], f.Fail[forge.OpClose], f.Fail[forge.OpRevert] = boom, boom, boom, boom
	f.Fail[forge.OpFindByPrefix] = boom
	_, _, findErr := f.FindPullRequest(ctx, repoA, "fail")
	_, prefixErr := f.FindPullRequestsByPrefix(ctx, repoA, "fa")
	_, revertErr := f.Revert(ctx, pr, "", nil)
	for op, err := range map[string]error{
		forge.OpFindPullRequest: findErr,
		forge.OpFindByPrefix:    prefixErr,
		forge.OpEnableAutoMerge: f.EnableAutoMerge(ctx, pr),
		forge.OpClose:           f.Close(ctx, pr, false),
		forge.OpRevert:          revertErr,
	} {
		if !errors.Is(err, boom) {
			t.Errorf("%s: want boom, got %v", op, err)
		}
	}
}

func TestApproveRecordsTheReviewAndTheRollup(t *testing.T) {
	f, _, _ := fixture(t)
	ctx := t.Context()
	pr := opened(t, f, "approved", map[string][]byte{oneFile: []byte("a")})
	if err := f.Approve(ctx, pr, "looks right"); err != nil {
		t.Fatal(err)
	}
	st, err := f.Status(ctx, pr)
	if err != nil || st.Review != forge.ReviewApproved {
		t.Fatalf("after Approve: %+v %v", st, err)
	}
	if prs := f.PullRequests(); len(prs) != 1 || len(prs[0].Approvals) != 1 || prs[0].Approvals[0] != "looks right" {
		t.Errorf("approvals: %+v", prs)
	}
	f.SetReview(pr, forge.ReviewChangesRequested)
	if err := f.Approve(ctx, pr, "again"); err != nil {
		t.Fatal(err)
	}
	if st, _ := f.Status(ctx, pr); st.Review != forge.ReviewChangesRequested {
		t.Error("an approval cleared another reviewer's changes requested")
	}
	if err := f.Close(ctx, pr, false); err != nil {
		t.Fatal(err)
	}
	if err := f.Approve(ctx, pr, "late"); err == nil {
		t.Error("a closed pull request took an approval")
	}
	if err := f.Approve(ctx, forge.PullRequest{Repository: repoA, Number: 99}, "x"); err == nil {
		t.Error("an unknown pull request took an approval")
	}
}

func TestCommitRemovesAPathWhoseContentIsNil(t *testing.T) {
	f := NewRemote()
	f.AddBranch(repoA, mainBranch, map[string][]byte{poolPath: []byte("pool"), kustomizationPath: []byte("resources: [pool.yaml]")})
	ctx := t.Context()
	if err := f.CreateBranch(ctx, repoA, "remove-pool", mainBranch); err != nil {
		t.Fatal(err)
	}
	if err := f.Commit(ctx, repoA, "remove-pool", "remove the pool", map[string][]byte{poolPath: nil, kustomizationPath: []byte("resources: []")}); err != nil {
		t.Fatal(err)
	}
	files := f.Files(repoA, "remove-pool")
	if _, ok := files[poolPath]; ok {
		t.Error("a/pool.yaml is still in the tree")
	}
	if got := string(files[kustomizationPath]); got != "resources: []" {
		t.Errorf("kustomization.yaml = %q", got)
	}
}

// TestFakeCreateBranchMergesTheBaseIntoAnExistingBranch: a branch behind its
// base takes the base's changes since they parted — a file added, one
// changed, one removed — keeps its own, and a change both sides made the
// same way is no conflict. A branch that contains the base is left as it is,
// and a conflict on a branch without a pull request names none.
func TestFakeCreateBranchMergesTheBaseIntoAnExistingBranch(t *testing.T) {
	f := NewRemote()
	f.AddBranch(repoA, mainBranch, map[string][]byte{readme: []byte("hello"), oldFile: []byte("old"), bothFile: []byte("v1"), poolPath: []byte("pool")})
	ctx := t.Context()
	if err := f.CreateBranch(ctx, repoA, featureBranch, mainBranch); err != nil {
		t.Fatal(err)
	}
	if err := f.Commit(ctx, repoA, featureBranch, "ours", map[string][]byte{oneFile: []byte("ours"), bothFile: []byte("v2")}); err != nil {
		t.Fatal(err)
	}
	ours := f.Commits(repoA, featureBranch)
	if err := f.CreateBranch(ctx, repoA, featureBranch, mainBranch); err != nil {
		t.Fatal(err)
	}
	if got := f.Commits(repoA, featureBranch); len(got) != 1 {
		t.Fatalf("a branch ahead of its base took a merge: %+v", got)
	}
	if err := f.Commit(ctx, repoA, mainBranch, "theirs", map[string][]byte{"new.yaml": []byte("new"), readme: []byte("changed"), oldFile: nil, bothFile: []byte("v2")}); err != nil {
		t.Fatal(err)
	}
	mainCommits := f.Commits(repoA, mainBranch)
	if err := f.CreateBranch(ctx, repoA, featureBranch, mainBranch); err != nil {
		t.Fatal(err)
	}
	files := f.Files(repoA, featureBranch)
	want := map[string]string{readme: "changed", "new.yaml": "new", bothFile: "v2", oneFile: "ours", poolPath: "pool"}
	if len(files) != len(want) {
		t.Errorf("merged tree has %d files, want %d: %q", len(files), len(want), files)
	}
	for path, content := range want {
		if string(files[path]) != content {
			t.Errorf("%s = %q, want %q", path, files[path], content)
		}
	}
	commits := f.Commits(repoA, featureBranch)
	if len(commits) != 2 || commits[1].Parent != ours[0].SHA || commits[1].MergeParent != mainCommits[0].SHA || commits[1].Message != "Merge branch 'main' into feature" {
		t.Errorf("commits after the update: %+v, want ours and the merge of main", commits)
	}
	if err := f.CreateBranch(ctx, repoA, featureBranch, mainBranch); err != nil {
		t.Fatal(err)
	}
	if got := f.Commits(repoA, featureBranch); len(got) != 2 {
		t.Errorf("an up-to-date branch took another merge: %+v", got)
	}
	if err := f.Commit(ctx, repoA, mainBranch, "conflict", map[string][]byte{oneFile: []byte("theirs")}); err != nil {
		t.Fatal(err)
	}
	err := f.CreateBranch(ctx, repoA, featureBranch, mainBranch)
	if !errors.Is(err, forge.ErrStaleBranch) || !strings.Contains(err.Error(), featureBranch) || !strings.Contains(err.Error(), "no open pull request") {
		t.Errorf("conflict without a pull request: %v", err)
	}
	if got := f.Commits(repoA, featureBranch); len(got) != 2 {
		t.Errorf("a refused update moved the branch: %+v", got)
	}
}

func TestFakeReadFileAtTheBranchHead(t *testing.T) {
	f := NewRemote()
	f.AddBranch(repoA, mainBranch, map[string][]byte{".sops.yaml": []byte("creation_rules: []")})
	ctx := t.Context()
	got, err := f.ReadFile(ctx, repoA, mainBranch, ".sops.yaml")
	if err != nil || string(got) != "creation_rules: []" {
		t.Fatalf("ReadFile = %q, %v", got, err)
	}
	if _, err := f.ReadFile(ctx, repoA, mainBranch, "missing.yaml"); !errors.Is(err, forge.ErrFileNotFound) {
		t.Errorf("missing file: want ErrFileNotFound, got %v", err)
	}
	f.Fail[forge.OpReadFile] = &forge.AuthError{Op: forge.OpReadFile, Status: 401}
	if _, err := f.ReadFile(ctx, repoA, mainBranch, ".sops.yaml"); !errors.Is(err, forge.ErrAuth) {
		t.Errorf("Fail: want ErrAuth, got %v", err)
	}
}

// readAll lists dir at ref and reads every listed file at ref.
func readAll(t *testing.T, f *Remote, ref, dir string) map[string]string {
	t.Helper()
	ctx := t.Context()
	paths, err := f.ListFiles(ctx, repoA, ref, dir)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, p := range paths {
		content, err := f.ReadFile(ctx, repoA, ref, p)
		if err != nil {
			t.Fatalf("ReadFile(%s@%s): %v", p, ref, err)
		}
		got[p] = string(content)
	}
	return got
}

func TestFakeReadsOneRevisionAtTheHeadItResolved(t *testing.T) {
	const (
		orgA, orgB, movedA = "orgs/a.yaml", "orgs/b.yaml", "orgs/moved/a.yaml"
		contentA           = "org a"
	)
	f := NewRemote()
	f.AddBranch(repoA, mainBranch, map[string][]byte{orgA: []byte(contentA), orgB: []byte("org b")})
	ctx := t.Context()
	sha, err := f.Head(ctx, repoA, mainBranch)
	if err != nil {
		t.Fatal(err)
	}
	paths, err := f.ListFiles(ctx, repoA, sha, "orgs")
	if err != nil {
		t.Fatal(err)
	}
	// A commit lands between the list and the reads: it moves one file and
	// changes the other.
	if err := f.Commit(ctx, repoA, mainBranch, "move", map[string][]byte{
		orgA: nil, movedA: []byte(contentA), orgB: []byte("org b v2"),
	}); err != nil {
		t.Fatal(err)
	}
	slices.Reverse(paths)
	got, err := forge.ReadFilesAt(ctx, f, repoA, sha, paths, 2)
	require.NoError(t, err)
	require.Equal(t, [][]byte{[]byte("org b"), []byte(contentA)}, got)

	got, err = forge.ReadFilesAt(ctx, f, repoA, sha, []string{orgB, movedA}, 2)
	require.ErrorIs(t, err, forge.ErrFileNotFound)
	require.ErrorContains(t, err, movedA)
	require.Nil(t, got)

	canceled, cancel := context.WithCancel(ctx)
	cancel()
	got, err = forge.ReadFilesAt(canceled, f, repoA, sha, paths, 2)
	require.ErrorIs(t, err, context.Canceled)
	require.Nil(t, got)

	// The branch name reads the new head, as before.
	want := map[string]string{movedA: contentA, orgB: "org b v2"}
	if got := readAll(t, f, mainBranch, "orgs"); !maps.Equal(got, want) {
		t.Errorf("at the branch = %v, want %v", got, want)
	}
}

func TestFakeCommitKeepsItsContentWhenTheCallerReusesTheBuffer(t *testing.T) {
	f := NewRemote()
	buf := []byte("first")
	f.AddBranch(repoA, mainBranch, map[string][]byte{oneFile: buf})
	ctx := t.Context()
	sha, err := f.Head(ctx, repoA, mainBranch)
	if err != nil {
		t.Fatal(err)
	}
	copy(buf, "later")
	if err := f.Commit(ctx, repoA, mainBranch, "reuse", map[string][]byte{oneFile: buf}); err != nil {
		t.Fatal(err)
	}
	if got, err := f.ReadFile(ctx, repoA, sha, oneFile); err != nil || string(got) != "first" {
		t.Errorf("ReadFile at the resolved commit = %q, %v; want first", got, err)
	}
}

func TestFakeReadAtAMissingCommitIsNotFound(t *testing.T) {
	f := NewRemote()
	f.AddBranch(repoA, mainBranch, map[string][]byte{readme: []byte("a")})
	f.AddBranch(repoB, mainBranch, map[string][]byte{readme: []byte("b")})
	ctx := t.Context()
	otherRepos, err := f.Head(ctx, repoB, mainBranch)
	if err != nil {
		t.Fatal(err)
	}
	for _, ref := range []string{strings.Repeat("0", 40), otherRepos} {
		if _, err := f.ReadFile(ctx, repoA, ref, readme); !errors.Is(err, forge.ErrFileNotFound) {
			t.Errorf("ReadFile at %s: want ErrFileNotFound, got %v", ref, err)
		}
		if _, err := f.ListFiles(ctx, repoA, ref, "orgs"); !errors.Is(err, forge.ErrFileNotFound) {
			t.Errorf("ListFiles at %s: want ErrFileNotFound, got %v", ref, err)
		}
	}
	// A missing branch keeps the error it gave before.
	if _, err := f.ReadFile(ctx, repoA, "gone", readme); err == nil || errors.Is(err, forge.ErrFileNotFound) || !strings.Contains(err.Error(), "has no branch") {
		t.Errorf("ReadFile at a missing branch: want the missing-branch error, got %v", err)
	}
	if _, err := f.Head(ctx, repoA, "gone"); err == nil || !strings.Contains(err.Error(), "has no branch") {
		t.Errorf("Head of a missing branch: want the missing-branch error, got %v", err)
	}
	boom := errors.New("boom")
	f.Fail[forge.OpHead] = boom
	if _, err := f.Head(ctx, repoA, mainBranch); !errors.Is(err, boom) {
		t.Errorf("Fail[OpHead]: want boom, got %v", err)
	}
}

func TestMergedFilesTellsTheMergeThatRemovedAFileFromOneThatDidNot(t *testing.T) {
	const orgFile = "organizations/acme.yaml"
	f := NewRemote()
	f.AddBranch(repoA, mainBranch, map[string][]byte{orgFile: []byte("kind: Organization"), readme: []byte("hello")})
	ctx := t.Context()
	var lister forge.MergedFilesLister = f

	deletion := opened(t, f, "delete-acme", map[string][]byte{orgFile: nil})
	if err := forge.Merge(ctx, f, deletion, true); err != nil {
		t.Fatal(err)
	}
	// Merged after the deletion: the base lacks the file, but this merge did not remove it.
	other := opened(t, f, "other", map[string][]byte{readme: []byte("changed")})
	if err := forge.Merge(ctx, f, other, true); err != nil {
		t.Fatal(err)
	}
	if _, err := f.ReadFile(ctx, repoA, mainBranch, orgFile); !errors.Is(err, forge.ErrFileNotFound) {
		t.Fatalf("the base still carries %s: %v", orgFile, err)
	}

	got, err := lister.MergedFiles(ctx, deletion)
	if err != nil {
		t.Fatal(err)
	}
	if !forge.Removes(got, orgFile) {
		t.Errorf("the deletion's listing does not remove %s: %+v", orgFile, got)
	}
	got, err = lister.MergedFiles(ctx, other)
	if err != nil {
		t.Fatal(err)
	}
	if forge.Removes(got, orgFile) {
		t.Errorf("the other merge's listing removes %s: %+v", orgFile, got)
	}
	if want := []forge.FileChange{{Path: readme, Kind: forge.FileModified}}; !slices.Equal(got, want) {
		t.Errorf("the other merge's listing = %+v, want %+v", got, want)
	}
}

func TestMergedFilesNamesEveryKindSortedByPath(t *testing.T) {
	f := NewRemote()
	f.AddBranch(repoA, mainBranch, map[string][]byte{
		readme:    []byte("hello"),
		oldFile:   []byte("old"),
		movedFile: []byte("package moved"),
		"same.go": []byte("package same"),
	})
	ctx := t.Context()
	pr := opened(t, f, featureBranch, map[string][]byte{
		readme:           []byte("changed"),
		oldFile:          nil,
		movedFile:        nil,
		"z/" + movedFile: []byte("package moved"),
		oneFile:          []byte("a"),
		"same.go":        []byte("package same"),
		"untouched.txt":  nil,
	})
	if err := forge.Merge(ctx, f, pr, true); err != nil {
		t.Fatal(err)
	}
	got, err := f.MergedFiles(ctx, pr)
	if err != nil {
		t.Fatal(err)
	}
	want := []forge.FileChange{
		{Path: readme, Kind: forge.FileModified},
		{Path: oneFile, Kind: forge.FileAdded},
		{Path: oldFile, Kind: forge.FileRemoved},
		{Path: "z/" + movedFile, Kind: forge.FileRenamed, PreviousPath: movedFile},
	}
	if !slices.Equal(got, want) {
		t.Errorf("MergedFiles = %+v, want %+v", got, want)
	}
}

func TestMergedFilesRefusesAPullRequestThatIsNotMerged(t *testing.T) {
	f, _, _ := fixture(t)
	ctx := t.Context()
	open := opened(t, f, featureBranch, map[string][]byte{oneFile: []byte("a")})
	if _, err := f.MergedFiles(ctx, open); !errors.Is(err, forge.ErrNotMerged) {
		t.Errorf("open: want ErrNotMerged, got %v", err)
	}
	if err := f.Close(ctx, open, false); err != nil {
		t.Fatal(err)
	}
	if _, err := f.MergedFiles(ctx, open); !errors.Is(err, forge.ErrNotMerged) {
		t.Errorf("closed: want ErrNotMerged, got %v", err)
	}
	if _, err := f.MergedFiles(ctx, forge.PullRequest{Repository: repoA, Number: 99}); err == nil || errors.Is(err, forge.ErrNotMerged) {
		t.Errorf("unknown: want an error that is not ErrNotMerged, got %v", err)
	}
	f.Fail[forge.OpMergedFiles] = &forge.AuthError{Op: forge.OpMergedFiles, Status: 401}
	if _, err := f.MergedFiles(ctx, open); !errors.Is(err, forge.ErrAuth) {
		t.Errorf("Fail: want ErrAuth, got %v", err)
	}
}

// movedFile is the path the rename in TestMergedFilesNamesEveryKindSortedByPath moves.
const movedFile = "moved.go"

func TestMergedFilesListsOnlyItsOwnChangeAfterAnotherMerge(t *testing.T) {
	const orgA, orgB = "organizations/a.yaml", "organizations/b.yaml"
	f := NewRemote()
	f.AddBranch(repoA, mainBranch, map[string][]byte{orgA: []byte("a"), orgB: []byte("b")})
	ctx := t.Context()
	// Both branches are cut from the same base; a merges first.
	a := opened(t, f, "delete-a", map[string][]byte{orgA: nil})
	b := opened(t, f, "delete-b", map[string][]byte{orgB: nil})
	for _, pr := range []forge.PullRequest{a, b} {
		if err := forge.Merge(ctx, f, pr, true); err != nil {
			t.Fatal(err)
		}
	}
	got, err := f.MergedFiles(ctx, b)
	if err != nil {
		t.Fatal(err)
	}
	if want := []forge.FileChange{{Path: orgB, Kind: forge.FileRemoved}}; !slices.Equal(got, want) {
		t.Errorf("MergedFiles(b) = %+v, want %+v", got, want)
	}
}

func TestRemovesCountsARenameFromThePath(t *testing.T) {
	changes := []forge.FileChange{
		{Path: "z/" + movedFile, Kind: forge.FileRenamed, PreviousPath: movedFile},
		{Path: oldFile, Kind: forge.FileRemoved},
		{Path: readme, Kind: forge.FileModified},
	}
	for path, want := range map[string]bool{movedFile: true, oldFile: true, "z/" + movedFile: false, readme: false} {
		if got := forge.Removes(changes, path); got != want {
			t.Errorf("Removes(%s) = %v, want %v", path, got, want)
		}
	}
}

func TestMergedFilesPairsNoEmptyFileAsARename(t *testing.T) {
	f := NewRemote()
	f.AddBranch(repoA, mainBranch, map[string][]byte{oldFile: {}})
	ctx := t.Context()
	pr := opened(t, f, featureBranch, map[string][]byte{oldFile: nil, oneFile: {}})
	if err := forge.Merge(ctx, f, pr, true); err != nil {
		t.Fatal(err)
	}
	got, err := f.MergedFiles(ctx, pr)
	if err != nil {
		t.Fatal(err)
	}
	if want := []forge.FileChange{{Path: oneFile, Kind: forge.FileAdded}, {Path: oldFile, Kind: forge.FileRemoved}}; !slices.Equal(got, want) {
		t.Errorf("MergedFiles = %+v, want %+v", got, want)
	}
}
