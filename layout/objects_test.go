package layout

import (
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/giantswarm/gitops-commit/manifest"
	"github.com/giantswarm/gitops-commit/provenance"
)

func objectsDir() Directory {
	return Directory{Location: provenance.Location{Repository: provenance.Repository{Owner: "acme", Name: "fleet"}, Branch: mainBranch, Directory: "apps"}, Name: "model-manager"}
}

func liveObject(kind, name string) *unstructured.Unstructured {
	obj := &unstructured.Unstructured{}
	obj.SetAPIVersion("v1")
	obj.SetKind(kind)
	obj.SetNamespace("team")
	obj.SetName(name)
	obj.SetResourceVersion("42")
	obj.SetLabels(map[string]string{"kustomize.toolkit.fluxcd.io/name": "apps"})
	obj.Object["status"] = map[string]any{"phase": "Ready"}
	return obj
}

func TestObjectFilesRendersDesiredObjects(t *testing.T) {
	change := manifest.Change{
		Apply:  []*unstructured.Unstructured{liveObject("ConfigMap", "settings"), liveObject("Secret", "token")},
		Remove: []*unstructured.Unstructured{liveObject("ConfigMap", "old")},
	}
	write, remove, err := ObjectFiles(objectsDir(), change, nil)
	if err != nil {
		t.Fatalf("ObjectFiles: %v", err)
	}
	if got := slices.Sorted(maps.Keys(write)); !slices.Equal(got, []string{"apps/model-manager/settings.yaml", "apps/model-manager/token-secret.enc.yaml"}) {
		t.Errorf("written files = %v", got)
	}
	if !slices.Equal(remove, []string{"apps/model-manager/old.yaml"}) {
		t.Errorf("removed files = %v", remove)
	}
	rendered := string(write["apps/model-manager/settings.yaml"])
	for _, gone := range []string{"resourceVersion", "status", "toolkit.fluxcd.io"} {
		if strings.Contains(rendered, gone) {
			t.Errorf("rendered file holds %s:\n%s", gone, rendered)
		}
	}
	if !strings.Contains(rendered, "name: settings") {
		t.Errorf("rendered file lacks the object:\n%s", rendered)
	}
}

func TestObjectFilesKeepsTheCallersNames(t *testing.T) {
	kindSuffix := func(obj *unstructured.Unstructured) string {
		return obj.GetName() + "-" + strings.ToLower(obj.GetKind())
	}
	write, remove, err := ObjectFiles(objectsDir(), manifest.Change{
		Apply:  []*unstructured.Unstructured{liveObject("Service", "web")},
		Remove: []*unstructured.Unstructured{liveObject("Secret", "token")},
	}, kindSuffix)
	if err != nil {
		t.Fatalf("ObjectFiles: %v", err)
	}
	if _, ok := write["apps/model-manager/web-service.yaml"]; !ok {
		t.Errorf("written files = %v, want web-service.yaml", write)
	}
	if !slices.Equal(remove, []string{"apps/model-manager/token-secret-secret.enc.yaml"}) {
		t.Errorf("removed files = %v, want the Secret in its secret file", remove)
	}
}

func TestObjectFilesRemovesFilesWithoutPruning(t *testing.T) {
	for _, prune := range []bool{false, true} {
		_, remove, err := ObjectFiles(objectsDir(), manifest.Change{
			Remove: []*unstructured.Unstructured{liveObject("ConfigMap", "old")},
			Prune:  prune,
		}, nil)
		if err != nil || !slices.Equal(remove, []string{"apps/model-manager/old.yaml"}) {
			t.Fatalf("ObjectFiles with prune=%v = %v, %v", prune, remove, err)
		}
	}
}

func TestObjectFilesRefusals(t *testing.T) {
	for name, test := range map[string]struct {
		dir    Directory
		change manifest.Change
		fn     func(*unstructured.Unstructured) string
		want   error
	}{
		"two objects in one file": {
			dir:    objectsDir(),
			change: manifest.Change{Apply: []*unstructured.Unstructured{liveObject("ConfigMap", "settings")}, Remove: []*unstructured.Unstructured{liveObject("ConfigMap", "settings")}},
			want:   ErrDuplicateFile,
		},
		"a name that is a path": {
			dir:    objectsDir(),
			change: manifest.Change{Apply: []*unstructured.Unstructured{liveObject("ConfigMap", "settings")}},
			fn:     func(*unstructured.Unstructured) string { return "../escape" },
		},
		"an object without kind": {
			dir:    objectsDir(),
			change: manifest.Change{Apply: []*unstructured.Unstructured{liveObject("", "settings")}},
		},
		"a directory name that is a path": {
			dir:    Directory{Location: objectsDir().Location, Name: "a/b"},
			change: manifest.Change{Apply: []*unstructured.Unstructured{liveObject("ConfigMap", "settings")}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			_, _, err := ObjectFiles(test.dir, test.change, test.fn)
			if err == nil || test.want != nil && !errors.Is(err, test.want) {
				t.Fatalf("ObjectFiles: %v, want %v", err, test.want)
			}
		})
	}
}

func TestCheckObjectFile(t *testing.T) {
	obj := liveObject("ConfigMap", "settings")
	const own = "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: settings\n  namespace: team\n"
	for _, tc := range []struct {
		name    string
		content string
		shared  bool
	}{
		{name: "the object alone", content: own},
		{name: "the object with comments and an empty document", content: "# settings\n---\n" + own + "---\n"},
		{name: "another object as well", content: own + "---\napiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: other\n", shared: true},
		{name: "another object only", content: "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: other\n", shared: true},
		{name: "a substituted name", content: "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: ${OTHER_NAME}\n  namespace: team\n", shared: true},
		{name: "an encrypted namespace", content: "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: settings\n  namespace: ENC[AES256_GCM,data:x]\n", shared: true},
		{name: "an implicit namespace", content: "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: settings\n", shared: true},
		{name: "a malformed API version", content: "apiVersion: core/v1/invalid\nkind: ConfigMap\nmetadata:\n  name: settings\n  namespace: team\n", shared: true},
		{name: "a List holding the object", content: "apiVersion: v1\nkind: List\nitems:\n  - apiVersion: v1\n    kind: ConfigMap\n    metadata:\n      name: settings\n", shared: true},
		{name: "nothing", content: "", shared: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := CheckObjectFile([]byte(tc.content), obj)
			if tc.shared {
				require.ErrorIs(t, err, ErrObjectFileMismatch)
				return
			}
			require.NoError(t, err)
		})
	}
}
