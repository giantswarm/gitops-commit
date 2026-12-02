package target_test

import (
	"context"
	"errors"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"

	"github.com/giantswarm/gitops-commit/provenance"
	"github.com/giantswarm/gitops-commit/target"
)

const (
	branch     = "main"
	agentsName = "agents"
	fluxNS     = "flux-system"
	nameKey    = "name"
)

func fluxLabels(namespace, name string) map[string]any {
	return map[string]any{
		target.LabelKustomizeName:      name,
		target.LabelKustomizeNamespace: namespace,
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
	return &unstructured.Unstructured{Object: map[string]any{"apiVersion": apiVersion, "kind": kind, "metadata": meta}}
}

// kustomization is a Kustomization building ./path from the GitRepository
// repo next to it, with the inventory ids (nil: none recorded).
func kustomization(namespace, name, repo, path string, inventory []string) *unstructured.Unstructured {
	ks := object("kustomize.toolkit.fluxcd.io/v1", "Kustomization", namespace, name, nil)
	ks.Object["spec"] = map[string]any{
		"path":      path,
		"prune":     true,
		"sourceRef": map[string]any{"kind": "GitRepository", nameKey: repo},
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

func gitRepository(namespace, name, url string, ref map[string]any) *unstructured.Unstructured {
	repo := object("source.toolkit.fluxcd.io/v1", "GitRepository", namespace, name, nil)
	repo.Object["spec"] = map[string]any{"url": url, "ref": ref}
	return repo
}

func client(objs ...runtime.Object) *dynamicfake.FakeDynamicClient {
	return dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		target.KustomizationGVR:                 "KustomizationList",
		target.GitRepositoryGVR:                 "GitRepositoryList",
		{Version: "v1", Resource: "namespaces"}: "NamespaceList",
	}, objs...)
}

// The cluster of every case: Kustomization flux-system/agents builds
// ./agents from giantswarm/agents and lists ConfigMap team-a/listed and the
// Namespace team-a and ClusterRole team:reader; flux-system/remote lists the
// same ConfigMap on another cluster; flux-system/other builds ./other from giantswarm/other.
func cluster(extra ...runtime.Object) *dynamicfake.FakeDynamicClient {
	remote := kustomization(fluxNS, "remote", agentsName, "./remote", []string{"team-a_listed__ConfigMap"})
	remote.Object["spec"].(map[string]any)["kubeConfig"] = map[string]any{"secretRef": map[string]any{nameKey: "workload-kubeconfig"}}
	objs := []runtime.Object{
		kustomization(fluxNS, agentsName, agentsName, "./agents", []string{"team-a_listed__ConfigMap", "_team-a__Namespace", "_team__reader_rbac.authorization.k8s.io_ClusterRole"}),
		gitRepository(fluxNS, agentsName, "https://github.com/giantswarm/agents", map[string]any{"branch": branch}),
		kustomization("flux-system", "other", "other", "./other", []string{"other_x__ConfigMap"}),
		gitRepository("flux-system", "other", "ssh://git@github.com/giantswarm/other.git", map[string]any{"branch": branch}),
		kustomization("flux-system", "fresh", "agents", "./fresh", nil),
		remote,
		kustomization("flux-system", "pinned", "pinned", "./pinned", []string{"team-a_pinned__ConfigMap"}),
		gitRepository("flux-system", "pinned", "https://github.com/giantswarm/pinned", map[string]any{"tag": "v1.0.0"}),
	}
	return client(append(objs, extra...)...)
}

func TestFluxForObject(t *testing.T) {
	agents := provenance.Location{Repository: provenance.Repository{Owner: "giantswarm", Name: agentsName}, Branch: branch, Directory: agentsName}
	for _, tc := range []struct {
		name    string
		obj     *unstructured.Unstructured
		want    provenance.Location
		wantErr error
	}{
		{
			name: "an object its Kustomization lists has that Kustomization's target",
			obj:  object("v1", "ConfigMap", "team-a", "listed", fluxLabels("flux-system", "agents")),
			want: agents,
		},
		{
			name:    "labels naming a Kustomization that does not list the object are forged",
			obj:     object("v1", "ConfigMap", "team-a", "listed", fluxLabels("flux-system", "other")),
			wantErr: target.ErrNotApplied,
		},
		{
			name:    "an object missing from its Kustomization's inventory is not applied",
			obj:     object("v1", "ConfigMap", "team-a", "left", fluxLabels("flux-system", "agents")),
			wantErr: target.ErrNotApplied,
		},
		{
			name:    "the same name in another group is another object",
			obj:     object("example.com/v1", "ConfigMap", "team-a", "listed", fluxLabels("flux-system", "agents")),
			wantErr: target.ErrNotApplied,
		},
		{
			name:    "an object without Flux labels is not applied",
			obj:     object("v1", "ConfigMap", "team-a", "listed", nil),
			wantErr: target.ErrNotApplied,
		},
		{
			name:    "labels naming a Kustomization that does not exist are unconfirmed",
			obj:     object("v1", "ConfigMap", "team-a", "listed", fluxLabels("flux-system", "gone")),
			wantErr: target.ErrUnconfirmed,
		},
		{
			name:    "a Kustomization with no recorded inventory leaves the labels unconfirmed",
			obj:     object("v1", "ConfigMap", "team-a", "listed", fluxLabels("flux-system", "fresh")),
			wantErr: target.ErrUnconfirmed,
		},
		{
			name:    "a Kustomization that applies to another cluster does not apply the object here",
			obj:     object("v1", "ConfigMap", "team-a", "listed", fluxLabels(fluxNS, "remote")),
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
			name:    "a GitRepository that follows no branch cannot receive a commit",
			obj:     object("v1", "ConfigMap", "team-a", "pinned", fluxLabels("flux-system", "pinned")),
			wantErr: provenance.ErrNoBranch,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := target.NewFlux(cluster()).ForObject(context.Background(), tc.obj)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("err = %v, want %v", err, tc.wantErr)
			}
			if got.Location != tc.want {
				t.Errorf("location = %+v, want %+v", got.Location, tc.want)
			}
			if tc.wantErr == nil && (got.Kustomization.Namespace != "flux-system" || got.Kustomization.Name != agentsName || !got.Kustomization.Prune) {
				t.Errorf("kustomization = %+v, want flux-system/agents with prune", got.Kustomization)
			}
		})
	}
}

func TestFluxForNamespace(t *testing.T) {
	moved := kustomization("flux-system", "moved", "agents", "./moved", []string{"_team-c__Namespace"})
	moved.Object["spec"].(map[string]any)["targetNamespace"] = "elsewhere"
	c := cluster(
		object("v1", "Namespace", "", "team-a", fluxLabels("flux-system", "agents")),
		object("v1", "Namespace", "", "team-b", fluxLabels("flux-system", "agents")),
		object("v1", "Namespace", "", "team-c", fluxLabels("flux-system", "moved")),
		object("v1", "Namespace", "", "live", nil),
		moved,
	)
	for _, tc := range []struct {
		name      string
		namespace string
		want      string
		wantErr   error
	}{
		{name: "a new object goes to the directory that applies its namespace", namespace: "team-a", want: agentsName},
		{name: "a namespace whose labels name a Kustomization that does not list it is not applied", namespace: "team-b", wantErr: target.ErrNotApplied},
		{name: "a namespace without Flux labels is not applied", namespace: "live", wantErr: target.ErrNotApplied},
		{name: "a Kustomization that moves objects to another namespace is refused", namespace: "team-c", wantErr: target.ErrTargetNamespace},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := target.NewFlux(c).ForNamespace(context.Background(), tc.namespace)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("err = %v, want %v", err, tc.wantErr)
			}
			if got.Directory != tc.want {
				t.Errorf("directory = %q, want %q", got.Directory, tc.want)
			}
		})
	}
}
