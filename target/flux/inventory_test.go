package flux_test

import (
	"testing"

	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/types"

	"github.com/giantswarm/gitops-commit/target"
)

func TestFluxInventory(t *testing.T) {
	r := resolver(cluster(), nil)

	objects, err := r.Inventory(t.Context(), fluxNS, agentsName)
	require.NoError(t, err)
	var got []string
	for _, obj := range objects {
		got = append(got, obj.GetAPIVersion()+" "+obj.GetKind()+" "+obj.GetNamespace()+"/"+obj.GetName())
	}
	require.Equal(t, []string{
		"v1 ConfigMap team-a/listed",
		"v1 Namespace /team-a",
		"rbac.authorization.k8s.io/v1 ClusterRole /team:reader",
	}, got)

	objects, err = r.Inventory(t.Context(), fluxNS, "gone")
	require.NoError(t, err)
	require.Empty(t, objects, "a Kustomization that does not exist lists nothing")

	_, err = r.Inventory(t.Context(), fluxNS, "fresh")
	require.ErrorIs(t, err, target.ErrUnconfirmed, "no inventory recorded")
}

func TestFluxInventoryOfTheObjectsCluster(t *testing.T) {
	workload := &types.NamespacedName{Namespace: fluxNS, Name: workloadKubeconfig}
	for _, tc := range []struct {
		name       string
		kubeConfig *types.NamespacedName
		namespace  string
		ks         string
		listed     bool
	}{
		{name: "local resolver, Kustomization applying to another cluster", ks: remoteName},
		{name: "remote resolver, Kustomization applying locally", kubeConfig: workload, ks: agentsName},
		{name: "remote resolver, another Secret", kubeConfig: workload, ks: "third"},
		{name: "remote resolver, a ConfigMap", kubeConfig: workload, ks: "identity"},
		{name: "remote resolver, same Secret name in another namespace", kubeConfig: workload, namespace: "tenant", ks: remoteName},
		{name: "remote resolver, through its Secret", kubeConfig: workload, ks: remoteName, listed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			namespace := tc.namespace
			if namespace == "" {
				namespace = fluxNS
			}
			objects, err := resolver(cluster(), tc.kubeConfig).Inventory(t.Context(), namespace, tc.ks)
			if !tc.listed {
				require.ErrorIs(t, err, target.ErrNotApplied)
				require.Nil(t, objects)
				return
			}
			require.NoError(t, err)
			require.Len(t, objects, 2)
		})
	}
}

func TestFluxInventoryRefusesAnEntryFluxCannotParse(t *testing.T) {
	for _, id := range []string{
		"team-a_listed_ConfigMap",
		"team-a",
		"_team_reader_rbac.authorization.k8s.io_ClusterRole",
	} {
		ks := kustomization(fluxNS, "broken", agentsName, "./broken", []string{id})
		_, err := resolver(client(ks), nil).Inventory(t.Context(), fluxNS, "broken")
		require.Error(t, err, "entry %q", id)
	}
}
