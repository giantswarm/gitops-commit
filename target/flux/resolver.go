package flux

import (
	"context"
	"fmt"
	"slices"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"

	"github.com/giantswarm/gitops-commit/internal/describe"
	"github.com/giantswarm/gitops-commit/target"
)

// The labels kustomize-controller sets on every object a Kustomization
// applies.
const (
	LabelName      = "kustomize.toolkit.fluxcd.io/name"
	LabelNamespace = "kustomize.toolkit.fluxcd.io/namespace"
)

// The labels helm-controller sets on every object a HelmRelease renders.
const (
	LabelHelmReleaseName      = "helm.toolkit.fluxcd.io/name"
	LabelHelmReleaseNamespace = "helm.toolkit.fluxcd.io/namespace"
)

// pruneKey, as a label or an annotation set to pruneDisabled, makes
// kustomize-controller keep an object that leaves its Kustomization.
const (
	pruneKey      = "kustomize.toolkit.fluxcd.io/prune"
	pruneDisabled = "disabled"
)

// The Flux and core resources the resolver reads.
var (
	KustomizationGVR = schema.GroupVersionResource{Group: "kustomize.toolkit.fluxcd.io", Version: "v1", Resource: "kustomizations"}
	GitRepositoryGVR = schema.GroupVersionResource{Group: "source.toolkit.fluxcd.io", Version: "v1", Resource: "gitrepositories"}
	namespaceGVR     = schema.GroupVersionResource{Version: "v1", Resource: "namespaces"}
)

// Resolver is the target.Resolver for objects a Flux Kustomization applies
// from a GitRepository.
//
// Labels can be set by whoever may write an object, so they alone are no
// proof. An object counts as applied, and its labels as its target, only when
// the Kustomization the labels name lists the object in its inventory
// (status.inventory): forged labels yield target.ErrNotApplied, never another
// target. A Kustomization that is gone (target.ErrControllerNotFound) or has
// recorded no inventory yet cannot confirm the labels: target.ErrUnconfirmed,
// which is a target.ErrNotApplied. A Kustomization that does not list the
// object and does not prune it, by spec.prune or the object's
// kustomize.toolkit.fluxcd.io/prune: disabled, kept it on the cluster:
// target.ErrNotPruned. An object a HelmRelease renders has no file of its own:
// target.ErrRendered.
//
// An inventory names no cluster, so the Kustomization must also apply to the
// cluster the object lives on, whatever its inventory lists. For NewResolver that
// is the cluster Flux runs on: a Kustomization that applies to another
// cluster (spec.kubeConfig) does not apply the object. For NewRemoteResolver it
// is the cluster that the caller's kubeconfig Secret names: only a
// Kustomization that applies through that Secret does.
type Resolver struct {
	// kustomizations reads the Kustomizations and their GitRepositories, on
	// the cluster Flux runs on.
	kustomizations dynamic.Interface
	// objects reads the cluster the objects live on: the Namespace of
	// ForNamespace.
	objects dynamic.Interface
	// kubeConfig is the kubeconfig Secret through which Flux applies to the
	// objects' cluster; nil when the objects live on the cluster Flux runs on.
	kubeConfig *types.NamespacedName
	// kustomizationNamespaces are the namespaces whose Kustomizations
	// ForNamespace follows by spec.targetNamespace
	// (WithKustomizationNamespaces).
	kustomizationNamespaces []string
}

// Option configures a Resolver.
type Option func(*Resolver)

// WithKustomizationNamespaces makes ForNamespace answer for a Namespace that
// carries no Flux labels, which something else created: the one Kustomization
// of namespaces whose spec.targetNamespace names it. Only those namespaces
// are read, so only who may write Kustomizations there decides where such a
// namespace's commits go; the client needs list on Kustomizations in each.
// Without it, such a Namespace is target.ErrNotApplied.
func WithKustomizationNamespaces(namespaces ...string) Option {
	return func(f *Resolver) {
		for _, namespace := range namespaces {
			if namespace != "" && !slices.Contains(f.kustomizationNamespaces, namespace) {
				f.kustomizationNamespaces = append(f.kustomizationNamespaces, namespace)
			}
		}
	}
}

// NewResolver returns the resolver that reads the Namespace, the
// Kustomization and its GitRepository with client: the manager's ServiceAccount, on the
// cluster Flux runs on.
func NewResolver(client dynamic.Interface, opts ...Option) *Resolver {
	return newResolver(&Resolver{kustomizations: client, objects: client}, opts)
}

func newResolver(f *Resolver, opts []Option) *Resolver {
	for _, opt := range opts {
		opt(f)
	}
	return f
}

// NewRemoteResolver returns the resolver for objects on another cluster,
// which Flux applies to through a Kustomization's spec.kubeConfig. It reads
// the Kustomization and its GitRepository with kustomizations, on the cluster
// Flux runs on, and the Namespace of ForNamespace with objects, on the
// objects' cluster; both normally use the manager's ServiceAccount.
//
// kubeConfig names the objects' cluster as the Kustomizations name it: the
// kubeconfig Secret, by namespace and name. A Kustomization counts only when
// it lives in that namespace and its spec.kubeConfig.secretRef names that
// Secret. One without spec.kubeConfig, or one that names another Secret or a
// ConfigMap (spec.kubeConfig.configMapRef), does not apply the object:
// target.ErrNotApplied. The key in the Secret (secretRef.key) is not compared: a
// Secret that holds the kubeconfigs of two clusters names both.
func NewRemoteResolver(kustomizations, objects dynamic.Interface, kubeConfig types.NamespacedName, opts ...Option) *Resolver {
	return newResolver(&Resolver{kustomizations: kustomizations, objects: objects, kubeConfig: &kubeConfig}, opts)
}

var _ target.Resolver = (*Resolver)(nil)

// ForObject implements target.Resolver.
func (f *Resolver) ForObject(ctx context.Context, obj *unstructured.Unstructured) (target.Target, error) {
	r, err := f.resolve(ctx, obj)
	return r.Target, err
}

// ControllerOf returns the Kustomization that applies obj: the one obj's
// labels name, when it applies to obj's cluster and lists obj in its
// inventory. It stops before the Kustomization's source, so a source that
// gives no commit target, or that cannot be read, does not change the answer.
// Otherwise the error is the one ForObject returns for those labels.
func (f *Resolver) ControllerOf(ctx context.Context, obj *unstructured.Unstructured) (target.Controller, error) {
	what := describe.Object(obj)
	labels := obj.GetLabels()
	name, namespace := labels[LabelName], labels[LabelNamespace]
	if name == "" || namespace == "" {
		if release := labels[LabelHelmReleaseName]; release != "" {
			return target.Controller{}, fmt.Errorf("%w: HelmRelease %s/%s renders %s", target.ErrRendered, labels[LabelHelmReleaseNamespace], release, what)
		}
		return target.Controller{}, fmt.Errorf("%w: %s carries no %s and %s labels", target.ErrNotApplied, what, LabelName, LabelNamespace)
	}
	if f.kubeConfig != nil && namespace != f.kubeConfig.Namespace {
		return target.Controller{}, fmt.Errorf("%w: %s is labelled as applied by Kustomization %s/%s, which cannot apply through Secret %s: a Kustomization's spec.kubeConfig names a Secret in its own namespace", target.ErrNotApplied, what, namespace, name, f.kubeConfig)
	}
	ks, err := f.kustomizations.Resource(KustomizationGVR).Namespace(namespace).Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return target.Controller{}, fmt.Errorf("%w: %s is labelled as applied by Kustomization %s/%s, which does not exist", target.ErrControllerNotFound, what, namespace, name)
	}
	if err != nil {
		return target.Controller{}, fmt.Errorf("get Kustomization %s/%s: %w", namespace, name, err)
	}
	if err := f.appliesHere(ks, fmt.Sprintf("Kustomization %s/%s, named by the labels of %s,", namespace, name, what)); err != nil {
		return target.Controller{}, err
	}
	entries, recorded, _ := unstructured.NestedSlice(ks.Object, "status", "inventory", "entries")
	if !recorded {
		return target.Controller{}, fmt.Errorf("%w: Kustomization %s/%s, named by the labels of %s, has recorded no inventory", target.ErrUnconfirmed, namespace, name, what)
	}
	if ambiguous(obj) {
		return target.Controller{}, fmt.Errorf("%w: the name of %s contains %q, which Flux's inventory also uses for a colon in an RBAC name", target.ErrUnconfirmed, what, colonTranscoded)
	}
	if !lists(entries, obj) {
		reason := target.ErrNotApplied
		if prune, _, _ := unstructured.NestedBool(ks.Object, "spec", "prune"); !prune || pruneOff(obj) {
			reason = target.ErrNotPruned
		}
		return target.Controller{}, fmt.Errorf("%w: Kustomization %s/%s, named by the labels of %s, does not list it in its inventory", reason, namespace, name, what)
	}
	return controller(ks, obj.GetNamespace())
}

// Inventory returns the objects Kustomization namespace/name lists in its
// inventory (status.inventory), as kustomize-controller reads it to prune and
// garbage-collect (inventory.ListMetaInventory): each object carries the
// entry's apiVersion, kind, namespace and name. Whether Flux deletes them is
// the Kustomization's spec.prune, spec.deletionPolicy and each object's
// kustomize.toolkit.fluxcd.io/prune label or annotation, which the caller
// reads. A Kustomization that does not exist lists nothing. One that has
// recorded no inventory is target.ErrUnconfirmed, and one that applies to
// another cluster than the objects' (spec.kubeConfig, as for ControllerOf)
// is target.ErrNotApplied: its objects live on a cluster the caller does not
// check.
func (f *Resolver) Inventory(ctx context.Context, namespace, name string) ([]*unstructured.Unstructured, error) {
	ks, err := f.kustomizations.Resource(KustomizationGVR).Namespace(namespace).Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get Kustomization %s/%s: %w", namespace, name, err)
	}
	if err := f.appliesHere(ks, fmt.Sprintf("Kustomization %s/%s", namespace, name)); err != nil {
		return nil, err
	}
	entries, recorded, _ := unstructured.NestedSlice(ks.Object, "status", "inventory", "entries")
	if !recorded {
		return nil, fmt.Errorf("%w: Kustomization %s/%s has recorded no inventory", target.ErrUnconfirmed, namespace, name)
	}
	objects := make([]*unstructured.Unstructured, 0, len(entries))
	for _, e := range entries {
		entry, _ := e.(map[string]any)
		id, _ := entry["id"].(string)
		version, _ := entry["v"].(string)
		obj, err := inventoryObject(id, version)
		if err != nil {
			return nil, fmt.Errorf("Kustomization %s/%s: %w", namespace, name, err)
		}
		objects = append(objects, obj)
	}
	return objects, nil
}

// inventoryObject is the object an inventory entry names, parsed as
// fluxcd/cli-utils object.ParseObjMetadata parses its id: the namespace up to
// the first separator, the kind after the last, the group before that, and
// the name in between, with colonTranscoded read as a colon and no separator
// left. version is the entry's v.
func inventoryObject(id, version string) (*unstructured.Unstructured, error) {
	invalid := fmt.Errorf("inventory entry %q is not namespace_name_group_kind", id)
	namespace, rest, ok := strings.Cut(id, "_")
	if !ok {
		return nil, invalid
	}
	rest, kind, ok := cutLast(rest, "_")
	if !ok {
		return nil, invalid
	}
	rawName, group, ok := cutLast(rest, "_")
	name := strings.ReplaceAll(rawName, colonTranscoded, ":")
	if !ok || strings.Contains(name, "_") {
		return nil, invalid
	}
	obj := &unstructured.Unstructured{}
	obj.SetGroupVersionKind(schema.GroupVersionKind{Group: group, Version: version, Kind: kind})
	obj.SetNamespace(namespace)
	obj.SetName(name)
	return obj, nil
}

// cutLast is strings.Cut at the last instance of sep.
func cutLast(s, sep string) (before, after string, found bool) {
	if i := strings.LastIndex(s, sep); i >= 0 {
		return s[:i], s[i+len(sep):], true
	}
	return s, "", false
}

// resolve is ForObject with the Kustomization's spec.targetNamespace.
func (f *Resolver) resolve(ctx context.Context, obj *unstructured.Unstructured) (resolved, error) {
	c, err := f.ControllerOf(ctx, obj)
	if err != nil {
		return resolved{}, err
	}
	return f.target(ctx, c)
}

// ForNamespace implements Resolver: the target of the Namespace object
// itself, refused when its Kustomization moves objects to another namespace.
// With WithKustomizationNamespaces, a Namespace that carries no Flux labels,
// which something else created, is applied into by the one Kustomization of
// those namespaces whose spec.targetNamespace names it (byTargetNamespace).
func (f *Resolver) ForNamespace(ctx context.Context, namespace string) (target.Target, error) {
	ns, err := f.objects.Resource(namespaceGVR).Get(ctx, namespace, metav1.GetOptions{})
	if err != nil {
		return target.Target{}, fmt.Errorf("get namespace %s: %w", namespace, err)
	}
	if !labelled(ns) && len(f.kustomizationNamespaces) > 0 {
		return f.byTargetNamespace(ctx, namespace)
	}
	t, err := f.resolve(ctx, ns)
	if err != nil {
		return target.Target{}, err
	}
	if t.targetNamespace != "" && t.targetNamespace != namespace {
		return target.Target{}, fmt.Errorf("%w: Kustomization %s/%s applies namespace %s but sets spec.targetNamespace %s", target.ErrTargetNamespace, t.Controller.Object.GetNamespace(), t.Controller.Object.GetName(), namespace, t.targetNamespace)
	}
	t.Controller.Transforms = transforms(t.Controller.Object, namespace)
	return t.Target, nil
}

// labelled reports whether obj carries a label of kustomize-controller or
// helm-controller: something claims to apply or render it.
func labelled(obj *unstructured.Unstructured) bool {
	labels := obj.GetLabels()
	return labels[LabelName] != "" || labels[LabelNamespace] != "" || labels[LabelHelmReleaseName] != "" || labels[LabelHelmReleaseNamespace] != ""
}

// byTargetNamespace is the target of a new object in namespace, which no
// Kustomization lists: the directory of the one Kustomization of
// f.kustomizationNamespaces that applies to the objects' cluster and sets
// spec.targetNamespace to namespace, so that whatever it applies lands there.
// For NewRemoteResolver only the kubeconfig Secret's namespace can hold one,
// as for appliesHere. A suspended Kustomization, or one being deleted,
// applies no merge and does not count. None is target.ErrNotApplied; more
// than one is target.ErrAmbiguous, so a second Kustomization never redirects
// a commit. A list that fails, a refused one too, is an error.
func (f *Resolver) byTargetNamespace(ctx context.Context, namespace string) (target.Target, error) {
	var candidates []unstructured.Unstructured
	for _, in := range f.kustomizationNamespaces {
		if f.kubeConfig != nil && in != f.kubeConfig.Namespace {
			continue
		}
		list, err := f.kustomizations.Resource(KustomizationGVR).Namespace(in).List(ctx, metav1.ListOptions{})
		if err != nil {
			return target.Target{}, fmt.Errorf("list Kustomizations in %s: %w", in, err)
		}
		candidates = append(candidates, list.Items...)
	}
	var found []*unstructured.Unstructured
	for i := range candidates {
		ks := &candidates[i]
		if into, _, _ := unstructured.NestedString(ks.Object, "spec", "targetNamespace"); into != namespace {
			continue
		}
		if suspended, _, _ := unstructured.NestedBool(ks.Object, "spec", "suspend"); suspended || ks.GetDeletionTimestamp() != nil {
			continue
		}
		if f.appliesHere(ks, "") != nil {
			continue
		}
		found = append(found, ks)
	}
	switch len(found) {
	case 0:
		return target.Target{}, fmt.Errorf("%w: namespace %s carries no %s and %s labels, and no Kustomization in %s sets spec.targetNamespace %s", target.ErrNotApplied, namespace, LabelName, LabelNamespace, strings.Join(f.kustomizationNamespaces, ", "), namespace)
	case 1:
	default:
		names := make([]string, 0, len(found))
		for _, ks := range found {
			names = append(names, ks.GetNamespace()+"/"+ks.GetName())
		}
		slices.Sort(names)
		return target.Target{}, fmt.Errorf("%w: Kustomizations %s all set spec.targetNamespace %s", target.ErrAmbiguous, strings.Join(names, ", "), namespace)
	}
	c, err := controller(found[0], namespace)
	if err != nil {
		return target.Target{}, err
	}
	t, err := f.target(ctx, c)
	return t.Target, err
}

// appliesHere returns target.ErrNotApplied, with the reason, when the Kustomization
// ks applies to another cluster than the one the objects live on: for
// NewResolver, any spec.kubeConfig; for NewRemoteResolver, anything but a secretRef
// that names f.kubeConfig. named describes ks in the message.
func (f *Resolver) appliesHere(ks *unstructured.Unstructured, named string) error {
	kubeConfig, _, _ := unstructured.NestedMap(ks.Object, "spec", "kubeConfig")
	secret, _, _ := unstructured.NestedString(kubeConfig, "secretRef", "name")
	configMap, _, _ := unstructured.NestedString(kubeConfig, "configMapRef", "name")
	if f.kubeConfig == nil {
		if len(kubeConfig) > 0 {
			return fmt.Errorf("%w: %s applies to another cluster (spec.kubeConfig)", target.ErrNotApplied, named)
		}
		return nil
	}
	switch {
	case len(kubeConfig) == 0:
		return fmt.Errorf("%w: %s applies to its own cluster (no spec.kubeConfig), not through Secret %s", target.ErrNotApplied, named, f.kubeConfig)
	case ks.GetNamespace() != f.kubeConfig.Namespace:
		return fmt.Errorf("%w: %s cannot apply through Secret %s: a Kustomization's spec.kubeConfig names a Secret in its own namespace", target.ErrNotApplied, named, f.kubeConfig)
	case configMap != "":
		return fmt.Errorf("%w: %s applies through ConfigMap %s/%s (spec.kubeConfig.configMapRef), not through Secret %s", target.ErrNotApplied, named, ks.GetNamespace(), configMap, f.kubeConfig)
	case secret == "" || secret != f.kubeConfig.Name:
		return fmt.Errorf("%w: %s applies through Secret %s/%s, not through Secret %s", target.ErrNotApplied, named, ks.GetNamespace(), secret, f.kubeConfig)
	}
	return nil
}

// resolved is a target.Target with the Kustomization's spec.targetNamespace.
type resolved struct {
	target.Target
	targetNamespace string
}

// controller is the target.Controller of the Kustomization ks, for objects of
// namespace ("" for cluster-scoped ones).
func controller(ks *unstructured.Unstructured, namespace string) (target.Controller, error) {
	k, err := KustomizationOf(target.Controller{Object: ks})
	if err != nil {
		return target.Controller{}, err
	}
	into, _, _ := unstructured.NestedString(ks.Object, "spec", "targetNamespace")
	return target.Controller{Object: ks, Prunes: k.Prune, Transforms: transforms(ks, namespace), TargetNamespace: into}, nil
}

// transforms reports whether the Kustomization ks changes the manifests of
// objects of namespace before it applies them. A spec.targetNamespace equal
// to namespace leaves them as they are: they already live there, and the
// caller checks the rest through target.Controller.TargetNamespace.
func transforms(ks *unstructured.Unstructured, namespace string) bool {
	for _, field := range []string{"commonMetadata", "postBuild", "namePrefix", "nameSuffix", "patches", "images", "targetNamespace", "buildMetadata", "components"} {
		value, found, _ := unstructured.NestedFieldNoCopy(ks.Object, "spec", field)
		switch {
		case !found || value == nil:
		case field == "targetNamespace" && namespace != "" && value == namespace:
		default:
			return true
		}
	}
	return false
}

// target follows the Kustomization c to its GitRepository and resolves the
// location.
func (f *Resolver) target(ctx context.Context, c target.Controller) (resolved, error) {
	var flux Objects
	if err := flux.Add(c.Object.Object); err != nil {
		return resolved{}, err
	}
	k := flux.Kustomizations[0]
	if k.SourceRef.Kind == KindGitRepository {
		srcNamespace := k.SourceRef.Namespace
		if srcNamespace == "" {
			srcNamespace = k.Namespace
		}
		repo, err := f.kustomizations.Resource(GitRepositoryGVR).Namespace(srcNamespace).Get(ctx, k.SourceRef.Name, metav1.GetOptions{})
		switch {
		case err == nil:
			if err := flux.Add(repo.Object); err != nil {
				return resolved{}, err
			}
		case !apierrors.IsNotFound(err):
			return resolved{}, fmt.Errorf("get GitRepository %s/%s: %w", srcNamespace, k.SourceRef.Name, err)
		}
		// A missing GitRepository is ErrNotFound from Resolve.
	}
	loc, err := flux.Resolve(k.Namespace, k.Name)
	if err != nil {
		return resolved{}, err
	}
	targetNamespace, _, _ := unstructured.NestedString(c.Object.Object, "spec", "targetNamespace")
	return resolved{Target: target.Target{Location: loc, Controller: c}, targetNamespace: targetNamespace}, nil
}

// pruneOff reports whether obj opts out of pruning with the prune label or
// annotation.
func pruneOff(obj *unstructured.Unstructured) bool {
	return obj.GetLabels()[pruneKey] == pruneDisabled || obj.GetAnnotations()[pruneKey] == pruneDisabled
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
