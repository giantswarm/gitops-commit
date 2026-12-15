package commit_test

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	clienttesting "k8s.io/client-go/testing"

	"github.com/giantswarm/gitops-commit/commit"
	"github.com/giantswarm/gitops-commit/dryrun"
	"github.com/giantswarm/gitops-commit/forge"
	"github.com/giantswarm/gitops-commit/forge/forgetest"
	"github.com/giantswarm/gitops-commit/layout"
	"github.com/giantswarm/gitops-commit/manifest"
	"github.com/giantswarm/gitops-commit/provenance"
	"github.com/giantswarm/gitops-commit/target"
)

const (
	mainBranch   = "main"
	writer       = "agent-manager"
	team         = "team"
	settings     = "settings"
	appsDir      = "apps"
	ownDir       = appsDir + "/" + writer
	settingsFile = ownDir + "/settings.yaml"
	ownKust      = ownDir + "/kustomization.yaml"
	branchPrefix = "agent-manager/update-team-settings"
	title        = "Update team/settings"
	createPrefix = "agent-manager/create-team-web"
	createTitle  = "Create team/web"
	apiVersion   = "apiVersion"
	kind         = "kind"
	mode         = "mode"
	nameKey      = "name"
)

var (
	fleet = provenance.Repository{Owner: "acme", Name: "fleet"}
	apps  = provenance.Location{Repository: fleet, Branch: mainBranch, Directory: appsDir}
	other = provenance.Location{Repository: fleet, Branch: mainBranch, Directory: "other"}
)

func configMap(name string, data map[string]any) *unstructured.Unstructured {
	obj := &unstructured.Unstructured{Object: map[string]any{apiVersion: "v1", kind: "ConfigMap"}}
	obj.SetNamespace(team)
	obj.SetName(name)
	if data != nil {
		obj.Object["data"] = data
	}
	return obj
}

func settingsYAML(value string) string {
	return "apiVersion: v1\ndata:\n  mode: " + value + "\nkind: ConfigMap\nmetadata:\n  name: settings\n  namespace: team\n"
}

func kustomization() *unstructured.Unstructured {
	ks := &unstructured.Unstructured{Object: map[string]any{apiVersion: "kustomize.toolkit.fluxcd.io/v1", kind: "Kustomization"}}
	ks.SetNamespace("flux-system")
	ks.SetName(appsDir)
	return ks
}

type resolver struct {
	objects    map[string]outcome
	namespaces map[string]outcome
}

type outcome struct {
	target target.Target
	err    error
}

func (r resolver) ForObject(_ context.Context, obj *unstructured.Unstructured) (target.Target, error) {
	o, ok := r.objects[obj.GetName()]
	if !ok {
		return target.Target{}, target.ErrNotApplied
	}
	return o.target, o.err
}

func (r resolver) ForNamespace(_ context.Context, namespace string) (target.Target, error) {
	o, ok := r.namespaces[namespace]
	if !ok {
		return target.Target{}, target.ErrNotApplied
	}
	return o.target, o.err
}

func applied() outcome {
	return outcome{target: target.Target{Location: apps, Controller: target.Controller{Object: kustomization(), Prunes: true}}}
}

func mapper() meta.RESTMapper {
	m := meta.NewDefaultRESTMapper(nil)
	m.Add(schema.GroupVersionKind{Version: "v1", Kind: "ConfigMap"}, meta.RESTScopeNamespace)
	return m
}

func cluster(refuse string) *dynamicfake.FakeDynamicClient {
	c := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme())
	answer := func(action clienttesting.Action) (bool, runtime.Object, error) {
		var name string
		switch a := action.(type) {
		case clienttesting.PatchAction:
			name = a.GetName()
		case clienttesting.DeleteAction:
			name = a.GetName()
		}
		if name == refuse {
			return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: "configmaps"}, name, nil)
		}
		return true, &unstructured.Unstructured{}, nil
	}
	c.PrependReactor("patch", "*", answer)
	c.PrependReactor("delete", "*", answer)
	return c
}

func fixture(t *testing.T, r resolver, files map[string]string) (*forgetest.Remote, *commit.Committer) {
	t.Helper()
	remote := forgetest.NewRemote()
	base := map[string][]byte{
		ownKust:      []byte("resources:\n  - settings.yaml\n"),
		settingsFile: []byte(settingsYAML("old")),
	}
	for p, c := range files {
		if c == "" {
			delete(base, p)
			continue
		}
		base[p] = []byte(c)
	}
	remote.AddBranch(fleet, mainBranch, base)
	return remote, committer(t, r, remote, cluster(""))
}

func committer(t *testing.T, r resolver, f commit.Forge, c *dynamicfake.FakeDynamicClient) *commit.Committer {
	t.Helper()
	cm, err := commit.New(commit.Config{Resolver: r, Cluster: dryrun.Checker{Client: c, Mapper: mapper(), FieldManager: writer}, Forge: f})
	require.NoError(t, err)
	return cm
}

func edit(value string) commit.Request {
	return commit.Request{
		BranchPrefix: branchPrefix,
		Title:        title,
		Parts: []commit.Part{{
			Object:    configMap(settings, nil),
			Directory: writer,
			Change:    manifest.Change{Apply: []*unstructured.Unstructured{configMap(settings, map[string]any{mode: value})}},
		}},
	}
}

func remove(name string) commit.Request {
	return commit.Request{
		BranchPrefix: branchPrefix,
		Title:        title,
		Parts: []commit.Part{{
			Object:    configMap(name, nil),
			Directory: writer,
			Change:    manifest.Change{Remove: []*unstructured.Unstructured{configMap(name, nil)}},
		}},
	}
}

func requireReason(t *testing.T, err error, reason metav1.StatusReason) commit.Error {
	t.Helper()
	var refusal *commit.Error
	require.ErrorAs(t, err, &refusal)
	require.Equal(t, reason, apierrors.ReasonForError(err), refusal.Error())
	return *refusal
}

func TestCommitOpensOnePullRequestForAnEdit(t *testing.T) {
	remote, c := fixture(t, resolver{objects: map[string]outcome{settings: applied()}}, nil)
	result, err := c.Commit(t.Context(), edit("new"))
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(result.PullRequest.Head, branchPrefix+"_"), result.PullRequest.Head)
	require.Equal(t, apps, result.Parts[0].Target.Location)
	require.Equal(t, []layout.File{{Path: ownKust, Action: layout.Unchanged}, {Path: settingsFile, Action: layout.Update, Content: []byte(settingsYAML("new"))}}, result.Parts[0].Plan.Files)
	require.Equal(t, settingsYAML("new"), string(remote.Files(fleet, result.PullRequest.Head)[settingsFile]))
	require.Len(t, remote.PullRequests(), 1)
	require.Equal(t, title, remote.PullRequests()[0].Title)
}

func TestCommitDryRunWritesNothing(t *testing.T) {
	remote, c := fixture(t, resolver{objects: map[string]outcome{settings: applied()}}, nil)
	request := edit("new")
	request.DryRun = true
	result, err := c.Commit(t.Context(), request)
	require.NoError(t, err)
	require.Zero(t, result.PullRequest)
	require.True(t, result.Parts[0].Plan.Changed())
	require.Empty(t, remote.PullRequests())
}

func TestCommitOfNoChangeOpensNothing(t *testing.T) {
	remote, c := fixture(t, resolver{objects: map[string]outcome{settings: applied()}}, nil)
	result, err := c.Commit(t.Context(), edit("old"))
	require.NoError(t, err)
	require.Zero(t, result.PullRequest)
	require.Empty(t, remote.PullRequests())
}

func TestCommitUsesTheNamedLocationOnlyWhenNothingIsFound(t *testing.T) {
	notApplied := outcome{err: target.ErrNotApplied}
	for _, tc := range []struct {
		name     string
		resolved outcome
		named    provenance.Location
		want     provenance.Location
		reason   metav1.StatusReason
	}{
		{name: "the found location when none is named", resolved: applied(), want: apps},
		{name: "the found location when the same is named", resolved: applied(), named: apps, want: apps},
		{name: "another named location than the found one conflicts", resolved: applied(), named: other, reason: commit.ReasonLocationConflict},
		{name: "the named location for an object nothing applies", resolved: notApplied, named: other, want: other},
		{name: "the named location for an object whose controller is gone", resolved: outcome{err: target.ErrControllerNotFound}, named: other, want: other},
		{name: "the named location for a namespace a Kustomization moves", resolved: outcome{err: target.ErrTargetNamespace}, named: other, want: other},
		{name: "no named location for an object nothing applies", resolved: notApplied, reason: commit.ReasonNotGitOpsApplied},
		{name: "an unconfirmed object is refused even with a named location", resolved: outcome{err: target.ErrUnconfirmed}, named: other, reason: commit.ReasonNotGitOpsApplied},
		{name: "a rendered object is refused even with a named location", resolved: outcome{err: target.ErrRendered}, named: other, reason: commit.ReasonNotGitOpsApplied},
		{name: "a namespace that several Kustomizations apply into is refused even with a named location", resolved: outcome{err: target.ErrAmbiguous}, named: other, reason: commit.ReasonLocationConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, c := fixture(t, resolver{objects: map[string]outcome{settings: tc.resolved}}, map[string]string{"other/" + writer + "/settings.yaml": settingsYAML("old")})
			request := edit("new")
			request.Parts[0].Location = tc.named
			request.DryRun = true
			result, err := c.Commit(t.Context(), request)
			if tc.reason != "" {
				requireReason(t, err, tc.reason)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.want, result.Parts[0].Target.Location)
			require.Equal(t, tc.want == apps, result.Parts[0].Target.Controller.Object != nil)
		})
	}
}

func TestCommitNewObjectsGoWhereTheirNamespaceIsApplied(t *testing.T) {
	remote, c := fixture(t, resolver{namespaces: map[string]outcome{team: applied()}}, nil)
	result, err := c.Commit(t.Context(), commit.Request{BranchPrefix: createPrefix, Title: createTitle, Parts: []commit.Part{{
		Namespace: team,
		Directory: writer,
		Change:    manifest.Change{Apply: []*unstructured.Unstructured{configMap("web", map[string]any{mode: "on"})}},
	}}})
	require.NoError(t, err)
	require.Contains(t, remote.Files(fleet, result.PullRequest.Head), ownDir+"/web.yaml")
}

func TestCommitChecksWhatATargetNamespaceChanges(t *testing.T) {
	binding := func(subjectNamespace string) *unstructured.Unstructured {
		obj := &unstructured.Unstructured{Object: map[string]any{apiVersion: rbacv1.SchemeGroupVersion.String(), kind: "RoleBinding", "roleRef": map[string]any{"apiGroup": rbacv1.GroupName, kind: "Role", nameKey: "reader"}}}
		obj.SetNamespace(team)
		obj.SetName("reader")
		obj.Object["subjects"] = []any{map[string]any{kind: "ServiceAccount", nameKey: "default", "namespace": subjectNamespace}}
		return obj
	}
	// create adds obj to namespace team.
	create := func(obj *unstructured.Unstructured) commit.Request {
		return commit.Request{BranchPrefix: createPrefix, Title: createTitle, Parts: []commit.Part{{
			Namespace: team,
			Directory: writer,
			Change:    manifest.Change{Apply: []*unstructured.Unstructured{obj}},
		}}}
	}
	elsewhere := configMap("web", nil)
	elsewhere.SetNamespace("elsewhere")
	for _, tc := range []struct {
		name   string
		object *unstructured.Unstructured
	}{
		{name: "an object of another namespace", object: elsewhere},
		{name: "a binding subject named default of another namespace", object: binding("elsewhere")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resolved := applied()
			resolved.target.Controller.TargetNamespace = team
			remote, c := fixture(t, resolver{namespaces: map[string]outcome{team: resolved}}, nil)
			_, err := c.Commit(t.Context(), create(tc.object))
			requireReason(t, err, metav1.StatusReasonInvalid)
			require.Empty(t, remote.PullRequests())
		})
	}
	t.Run("an object of the target namespace", func(t *testing.T) {
		resolved := applied()
		resolved.target.Controller.TargetNamespace = team
		remote, c := fixture(t, resolver{namespaces: map[string]outcome{team: resolved}}, nil)
		result, err := c.Commit(t.Context(), create(configMap("web", map[string]any{mode: "on"})))
		require.NoError(t, err)
		require.Contains(t, remote.Files(fleet, result.PullRequest.Head), ownDir+"/web.yaml")
	})
}

func TestCommitRefusesAnUnreadableRepositoryEvenOnADryRun(t *testing.T) {
	remote, c := fixture(t, resolver{objects: map[string]outcome{settings: applied()}}, nil)
	remote.UnreadableRepositories = []forge.Repository{fleet}
	request := edit("new")
	request.DryRun = true
	_, err := c.Commit(t.Context(), request)
	refusal := requireReason(t, err, commit.ReasonRepositoryUnreadable)
	require.EqualValues(t, http.StatusPreconditionFailed, refusal.Status().Code)
}

func TestCommitPreservesRepositoryReadFailures(t *testing.T) {
	remote, committer := fixture(t, resolver{objects: map[string]outcome{settings: applied()}}, nil)
	readErr := errors.New("repository read unavailable")
	remote.Fail[forge.OpReadRepository] = readErr
	_, err := committer.Commit(t.Context(), edit("new"))
	require.ErrorIs(t, err, readErr)
	var refusal *commit.Error
	require.False(t, errors.As(err, &refusal))
	require.Empty(t, remote.PullRequests())
}

func TestCommitPassesOnTheClustersRefusal(t *testing.T) {
	remote := forgetest.NewRemote()
	remote.AddBranch(fleet, mainBranch, nil)
	c := committer(t, resolver{objects: map[string]outcome{settings: applied()}}, remote, cluster(settings))
	_, err := c.Commit(t.Context(), edit("new"))
	requireReason(t, err, metav1.StatusReasonForbidden)
	require.True(t, apierrors.IsForbidden(err))
	require.Empty(t, remote.PullRequests())
}

func TestCommitRefusesAnEditOfAnObjectAppliedFromAnotherFile(t *testing.T) {
	gone := map[string]string{settingsFile: "", ownKust: ""}
	_, c := fixture(t, resolver{objects: map[string]outcome{settings: applied()}}, gone)
	_, err := c.Commit(t.Context(), edit("new"))
	requireReason(t, err, commit.ReasonObjectFileMismatch)

	remote, c := fixture(t, resolver{}, gone)
	request := edit("new")
	request.Parts[0].Location = apps
	result, err := c.Commit(t.Context(), request)
	require.NoError(t, err, "an object nothing applies gets a new file at the named location")
	require.Contains(t, remote.Files(fleet, result.PullRequest.Head), settingsFile)
}

func TestCommitRefusesARemovalOfAFileThatIsNotThere(t *testing.T) {
	for _, tc := range []struct {
		name     string
		resolved outcome
		reason   metav1.StatusReason
	}{
		{name: "an object applied from another file", resolved: applied(), reason: commit.ReasonObjectFileMismatch},
		{name: "an object its controller keeps", resolved: outcome{err: target.ErrNotPruned}, reason: commit.ReasonKeptByController},
		{name: "an object written on the cluster", resolved: outcome{err: target.ErrNotApplied}, reason: commit.ReasonNotGitOpsApplied},
	} {
		t.Run(tc.name, func(t *testing.T) {
			remote, c := fixture(t, resolver{objects: map[string]outcome{settings: applied(), "orphan": tc.resolved}}, nil)
			request := remove("orphan")
			request.Parts[0].Object = configMap(settings, nil)
			_, err := c.Commit(t.Context(), request)
			requireReason(t, err, tc.reason)
			require.Empty(t, remote.PullRequests())
		})
	}
}

func TestCommitRefusesAFileThatHoldsMoreThanTheObject(t *testing.T) {
	shared := map[string]string{settingsFile: settingsYAML("old") + "---\napiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: neighbour\n  namespace: team\n"}
	for name, request := range map[string]commit.Request{"an edit": edit("new"), "a removal": remove(settings)} {
		t.Run(name, func(t *testing.T) {
			remote, c := fixture(t, resolver{objects: map[string]outcome{settings: applied()}}, shared)
			_, err := c.Commit(t.Context(), request)
			requireReason(t, err, commit.ReasonObjectFileMismatch)
			require.ErrorIs(t, err, layout.ErrObjectFileMismatch)
			require.Empty(t, remote.PullRequests())
		})
	}
}

func TestCommitRefusesAnUnresolvedFileIdentity(t *testing.T) {
	for name, request := range map[string]commit.Request{"edit": edit("new"), "removal": remove(settings)} {
		t.Run(name, func(t *testing.T) {
			remote, committer := fixture(t, resolver{objects: map[string]outcome{settings: applied()}}, map[string]string{
				settingsFile: "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: ${OTHER_NAME}\n  namespace: team\n",
			})
			_, err := committer.Commit(t.Context(), request)
			requireReason(t, err, commit.ReasonObjectFileMismatch)
			require.ErrorIs(t, err, layout.ErrObjectFileMismatch)
			require.Empty(t, remote.PullRequests())
		})
	}
}

func TestCommitRemovesAnObjectsFile(t *testing.T) {
	remote, c := fixture(t, resolver{objects: map[string]outcome{settings: applied()}}, nil)
	result, err := c.Commit(t.Context(), remove(settings))
	require.NoError(t, err)
	require.NotContains(t, remote.Files(fleet, result.PullRequest.Head), settingsFile)
}

func TestCommitPartsShareOneBase(t *testing.T) {
	elsewhere := outcome{target: target.Target{Location: provenance.Location{Repository: fleet, Branch: "staging", Directory: appsDir}}}
	_, c := fixture(t, resolver{objects: map[string]outcome{settings: applied(), "web": elsewhere}}, nil)
	request := edit("new")
	request.Parts = append(request.Parts, commit.Part{Object: configMap("web", nil), Directory: writer})
	_, err := c.Commit(t.Context(), request)
	requireReason(t, err, commit.ReasonLocationConflict)
}

func TestCommitRefusesAPathTwoPartsChange(t *testing.T) {
	_, c := fixture(t, resolver{objects: map[string]outcome{settings: applied()}}, nil)
	request := edit("new")
	request.Parts = append(request.Parts, remove(settings).Parts...)
	_, err := c.Commit(t.Context(), request)
	requireReason(t, err, metav1.StatusReasonInvalid)

}

func TestCommitCreateRefusesAnExistingFile(t *testing.T) {
	for _, value := range []string{"old", "new"} {
		t.Run(value, func(t *testing.T) {
			remote, committer := fixture(t, resolver{namespaces: map[string]outcome{team: applied()}}, nil)
			request := edit(value)
			request.Parts[0].Object = nil
			request.Parts[0].Namespace = team
			for _, preview := range []bool{true, false} {
				request.DryRun = preview
				_, err := committer.Commit(t.Context(), request)
				requireReason(t, err, metav1.StatusReasonAlreadyExists)
				require.ErrorIs(t, err, forge.ErrFileExists)
			}
			require.Empty(t, remote.PullRequests())
			require.Equal(t, settingsYAML("old"), string(remote.Files(fleet, mainBranch)[settingsFile]))
		})
	}
}

func TestCommitChecksForPullRequestsWithTheSameBranchPrefix(t *testing.T) {
	remote, c := fixture(t, resolver{objects: map[string]outcome{settings: applied()}}, nil)
	first, err := c.Commit(t.Context(), edit("new"))
	require.NoError(t, err)
	_, err = c.Commit(t.Context(), edit("newer"))
	refusal := requireReason(t, err, commit.ReasonPullRequestOpen)
	require.Equal(t, first.PullRequest.Number, refusal.PullRequest.Number)
	require.Len(t, remote.PullRequests(), 1)
}

// racing opens another pull request for the object between OpenOne's first
// lookup and its own, which is then the younger one.
type racing struct {
	*forgetest.Remote
	lookups int
}

func (r *racing) FindPullRequestsByPrefix(ctx context.Context, repo forge.Repository, prefix string) ([]forge.PullRequest, error) {
	found, err := r.Remote.FindPullRequestsByPrefix(ctx, repo, prefix)
	r.lookups++
	if r.lookups == 1 {
		if err := r.CreateBranch(ctx, repo, prefix+"other", mainBranch); err != nil {
			return nil, err
		}
		if _, err := r.OpenPullRequest(ctx, repo, prefix+"other", mainBranch, title, ""); err != nil {
			return nil, err
		}
	}
	return found, err
}

func TestCommitClosesItsPullRequestWhenAnotherOpenedMeanwhile(t *testing.T) {
	remote, _ := fixture(t, resolver{}, nil)
	c := committer(t, resolver{objects: map[string]outcome{settings: applied()}}, &racing{Remote: remote}, cluster(""))
	result, err := c.Commit(t.Context(), edit("new"))
	refusal := requireReason(t, err, commit.ReasonPullRequestClosed)
	require.Equal(t, 1, refusal.PullRequest.Number)
	require.Equal(t, 2, result.PullRequest.Number)
	require.True(t, remote.PullRequests()[1].Closed)
}

func TestCommitReportsFailedPullRequestClosure(t *testing.T) {
	remote, _ := fixture(t, resolver{}, nil)
	closeErr := errors.New("close unavailable")
	remote.Fail[forge.OpClose] = closeErr
	committer := committer(t, resolver{objects: map[string]outcome{settings: applied()}}, &racing{Remote: remote}, cluster(""))
	result, err := committer.Commit(t.Context(), edit("new"))
	refusal := requireReason(t, err, commit.ReasonPullRequestCloseFailed)
	require.Equal(t, 1, refusal.PullRequest.Number)
	require.Equal(t, 2, result.PullRequest.Number)
	require.False(t, remote.PullRequests()[1].Closed)
	require.Contains(t, refusal.Error(), "could not be confirmed closed")
	var conflict *forge.PullRequestConflictError
	require.ErrorAs(t, err, &conflict)
	require.ErrorIs(t, conflict.CleanupErr, closeErr)
}

// landing adds a file to the base after the Committer planned, before
// OpenOne reads the base, and counts the branches cut.
type landing struct {
	*forgetest.Remote
	file    string
	cuts    int
	content []byte
	base    string
}

func (l *landing) FindPullRequestsByPrefix(ctx context.Context, repo forge.Repository, prefix string) ([]forge.PullRequest, error) {
	files := l.Files(repo, mainBranch)
	content := l.content
	if content == nil {
		content = []byte("landed meanwhile\n")
	}
	files[l.file] = content
	l.AddBranch(repo, mainBranch, files)
	return l.Remote.FindPullRequestsByPrefix(ctx, repo, prefix)
}

func (l *landing) CreateBranch(ctx context.Context, repo forge.Repository, branch, base string) error {
	l.cuts++
	l.base = base
	return l.Remote.CreateBranch(ctx, repo, branch, base)
}

func TestCommitKeepsConcurrentBaseChangesOutOfItsBranch(t *testing.T) {
	remote, _ := fixture(t, resolver{}, nil)
	baseSHA, err := remote.Head(t.Context(), fleet, mainBranch)
	require.NoError(t, err)
	concurrent := []byte(settingsYAML("old") + "---\napiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: neighbour\n  namespace: team\n")
	host := &landing{Remote: remote, file: settingsFile, content: concurrent}
	committer := committer(t, resolver{objects: map[string]outcome{settings: applied()}}, host, cluster(""))
	result, err := committer.Commit(t.Context(), edit("new"))
	require.NoError(t, err)
	require.Equal(t, baseSHA, host.base)
	require.Equal(t, mainBranch, result.PullRequest.Base)
	require.Equal(t, concurrent, remote.Files(fleet, mainBranch)[settingsFile])
	require.Equal(t, settingsYAML("new"), string(remote.Files(fleet, result.PullRequest.Head)[settingsFile]))
}

func TestCommitRefusesAFileThatLandedAfterThePlan(t *testing.T) {
	remote, _ := fixture(t, resolver{}, nil)
	host := &landing{Remote: remote, file: ownDir + "/web.yaml"}
	c := committer(t, resolver{namespaces: map[string]outcome{team: applied()}}, host, cluster(""))
	_, err := c.Commit(t.Context(), commit.Request{BranchPrefix: createPrefix, Title: createTitle, Parts: []commit.Part{{
		Namespace: team,
		Directory: writer,
		Change:    manifest.Change{Apply: []*unstructured.Unstructured{configMap("web", map[string]any{mode: "on"})}},
	}}})
	requireReason(t, err, metav1.StatusReasonAlreadyExists)
	require.ErrorIs(t, err, forge.ErrFileExists)
	require.Zero(t, host.cuts, "a branch was cut")
	require.Empty(t, remote.PullRequests())
}

func TestCommitMapsTheGitHostsRefusals(t *testing.T) {
	for _, tc := range []struct {
		name   string
		op     string
		status int
		reason metav1.StatusReason
		write  bool
	}{
		{name: "a refused token", op: forge.OpReadFile, status: http.StatusUnauthorized, reason: metav1.StatusReasonUnauthorized},
		{name: "a refused read", op: forge.OpReadFile, status: http.StatusForbidden, reason: metav1.StatusReasonForbidden},
		{name: "a refused write", op: forge.OpCreateBranch, status: http.StatusForbidden, reason: metav1.StatusReasonForbidden, write: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			remote, c := fixture(t, resolver{objects: map[string]outcome{settings: applied()}}, nil)
			remote.Fail[tc.op] = &forge.AuthError{Op: tc.op, Status: tc.status}
			_, err := c.Commit(t.Context(), edit("new"))
			refusal := requireReason(t, err, tc.reason)
			require.EqualValues(t, tc.status, refusal.Status().Code)
			var auth *forge.AuthError
			require.ErrorAs(t, err, &auth)
			require.Equal(t, tc.write, auth.Write())
		})
	}
}

func TestCommitRefusesAnIncompleteRequest(t *testing.T) {
	_, c := fixture(t, resolver{objects: map[string]outcome{settings: applied()}}, nil)
	for name, change := range map[string]func(*commit.Request){
		"no part":                     func(r *commit.Request) { r.Parts = nil },
		"no title":                    func(r *commit.Request) { r.Title = "" },
		"a branch with an underscore": func(r *commit.Request) { r.BranchPrefix = "agent_manager" },
		"an object and a namespace":   func(r *commit.Request) { r.Parts[0].Namespace = team },
		"a location that leaves the repository": func(r *commit.Request) {
			r.Parts[0].Location = provenance.Location{Repository: fleet, Branch: mainBranch, Directory: "../x"}
		},
	} {
		t.Run(name, func(t *testing.T) {
			request := edit("new")
			change(&request)
			_, err := c.Commit(t.Context(), request)
			requireReason(t, err, metav1.StatusReasonInvalid)
		})
	}
}

func secret(name string) *unstructured.Unstructured {
	obj := &unstructured.Unstructured{Object: map[string]any{apiVersion: "v1", kind: "Secret"}}
	obj.SetNamespace(team)
	obj.SetName(name)
	return obj
}

func TestCommitRefusesSecrets(t *testing.T) {
	for name, change := range map[string]func(*commit.Request){
		"an applied Secret": func(r *commit.Request) {
			r.Parts[0].Change.Apply = []*unstructured.Unstructured{secret(settings)}
		},
		"an applied Secret beside another object": func(r *commit.Request) {
			r.Parts[0].Change.Apply = append(r.Parts[0].Change.Apply, secret("other"))
		},
		"a removed Secret": func(r *commit.Request) {
			r.Parts[0].Change = manifest.Change{Remove: []*unstructured.Unstructured{secret(settings)}}
		},
	} {
		t.Run(name, func(t *testing.T) {
			remote, c := fixture(t, resolver{objects: map[string]outcome{settings: applied()}}, nil)
			request := edit("new")
			change(&request)
			_, err := c.Commit(t.Context(), request)
			requireReason(t, err, metav1.StatusReasonInvalid)
			require.Empty(t, remote.PullRequests())
		})
	}
}

func TestCommitRefusesKustomizeTransformations(t *testing.T) {
	for _, file := range []string{"apps/kustomization.yaml", ownKust} {
		for _, transformation := range []string{"namePrefix: prod-\n", "namespace: other\n", "commonLabels: {authorization: privileged}\n", "components: [../component]\n"} {
			t.Run(file+transformation, func(t *testing.T) {
				remote, committer := fixture(t, resolver{objects: map[string]outcome{settings: applied()}}, map[string]string{
					file: transformation + "resources: [settings.yaml]\n",
				})
				_, err := committer.Commit(t.Context(), edit("new"))
				requireReason(t, err, metav1.StatusReasonInvalid)
				require.ErrorIs(t, err, layout.ErrUnsupportedKustomization)
				require.Empty(t, remote.PullRequests())
			})
		}
	}
}

func TestCommitRefusesControllerTransformations(t *testing.T) {
	resolved := applied()
	resolved.target.Controller.Transforms = true
	remote, committer := fixture(t, resolver{objects: map[string]outcome{settings: resolved}}, nil)
	_, err := committer.Commit(t.Context(), edit("new"))
	requireReason(t, err, metav1.StatusReasonInvalid)
	require.Empty(t, remote.PullRequests())
}
