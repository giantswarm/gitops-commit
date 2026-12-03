package layout

import (
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/yaml"
)

func TestClusterDecryptionServiceAccount(t *testing.T) {
	for _, serviceAccount := range []string{"", "kms-reader"} {
		t.Run("serviceAccount="+serviceAccount, func(t *testing.T) {
			organization := owner(true)
			if serviceAccount != "" {
				if err := unstructured.SetNestedField(organization.Controller.Object.Object, serviceAccount, "spec", "decryption", "serviceAccountName"); err != nil {
					t.Fatal(err)
				}
			}
			created, err := NewCluster(organization, mc1, acme, wc1)
			if err != nil {
				t.Fatal(err)
			}
			rendered, err := created.fluxKustomization()
			if err != nil {
				t.Fatal(err)
			}
			var object map[string]any
			if err := yaml.Unmarshal(rendered, &object); err != nil {
				t.Fatal(err)
			}
			got, found, err := unstructured.NestedString(object, "spec", "decryption", "serviceAccountName")
			if err != nil || got != serviceAccount || found != (serviceAccount != "") {
				t.Fatalf("decryption.serviceAccountName = %q, %v, %v; want %q", got, found, err, serviceAccount)
			}
		})
	}
}
