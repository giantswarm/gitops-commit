package commit_test

import (
	"testing"

	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	dynamicfake "k8s.io/client-go/dynamic/fake"

	"github.com/giantswarm/gitops-commit/commit"
	"github.com/giantswarm/gitops-commit/dryrun"
	"github.com/giantswarm/gitops-commit/forge/forgetest"
	"github.com/giantswarm/gitops-commit/manifest"
	"github.com/giantswarm/gitops-commit/target/flux"
)

const fluxNamespace = "flux-system"

// throughSecret is a Kustomization that applies ./<name> from the fleet
// repository to another cluster through the kubeconfig Secret secret, and
// lists team/settings there.
func throughSecret(name, secret string) *unstructured.Unstructured {
	ks := &unstructured.Unstructured{Object: map[string]any{
		apiVersion: "kustomize.toolkit.fluxcd.io/v1",
		kind:       "Kustomization",
		"spec": map[string]any{
			"path":       "./" + name,
			"prune":      true,
			"sourceRef":  map[string]any{"kind": "GitRepository", "name": "fleet"},
			"kubeConfig": map[string]any{"secretRef": map[string]any{"name": secret}},
		},
		"status": map[string]any{"inventory": map[string]any{"entries": []any{map[string]any{"id": "team_settings__ConfigMap", "v": "v1"}}}},
	}}
	ks.SetNamespace(fluxNamespace)
	ks.SetName(name)
	return ks
}

func TestCommitOnAnotherClusterGoesThroughItsKubeconfigSecret(t *testing.T) {
	repo := &unstructured.Unstructured{Object: map[string]any{
		apiVersion: "source.toolkit.fluxcd.io/v1",
		kind:       "GitRepository",
		"spec":     map[string]any{"url": "https://github.com/acme/fleet", "ref": map[string]any{"branch": mainBranch}},
	}}
	repo.SetNamespace(fluxNamespace)
	repo.SetName("fleet")
	management := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		flux.KustomizationGVR: "KustomizationList",
		flux.GitRepositoryGVR: "GitRepositoryList",
	}, repo, throughSecret("workload", "workload-kubeconfig"), throughSecret("third", "third-kubeconfig"))
	resolver := flux.NewRemoteResolver(management, cluster(""), types.NamespacedName{Namespace: fluxNamespace, Name: "workload-kubeconfig"})

	for _, tc := range []struct {
		name          string
		kustomization string
		wantErr       bool
	}{
		{name: "the Kustomization that applies through the Secret", kustomization: "workload"},
		{name: "a Kustomization that applies through another Secret", kustomization: "third", wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			remote := forgetest.NewRemote()
			remote.AddBranch(fleet, mainBranch, map[string][]byte{
				"workload/" + writer + "/kustomization.yaml": []byte("resources:\n  - settings.yaml\n"),
				"workload/" + writer + "/settings.yaml":      []byte(settingsYAML("old")),
			})
			c, err := commit.New(commit.Config{Resolver: resolver, Cluster: dryrun.Checker{Client: cluster(""), Mapper: mapper(), FieldManager: writer}, Forge: remote})
			require.NoError(t, err)
			live := configMap(settings, nil)
			live.SetLabels(map[string]string{flux.LabelName: tc.kustomization, flux.LabelNamespace: fluxNamespace})
			result, err := c.Commit(t.Context(), commit.Request{BranchPrefix: branchPrefix, Title: title, Parts: []commit.Part{{
				Object:    live,
				Directory: writer,
				Change:    manifest.Change{Apply: []*unstructured.Unstructured{configMap(settings, map[string]any{mode: "new"})}},
			}}})
			if tc.wantErr {
				requireReason(t, err, commit.ReasonNotGitOpsApplied)
				return
			}
			require.NoError(t, err)
			require.Equal(t, "workload", result.Parts[0].Target.Directory)
			require.Equal(t, settingsYAML("new"), string(remote.Files(fleet, result.PullRequest.Head)["workload/"+writer+"/settings.yaml"]))
		})
	}
}
