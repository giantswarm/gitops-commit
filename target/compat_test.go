package target_test

import (
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	dynamicfake "k8s.io/client-go/dynamic/fake"

	"github.com/giantswarm/gitops-commit/target"
)

func TestReleasedResolverPopulatesBothControllerViews(t *testing.T) {
	kustomization := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "kustomize.toolkit.fluxcd.io/v1", "kind": "Kustomization",
		"metadata": map[string]any{"name": "apps", "namespace": "flux-system"},
		"spec":     map[string]any{"prune": true, "path": "./apps", "sourceRef": map[string]any{"kind": "GitRepository", "name": "apps"}},
		"status":   map[string]any{"inventory": map[string]any{"entries": []any{map[string]any{"id": "team_settings__ConfigMap"}}}},
	}}
	repository := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "source.toolkit.fluxcd.io/v1", "kind": "GitRepository",
		"metadata": map[string]any{"name": "apps", "namespace": "flux-system"},
		"spec":     map[string]any{"url": "https://github.com/acme/fleet", "ref": map[string]any{"branch": "main"}},
	}}
	object := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1", "kind": "ConfigMap",
		"metadata": map[string]any{"name": "settings", "namespace": "team", "labels": map[string]any{
			target.LabelName: "apps", target.LabelNamespace: "flux-system",
		}},
	}}
	client := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), kustomization, repository)
	resolved, err := target.NewFlux(client).ForObject(t.Context(), object)
	if err != nil {
		t.Fatal(err)
	}
	if resolved.Kustomization.Name != "apps" || !resolved.Kustomization.Prune || !resolved.Controller.Prunes || resolved.Controller.Object.GetName() != "apps" {
		t.Fatalf("inconsistent controller views: %+v", resolved)
	}
}
