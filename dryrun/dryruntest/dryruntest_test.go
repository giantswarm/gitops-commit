package dryruntest_test

import (
	"errors"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"

	"github.com/giantswarm/gitops-commit/dryrun"
	"github.com/giantswarm/gitops-commit/dryrun/dryruntest"
	"github.com/giantswarm/gitops-commit/manifest"
)

var configMaps = schema.GroupVersionResource{Version: "v1", Resource: "configmaps"}

func checker(client *dynamicfake.FakeDynamicClient) dryrun.Checker {
	mapper := meta.NewDefaultRESTMapper(nil)
	mapper.Add(schema.GroupVersionKind{Version: "v1", Kind: "ConfigMap"}, meta.RESTScopeNamespace)
	return dryrun.Checker{Client: client, Mapper: mapper, FieldManager: "test"}
}

func configMap(name string) *unstructured.Unstructured {
	obj := &unstructured.Unstructured{}
	obj.SetAPIVersion("v1")
	obj.SetKind("ConfigMap")
	obj.SetNamespace("team")
	obj.SetName(name)
	return obj
}

func fake(objs ...runtime.Object) *dynamicfake.FakeDynamicClient {
	return dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{configMaps: "ConfigMapList"}, objs...)
}

func TestAnswerAcceptsAndPersistsNothing(t *testing.T) {
	client := fake(configMap("old"))
	dryruntest.Answer(client)
	change := manifest.Change{Prune: true, Apply: []*unstructured.Unstructured{configMap("new")}, Remove: []*unstructured.Unstructured{configMap("old")}}
	if err := checker(client).Check(t.Context(), change); err != nil {
		t.Fatalf("Check: %v", err)
	}
	if _, err := client.Resource(configMaps).Namespace("team").Get(t.Context(), "new", metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Errorf("applied object persisted: %v", err)
	}
	if _, err := client.Resource(configMaps).Namespace("team").Get(t.Context(), "old", metav1.GetOptions{}); err != nil {
		t.Errorf("pruned object removed: %v", err)
	}
}

func TestRefuseIsARefusal(t *testing.T) {
	for verb, change := range map[string]manifest.Change{
		"patch":  {Apply: []*unstructured.Unstructured{configMap("new")}},
		"delete": {Prune: true, Remove: []*unstructured.Unstructured{configMap("old")}},
	} {
		client := fake(configMap("old"))
		dryruntest.Answer(client)
		dryruntest.Refuse(client, verb, configMaps)
		err := checker(client).Check(t.Context(), change)
		if !errors.Is(err, dryrun.ErrRefused) || !apierrors.IsForbidden(err) {
			t.Errorf("%s: Check = %v, want a Forbidden refusal", verb, err)
		}
	}
}
