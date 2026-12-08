package dryrun

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	clienttesting "k8s.io/client-go/testing"

	"github.com/giantswarm/gitops-commit/manifest"
)

const (
	fieldManager  = "manager"
	teamNamespace = "team"
	configMapsRes = "configmaps"
)

var (
	configMaps = schema.GroupVersionResource{Version: "v1", Resource: configMapsRes}
	namespaces = schema.GroupVersionResource{Version: "v1", Resource: "namespaces"}
)

func testMapper() meta.RESTMapper {
	mapper := meta.NewDefaultRESTMapper(nil)
	mapper.Add(schema.GroupVersionKind{Version: "v1", Kind: "ConfigMap"}, meta.RESTScopeNamespace)
	mapper.Add(schema.GroupVersionKind{Version: "v1", Kind: "Namespace"}, meta.RESTScopeRoot)
	return mapper
}

func object(kind, namespace, name string) *unstructured.Unstructured {
	obj := &unstructured.Unstructured{}
	obj.SetAPIVersion("v1")
	obj.SetKind(kind)
	obj.SetNamespace(namespace)
	obj.SetName(name)
	return obj
}

// call is one request the fake client saw.
type call struct {
	verb, namespace, name string
	resource              schema.GroupVersionResource
	dryRun                []string
	force                 bool
	fieldManager          string
	sent                  map[string]any
}

// recorder answers every request with errs[name], or success.
func recorder(t *testing.T, errs map[string]error) (*dynamicfake.FakeDynamicClient, *[]call) {
	t.Helper()
	client := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme())
	var calls []call
	client.PrependReactor("*", "*", func(action clienttesting.Action) (bool, runtime.Object, error) {
		c := call{verb: action.GetVerb(), namespace: action.GetNamespace(), resource: action.GetResource()}
		switch a := action.(type) {
		case clienttesting.PatchActionImpl:
			if a.PatchType != types.ApplyPatchType {
				t.Errorf("patch type %s, want server-side apply", a.PatchType)
			}
			c.name, c.dryRun, c.fieldManager = a.Name, a.PatchOptions.DryRun, a.PatchOptions.FieldManager
			c.force = a.PatchOptions.Force != nil && *a.PatchOptions.Force
			if err := json.Unmarshal(a.Patch, &c.sent); err != nil {
				t.Errorf("apply body: %v", err)
			}
		case clienttesting.DeleteActionImpl:
			c.name, c.dryRun = a.Name, a.DeleteOptions.DryRun
		default:
			t.Errorf("unexpected %s request", action.GetVerb())
		}
		calls = append(calls, c)
		if err := errs[c.name]; err != nil {
			return true, nil, err
		}
		return true, object("ConfigMap", c.namespace, c.name), nil
	})
	return client, &calls
}

func TestCheckDryRunsEveryObjectAsSent(t *testing.T) {
	client, calls := recorder(t, nil)
	applied := object("ConfigMap", teamNamespace, existingConfigMap)
	applied.SetResourceVersion("42")
	applied.SetManagedFields([]metav1.ManagedFieldsEntry{{Manager: "kubectl"}})
	change := manifest.Change{Prune: true,
		Apply:  []*unstructured.Unstructured{applied, object("Namespace", "", teamNamespace)},
		Remove: []*unstructured.Unstructured{object("ConfigMap", teamNamespace, "old")},
	}

	if err := (Checker{Client: client, Mapper: testMapper(), FieldManager: fieldManager}).Check(t.Context(), change); err != nil {
		t.Fatalf("Check: %v", err)
	}

	if len(*calls) != 3 {
		t.Fatalf("got %d requests, want 3", len(*calls))
	}
	for _, c := range *calls {
		if !slices.Equal(c.dryRun, []string{metav1.DryRunAll}) {
			t.Errorf("%s %s: dryRun %v, want [All]", c.verb, c.name, c.dryRun)
		}
	}
	first := (*calls)[0]
	if first.verb != "patch" || first.resource != configMaps || first.namespace != teamNamespace || first.name != existingConfigMap || !first.force || first.fieldManager != fieldManager {
		t.Errorf("apply request %+v, want a forced server-side apply of team/settings by %s", first, fieldManager)
	}
	metadata := first.sent["metadata"].(map[string]any)
	for _, field := range []string{"resourceVersion", "managedFields"} {
		if _, ok := metadata[field]; ok {
			t.Errorf("apply sent metadata.%s", field)
		}
	}
	if applied.GetResourceVersion() != "42" {
		t.Error("Check changed the caller's object")
	}
	if second := (*calls)[1]; second.resource != namespaces || second.namespace != "" {
		t.Errorf("cluster-scoped apply %+v, want namespaces without a namespace", second)
	}
	if third := (*calls)[2]; third.verb != "delete" || third.name != "old" || third.namespace != teamNamespace {
		t.Errorf("prune request %+v, want a delete of team/old", third)
	}
}

func TestCheckNamesEveryRefusal(t *testing.T) {
	client, calls := recorder(t, map[string]error{
		"rbac":      apierrors.NewForbidden(configMaps.GroupResource(), "rbac", errors.New("no binding")),
		"admission": apierrors.NewInvalid(schema.GroupKind{Kind: "ConfigMap"}, "admission", nil),
		// An admission webhook's denial, as the apiserver returns one whose
		// webhook sets no code: 400 and no reason.
		"webhook": &apierrors.StatusError{ErrStatus: metav1.Status{Status: metav1.StatusFailure, Code: http.StatusBadRequest, Message: `admission webhook "validate.policy.example" denied the request: serviceAccountName is required`}},
	})
	change := manifest.Change{Prune: true,
		Apply:  []*unstructured.Unstructured{object("ConfigMap", teamNamespace, "rbac"), object("ConfigMap", teamNamespace, "fine"), object("ConfigMap", teamNamespace, "webhook")},
		Remove: []*unstructured.Unstructured{object("ConfigMap", teamNamespace, "admission")},
	}

	err := (Checker{Client: client, Mapper: testMapper(), FieldManager: fieldManager}).Check(t.Context(), change)
	if !errors.Is(err, ErrRefused) {
		t.Fatalf("Check: %v, want ErrRefused", err)
	}
	if !apierrors.IsForbidden(err) {
		t.Errorf("Check: %v, want the Forbidden refusal wrapped", err)
	}
	for _, want := range []string{"apply ConfigMap team/rbac", "apply ConfigMap team/webhook", "prune ConfigMap team/admission"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("Check: %v, want it to name %q", err, want)
		}
	}
	if strings.Contains(err.Error(), "fine") {
		t.Errorf("Check: %v names an accepted object", err)
	}
	if len(*calls) != 4 {
		t.Errorf("got %d requests, want every object checked", len(*calls))
	}
}

func TestCheckPassesWhatIsGone(t *testing.T) {
	client, _ := recorder(t, map[string]error{
		"gone": apierrors.NewNotFound(configMaps.GroupResource(), "gone"),
	})
	change := manifest.Change{Prune: true,
		Remove: []*unstructured.Unstructured{object("ConfigMap", teamNamespace, "gone")},
	}
	if err := (Checker{Client: client, Mapper: testMapper(), FieldManager: fieldManager}).Check(t.Context(), change); err != nil {
		t.Fatalf("Check: %v", err)
	}
}

func TestCheckFailuresAreNotRefusals(t *testing.T) {
	for name, test := range map[string]struct {
		errs   map[string]error
		change manifest.Change
	}{
		"missing namespace leaves admission unverified": {
			errs:   map[string]error{existingConfigMap: apierrors.NewNotFound(schema.GroupResource{Resource: "namespaces"}, "new-team")},
			change: manifest.Change{Prune: true, Apply: []*unstructured.Unstructured{object("ConfigMap", "new-team", existingConfigMap)}},
		},
		"apply of an unserved resource": {
			errs:   map[string]error{existingConfigMap: apierrors.NewNotFound(configMaps.GroupResource(), "")},
			change: manifest.Change{Prune: true, Apply: []*unstructured.Unstructured{object("ConfigMap", teamNamespace, existingConfigMap)}},
		},
		"server error beside a refusal": {
			errs: map[string]error{
				existingConfigMap: apierrors.NewInternalError(errors.New("etcd down")),
				"rbac":            apierrors.NewForbidden(configMaps.GroupResource(), "rbac", errors.New("no binding")),
			},
			change: manifest.Change{Prune: true, Apply: []*unstructured.Unstructured{object("ConfigMap", teamNamespace, existingConfigMap), object("ConfigMap", teamNamespace, "rbac")}},
		},
		"admission webhook without dry run support": {
			errs:   map[string]error{existingConfigMap: apierrors.NewBadRequest(`admission webhook "validate.policy.example" does not support dry run`)},
			change: manifest.Change{Prune: true, Apply: []*unstructured.Unstructured{object("ConfigMap", teamNamespace, existingConfigMap)}},
		},
		"bad request that no webhook denied": {
			errs:   map[string]error{existingConfigMap: apierrors.NewBadRequest("the server rejected our request due to an error in our request")},
			change: manifest.Change{Prune: true, Apply: []*unstructured.Unstructured{object("ConfigMap", teamNamespace, existingConfigMap)}},
		},
		"namespaced object without namespace": {
			change: manifest.Change{Prune: true, Apply: []*unstructured.Unstructured{object("ConfigMap", "", existingConfigMap)}},
		},
		"unmapped kind": {
			change: manifest.Change{Prune: true, Remove: []*unstructured.Unstructured{object("Secret", teamNamespace, existingConfigMap)}},
		},
		"object without kind": {
			change: manifest.Change{Prune: true, Apply: []*unstructured.Unstructured{{Object: map[string]any{"metadata": map[string]any{"name": existingConfigMap}}}}},
		},
		"nil object": {
			change: manifest.Change{Prune: true, Apply: []*unstructured.Unstructured{nil}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			client, _ := recorder(t, test.errs)
			err := (Checker{Client: client, Mapper: testMapper(), FieldManager: fieldManager}).Check(t.Context(), test.change)
			if err == nil || errors.Is(err, ErrRefused) {
				t.Fatalf("Check: %v, want a failure without ErrRefused", err)
			}
		})
	}
}

func TestCheckRequiresItsInputs(t *testing.T) {
	client, calls := recorder(t, nil)
	change := manifest.Change{Prune: true, Apply: []*unstructured.Unstructured{object("ConfigMap", teamNamespace, existingConfigMap)}}
	for name, err := range map[string]error{
		"no client":        (Checker{Client: nil, Mapper: testMapper(), FieldManager: fieldManager}).Check(t.Context(), change),
		"no mapper":        (Checker{Client: client, Mapper: nil, FieldManager: fieldManager}).Check(t.Context(), change),
		"no field manager": (Checker{Client: client, Mapper: testMapper(), FieldManager: ""}).Check(t.Context(), change),
	} {
		if err == nil {
			t.Errorf("%s: Check passed", name)
		}
	}
	if len(*calls) != 0 {
		t.Errorf("got %d requests, want none", len(*calls))
	}
}

func TestCheckDoesNotDeleteWhenPruningIsDisabled(t *testing.T) {
	client, calls := recorder(t, map[string]error{
		"retained": apierrors.NewForbidden(configMaps.GroupResource(), "retained", errors.New("no delete permission")),
	})
	err := (Checker{Client: client, Mapper: testMapper(), FieldManager: fieldManager}).Check(t.Context(), manifest.Change{
		Remove: []*unstructured.Unstructured{object("ConfigMap", teamNamespace, "retained")},
	})
	if err != nil || len(*calls) != 0 {
		t.Fatalf("Check = %v, calls = %v; want no deletion", err, *calls)
	}
}

func TestCheckKeepsRefusalsBesideFailures(t *testing.T) {
	client, _ := recorder(t, map[string]error{
		"unavailable": apierrors.NewInternalError(errors.New("unavailable")),
		"denied":      apierrors.NewForbidden(configMaps.GroupResource(), "denied", errors.New("no binding")),
	})
	err := (Checker{Client: client, Mapper: testMapper(), FieldManager: fieldManager}).Check(t.Context(), manifest.Change{Prune: true,
		Apply: []*unstructured.Unstructured{object("ConfigMap", teamNamespace, "unavailable"), object("ConfigMap", teamNamespace, "denied")},
	})
	if err == nil || errors.Is(err, ErrRefused) {
		t.Fatalf("Check = %v, want an operational failure", err)
	}
	for _, name := range []string{"unavailable", "denied"} {
		if !strings.Contains(err.Error(), name) {
			t.Errorf("Check = %v, missing %s", err, name)
		}
	}
}

func TestCheckPreservesControllerSettingsAndDropsTracking(t *testing.T) {
	client, calls := recorder(t, nil)
	applied := object("ConfigMap", teamNamespace, existingConfigMap)
	applied.SetLabels(map[string]string{
		"kustomize.toolkit.fluxcd.io/name":  "apps",
		"kustomize.toolkit.fluxcd.io/prune": "disabled",
	})
	applied.Object["status"] = map[string]any{"phase": "Ready"}
	if err := (Checker{Client: client, Mapper: testMapper(), FieldManager: fieldManager}).Check(t.Context(), manifest.Change{Apply: []*unstructured.Unstructured{applied}}); err != nil {
		t.Fatal(err)
	}
	sent := (*calls)[0].sent
	if _, exists := sent["status"]; exists {
		t.Fatal("dry run sent status")
	}
	labels := sent["metadata"].(map[string]any)["labels"].(map[string]any)
	if labels["kustomize.toolkit.fluxcd.io/prune"] != "disabled" || labels["kustomize.toolkit.fluxcd.io/name"] != nil {
		t.Fatalf("dry run changed desired control metadata or kept tracking: %v", labels)
	}
}
