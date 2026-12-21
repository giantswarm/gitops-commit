package layout

import (
	"maps"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestBuildControllerDirectory(t *testing.T) {
	const controllerPath = "clusters/org-acme/model-manager.yaml"
	controller := []byte("apiVersion: example.org/v1\nkind: Controller\nmetadata:\n  name: model-manager\nspec:\n  directory: model-manager\n")
	base := map[string][]byte{parentPath: []byte(parentKustomization)}
	desired := map[string][]byte{plainFile: []byte("kind: ConfigMap\n")}

	plan, err := Build(t.Context(), seed(t, base), dir(), desired, nil, Controller(controller))
	require.NoError(t, err)
	require.Equal(t, map[string]Action{plainFile: Add, controllerPath: Add, dirKustomization: Add, parentPath: Update}, actions(plan))
	resources, err := Resources(plan.Change().Files[parentPath])
	require.NoError(t, err)
	require.Contains(t, resources, "model-manager.yaml")
	require.NotContains(t, resources, "model-manager")
	maps.Copy(base, plan.Change().Files)

	plan, err = Build(t.Context(), seed(t, base), dir(), desired, nil, Controller(controller))
	require.NoError(t, err)
	require.False(t, plan.Changed())

	plan, err = Build(t.Context(), seed(t, base), dir(), nil, []string{plainFile}, Controller(controller))
	require.NoError(t, err)
	require.Equal(t, map[string]Action{plainFile: Remove, controllerPath: Remove, dirKustomization: Remove, parentPath: Update}, actions(plan))
	require.Equal(t, parentKustomization, string(plan.Change().Files[parentPath]))
}
