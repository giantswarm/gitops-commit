package layout

import (
	"bytes"
	"errors"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

// The parent kustomization's lists in the cases below.
const (
	resourcesApps      = "resources:\n  - apps.yaml\n"
	resourcesAppsAgent = "resources:\n  - apps.yaml\n  - model-manager\n"
	resourcesAgent     = "resources:\n  - model-manager\n"
	basesAgent         = "bases:\n  - model-manager\n"
	basesEmpty         = "bases: []\n"
	// aliasedResourcesAgent repeats the resources key; the last one, which
	// Kustomize reads, is an alias of the first.
	aliasedResourcesAgent = "resources: &listed\n  - apps.yaml\n  - model-manager\nresources: *listed\n"
)

// The ConfigMaps of the cases: apps.yaml beside the writer's directory, and
// qwen.yaml and llama.yaml in it.
const (
	appsObject  = "apps"
	qwenObject  = "qwen"
	llamaObject = "llama"
)

// configMap is a ConfigMap named name, as Kustomize builds it.
func configMap(name string) []byte {
	return []byte("apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: " + name + "\n")
}

// TestBuildParentListsTheDirectoryAsKustomizeBuildsIt checks the parent's
// kustomization file a write plans, and that Kustomize builds the tree the
// merge leaves, with the writer's directory while it keeps a file and
// without it once its last file goes.
func TestBuildParentListsTheDirectoryAsKustomizeBuildsIt(t *testing.T) {
	for name, tc := range map[string]struct {
		parent string
		// agent: the base carries the directory with qwen.yaml.
		agent  bool
		write  map[string][]byte
		remove []string
		// wantParent is the parent the plan writes, empty for no change.
		wantParent string
		// wantBuilt are the objects Kustomize builds from the planned tree.
		wantBuilt []string
	}{
		"bases lists it, a write keeps a file": {
			parent:    resourcesApps + basesAgent,
			agent:     true,
			write:     map[string][]byte{ownFile: configMap(llamaObject)},
			wantBuilt: []string{appsObject, llamaObject, qwenObject},
		},
		"bases lists it, the last file goes": {
			parent:     resourcesApps + basesAgent,
			agent:      true,
			remove:     []string{plainFile},
			wantParent: resourcesApps + basesEmpty,
			wantBuilt:  []string{appsObject},
		},
		"bases alone lists it, the last file goes": {
			parent:     basesAgent,
			agent:      true,
			remove:     []string{plainFile},
			wantParent: basesEmpty + "resources: []\n",
		},
		"an alias in bases lists it, a write keeps a file": {
			parent:    "metadata:\n  name: &writer model-manager\n" + resourcesApps + "bases:\n  - *writer\n",
			agent:     true,
			write:     map[string][]byte{ownFile: configMap(llamaObject)},
			wantBuilt: []string{appsObject, llamaObject, qwenObject},
		},
		"an alias is the last resources key, a write keeps a file": {
			parent:    aliasedResourcesAgent,
			agent:     true,
			write:     map[string][]byte{ownFile: configMap(llamaObject)},
			wantBuilt: []string{appsObject, llamaObject, qwenObject},
		},
		"an alias is the last resources key, the last file goes": {
			parent:     aliasedResourcesAgent,
			agent:      true,
			remove:     []string{plainFile},
			wantParent: "resources: &listed\n  - apps.yaml\n  - model-manager\n" + resourcesApps,
			wantBuilt:  []string{appsObject},
		},
		"an alias is the last resources key, a create": {
			parent:     "resources: &listed\n  - apps.yaml\nresources: *listed\n",
			write:      map[string][]byte{plainFile: configMap(qwenObject)},
			wantParent: "resources: &listed\n  - apps.yaml\n" + resourcesAppsAgent,
			wantBuilt:  []string{appsObject, qwenObject},
		},
		"an alias entry stays, the last file goes": {
			parent:     "metadata:\n  name: &a apps.yaml\nresources:\n  - *a # keep\n  - model-manager\n",
			agent:      true,
			remove:     []string{plainFile},
			wantParent: "metadata:\n  name: &a apps.yaml\nresources:\n  - *a # keep\n",
			wantBuilt:  []string{appsObject},
		},
		"resources and bases list it, the last file goes": {
			parent:     resourcesAppsAgent + basesAgent,
			agent:      true,
			remove:     []string{plainFile},
			wantParent: resourcesApps + basesEmpty,
			wantBuilt:  []string{appsObject},
		},
		"the first of two resources keys lists it, a create": {
			parent:     resourcesAgent + resourcesApps,
			write:      map[string][]byte{plainFile: configMap(qwenObject)},
			wantParent: resourcesAgent + resourcesAppsAgent,
			wantBuilt:  []string{appsObject, qwenObject},
		},
		"the last of two resources keys lists it, the last file goes": {
			parent:     resourcesApps + resourcesAppsAgent,
			agent:      true,
			remove:     []string{plainFile},
			wantParent: resourcesApps + resourcesApps,
			wantBuilt:  []string{appsObject},
		},
		"one resources key, a create": {
			parent:     resourcesApps,
			write:      map[string][]byte{plainFile: configMap(qwenObject)},
			wantParent: resourcesAppsAgent,
			wantBuilt:  []string{appsObject, qwenObject},
		},
		"one resources key, a write keeps a file": {
			parent:    resourcesAppsAgent,
			agent:     true,
			write:     map[string][]byte{ownFile: configMap(llamaObject)},
			wantBuilt: []string{appsObject, llamaObject, qwenObject},
		},
		"one resources key, the last file goes": {
			parent:     resourcesAppsAgent,
			agent:      true,
			remove:     []string{plainFile},
			wantParent: resourcesApps,
			wantBuilt:  []string{appsObject},
		},
	} {
		t.Run(name, func(t *testing.T) {
			base := map[string][]byte{parentPath: []byte(tc.parent), parentDir + "/apps.yaml": configMap(appsObject)}
			if tc.agent {
				base[plainFile] = configMap(qwenObject)
				base[dirKustomization] = []byte("resources:\n  - qwen.yaml\n")
			}
			plan, err := Build(t.Context(), seed(t, base), dir(), tc.write, tc.remove)
			require.NoError(t, err)
			parent, written := plan.Change().Files[parentPath]
			if tc.wantParent == "" {
				require.False(t, written, "the parent kustomization changed:\n%s", parent)
			} else {
				require.Equal(t, tc.wantParent, string(parent))
			}
			tree := maps.Clone(base)
			for p, content := range plan.Change().Files {
				if content == nil {
					delete(tree, p)
				} else {
					tree[p] = content
				}
			}
			t.Run("kustomize build", func(t *testing.T) {
				require.Equal(t, tc.wantBuilt, kustomizeBuild(t, tree, parentDir))
			})
		})
	}
}

// kustomizeBuild is the sorted names of the objects the kustomize CLI builds
// from dir of tree; the test is skipped where the CLI is not on PATH.
func kustomizeBuild(t *testing.T, tree map[string][]byte, dir string) []string {
	t.Helper()
	if _, err := exec.LookPath("kustomize"); err != nil {
		t.Skip("kustomize is not on PATH")
	}
	root := t.TempDir()
	for p, content := range tree {
		file := filepath.Join(root, filepath.FromSlash(p))
		require.NoError(t, os.MkdirAll(filepath.Dir(file), 0o750))
		require.NoError(t, os.WriteFile(file, content, 0o600))
	}
	// #nosec G204 -- the kustomize CLI builds the test's own temporary directory.
	out, err := exec.CommandContext(t.Context(), "kustomize", "build", filepath.Join(root, dir)).Output()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		t.Fatalf("kustomize build: %v\n%s", err, exit.Stderr)
	}
	require.NoError(t, err)
	var names []string
	decoder := yaml.NewDecoder(bytes.NewReader(out))
	for {
		var object struct {
			Metadata struct {
				Name string `yaml:"name"`
			} `yaml:"metadata"`
		}
		err := decoder.Decode(&object)
		if errors.Is(err, io.EOF) {
			break
		}
		require.NoError(t, err)
		names = append(names, object.Metadata.Name)
	}
	slices.Sort(names)
	return names
}
