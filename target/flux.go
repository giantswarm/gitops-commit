package target

import (
	"context"
	"fmt"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"

	"github.com/giantswarm/gitops-commit/provenance"
)

// The labels kustomize-controller sets on every object a Kustomization
// applies.
const (
	LabelKustomizeName      = "kustomize.toolkit.fluxcd.io/name"
	LabelKustomizeNamespace = "kustomize.toolkit.fluxcd.io/namespace"
)

// The Flux and core resources the Flux resolver reads.
var (
	KustomizationGVR = schema.GroupVersionResource{Group: "kustomize.toolkit.fluxcd.io", Version: "v1", Resource: "kustomizations"}
	GitRepositoryGVR = schema.GroupVersionResource{Group: "source.toolkit.fluxcd.io", Version: "v1", Resource: "gitrepositories"}
	namespaceGVR     = schema.GroupVersionResource{Version: "v1", Resource: "namespaces"}
)

// Flux is the Resolver for objects a Flux Kustomization applies from a
// GitRepository.
//
// Labels can be set by whoever may write an object, so they alone are no
// proof. An object counts as applied, and its labels as its target, only when
// the Kustomization the labels name lists the object in its inventory
// (status.inventory): forged labels yield ErrNotApplied, never another
// target. A Kustomization that is gone or has recorded no inventory yet
// cannot confirm the labels: ErrUnconfirmed, which is an ErrNotApplied. An
// object a HelmRelease renders has no file of its own and is not applied from
// a file either.
//
// The object must live on the cluster the client reads: an inventory names
// no cluster, so a Kustomization that applies to another cluster
// (spec.kubeConfig) does not apply the object, whatever its inventory lists.
type Flux struct {
	client dynamic.Interface
}

// NewFlux returns the Flux resolver that reads the Namespace, the
// Kustomization and its GitRepository with client: the caller's own, on the
// cluster Flux runs on.
func NewFlux(client dynamic.Interface) *Flux {
	return &Flux{client: client}
}

var _ Resolver = (*Flux)(nil)

// ForObject implements Resolver.
func (f *Flux) ForObject(ctx context.Context, obj *unstructured.Unstructured) (Target, error) {
	r, err := f.resolve(ctx, obj)
	return r.Target, err
}

// resolve is ForObject with the Kustomization's spec.targetNamespace.
func (f *Flux) resolve(ctx context.Context, obj *unstructured.Unstructured) (resolved, error) {
	what := describe(obj)
	labels := obj.GetLabels()
	name, namespace := labels[LabelKustomizeName], labels[LabelKustomizeNamespace]
	if name == "" || namespace == "" {
		return resolved{}, fmt.Errorf("%w: %s carries no %s and %s labels", ErrNotApplied, what, LabelKustomizeName, LabelKustomizeNamespace)
	}
	ks, err := f.client.Resource(KustomizationGVR).Namespace(namespace).Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return resolved{}, fmt.Errorf("%w: %s is labelled as applied by Kustomization %s/%s, which does not exist", ErrUnconfirmed, what, namespace, name)
	}
	if err != nil {
		return resolved{}, fmt.Errorf("get Kustomization %s/%s: %w", namespace, name, err)
	}
	if secret, _, _ := unstructured.NestedString(ks.Object, "spec", "kubeConfig", "secretRef", "name"); secret != "" {
		return resolved{}, fmt.Errorf("%w: Kustomization %s/%s, named by the labels of %s, applies to another cluster (spec.kubeConfig)", ErrNotApplied, namespace, name, what)
	}
	entries, recorded, _ := unstructured.NestedSlice(ks.Object, "status", "inventory", "entries")
	if !recorded {
		return resolved{}, fmt.Errorf("%w: Kustomization %s/%s, named by the labels of %s, has recorded no inventory", ErrUnconfirmed, namespace, name, what)
	}
	if ambiguous(obj) {
		return resolved{}, fmt.Errorf("%w: the name of %s contains %q, which Flux's inventory also uses for a colon in an RBAC name", ErrUnconfirmed, what, colonTranscoded)
	}
	if !lists(entries, obj) {
		return resolved{}, fmt.Errorf("%w: Kustomization %s/%s, named by the labels of %s, does not list it in its inventory", ErrNotApplied, namespace, name, what)
	}
	return f.target(ctx, ks)
}

// ForNamespace implements Resolver: the target of the Namespace object
// itself, refused when its Kustomization moves objects to another namespace.
func (f *Flux) ForNamespace(ctx context.Context, namespace string) (Target, error) {
	ns, err := f.client.Resource(namespaceGVR).Get(ctx, namespace, metav1.GetOptions{})
	if err != nil {
		return Target{}, fmt.Errorf("get namespace %s: %w", namespace, err)
	}
	t, err := f.resolve(ctx, ns)
	if err != nil {
		return Target{}, err
	}
	if t.targetNamespace != "" && t.targetNamespace != namespace {
		return Target{}, fmt.Errorf("%w: Kustomization %s/%s applies namespace %s but sets spec.targetNamespace %s", ErrTargetNamespace, t.Kustomization.Namespace, t.Kustomization.Name, namespace, t.targetNamespace)
	}
	return t.Target, nil
}

// resolved is a Target with the Kustomization's spec.targetNamespace.
type resolved struct {
	Target
	targetNamespace string
}

// target follows the Kustomization ks to its GitRepository and resolves the
// location with provenance.
func (f *Flux) target(ctx context.Context, ks *unstructured.Unstructured) (resolved, error) {
	var flux provenance.Flux
	if err := flux.Add(ks.Object); err != nil {
		return resolved{}, err
	}
	k := flux.Kustomizations[0]
	if k.SourceRef.Kind == provenance.KindGitRepository {
		srcNamespace := k.SourceRef.Namespace
		if srcNamespace == "" {
			srcNamespace = k.Namespace
		}
		repo, err := f.client.Resource(GitRepositoryGVR).Namespace(srcNamespace).Get(ctx, k.SourceRef.Name, metav1.GetOptions{})
		switch {
		case err == nil:
			if err := flux.Add(repo.Object); err != nil {
				return resolved{}, err
			}
		case !apierrors.IsNotFound(err):
			return resolved{}, fmt.Errorf("get GitRepository %s/%s: %w", srcNamespace, k.SourceRef.Name, err)
		}
		// A missing GitRepository is provenance.ErrNotFound from Resolve.
	}
	loc, err := flux.Resolve(k.Namespace, k.Name)
	if err != nil {
		return resolved{}, err
	}
	targetNamespace, _, _ := unstructured.NestedString(ks.Object, "spec", "targetNamespace")
	return resolved{Target: Target{Location: loc, Kustomization: k}, targetNamespace: targetNamespace}, nil
}

// rbacGroup is the API group of the kinds whose names Flux's inventory
// transcodes: a colon in a Role, ClusterRole, RoleBinding or ClusterRoleBinding
// name is written as colonTranscoded (fluxcd/cli-utils ObjMetadata.String).
const (
	rbacGroup       = "rbac.authorization.k8s.io"
	colonTranscoded = "__"
)

// transcoded reports whether Flux's inventory transcodes obj's name.
func transcoded(obj *unstructured.Unstructured) bool {
	gvk := obj.GroupVersionKind()
	switch gvk.Kind {
	case "Role", "ClusterRole", "RoleBinding", "ClusterRoleBinding":
		return gvk.Group == rbacGroup
	}
	return false
}

// ambiguous reports whether obj's inventory id would also be the id of
// another object: an RBAC name with colonTranscoded in it reads the same as
// the name with a colon there.
func ambiguous(obj *unstructured.Unstructured) bool {
	return transcoded(obj) && strings.Contains(obj.GetName(), colonTranscoded)
}

// lists reports whether the inventory entries name obj: an entry's id is
// kustomize-controller's namespace_name_group_kind, the namespace empty for a
// cluster-scoped object, the group empty for the core API, and a colon in an
// RBAC name transcoded.
func lists(entries []any, obj *unstructured.Unstructured) bool {
	gvk := obj.GroupVersionKind()
	name := obj.GetName()
	if transcoded(obj) {
		name = strings.ReplaceAll(name, ":", colonTranscoded)
	}
	id := strings.Join([]string{obj.GetNamespace(), name, gvk.Group, gvk.Kind}, "_")
	for _, e := range entries {
		if entry, _ := e.(map[string]any); entry["id"] == id {
			return true
		}
	}
	return false
}

// describe names obj in a message.
func describe(obj *unstructured.Unstructured) string {
	if obj.GetNamespace() == "" {
		return fmt.Sprintf("%s %s", obj.GetKind(), obj.GetName())
	}
	return fmt.Sprintf("%s %s/%s", obj.GetKind(), obj.GetNamespace(), obj.GetName())
}
