// Package manifest holds a GitOps change as Kubernetes objects: what the
// GitOps controller applies and prunes once the change is merged. The same
// Change is checked against the cluster (dryrun) and written to Git.
package manifest

import (
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// Change is a change to the objects a GitOps controller manages.
type Change struct {
	// Apply are the objects the controller creates or updates.
	Apply []*unstructured.Unstructured
	// Prune are the objects the controller deletes. Only their apiVersion,
	// kind, namespace and name are read.
	Prune []*unstructured.Unstructured
}
