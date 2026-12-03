// Package manifest describes Kubernetes objects added to or removed from Git.
package manifest

import "k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

// Change describes repository changes and the controller's pruning policy.
type Change struct {
	// Apply are the objects whose manifests are created or updated.
	Apply []*unstructured.Unstructured
	// Remove identifies the objects whose manifests are removed from Git.
	Remove []*unstructured.Unstructured
	// Prune reports whether the controller deletes the removed objects.
	// It must match the resolved controller's policy.
	Prune bool
}
