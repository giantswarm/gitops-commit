// Package target answers where a commit about a live object goes: the
// repository, branch and directory its file lives in (an edit), or where a new
// object in a namespace goes. A Resolver reads the GitOps objects on the
// cluster with the clients the caller passes in; it holds no credentials of
// its own, and the caller cannot name a repository.
//
// The package holds what every GitOps tool shares: Target, Controller and the
// Resolver interface. Each tool's resolver lives in its own package, Flux's
// in target/flux, so another tool is another Resolver without a change in
// the callers.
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
// that cannot confirm them: it is not found, it has recorded no inventory yet, or
// the object's inventory id is ambiguous. It is an ErrNotApplied: there is no
// target. A caller that refuses a live write on an object GitOps may still
// apply can tell it apart with errors.Is.
var ErrUnconfirmed = fmt.Errorf("%w: labels unconfirmed", ErrNotApplied)

// ErrControllerNotFound is returned when an object's labels name a GitOps
// object that does not exist. It is an ErrUnconfirmed: whatever applied the
// object was deleted, so nothing applies it from a file any more, which a
// caller that refuses only what GitOps may still apply tells apart with
// errors.Is.
var ErrControllerNotFound = fmt.Errorf("%w: the GitOps object is not found", ErrUnconfirmed)

// ErrNotPruned is returned when an object's labels name a GitOps object that
// no longer applies it and does not prune it: its file left Git, and the
// object stays on the cluster. It is an ErrNotApplied.
var ErrNotPruned = fmt.Errorf("%w: kept on the cluster", ErrNotApplied)

// ErrRendered is returned for an object a release renders (a Flux
// HelmRelease): its manifest is a chart's output, not a file of its own. It is
// an ErrNotApplied.
var ErrRendered = fmt.Errorf("%w: rendered by a release", ErrNotApplied)

// ErrAmbiguous is returned for a namespace that more than one GitOps object
// applies into: a new object there has no one directory, and the caller
// does not pick one.
var ErrAmbiguous = errors.New("several GitOps objects apply into the namespace")

// ErrTargetNamespace is returned for a namespace whose applying Kustomization
// sets spec.targetNamespace to another namespace: a new object in its
// directory would land in that other namespace.
var ErrTargetNamespace = errors.New("kustomization moves objects to another namespace")

// Target is where a commit goes and what lands it after the merge.
type Target struct {
	// Location is the repository, branch and directory the files live in.
	provenance.Location
	// Controller is the GitOps object that applies the location.
	Controller Controller
}

// Controller is the GitOps object that applies a location once a change is
// merged: a Flux Kustomization, or another tool's equivalent.
type Controller struct {
	// Object is the controller object as the resolver read it from the
	// cluster.
	Object *unstructured.Unstructured
	// Prunes reports whether pruning is enabled for the controller.
	// Per-object policies may still retain objects.
	Prunes bool
	// Transforms reports controller configuration that can change manifest
	// content or identity before apply. A direct-object dry run cannot
	// authorize the resulting objects without rendering them.
	Transforms bool
	// TargetNamespace is the namespace the controller sets on every
	// namespaced object it applies, in place of the manifest's; empty when
	// it keeps each manifest's namespace. It is no transformation for the
	// objects of that namespace (Transforms), apart from what the override
	// still changes in them: a manifest of another namespace, and a
	// RoleBinding or ClusterRoleBinding subject named default.
	TargetNamespace string
}

// Resolver returns the commit target of a live object or of a new object.
type Resolver interface {
	// Successful targets must report controller-side transformations in
	// Controller.Transforms, separately from transformations in source files.
	// ForObject returns the target of obj, an object read from the cluster
	// the resolver reads objects on: where its file lives. ErrNotApplied
	// when no GitOps tool applies obj from a file.
	ForObject(ctx context.Context, obj *unstructured.Unstructured) (Target, error)
	// ForNamespace returns the target of a new object in namespace: the
	// directory that applies the namespace, or, for a namespace that no
	// GitOps tool applies, the one directory a GitOps tool applies into it.
	// ErrNotApplied when there is none, ErrAmbiguous when there are several.
	ForNamespace(ctx context.Context, namespace string) (Target, error)
}
