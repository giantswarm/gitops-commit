package flux_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/giantswarm/gitops-commit/target"
)

func TestFluxApplied(t *testing.T) {
	r := resolver(cluster(), nil)

	objects, err := r.Applied(t.Context(), fluxNS, agentsName)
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

	objects, err = r.Applied(t.Context(), fluxNS, "gone")
	require.NoError(t, err)
	require.Empty(t, objects, "a Kustomization that does not exist applies nothing")

	_, err = r.Applied(t.Context(), fluxNS, "fresh")
	require.ErrorIs(t, err, target.ErrUnconfirmed, "no inventory recorded")
}

func TestFluxAppliedRefusesAnEntryItCannotRead(t *testing.T) {
	for _, entry := range []map[string]any{
		{"id": "team-a_listed_ConfigMap", "v": "v1"},
		{"id": "team-a", "v": "v1"},
		{"id": listedID},
	} {
		ks := kustomization(fluxNS, "broken", agentsName, "./broken", []string{})
		ks.Object["status"] = map[string]any{"inventory": map[string]any{"entries": []any{entry}}}
		_, err := resolver(client(ks), nil).Applied(t.Context(), fluxNS, "broken")
		require.Error(t, err, "entry %v", entry)
	}
}
