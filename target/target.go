// Package target answers where a commit about a live object goes: the
// repository, branch and directory its file lives in (an edit), or where a new
// object in a namespace goes. A Resolver reads the GitOps objects on the
// cluster with the client the caller passes in; it holds no credentials of its
// own, and the caller cannot name a repository.
//
// Flux is the only implementation. Another GitOps tool can be added as another
// Resolver without a change in the callers.
package target

import (
	"context"
	"errors"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/giantswarm/gitops-commit/provenance"
)

// ErrNotApplied is returned for an object, or a namespace, that no GitOps
// tool applies from a file: it has no target. The message says why.
var ErrNotApplied = errors.New("not GitOps-applied")

// ErrTargetNamespace is returned for a namespace whose applying Kustomization
// sets spec.targetNamespace to another namespace: a new object in its
// directory would land in that other namespace.
var ErrTargetNamespace = errors.New("kustomization moves objects to another namespace")

// Target is where a commit goes and what lands it after the merge.
type Target struct {
	// Location is the repository, branch and directory the files live in.
	provenance.Location
	// Kustomization is the Flux Kustomization that applies the directory.
	Kustomization provenance.Kustomization
}

// Resolver returns the commit target of a live object or of a new object.
type Resolver interface {
	// ForObject returns the target of obj, an object read from the cluster:
	// where its file lives. ErrNotApplied when no GitOps tool applies obj
	// from a file.
	ForObject(ctx context.Context, obj *unstructured.Unstructured) (Target, error)
	// ForNamespace returns the target of a new object in namespace: the
	// directory that applies the namespace. ErrNotApplied when no GitOps
	// tool applies the namespace from a file.
	ForNamespace(ctx context.Context, namespace string) (Target, error)
}
