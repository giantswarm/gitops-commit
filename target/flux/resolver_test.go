package flux_test

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/giantswarm/gitops-commit/provenance"
	"github.com/giantswarm/gitops-commit/target"
	"github.com/giantswarm/gitops-commit/target/flux"
)

const (
	branchKey  = "branch"
	branch     = "main"
	agentsName = "agents"
	fluxNS     = "flux-system"
	kindKey    = "kind"
	nameKey    = "name"
	remoteName = "remote"
	orgA       = "org-a"
	remoteOCI  = "remote-oci"
	teamA      = "team-a"
	// listedID is the inventory id of ConfigMap team-a/listed.
	listedID = "team-a_listed__ConfigMap"
	// workloadKubeconfig is the kubeconfig Secret through which Flux applies
	// to the workload cluster.
	workloadKubeconfig = "workload-kubeconfig"
)

func fluxLabels(namespace, name string) map[string]any {
	return map[string]any{
		flux.LabelName:      name,
		flux.LabelNamespace: namespace,
	}
}

func object(apiVersion, kind, namespace, name string, labels map[string]any) *unstructured.Unstructured {
	meta := map[string]any{nameKey: name}
	if namespace != "" {
		meta["namespace"] = namespace
	}
	if labels != nil {
		meta["labels"] = labels
	}
	return &unstructured.Unstructured{Object: map[string]any{"apiVersion": apiVersion, kindKey: kind, "metadata": meta}}
}

// kustomization is a Kustomization building ./path from the GitRepository
// repo next to it, with the inventory ids (nil: none recorded).
func kustomization(namespace, name, repo, path string, inventory []string) *unstructured.Unstructured {
	ks := object("kustomize.toolkit.fluxcd.io/v1", "Kustomization", namespace, name, nil)
	ks.Object["spec"] = map[string]any{
		"path":      path,
		"prune":     true,
		"sourceRef": map[string]any{kindKey: "GitRepository", nameKey: repo},
	}
	if inventory != nil {
		entries := []any{}
		for _, id := range inventory {
			entries = append(entries, map[string]any{"id": id, "v": "v1"})
		}
		ks.Object["status"] = map[string]any{"inventory": map[string]any{"entries": entries}}
	}
	return ks
}

// applyThrough makes the Kustomization ks apply to another cluster with
// spec.kubeConfig set to kubeConfig.
func applyThrough(ks *unstructured.Unstructured, kubeConfig map[string]any) *unstructured.Unstructured {
	ks.Object["spec"].(map[string]any)["kubeConfig"] = kubeConfig
	return ks
}

// secretRef is a spec.kubeConfig that names the kubeconfig Secret secret.
func secretRef(secret string) map[string]any {
	return map[string]any{"secretRef": map[string]any{nameKey: secret}}
}

func gitRepository(namespace, name, url string, ref map[string]any) *unstructured.Unstructured {
	repo := object("source.toolkit.fluxcd.io/v1", "GitRepository", namespace, name, nil)
	repo.Object["spec"] = map[string]any{"url": url, "ref": ref}
	return repo
}

func client(objs ...runtime.Object) *dynamicfake.FakeDynamicClient {
	return dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		flux.KustomizationGVR:                   "KustomizationList",
		flux.GitRepositoryGVR:                   "GitRepositoryList",
		{Version: "v1", Resource: "namespaces"}: "NamespaceList",
	}, objs...)
}

// The cluster Flux runs on, in every case: Kustomization flux-system/agents
// builds ./agents from giantswarm/agents and lists ConfigMap team-a/listed and
// the Namespace team-a and ClusterRole team:reader; flux-system/other builds
// ./other from giantswarm/other.
//
// The Kustomizations that apply to another cluster: flux-system/remote builds
// ./remote from giantswarm/agents through the Secret
// flux-system/workload-kubeconfig and lists the same ConfigMap and Namespace
// there; flux-system/remote-oci applies through that Secret from an
// OCIRepository; flux-system/third through another Secret, tenant/remote
// through a Secret of the same name in another namespace and
// flux-system/identity through a ConfigMap, each listing the same ConfigMap.
func cluster(extra ...runtime.Object) *dynamicfake.FakeDynamicClient {
	listed := listedID
	oci := applyThrough(kustomization(fluxNS, remoteOCI, "oci", "./oci", []string{"team-a_oci__ConfigMap"}), secretRef(workloadKubeconfig))
	oci.Object["spec"].(map[string]any)["sourceRef"] = map[string]any{kindKey: "OCIRepository", nameKey: "oci"}
	objs := []runtime.Object{
		kustomization(fluxNS, agentsName, agentsName, "./agents", []string{listed, "_team-a__Namespace", "_team__reader_rbac.authorization.k8s.io_ClusterRole"}),
		gitRepository(fluxNS, agentsName, "https://github.com/giantswarm/agents", map[string]any{branchKey: branch}),
		kustomization(fluxNS, "other", "other", "./other", []string{"other_x__ConfigMap"}),
		gitRepository(fluxNS, "other", "ssh://git@github.com/giantswarm/other.git", map[string]any{branchKey: branch}),
		kustomization(fluxNS, "fresh", agentsName, "./fresh", nil),
		keeper(),
		kustomization(fluxNS, "pinned", "pinned", "./pinned", []string{"team-a_pinned__ConfigMap"}),
		gitRepository(fluxNS, "pinned", "https://github.com/giantswarm/pinned", map[string]any{branchKey: branch, "commit": "0123456789abcdef0123456789abcdef01234567"}),
		applyThrough(kustomization(fluxNS, remoteName, agentsName, "./remote", []string{listed, "_team-a__Namespace"}), secretRef(workloadKubeconfig)),
		applyThrough(kustomization(fluxNS, "remote-fresh", agentsName, "./remote-fresh", nil), secretRef(workloadKubeconfig)),
		oci,
		applyThrough(kustomization(fluxNS, "third", agentsName, "./third", []string{listed}), secretRef("third-kubeconfig")),
		applyThrough(kustomization("tenant", remoteName, agentsName, "./tenant", []string{listed}), secretRef(workloadKubeconfig)),
		applyThrough(kustomization(fluxNS, "identity", agentsName, "./identity", []string{listed}), map[string]any{"configMapRef": map[string]any{nameKey: "workload-identity"}}),
	}
	return client(append(objs, extra...)...)
}

// keeper is Kustomization flux-system/keeper, which does not prune and lists
// nothing but ConfigMap team-a/kept.
func keeper() *unstructured.Unstructured {
	ks := kustomization(fluxNS, "keeper", agentsName, "./keeper", []string{"team-a_kept__ConfigMap"})
	ks.Object["spec"].(map[string]any)["prune"] = false
	return ks
}

// workload is the cluster flux-system/remote applies to: it holds the
// Namespace team-a, labelled as applied by that Kustomization, the unlabelled
// Namespaces org-a and org-r, and no Flux object, so a Kustomization or
// GitRepository read there is not found.
func workload() *dynamicfake.FakeDynamicClient {
	return client(
		object("v1", "Namespace", "", teamA, fluxLabels(fluxNS, remoteName)),
		object("v1", "Namespace", "", orgA, nil),
		object("v1", "Namespace", "", "org-r", nil),
	)
}

// resolver is NewResolver on c, or NewRemoteResolver on c and the workload cluster
// through kubeConfig when it is set.
func resolver(c *dynamicfake.FakeDynamicClient, kubeConfig *types.NamespacedName, opts ...flux.Option) *flux.Resolver {
	if kubeConfig == nil {
		return flux.NewResolver(c, opts...)
	}
	return flux.NewRemoteResolver(c, workload(), *kubeConfig, opts...)
}

// checkErr fails t unless err is want. An ErrNotApplied wanted must not be an
// ErrUnconfirmed, which a caller reads as "Flux may still apply it".
func checkErr(t *testing.T, err, want error) {
	t.Helper()
	if !errors.Is(err, want) {
		t.Fatalf("err = %v, want %v", err, want)
	}
	if want == target.ErrNotApplied && (errors.Is(err, target.ErrUnconfirmed) || errors.Is(err, target.ErrNotPruned) || errors.Is(err, target.ErrRendered)) {
		t.Fatalf("err = %v, want an ErrNotApplied that is no ErrUnconfirmed, ErrNotPruned or ErrRendered", err)
	}
	if want == target.ErrUnconfirmed && errors.Is(err, target.ErrControllerNotFound) {
		t.Fatalf("err = %v, want an ErrUnconfirmed that is no ErrControllerNotFound", err)
	}
}

func TestFluxForObject(t *testing.T) {
	agents := provenance.Location{Repository: provenance.Repository{Owner: "giantswarm", Name: agentsName}, Branch: branch, Directory: agentsName}
	remote := provenance.Location{Repository: provenance.Repository{Owner: "giantswarm", Name: agentsName}, Branch: branch, Directory: remoteName}
	workloadSecret := &types.NamespacedName{Namespace: fluxNS, Name: workloadKubeconfig}
	for _, tc := range []struct {
		name string
		// kubeConfig, when set, makes the resolver NewRemoteResolver for the
		// cluster that Secret names.
		kubeConfig *types.NamespacedName
		obj        *unstructured.Unstructured
		want       provenance.Location
		// wantKustomization is the Kustomization of the target; agents
		// when empty.
		wantKustomization string
		wantErr           error
	}{
		{
			name: "an object its Kustomization lists has that Kustomization's target",
			obj:  object("v1", "ConfigMap", teamA, "listed", fluxLabels(fluxNS, agentsName)),
			want: agents,
		},
		{
			name:    "labels naming a Kustomization that does not list the object are forged",
			obj:     object("v1", "ConfigMap", teamA, "listed", fluxLabels(fluxNS, "other")),
			wantErr: target.ErrNotApplied,
		},
		{
			name:    "an object missing from its Kustomization's inventory is not applied",
			obj:     object("v1", "ConfigMap", teamA, "left", fluxLabels(fluxNS, agentsName)),
			wantErr: target.ErrNotApplied,
		},
		{
			name:    "the same name in another group is another object",
			obj:     object("example.com/v1", "ConfigMap", teamA, "listed", fluxLabels(fluxNS, agentsName)),
			wantErr: target.ErrNotApplied,
		},
		{
			name:    "an object without Flux labels is not applied",
			obj:     object("v1", "ConfigMap", teamA, "listed", nil),
			wantErr: target.ErrNotApplied,
		},
		{
			name:    "labels naming a Kustomization that does not exist name a controller that is gone",
			obj:     object("v1", "ConfigMap", teamA, "listed", fluxLabels(fluxNS, "gone")),
			wantErr: target.ErrControllerNotFound,
		},
		{
			name:    "an object a Kustomization that does not prune no longer lists is kept",
			obj:     object("v1", "ConfigMap", teamA, "left", fluxLabels(fluxNS, "keeper")),
			wantErr: target.ErrNotPruned,
		},
		{
			name: "an object that opts out of pruning is kept when its Kustomization no longer lists it",
			obj: func() *unstructured.Unstructured {
				obj := object("v1", "ConfigMap", teamA, "left", fluxLabels(fluxNS, agentsName))
				obj.SetAnnotations(map[string]string{"kustomize.toolkit.fluxcd.io/prune": "disabled"})
				return obj
			}(),
			wantErr: target.ErrNotPruned,
		},
		{
			name:    "an object a HelmRelease renders has no file of its own",
			obj:     object("v1", "ConfigMap", teamA, "chart", map[string]any{flux.LabelHelmReleaseName: "web", flux.LabelHelmReleaseNamespace: teamA}),
			wantErr: target.ErrRendered,
		},
		{
			name:    "a Kustomization with no recorded inventory leaves the labels unconfirmed",
			obj:     object("v1", "ConfigMap", teamA, "listed", fluxLabels(fluxNS, "fresh")),
			wantErr: target.ErrUnconfirmed,
		},
		{
			name:    "a Kustomization that applies to another cluster does not apply the object here",
			obj:     object("v1", "ConfigMap", teamA, "listed", fluxLabels(fluxNS, remoteName)),
			wantErr: target.ErrNotApplied,
		},
		{
			name:    "a Kustomization that applies to another cluster through a ConfigMap does not apply the object here",
			obj:     object("v1", "ConfigMap", teamA, "listed", fluxLabels(fluxNS, "identity")),
			wantErr: target.ErrNotApplied,
		},
		{
			name: "an RBAC name with a colon matches Flux's transcoded inventory id",
			obj:  object("rbac.authorization.k8s.io/v1", "ClusterRole", "", "team:reader", fluxLabels(fluxNS, agentsName)),
			want: agents,
		},
		{
			name:    "an RBAC name that reads like a transcoded colon is unconfirmed",
			obj:     object("rbac.authorization.k8s.io/v1", "ClusterRole", "", "team__reader", fluxLabels(fluxNS, agentsName)),
			wantErr: target.ErrUnconfirmed,
		},
		{
			name:    "a GitRepository pinned to a commit on its branch cannot receive a commit",
			obj:     object("v1", "ConfigMap", teamA, "pinned", fluxLabels(fluxNS, "pinned")),
			wantErr: flux.ErrNotBranch,
		},
		{
			name:              "on another cluster, an object the Kustomization applying through the Secret lists has its target",
			kubeConfig:        workloadSecret,
			obj:               object("v1", "ConfigMap", teamA, "listed", fluxLabels(fluxNS, remoteName)),
			want:              remote,
			wantKustomization: remoteName,
		},
		{
			name:       "on another cluster, labels naming a Kustomization through the Secret that does not list the object are forged",
			kubeConfig: workloadSecret,
			obj:        object("v1", "ConfigMap", teamA, "listed", fluxLabels(fluxNS, remoteOCI)),
			wantErr:    target.ErrNotApplied,
		},
		{
			name:       "on another cluster, an object missing from the inventory is not applied",
			kubeConfig: workloadSecret,
			obj:        object("v1", "ConfigMap", teamA, "left", fluxLabels(fluxNS, remoteName)),
			wantErr:    target.ErrNotApplied,
		},
		{
			name:       "on another cluster, a Kustomization that applies to its own cluster does not apply the object",
			kubeConfig: workloadSecret,
			obj:        object("v1", "ConfigMap", teamA, "listed", fluxLabels(fluxNS, agentsName)),
			wantErr:    target.ErrNotApplied,
		},
		{
			name:       "on another cluster, a Kustomization that applies through another Secret does not apply the object",
			kubeConfig: workloadSecret,
			obj:        object("v1", "ConfigMap", teamA, "listed", fluxLabels(fluxNS, "third")),
			wantErr:    target.ErrNotApplied,
		},
		{
			name:       "on another cluster, a Secret of the same name in another namespace is another Secret",
			kubeConfig: workloadSecret,
			obj:        object("v1", "ConfigMap", teamA, "listed", fluxLabels("tenant", remoteName)),
			wantErr:    target.ErrNotApplied,
		},
		{
			name:       "a kubeconfig Secret without a name matches no Kustomization, not one without spec.kubeConfig",
			kubeConfig: &types.NamespacedName{Namespace: fluxNS},
			obj:        object("v1", "ConfigMap", teamA, "listed", fluxLabels(fluxNS, agentsName)),
			wantErr:    target.ErrNotApplied,
		},
		{
			name:       "on another cluster, a Kustomization with no recorded inventory leaves the labels unconfirmed",
			kubeConfig: workloadSecret,
			obj:        object("v1", "ConfigMap", teamA, "listed", fluxLabels(fluxNS, "remote-fresh")),
			wantErr:    target.ErrUnconfirmed,
		},
		{
			name:       "on another cluster, labels naming a Kustomization that does not exist name a controller that is gone",
			kubeConfig: workloadSecret,
			obj:        object("v1", "ConfigMap", teamA, "listed", fluxLabels(fluxNS, "gone")),
			wantErr:    target.ErrControllerNotFound,
		},
		{
			name:       "on another cluster, a Kustomization that builds from a source other than git gives no target",
			kubeConfig: workloadSecret,
			obj:        object("v1", "ConfigMap", teamA, "oci", fluxLabels(fluxNS, remoteOCI)),
			wantErr:    flux.ErrNotGit,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := resolver(cluster(), tc.kubeConfig).ForObject(context.Background(), tc.obj)
			checkErr(t, err, tc.wantErr)
			if got.Location != tc.want {
				t.Errorf("location = %+v, want %+v", got.Location, tc.want)
			}
			wantKustomization := tc.wantKustomization
			if wantKustomization == "" {
				wantKustomization = agentsName
			}
			if tc.wantErr != nil {
				return
			}
			if c := got.Controller; c.Object == nil || c.Object.GetKind() != "Kustomization" || c.Object.GetNamespace() != fluxNS || c.Object.GetName() != wantKustomization || !c.Prunes {
				t.Errorf("controller = %+v, want Kustomization %s/%s that prunes", c, fluxNS, wantKustomization)
			}
			ks, err := flux.KustomizationOf(got.Controller)
			if err != nil {
				t.Fatalf("KustomizationOf: %v", err)
			}
			if ks.Namespace != fluxNS || ks.Name != wantKustomization || !ks.Prune || ks.SourceRef.Kind != flux.KindGitRepository {
				t.Errorf("KustomizationOf = %+v, want %s/%s from a GitRepository with prune", ks, fluxNS, wantKustomization)
			}
		})
	}
}

// ControllerOf answers ForObject's verdict on the labels and stops before
// the Kustomization's source: a source that gives no target, or whose read
// fails, still applies the object.
func TestFluxControllerOf(t *testing.T) {
	workloadSecret := &types.NamespacedName{Namespace: fluxNS, Name: workloadKubeconfig}
	for _, tc := range []struct {
		name       string
		kubeConfig *types.NamespacedName
		obj        *unstructured.Unstructured
		failSource bool
		want       string
		wantErr    error
	}{
		{name: "an object its Kustomization lists is applied", obj: object("v1", "ConfigMap", teamA, "listed", fluxLabels(fluxNS, agentsName)), want: agentsName},
		{name: "a GitRepository pinned to a commit still applies the object", obj: object("v1", "ConfigMap", teamA, "pinned", fluxLabels(fluxNS, "pinned")), want: "pinned"},
		{name: "a source other than git still applies the object", kubeConfig: workloadSecret, obj: object("v1", "ConfigMap", teamA, "oci", fluxLabels(fluxNS, remoteOCI)), want: remoteOCI},
		{name: "a GitRepository read that fails does not change the answer", obj: object("v1", "ConfigMap", teamA, "listed", fluxLabels(fluxNS, agentsName)), failSource: true, want: agentsName},
		{name: "forged labels are not applied", obj: object("v1", "ConfigMap", teamA, "listed", fluxLabels(fluxNS, "other")), wantErr: target.ErrNotApplied},
		{name: "a Kustomization that does not prune kept the object", obj: object("v1", "ConfigMap", teamA, "left", fluxLabels(fluxNS, "keeper")), wantErr: target.ErrNotPruned},
		{name: "a Kustomization with no recorded inventory leaves the labels unconfirmed", obj: object("v1", "ConfigMap", teamA, "listed", fluxLabels(fluxNS, "fresh")), wantErr: target.ErrUnconfirmed},
		{name: "a Kustomization that is gone names a controller that is gone", obj: object("v1", "ConfigMap", teamA, "listed", fluxLabels(fluxNS, "gone")), wantErr: target.ErrControllerNotFound},
		{name: "an object a HelmRelease renders is rendered", obj: object("v1", "ConfigMap", teamA, "chart", map[string]any{flux.LabelHelmReleaseName: "web", flux.LabelHelmReleaseNamespace: teamA}), wantErr: target.ErrRendered},
		{name: "on another cluster, a Kustomization that applies to its own cluster does not apply the object", kubeConfig: workloadSecret, obj: object("v1", "ConfigMap", teamA, "listed", fluxLabels(fluxNS, agentsName)), wantErr: target.ErrNotApplied},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := cluster()
			if tc.failSource {
				c.PrependReactor("get", "gitrepositories", func(k8stesting.Action) (bool, runtime.Object, error) {
					return true, nil, errors.New("connection reset by peer")
				})
				if _, err := resolver(c, tc.kubeConfig).ForObject(t.Context(), tc.obj); err == nil {
					t.Fatal("ForObject answered without its GitRepository")
				}
			}
			got, err := resolver(c, tc.kubeConfig).ControllerOf(t.Context(), tc.obj)
			if tc.wantErr != nil {
				checkErr(t, err, tc.wantErr)
				return
			}
			require.NoError(t, err)
			require.Equal(t, fluxNS+"/"+tc.want, got.Object.GetNamespace()+"/"+got.Object.GetName())
			if tc.failSource {
				return
			}
			if full, err := resolver(c, tc.kubeConfig).ForObject(t.Context(), tc.obj); err == nil {
				require.Equal(t, full.Controller, got)
			}
		})
	}
}

func TestFluxForNamespace(t *testing.T) {
	moved := kustomization(fluxNS, "moved", agentsName, "./moved", []string{"_team-c__Namespace"})
	moved.Object["spec"].(map[string]any)["targetNamespace"] = "elsewhere"
	// into makes the Kustomization ks apply into namespace.
	into := func(ks *unstructured.Unstructured, namespace string) *unstructured.Unstructured {
		ks.Object["spec"].(map[string]any)["targetNamespace"] = namespace
		return ks
	}
	// Namespace team-a also lives on the workload cluster (workload), where
	// flux-system/remote applies it: a read of it on this cluster names
	// flux-system/agents instead.
	c := cluster(
		object("v1", "Namespace", "", teamA, fluxLabels(fluxNS, agentsName)),
		object("v1", "Namespace", "", "team-b", fluxLabels(fluxNS, agentsName)),
		object("v1", "Namespace", "", "team-c", fluxLabels(fluxNS, "moved")),
		object("v1", "Namespace", "", "live", nil),
		moved,
		// Namespaces that something else created and that a Kustomization
		// applies into: org-a by tenant/org-a alone (flux-system/far applies
		// into it on another cluster and does not count), org-b by two, and
		// org-r on the workload cluster by flux-system/org-r.
		object("v1", "Namespace", "", orgA, nil),
		into(kustomization("tenant", orgA, agentsName, "./orgs/org-a", nil), orgA),
		gitRepository("tenant", agentsName, "https://github.com/giantswarm/tenant", map[string]any{branchKey: branch}),
		into(applyThrough(kustomization(fluxNS, "far", agentsName, "./far", nil), secretRef("third-kubeconfig")), orgA),
		object("v1", "Namespace", "", "org-b", nil),
		into(kustomization(fluxNS, "org-b", agentsName, "./orgs/org-b", nil), "org-b"),
		into(kustomization("tenant", "org-b", agentsName, "./tenant/org-b", nil), "org-b"),
		into(applyThrough(kustomization(fluxNS, "org-r", agentsName, "./orgs/org-r", nil), secretRef(workloadKubeconfig)), "org-r"),
		// Namespace org-c carries the labels of flux-system/agents, which
		// does not list it: the labels decide, not tenant/org-c.
		object("v1", "Namespace", "", "org-c", fluxLabels(fluxNS, agentsName)),
		into(kustomization("tenant", "org-c", agentsName, "./orgs/org-c", nil), "org-c"),
		// org-s is applied into only by a suspended Kustomization; org-d by
		// tenant/org-d and by flux-system/org-d, which is being deleted.
		object("v1", "Namespace", "", "org-s", nil),
		suspend(into(kustomization("tenant", "org-s", agentsName, "./orgs/org-s", nil), "org-s")),
		object("v1", "Namespace", "", "org-d", nil),
		into(kustomization("tenant", "org-d", agentsName, "./orgs/org-d", nil), "org-d"),
		deleting(into(kustomization(fluxNS, "org-d", agentsName, "./old/org-d", nil), "org-d")),
	)
	for _, tc := range []struct {
		name string
		// kubeConfig, when set, makes the resolver NewRemoteResolver for the
		// cluster that Secret names.
		kubeConfig *types.NamespacedName
		namespace  string
		want       string
		wantRepo   string
		wantErr    error
		// in are the namespaces of WithKustomizationNamespaces; nil is
		// flux-system and tenant, empty is no option.
		in []string
	}{
		{name: "a new object goes to the directory that applies its namespace", namespace: teamA, want: agentsName},
		{name: "a namespace whose labels name a Kustomization that does not list it is not applied", namespace: "team-b", wantErr: target.ErrNotApplied},
		{name: "a namespace without Flux labels is not applied", namespace: "live", wantErr: target.ErrNotApplied},
		{name: "a Kustomization that moves objects to another namespace is refused", namespace: "team-c", wantErr: target.ErrTargetNamespace},
		{name: "a namespace that no Kustomization lists goes to the one that applies into it", namespace: orgA, want: "orgs/org-a", wantRepo: "giantswarm/tenant"},
		{name: "two Kustomizations that apply into a namespace are refused", namespace: "org-b", wantErr: target.ErrAmbiguous},
		{name: "without WithKustomizationNamespaces a namespace without Flux labels is not applied", namespace: orgA, in: []string{}, wantErr: target.ErrNotApplied},
		{name: "a Kustomization outside the namespaces read does not count", namespace: orgA, in: []string{fluxNS}, wantErr: target.ErrNotApplied},
		{name: "a second Kustomization outside the namespaces read makes no ambiguity", namespace: "org-b", in: []string{fluxNS}, want: "orgs/org-b"},
		{name: "the labels of a namespace decide over a Kustomization that applies into it", namespace: "org-c", wantErr: target.ErrNotApplied},
		{name: "a suspended Kustomization applies nothing into a namespace", namespace: "org-s", wantErr: target.ErrNotApplied},
		{name: "a Kustomization being deleted applies nothing into a namespace", namespace: "org-d", want: "orgs/org-d"},
		{
			name:       "on another cluster, only a Kustomization that applies there into the namespace counts",
			kubeConfig: &types.NamespacedName{Namespace: fluxNS, Name: workloadKubeconfig},
			namespace:  "org-r",
			want:       "orgs/org-r",
		},
		{
			name:       "on another cluster, a Kustomization that applies into the namespace here does not count",
			kubeConfig: &types.NamespacedName{Namespace: fluxNS, Name: workloadKubeconfig},
			namespace:  orgA,
			wantErr:    target.ErrNotApplied,
		},
		{
			name:       "on another cluster, a new object goes to the directory that applies the namespace there",
			kubeConfig: &types.NamespacedName{Namespace: fluxNS, Name: workloadKubeconfig},
			namespace:  teamA,
			want:       remoteName,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := tc.in
			if in == nil {
				in = []string{fluxNS, "tenant"}
			}
			got, err := resolver(c, tc.kubeConfig, flux.WithKustomizationNamespaces(in...)).ForNamespace(t.Context(), tc.namespace)
			checkErr(t, err, tc.wantErr)
			if got.Directory != tc.want {
				t.Errorf("directory = %q, want %q", got.Directory, tc.want)
			}
			if tc.wantRepo != "" {
				require.Equal(t, tc.wantRepo, got.Repository.String())
			}
			if err == nil {
				require.False(t, got.Controller.Transforms, "a spec.targetNamespace of the namespace itself is no transform")
			}
			if tc.wantRepo != "" {
				require.Equal(t, tc.namespace, got.Controller.TargetNamespace)
			}
		})
	}
}

// suspend sets spec.suspend on the Kustomization ks.
func suspend(ks *unstructured.Unstructured) *unstructured.Unstructured {
	ks.Object["spec"].(map[string]any)["suspend"] = true
	return ks
}

// deleting marks the Kustomization ks as being deleted, held by its finalizer.
func deleting(ks *unstructured.Unstructured) *unstructured.Unstructured {
	now := metav1.Now()
	ks.SetDeletionTimestamp(&now)
	ks.SetFinalizers([]string{"finalizers.fluxcd.io"})
	return ks
}

func TestFluxForNamespaceRefusedListIsNoAnswer(t *testing.T) {
	c := client(object("v1", "Namespace", "", orgA, nil))
	c.PrependReactor("list", "kustomizations", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(flux.KustomizationGVR.GroupResource(), "", errors.New("no list"))
	})
	_, err := flux.NewResolver(c, flux.WithKustomizationNamespaces(fluxNS)).ForNamespace(t.Context(), orgA)
	require.True(t, apierrors.IsForbidden(err), "err = %v", err)
	require.NotErrorIs(t, err, target.ErrNotApplied)
}

func TestFluxReportsControllerTransformations(t *testing.T) {
	for field, value := range map[string]any{
		"commonMetadata": map[string]any{"labels": map[string]any{"team": "test"}},
		"postBuild":      map[string]any{"substitute": map[string]any{"name": "settings"}},
		"namePrefix":     "prod-", "nameSuffix": "-prod", "targetNamespace": "elsewhere",
		"patches":       []any{map[string]any{"patch": "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: listed\n"}},
		"images":        []any{map[string]any{"name": "server", "newTag": "1.0.0"}},
		"buildMetadata": []any{"originAnnotations"}, "components": []any{"../component"},
	} {
		t.Run(field, func(t *testing.T) {
			kustomization := kustomization(fluxNS, agentsName, agentsName, "./apps", []string{listedID})
			require.NoError(t, unstructured.SetNestedField(kustomization.Object, value, "spec", field))
			resolver := flux.NewResolver(client(kustomization, gitRepository(fluxNS, agentsName, "https://github.com/giantswarm/agents", map[string]any{branchKey: branch})))
			resolved, err := resolver.ForObject(t.Context(), object("v1", "ConfigMap", teamA, "listed", fluxLabels(fluxNS, agentsName)))
			require.NoError(t, err)
			require.True(t, resolved.Controller.Transforms)
		})
	}
}

func TestFluxTargetNamespaceOfTheObjectIsNoTransformation(t *testing.T) {
	kustomization := kustomization(fluxNS, agentsName, agentsName, "./apps", []string{listedID})
	require.NoError(t, unstructured.SetNestedField(kustomization.Object, teamA, "spec", "targetNamespace"))
	resolver := flux.NewResolver(client(kustomization, gitRepository(fluxNS, agentsName, "https://github.com/giantswarm/agents", map[string]any{branchKey: branch})))
	resolved, err := resolver.ForObject(t.Context(), object("v1", "ConfigMap", teamA, "listed", fluxLabels(fluxNS, agentsName)))
	require.NoError(t, err)
	require.False(t, resolved.Controller.Transforms)
	require.Equal(t, teamA, resolved.Controller.TargetNamespace)
}
