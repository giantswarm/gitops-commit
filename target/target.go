// Package target answers where a commit about a live object goes: the
// repository, branch and directory its file lives in (an edit), or where a new
// object in a namespace goes. A Resolver reads the GitOps objects on the
// cluster with the clients the caller passes in; it holds no credentials of
// its own, and the caller cannot name a repository.
//
// Flux is the only implementation: NewFlux for objects on the cluster Flux
// runs on, NewFluxRemote for objects on a cluster Flux applies to through a
// Kustomization's spec.kubeConfig. Another GitOps tool can be added as
// another Resolver without a change in the callers.
package target

import (
	"context"
	"errors"
	"fmt"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/giantswarm/gitops-commit/provenance"
)

// ErrNotApplied is returned for an object, or a namespace, that no GitOps
// tool applies from a file: it has no target. The message says why.
var ErrNotApplied = errors.New("not GitOps-applied")

// ErrUnconfirmed is returned when an object's labels name a GitOps object
// that cannot confirm them: it is gone, it has recorded no inventory yet, or
// the object's inventory id is ambiguous. It is an ErrNotApplied: there is no
// target. A caller that refuses a live write on an object GitOps may still
// apply can tell it apart with errors.Is.
var ErrUnconfirmed = fmt.Errorf("%w: labels unconfirmed", ErrNotApplied)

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
	// ForObject returns the target of obj, an object read from the cluster
	// the resolver reads objects on: where its file lives. ErrNotApplied
	// when no GitOps tool applies obj from a file.
	ForObject(ctx context.Context, obj *unstructured.Unstructured) (Target, error)
	// ForNamespace returns the target of a new object in namespace: the
	// directory that applies the namespace. ErrNotApplied when no GitOps
	// tool applies the namespace from a file.
	ForNamespace(ctx context.Context, namespace string) (Target, error)
}
