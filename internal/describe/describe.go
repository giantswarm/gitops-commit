// Package describe names Kubernetes objects in messages, the same in every
// package of the module.
package describe

import (
	"fmt"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// Object names obj by kind, namespace and name: "ConfigMap team/settings",
// or "Namespace team" for a cluster-scoped object.
func Object(obj *unstructured.Unstructured) string {
	if obj.GetNamespace() == "" {
		return fmt.Sprintf("%s %s", obj.GetKind(), obj.GetName())
	}
	return fmt.Sprintf("%s %s/%s", obj.GetKind(), obj.GetNamespace(), obj.GetName())
}
