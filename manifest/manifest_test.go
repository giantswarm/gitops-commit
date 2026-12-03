package manifest

import (
	"reflect"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

const (
	configMapKind            = "ConfigMap"
	disabledValue            = "disabled"
	driftDetectionAnnotation = "helm.toolkit.fluxcd.io/driftDetection"
	lastAppliedAnnotation    = "kubectl.kubernetes.io/last-applied-configuration"
	fluxNameLabel            = "kustomize.toolkit.fluxcd.io/name"
	metadataKey              = "metadata"
	objectName               = "settings"
	coreAPIVersion           = "v1"
	nameKey                  = "name"
	labelsKey                = "labels"
	annotationsKey           = "annotations"
	agents                   = "agents"
)

func TestDesiredKeepsWhatGitHolds(t *testing.T) {
	live := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": coreAPIVersion,
		"kind":       configMapKind,
		metadataKey: map[string]any{
			nameKey: objectName, "namespace": "team",
			"uid": "u", "resourceVersion": "42", "generation": int64(3), "creationTimestamp": "2026-12-03T10:00:00Z",
			"deletionTimestamp": "2026-12-03T11:00:00Z", "deletionGracePeriodSeconds": int64(30),
			"managedFields": []any{map[string]any{"manager": "kubectl"}}, "selfLink": "/api/v1/x",
			labelsKey: map[string]any{
				"app":                                   "web",
				fluxNameLabel:                           agents,
				"kustomize.toolkit.fluxcd.io/namespace": "flux-system",
				"argocd.argoproj.io/instance":           agents,
				"example.com/toolkit.fluxcd.io":         "kept: the domain is example.com",
			},
			annotationsKey: map[string]any{
				lastAppliedAnnotation:    "{}",
				driftDetectionAnnotation: disabledValue,
				"team.example.com/owner": "platform",
			},
			"ownerReferences": []any{map[string]any{nameKey: "parent"}},
		},
		"data":   map[string]any{"key": "value"},
		"status": map[string]any{"phase": "Ready"},
	}}
	original := live.DeepCopy()

	desired := Desired(live)

	want := map[string]any{
		"apiVersion": coreAPIVersion,
		"kind":       configMapKind,
		metadataKey: map[string]any{
			nameKey: objectName, "namespace": "team",
			labelsKey:         map[string]any{"app": "web", "example.com/toolkit.fluxcd.io": "kept: the domain is example.com"},
			annotationsKey:    map[string]any{"team.example.com/owner": "platform", driftDetectionAnnotation: disabledValue},
			"ownerReferences": []any{map[string]any{nameKey: "parent"}},
		},
		"data": map[string]any{"key": "value"},
	}
	if !reflect.DeepEqual(desired.Object, want) {
		t.Errorf("Desired =\n%v\nwant\n%v", desired.Object, want)
	}
	if !reflect.DeepEqual(live.Object, original.Object) {
		t.Error("Desired changed its argument")
	}
}

func TestDesiredDropsEmptiedMetadataMaps(t *testing.T) {
	live := &unstructured.Unstructured{}
	live.SetAPIVersion(coreAPIVersion)
	live.SetKind(configMapKind)
	live.SetName(objectName)
	live.SetLabels(map[string]string{fluxNameLabel: agents})
	live.SetAnnotations(map[string]string{lastAppliedAnnotation: "{}"})

	metadata := Desired(live).Object[metadataKey].(map[string]any)
	for _, field := range []string{labelsKey, annotationsKey} {
		if _, ok := metadata[field]; ok {
			t.Errorf("metadata.%s kept although emptied", field)
		}
	}
}

func TestDesiredPreservesControllerConfiguration(t *testing.T) {
	object := &unstructured.Unstructured{}
	labels := map[string]string{
		"kustomize.toolkit.fluxcd.io/prune": disabledValue,
		"argocd.argoproj.io/secret-type":    "repository",
		"app.kubernetes.io/instance":        "application",
	}
	annotations := map[string]string{
		driftDetectionAnnotation:          disabledValue,
		"argocd.argoproj.io/sync-options": "Prune=false",
		"argocd.argoproj.io/sync-wave":    "1",
		"argocd.argoproj.io/hook":         "PreSync",
	}
	object.SetLabels(labels)
	object.SetAnnotations(annotations)
	desired := Desired(object)
	if !reflect.DeepEqual(desired.GetLabels(), labels) || !reflect.DeepEqual(desired.GetAnnotations(), annotations) {
		t.Fatalf("controller configuration changed: %v", desired.Object)
	}
	if Desired(nil) != nil {
		t.Fatal("nil object must remain nil")
	}
}
