package layout

import (
	"testing"

	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/giantswarm/gitops-commit/forge/forgetest"
)

const (
	organizationsDir  = "organizations"
	organizationsKust = organizationsDir + "/kustomization.yaml"
)

func organization(name string) *unstructured.Unstructured {
	obj := &unstructured.Unstructured{}
	obj.SetAPIVersion("security.giantswarm.io/v1alpha1")
	obj.SetKind("Organization")
	obj.SetName(name)
	return obj
}

func TestDefiningFiles(t *testing.T) {
	const org = "kind: Organization\napiVersion: security.giantswarm.io/v1alpha1\nmetadata:\n  name: acme\n"
	for _, tc := range []struct {
		name  string
		files map[string]string
		want  []string
	}{
		{name: "no file defines a removed object", files: map[string]string{"organizations/other.yaml": "kind: Organization\napiVersion: security.giantswarm.io/v1alpha1\nmetadata:\n  name: other\n"}},
		{name: "a file defines the object under any name", files: map[string]string{"organizations/renamed.yaml": org}, want: []string{"organizations/renamed.yaml"}},
		{name: "a later document of a file defines it", files: map[string]string{"organizations/all.yaml": "kind: ConfigMap\napiVersion: v1\nmetadata:\n  name: acme\n---\n" + org}, want: []string{"organizations/all.yaml"}},
		{name: "an item of a List defines it", files: map[string]string{"organizations/list.json": `{"apiVersion":"v1","kind":"List","items":[{"apiVersion":"security.giantswarm.io/v1alpha1","kind":"Organization","metadata":{"name":"acme"}}]}`}, want: []string{"organizations/list.json"}},
		{name: "the same kind in another group is another object", files: map[string]string{"organizations/other-group.yaml": "kind: Organization\napiVersion: example.com/v1\nmetadata:\n  name: acme\n"}},
		{name: "an encrypted name may be the object", files: map[string]string{"organizations/sealed.yaml": "kind: Organization\napiVersion: security.giantswarm.io/v1alpha1\nmetadata:\n  name: ENC[AES256_GCM,data:x]\n"}, want: []string{"organizations/sealed.yaml"}},
		{name: "a substituted name may be the object", files: map[string]string{"organizations/substituted.yaml": "kind: Organization\napiVersion: security.giantswarm.io/v1alpha1\nmetadata:\n  name: ${org}\n"}, want: []string{"organizations/substituted.yaml"}},
		{name: "a kustomization that renames may define it", files: map[string]string{organizationsKust: "namePrefix: ac\nresources:\n  - me.yaml\n", "organizations/me.yaml": "kind: Organization\napiVersion: security.giantswarm.io/v1alpha1\nmetadata:\n  name: me\n"}, want: []string{organizationsKust}},
		{name: "a kustomization that loads from outside the directory may define it", files: map[string]string{organizationsKust: "resources:\n  - ../shared\n"}, want: []string{organizationsKust}},
		{name: "a kustomization listing the directory's own files defines nothing", files: map[string]string{organizationsKust: "resources:\n  - other.yaml\n  - sub/\n"}},
		{name: "a file that does not parse defines nothing", files: map[string]string{"organizations/README.md": "# acme: {\n"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := map[string][]byte{"elsewhere/acme.yaml": []byte(org)}
			for p, c := range tc.files {
				files[p] = []byte(c)
			}
			f := forgetest.NewRemote()
			f.AddBranch(repo, mainBranch, files)
			sha, err := f.Head(t.Context(), repo, mainBranch)
			require.NoError(t, err)
			got, err := DefiningFiles(t.Context(), f, repo, sha, organizationsDir, organization("acme"))
			require.NoError(t, err)
			require.Equal(t, tc.want, got)
		})
	}
}

func TestDefiningFilesMatchesTheNamespace(t *testing.T) {
	cm := &unstructured.Unstructured{}
	cm.SetAPIVersion("v1")
	cm.SetKind("ConfigMap")
	cm.SetNamespace("team")
	cm.SetName("settings")
	f := forgetest.NewRemote()
	f.AddBranch(repo, mainBranch, map[string][]byte{
		"apps/other-namespace.yaml": []byte("apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: settings\n  namespace: other\n"),
		"apps/no-namespace.yaml":    []byte("apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: settings\n"),
	})
	got, err := DefiningFiles(t.Context(), f, repo, mainBranch, "apps", cm)
	require.NoError(t, err)
	require.Equal(t, []string{"apps/no-namespace.yaml"}, got)
}

func TestDefiningFilesIncludesNamespaceTransformations(t *testing.T) {
	object := &unstructured.Unstructured{}
	object.SetAPIVersion("v1")
	object.SetKind("ConfigMap")
	object.SetNamespace("team")
	object.SetName("settings")
	remote := forgetest.NewRemote()
	remote.AddBranch(repo, mainBranch, map[string][]byte{
		"apps/kustomization.yaml": []byte("namespace: team\nresources: [settings.yaml]\n"),
		"apps/settings.yaml":      []byte("apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: settings\n  namespace: other\n"),
	})
	files, err := DefiningFiles(t.Context(), remote, repo, mainBranch, "apps", object)
	require.NoError(t, err)
	require.Equal(t, []string{"apps/kustomization.yaml"}, files)
}
