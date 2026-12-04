package layout

import (
	"maps"
	"testing"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

const (
	firstResourceFile  = "a.yaml"
	secondResourceFile = "b.yaml"
)

func TestBuildParentYAMLReferences(t *testing.T) {
	for name, test := range map[string]struct {
		parent         string
		remove         bool
		unchanged      bool
		emptyResources bool
	}{
		"removed resource anchor": {
			parent: "resources: [apps.yaml, &writer model-manager]\nnamespace: *writer\n",
			remove: true,
		},
		"removed base anchor": {
			parent: "resources: [apps.yaml]\nbases: [&writer model-manager]\nnamespace: *writer\n",
			remove: true,
		},
		"edited resource list anchor": {
			parent:         "resources: &listed []\nbases: [model-manager]\ncrds: *listed\n",
			remove:         true,
			emptyResources: true,
		},
		"merged bases keep a file": {
			parent:    "<<: {bases: [model-manager]}\nresources: [apps.yaml]\n",
			unchanged: true,
		},
		"merged bases remove the last file": {
			parent: "<<: {bases: [model-manager]}\nresources: [apps.yaml]\n",
			remove: true,
		},
		"merged resources keep a file": {
			parent:    "<<: {resources: [apps.yaml, model-manager]}\n",
			unchanged: true,
		},
		"merged resources remove the last file": {
			parent: "<<: {resources: [apps.yaml, model-manager]}\n",
			remove: true,
		},
		"merge sequence uses the first mapping": {
			parent:    "<<: [{resources: [apps.yaml, model-manager]}, {resources: [missing]}]\n",
			unchanged: true,
		},
		"nested merged bases": {
			parent: "<<: {<<: {bases: [model-manager]}}\nresources: [apps.yaml]\n",
			remove: true,
		},
		"merged aliased bases": {
			parent: "metadata: {name: &writer model-manager}\n<<: {bases: [*writer]}\nresources: [apps.yaml]\n",
		},
		"aliased merge mapping": {
			parent:    "<<: [&defaults {resources: [apps.yaml, model-manager]}, *defaults]\n",
			unchanged: true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			base := map[string][]byte{
				parentPath:               []byte(test.parent),
				parentDir + "/apps.yaml": configMap(appsObject),
				dirKustomization:         []byte("resources: [qwen.yaml]\n"),
				plainFile:                configMap(qwenObject),
			}
			wantBase := []string{appsObject, qwenObject}
			if test.emptyResources {
				wantBase = []string{qwenObject}
			}
			require.Equal(t, wantBase, kustomizeBuild(t, base, parentDir))
			write := map[string][]byte{ownFile: configMap(llamaObject)}
			var remove []string
			wantBuilt := []string{appsObject, llamaObject, qwenObject}
			if test.remove {
				write = nil
				remove = []string{plainFile}
				wantBuilt = []string{appsObject}
				if test.emptyResources {
					wantBuilt = nil
				}
			}
			plan, err := Build(t.Context(), seed(t, base), dir(), write, remove)
			require.NoError(t, err)
			if test.unchanged {
				require.NotContains(t, plan.Change().Files, parentPath)
			}
			tree := maps.Clone(base)
			for filename, content := range plan.Change().Files {
				if content == nil {
					delete(tree, filename)
				} else {
					tree[filename] = content
				}
			}
			require.Equal(t, wantBuilt, kustomizeBuild(t, tree, parentDir))
			var document map[string]any
			require.NoError(t, yaml.Unmarshal(tree[parentPath], &document))
			if namespace, exists := document["namespace"]; exists {
				require.Equal(t, "model-manager", namespace)
			}
			if crds, exists := document["crds"]; exists {
				require.Empty(t, crds)
			}
		})
	}
}

func TestWithResourcesPreservesAliasValues(t *testing.T) {
	for name, test := range map[string]struct {
		input string
		want  any
	}{
		"list anchor":      {"resources: &listed [b.yaml]\nopenapi: *listed\n", []any{secondResourceFile}},
		"entry anchor":     {"resources: [&entry b.yaml]\nopenapi: *entry\n", secondResourceFile},
		"nested alias":     {"metadata: {name: &entry b.yaml}\nresources: &listed [*entry]\nopenapi: *listed\n", []any{secondResourceFile}},
		"kept entry alias": {"resources: [&entry a.yaml, *entry]\nopenapi: *entry\n", firstResourceFile},
	} {
		t.Run(name, func(t *testing.T) {
			updated, err := WithResources([]byte(test.input), []string{firstResourceFile})
			require.NoError(t, err)
			var document map[string]any
			require.NoError(t, yaml.Unmarshal(updated, &document))
			require.Equal(t, []any{firstResourceFile}, document[resourcesKey])
			require.Equal(t, test.want, document["openapi"])
		})
	}
}

func TestWithResourcesAnchoredListBuild(t *testing.T) {
	updated, err := WithResources([]byte("resources: &listed []\ncrds: *listed # schemas\n"), []string{"apps.yaml"})
	require.NoError(t, err)
	require.Contains(t, string(updated), "# schemas")
	tree := map[string][]byte{
		parentPath:               updated,
		parentDir + "/apps.yaml": configMap(appsObject),
	}
	require.Equal(t, []string{appsObject}, kustomizeBuild(t, tree, parentDir))
}

func TestBuildRefusesInvalidYAMLMerges(t *testing.T) {
	for name, parent := range map[string]string{
		"scalar":   "<<: invalid\nresources: [apps.yaml]\n",
		"sequence": "<<: [invalid]\nresources: [apps.yaml]\n",
		"cycle":    "<<: &recursive {<<: *recursive}\nresources: [apps.yaml]\n",
	} {
		t.Run(name, func(t *testing.T) {
			plan, err := Build(t.Context(), seed(t, map[string][]byte{parentPath: []byte(parent)}), dir(), map[string][]byte{plainFile: configMap(qwenObject)}, nil)
			require.ErrorContains(t, err, parentPath)
			require.Nil(t, plan)
		})
	}
}

func TestWithResourcesRefusesRecursiveAlias(t *testing.T) {
	updated, err := WithResources([]byte("resources: &recursive [*recursive]\ncrds: *recursive\n"), nil)
	require.ErrorContains(t, err, "contains itself")
	require.Nil(t, updated)
}

func TestResourcesMergedKeys(t *testing.T) {
	for name, test := range map[string]struct {
		input string
		want  []string
	}{
		"mapping":                {"<<: {resources: [a.yaml]}\n", []string{firstResourceFile}},
		"sequence":               {"<<: [{resources: [a.yaml]}, {resources: [b.yaml]}]\n", []string{firstResourceFile}},
		"nested mapping":         {"<<: {<<: {resources: [a.yaml]}}\n", []string{firstResourceFile}},
		"explicit override":      {"resources: []\n<<: {resources: [a.yaml]}\n", nil},
		"null override":          {"resources: null\n<<: {resources: [a.yaml]}\n", nil},
		"last explicit key":      {"resources: [a.yaml]\nresources: [b.yaml]\n<<: {resources: [c.yaml]}\n", []string{secondResourceFile}},
		"unrelated repeated key": {"namespace: a\nnamespace: b\n<<: {resources: [a.yaml]}\n", []string{firstResourceFile}},
		"quoted merge key":       {"'<<': {resources: [a.yaml]}\n", nil},
	} {
		t.Run(name, func(t *testing.T) {
			resources, err := Resources([]byte(test.input))
			require.NoError(t, err)
			require.Equal(t, test.want, resources)
		})
	}
}
