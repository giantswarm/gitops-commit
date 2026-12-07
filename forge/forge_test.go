package forge_test

import (
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/giantswarm/gitops-commit/forge"
	"github.com/giantswarm/gitops-commit/forge/forgetest"
	"github.com/giantswarm/gitops-commit/provenance"
)

var (
	repoA = forge.Repository{Owner: "acme", Name: "management-clusters"}
	repoB = forge.Repository{Owner: "acme", Name: "shared-configs"}
)

const (
	mainBranch        = "main"
	kustomizationPath = "a/kustomization.yaml"
	poolPath          = "a/pool.yaml"
	shaKey            = "sha"
	headSHA           = "head"
	refKey            = "ref"
	generatedContent  = "gen-3f9a1c7e-not-for-logs"
	actionID          = "action 0f6b2d; approved in the team review"
	readme            = "README.md"
)

func fixture(t *testing.T) (*forgetest.Remote, forge.Request, []forge.Change) {
	t.Helper()
	f := forgetest.NewRemote()
	f.AddBranch(repoA, mainBranch, map[string][]byte{readme: []byte("hello")})
	f.AddBranch(repoB, mainBranch, nil)
	locA1 := location(t, repoA, mainBranch, "management-clusters/example/dex")
	locA2 := location(t, repoA, mainBranch, "management-clusters/example/portal")
	locB := location(t, repoB, mainBranch, "")
	changes := []forge.Change{
		{Location: locA1, Files: map[string][]byte{path(t, locA1, "kustomization.yaml"): []byte("resources: [a]"), path(t, locA1, "secret.enc.yaml"): []byte(generatedContent)}},
		{Location: locA2, Files: map[string][]byte{path(t, locA2, "values.yaml"): []byte("portal: on")}},
		{Location: locB, Files: map[string][]byte{path(t, locB, "clients.yaml"): []byte("client: portal")}},
	}
	return f, forge.Request{Branch: "capability/dex-0f6b2d", Title: "Enable Dex on example", Body: actionID}, changes
}

func location(t *testing.T, repo forge.Repository, branch, dir string) provenance.Location {
	t.Helper()
	loc, err := provenance.Explicit(repo.String(), branch, dir)
	if err != nil {
		t.Fatal(err)
	}
	return loc
}

func path(t *testing.T, loc provenance.Location, name string) string {
	t.Helper()
	p, err := loc.Path(name)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestOpenOneCommitPerRepositoryAndTheCallersBody(t *testing.T) {
	f, request, changes := fixture(t)
	prs, err := forge.Open(t.Context(), f, request, changes)
	if err != nil {
		t.Fatal(err)
	}
	if len(prs) != 2 {
		t.Fatalf("got %d pull requests, want one per repository", len(prs))
	}
	for _, repo := range []forge.Repository{repoA, repoB} {
		commits := f.Commits(repo, request.Branch)
		if len(commits) != 1 {
			t.Errorf("%s: %d commits on %s, want one", repo, len(commits), request.Branch)
		}
		if commits[0].Message != request.Title {
			t.Errorf("%s: commit message %q, want %q", repo, commits[0].Message, request.Title)
		}
	}
	tree := f.Files(repoA, request.Branch)
	for _, want := range []string{readme, "management-clusters/example/dex/kustomization.yaml", "management-clusters/example/dex/secret.enc.yaml", "management-clusters/example/portal/values.yaml"} {
		if _, ok := tree[want]; !ok {
			t.Errorf("%s: %s missing from the head tree", repoA, want)
		}
	}
	if got := string(f.Files(repoB, request.Branch)["clients.yaml"]); got != "client: portal" {
		t.Errorf("%s: clients.yaml = %q", repoB, got)
	}
	held := f.PullRequests()
	for i, pr := range prs {
		if pr.Repository != held[i].Repository || pr.Number != held[i].Number {
			t.Fatalf("pull request %d does not match the remote's: %+v vs %+v", i, pr, held[i].PullRequest)
		}
		if held[i].Body != actionID || held[i].Title != request.Title {
			t.Errorf("%s#%d: title %q body %q, want the caller's", pr.Repository, pr.Number, held[i].Title, held[i].Body)
		}
		if pr.Head != request.Branch || pr.Base != mainBranch || pr.HeadSHA == "" {
			t.Errorf("%s#%d: head %q base %q sha %q", pr.Repository, pr.Number, pr.Head, pr.Base, pr.HeadSHA)
		}
	}
	if prs[0].Repository != repoA || prs[1].Repository != repoB {
		t.Errorf("repositories out of name order: %s, %s", prs[0].Repository, prs[1].Repository)
	}
}

func TestOpenAgainReusesTheOpenPullRequest(t *testing.T) {
	f, request, changes := fixture(t)
	first, err := forge.Open(t.Context(), f, request, changes)
	if err != nil {
		t.Fatal(err)
	}
	second, err := forge.Open(t.Context(), f, request, changes)
	if err != nil {
		t.Fatal(err)
	}
	if len(f.PullRequests()) != 2 || second[0].Number != first[0].Number {
		t.Errorf("second run opened new pull requests: %d held", len(f.PullRequests()))
	}
	if second[0].HeadSHA == first[0].HeadSHA {
		t.Error("second run made no commit")
	}
}

func TestOpenRefusesBadInput(t *testing.T) {
	f, request, changes := fixture(t)
	ctx := t.Context()
	if _, err := forge.Open(ctx, f, forge.Request{Title: "x"}, changes); !errors.Is(err, forge.ErrInvalidRequest) {
		t.Errorf("no branch: %v", err)
	}
	if _, err := forge.Open(ctx, f, request, []forge.Change{{Location: changes[0].Location}}); !errors.Is(err, forge.ErrNoFiles) {
		t.Errorf("no files: %v", err)
	}
	other := changes[1]
	other.Location.Branch = "release"
	if _, err := forge.Open(ctx, f, request, []forge.Change{changes[0], other}); !errors.Is(err, forge.ErrConflictingBase) {
		t.Errorf("conflicting base: %v", err)
	}
	if _, err := forge.Open(ctx, f, request, []forge.Change{changes[0], changes[0]}); !errors.Is(err, forge.ErrDuplicatePath) {
		t.Errorf("duplicate path: %v", err)
	}
	if len(f.PullRequests()) != 0 {
		t.Error("a refused request reached the remote")
	}
}

func TestMergeRefusedBeforeApprovalAndBeforeGreen(t *testing.T) {
	f, request, changes := fixture(t)
	ctx := t.Context()
	prs, err := forge.Open(ctx, f, request, changes)
	if err != nil {
		t.Fatal(err)
	}
	pr := prs[0]
	f.Fail[forge.OpStatus] = errors.New("status must not be read before approval")
	if err := forge.Merge(ctx, f, pr, false); !errors.Is(err, forge.ErrNotApproved) {
		t.Errorf("before approval: %v", err)
	}
	delete(f.Fail, forge.OpStatus)
	f.SetChecks(pr, forge.ChecksPending)
	if err := forge.Merge(ctx, f, pr, true); !errors.Is(err, forge.ErrChecksPending) {
		t.Errorf("checks pending: %v", err)
	}
	f.SetChecks(pr, forge.ChecksFailure)
	if err := forge.Merge(ctx, f, pr, true); !errors.Is(err, forge.ErrChecksFailed) {
		t.Errorf("checks failed: %v", err)
	}
	if f.PullRequests()[0].Merged {
		t.Fatal("merged although refused")
	}
	f.SetChecks(pr, forge.ChecksSuccess)
	if err := forge.Merge(ctx, f, pr, true); err != nil {
		t.Fatalf("approved and green: %v", err)
	}
	if !f.PullRequests()[0].Merged {
		t.Error("not merged although approved and green")
	}
	if err := forge.Merge(ctx, f, pr, true); err != nil {
		t.Errorf("merging a merged pull request: %v", err)
	}
	if got := f.Files(repoA, mainBranch)["management-clusters/example/dex/kustomization.yaml"]; string(got) != "resources: [a]" {
		t.Error("main does not carry the merged files")
	}
}

func TestMergeRefusedWhenTheHeadMoved(t *testing.T) {
	f, request, changes := fixture(t)
	ctx := t.Context()
	prs, err := forge.Open(ctx, f, request, changes)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Commit(ctx, repoA, request.Branch, "someone else", map[string][]byte{"x": []byte("y")}); err != nil {
		t.Fatal(err)
	}
	if err := forge.Merge(ctx, f, prs[0], true); !errors.Is(err, forge.ErrHeadMoved) {
		t.Errorf("head moved: %v", err)
	}
	if f.PullRequests()[0].Merged {
		t.Error("merged a head the caller never saw")
	}
}

func TestMergeWithoutChecksHasNothingToWaitFor(t *testing.T) {
	f, request, changes := fixture(t)
	ctx := t.Context()
	prs, err := forge.Open(ctx, f, request, changes)
	if err != nil {
		t.Fatal(err)
	}
	if err := forge.Merge(ctx, f, prs[1], true); err != nil {
		t.Fatal(err)
	}
}

func TestAuthErrorFromTheRemoteIsErrAuthWithStatus(t *testing.T) {
	f, request, changes := fixture(t)
	f.Fail[forge.OpCommit] = &forge.AuthError{Op: forge.OpCommit, Status: 403}
	prs, err := forge.Open(t.Context(), f, request, changes)
	if !errors.Is(err, forge.ErrAuth) {
		t.Fatalf("want ErrAuth, got %v", err)
	}
	var auth *forge.AuthError
	if !errors.As(err, &auth) || auth.Status != 403 || auth.Op != forge.OpCommit {
		t.Errorf("auth error carries %+v", auth)
	}
	if len(prs) != 0 {
		t.Errorf("pull requests opened before the refusal: %d", len(prs))
	}
}

func TestOpenReturnsWhatLandedBeforeAnError(t *testing.T) {
	f, request, changes := fixture(t)
	changes[2].Location.Branch = "missing"
	prs, err := forge.Open(t.Context(), f, request, changes)
	if err == nil || len(prs) != 1 || prs[0].Repository != repoA {
		t.Errorf("want repoA's pull request with the error, got %v / %v", prs, err)
	}
}

// TestOpenOntoAStaleBranchBringsItUpToDate: the branch an earlier run left
// behind is behind main, which gained a directory since. The second run's
// files, composed from the current main, land on a head that carries that
// directory, in the pull request the first run opened.
func TestOpenOntoAStaleBranchBringsItUpToDate(t *testing.T) {
	f, request, changes := fixture(t)
	ctx := t.Context()
	first, err := forge.Open(ctx, f, request, changes)
	if err != nil {
		t.Fatal(err)
	}
	later := "management-clusters/example/later/values.yaml"
	if err := f.Commit(ctx, repoA, mainBranch, "later", map[string][]byte{later: []byte("later")}); err != nil {
		t.Fatal(err)
	}
	mainCommits := f.Commits(repoA, mainBranch)
	mainHead := mainCommits[len(mainCommits)-1].SHA
	dexKustomization := path(t, changes[0].Location, "kustomization.yaml")
	changes[0].Files[dexKustomization] = []byte("resources: [a, ../later]")
	second, err := forge.Open(ctx, f, request, changes)
	if err != nil {
		t.Fatal(err)
	}
	if second[0].Number != first[0].Number || second[0].HeadSHA == first[0].HeadSHA {
		t.Errorf("second run: %+v, want the first run's pull request on a new head", second[0])
	}
	tree := f.Files(repoA, request.Branch)
	if string(tree[later]) != "later" || string(tree[dexKustomization]) != "resources: [a, ../later]" {
		t.Errorf("the head lacks main's later commit or the second run's files: %q", tree)
	}
	commits := f.Commits(repoA, request.Branch)
	if len(commits) != 3 || commits[1].MergeParent != mainHead || commits[1].Message != "Merge branch 'main' into "+request.Branch || commits[2].Message != request.Title {
		t.Errorf("commits on %s: %+v, want the first commit, the merge of main, the second commit", request.Branch, commits)
	}
	if commits := f.Commits(repoB, request.Branch); len(commits) != 2 {
		t.Errorf("%s: %d commits, want two and no merge: its base did not move", repoB, len(commits))
	}
}

// TestOpenOntoAStaleBranchRefusesAConflict: main and the stale branch changed
// the same file differently. The run is refused naming the branch and its
// pull request, nothing is opened, and the branch head stays where the
// earlier run left it.
func TestOpenOntoAStaleBranchRefusesAConflict(t *testing.T) {
	f, request, changes := fixture(t)
	ctx := t.Context()
	changes[0].Files[readme] = []byte("the branch's readme")
	first, err := forge.Open(ctx, f, request, changes)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Commit(ctx, repoA, mainBranch, "someone else", map[string][]byte{readme: []byte("main's readme")}); err != nil {
		t.Fatal(err)
	}
	prs, err := forge.Open(ctx, f, request, changes)
	if !errors.Is(err, forge.ErrStaleBranch) {
		t.Fatalf("want ErrStaleBranch, got %v", err)
	}
	if !strings.Contains(err.Error(), repoA.String()+"@"+request.Branch) || !strings.Contains(err.Error(), first[0].URL) {
		t.Errorf("the error does not name the branch and its pull request: %v", err)
	}
	if strings.Contains(err.Error(), generatedContent) {
		t.Errorf("the error carries file content: %v", err)
	}
	if len(prs) != 0 {
		t.Errorf("pull requests despite the refusal: %v", prs)
	}
	if commits := f.Commits(repoA, request.Branch); len(commits) != 1 || commits[0].SHA != first[0].HeadSHA {
		t.Errorf("the stale branch moved: %+v", commits)
	}
}

// TestNoSecretValueInErrorsOrLogs: an error from any step names the operation,
// never the content; and no package under forge or commit has a way to log at all.
func TestNoSecretValueInErrorsOrLogs(t *testing.T) {
	f, request, changes := fixture(t)
	for _, op := range []string{forge.OpCreateBranch, forge.OpCommit, forge.OpOpenPullRequest} {
		f.Fail = map[string]error{op: errors.New(op + " refused")}
		_, err := forge.Open(t.Context(), f, request, changes)
		if err == nil || strings.Contains(err.Error(), generatedContent) {
			t.Errorf("%s: error carries the secret value: %v", op, err)
		}
	}
	forbidden := regexp.MustCompile(`^(Print|Println|Printf|Fprint|Fprintln|Fprintf|Stdout|Stderr)$`)
	fset := token.NewFileSet()
	scanned := 0
	err := filepath.WalkDir("..", func(name string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if e.IsDir() && name != ".." && name != "../forge" && !strings.HasPrefix(name, "../forge/") && name != "../commit" {
			return filepath.SkipDir
		}
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			return err
		}
		scanned++
		file, err := parser.ParseFile(fset, name, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		for _, imp := range file.Imports {
			switch p := strings.Trim(imp.Path.Value, `"`); p {
			case "log", "log/slog", "os", "io":
				t.Errorf("%s imports %s: the package must not log", name, p)
			}
		}
		ast.Inspect(file, func(n ast.Node) bool {
			if id, ok := n.(*ast.Ident); ok && forbidden.MatchString(id.Name) {
				t.Errorf("%s: %s at %s", name, id.Name, fset.Position(id.Pos()))
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if scanned < 4 {
		t.Fatalf("scanned %d source files, want forge and its adapters", scanned)
	}
}

// landing lands a file on the base right before the branch is cut, after
// Open read the base.
type landing struct {
	*forgetest.Remote
	file string
}

func (l *landing) CreateBranch(ctx context.Context, repo forge.Repository, branch, base string) error {
	files := map[string][]byte{l.file: []byte("landed meanwhile")}
	for p, c := range l.Files(repo, mainBranch) {
		files[p] = c
	}
	l.AddBranch(repo, mainBranch, files)
	return l.Remote.CreateBranch(ctx, repo, branch, base)
}

func TestOpenChecksTheAddedFilesOnTheCommitItCutsTheBranchFrom(t *testing.T) {
	added := "a/new.yaml"
	loc := location(t, repoA, mainBranch, "a")
	change := forge.Change{Location: loc, Files: map[string][]byte{added: []byte("new")}, Added: []string{added}}
	request := forge.Request{Branch: "agent-manager/create-new", Title: "Create new"}

	t.Run("a file the base carries with other content refuses, and no branch is left", func(t *testing.T) {
		f := forgetest.NewRemote()
		f.AddBranch(repoA, mainBranch, map[string][]byte{added: []byte("landed before")})
		_, err := forge.Open(t.Context(), f, request, []forge.Change{change})
		require.ErrorIs(t, err, forge.ErrFileExists)
		_, err = f.Head(t.Context(), repoA, request.Branch)
		require.Error(t, err, "the branch was cut")
		require.Empty(t, f.PullRequests())
	})
	t.Run("the same content on the base passes", func(t *testing.T) {
		f := forgetest.NewRemote()
		f.AddBranch(repoA, mainBranch, map[string][]byte{added: []byte("new")})
		_, err := forge.Open(t.Context(), f, request, []forge.Change{change})
		require.NoError(t, err)
	})
	t.Run("a file landing after the check is not on the branch", func(t *testing.T) {
		f := forgetest.NewRemote()
		f.AddBranch(repoA, mainBranch, nil)
		prs, err := forge.Open(t.Context(), &landing{Remote: f, file: "a/other.yaml"}, request, []forge.Change{change})
		require.NoError(t, err)
		require.Len(t, prs, 1)
		files := f.Files(repoA, request.Branch)
		require.Equal(t, []byte("new"), files[added])
		require.NotContains(t, files, "a/other.yaml", "the branch was not cut at the commit Open checked")
	})
	t.Run("an added path without content is an invalid request", func(t *testing.T) {
		f := forgetest.NewRemote()
		f.AddBranch(repoA, mainBranch, nil)
		bad := change
		bad.Added = []string{"a/elsewhere.yaml"}
		_, err := forge.Open(t.Context(), f, request, []forge.Change{bad})
		require.ErrorIs(t, err, forge.ErrInvalidRequest)
	})
}

func TestOpenPinsTheBaseCommit(t *testing.T) {
	const settingsPath = "a/settings.yaml"
	for _, addFile := range []bool{false, true} {
		t.Run(fmt.Sprint(addFile), func(t *testing.T) {
			remote := forgetest.NewRemote()
			remote.AddBranch(repoA, mainBranch, map[string][]byte{settingsPath: []byte("old")})
			baseSHA, err := remote.Head(t.Context(), repoA, mainBranch)
			require.NoError(t, err)
			remote.AddBranch(repoA, mainBranch, map[string][]byte{settingsPath: []byte("old"), "a/concurrent.yaml": []byte("concurrent")})
			change := forge.Change{Location: location(t, repoA, mainBranch, "a"), BaseSHA: baseSHA, Files: map[string][]byte{settingsPath: []byte("new")}}
			if addFile {
				change.Files["a/new.yaml"] = []byte("created")
				change.Added = []string{"a/new.yaml"}
			}
			pullRequests, err := forge.Open(t.Context(), remote, forge.Request{Branch: "pinned", Title: "Update settings"}, []forge.Change{change})
			require.NoError(t, err)
			require.Len(t, pullRequests, 1)
			require.Equal(t, mainBranch, pullRequests[0].Base)
			require.NotContains(t, remote.Files(repoA, "pinned"), "a/concurrent.yaml")
		})
	}
}

func TestOpenRefusesConflictingOrInvalidBaseCommits(t *testing.T) {
	remote := forgetest.NewRemote()
	remote.AddBranch(repoA, mainBranch, nil)
	baseSHA, err := remote.Head(t.Context(), repoA, mainBranch)
	require.NoError(t, err)
	first := forge.Change{Location: location(t, repoA, mainBranch, "a"), BaseSHA: baseSHA, Files: map[string][]byte{"a/one.yaml": []byte("one")}}
	second := forge.Change{Location: first.Location, Files: map[string][]byte{"a/two.yaml": []byte("two")}}
	request := forge.Request{Branch: "refused", Title: "Update settings"}
	_, err = forge.Open(t.Context(), remote, request, []forge.Change{first, second})
	require.ErrorIs(t, err, forge.ErrConflictingBase)
	first.BaseSHA = "main"
	_, err = forge.Open(t.Context(), remote, request, []forge.Change{first})
	require.ErrorIs(t, err, forge.ErrInvalidRequest)
	require.Empty(t, remote.PullRequests())
}

func TestAtRevisionReadsTheRevisionWhateverRefItIsGiven(t *testing.T) {
	ctx := t.Context()
	f := forgetest.NewRemote()
	f.AddBranch(repoA, mainBranch, map[string][]byte{readme: []byte("planned")})
	revision, err := f.Head(ctx, repoA, mainBranch)
	require.NoError(t, err)
	require.NoError(t, f.Commit(ctx, repoA, mainBranch, "land meanwhile", map[string][]byte{readme: []byte("landed")}))

	content, err := forge.AtRevision(f, revision).ReadFile(ctx, repoA, mainBranch, readme)
	require.NoError(t, err)
	require.Equal(t, "planned", string(content))

	content, err = f.ReadFile(ctx, repoA, mainBranch, readme)
	require.NoError(t, err)
	require.Equal(t, "landed", string(content))
}
