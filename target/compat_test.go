package target_test

import (
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	dynamicfake "k8s.io/client-go/dynamic/fake"

	"github.com/giantswarm/gitops-commit/target"
)

const (
	apiVersionKey = "apiVersion"
	appsName      = "apps"
	kindKey       = "kind"
	fluxNamespace = "flux-system"
	metadataKey   = "metadata"
	nameKey       = "name"
	namespaceKey  = "namespace"
	specKey       = "spec"
)

//nolint:staticcheck // The compatibility contract includes deprecated APIs.
func TestReleasedResolverPopulatesBothControllerViews(t *testing.T) {
	kustomization := &unstructured.Unstructured{Object: map[string]any{
		apiVersionKey: "kustomize.toolkit.fluxcd.io/v1", kindKey: "Kustomization",
		metadataKey: map[string]any{nameKey: appsName, namespaceKey: fluxNamespace},
		specKey:     map[string]any{"prune": true, "path": "./apps", "sourceRef": map[string]any{kindKey: "GitRepository", nameKey: appsName}},
		"status":    map[string]any{"inventory": map[string]any{"entries": []any{map[string]any{"id": "team_settings__ConfigMap"}}}},
	}}
	repository := &unstructured.Unstructured{Object: map[string]any{
		apiVersionKey: "source.toolkit.fluxcd.io/v1", kindKey: "GitRepository",
		metadataKey: map[string]any{nameKey: appsName, namespaceKey: fluxNamespace},
		specKey:     map[string]any{"url": "https://github.com/acme/fleet", "ref": map[string]any{"branch": "main"}},
	}}
	object := &unstructured.Unstructured{Object: map[string]any{
		apiVersionKey: "v1", kindKey: "ConfigMap",
		metadataKey: map[string]any{nameKey: "settings", namespaceKey: "team", "labels": map[string]any{
			target.LabelName: appsName, target.LabelNamespace: fluxNamespace,
		}},
	}}
	client := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), kustomization, repository)
	resolved, err := target.NewFlux(client).ForObject(t.Context(), object)
	if err != nil {
		t.Fatal(err)
	}
	if resolved.Kustomization.Name != appsName || !resolved.Kustomization.Prune || !resolved.Controller.Prunes || resolved.Controller.Object.GetName() != appsName {
		t.Fatalf("inconsistent controller views: %+v", resolved)
	}
}
