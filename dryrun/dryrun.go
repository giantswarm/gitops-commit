// Package dryrun asks the cluster whether it would accept a GitOps change from
// the caller, before the change goes to Git. Every object the GitOps
// controller would apply is server-side applied, and every object it would
// prune is deleted, both with DryRunAll and the client the caller passes:
// RBAC and admission decide for the identity it authenticates as (a person,
// an agent or another machine account) exactly as for a real write, and
// nothing is persisted. That identity should be the one the change is
// committed as, or the check proves nothing about the commit.
//
// The package reads no GitOps controller object, so it holds for Flux, Argo
// CD or any other controller.
package dryrun

import (
	"context"
	"errors"
	"fmt"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/dynamic"

	"github.com/giantswarm/gitops-commit/manifest"
)

// ErrRefused is the cluster refusing at least one object of a change for the
// caller's identity: RBAC (Forbidden) or admission (Forbidden or Invalid). The error
// Check returns also wraps each refusal, so apierrors.IsForbidden and
// apierrors.IsInvalid hold for the first one.
var ErrRefused = errors.New("the cluster refuses the change")

// Check dry-runs change with client, as the identity it authenticates as,
// mapping each
// object's kind with mapper. fieldManager names the server-side apply.
//
// It returns nil when the cluster accepts every object, and an error wrapping
// ErrRefused that names each refused object otherwise. A namespace that does
// not exist yet passes, because it arrives with the same change, and so does
// an object to prune that is already gone. A namespaced object without a
// namespace, a kind the mapper does not know and a request that fails are
// errors without ErrRefused: the cluster did not answer for the identity.
//
// An applied object is sent without metadata.managedFields and
// metadata.resourceVersion, as a file in Git carries neither: server-side
// apply rejects the first and takes the second as a precondition.
func Check(ctx context.Context, client dynamic.Interface, mapper meta.RESTMapper, fieldManager string, change manifest.Change) error {
	if client == nil || mapper == nil || fieldManager == "" {
		return errors.New("dry run: client, REST mapper and field manager are required")
	}
	var refusals, failures []error
	for _, obj := range change.Apply {
		collect(&refusals, &failures, apply(ctx, client, mapper, fieldManager, obj))
	}
	for _, obj := range change.Prune {
		collect(&refusals, &failures, prune(ctx, client, mapper, obj))
	}
	if len(failures) > 0 {
		return errors.Join(failures...)
	}
	if len(refusals) > 0 {
		return fmt.Errorf("%w: %w", ErrRefused, errors.Join(refusals...))
	}
	return nil
}

// outcome is one object's answer: refused by the cluster, or failed.
type outcome struct {
	refused error
	failed  error
}

func collect(refusals, failures *[]error, o outcome) {
	if o.failed != nil {
		*failures = append(*failures, o.failed)
	}
	if o.refused != nil {
		*refusals = append(*refusals, o.refused)
	}
}

func apply(ctx context.Context, client dynamic.Interface, mapper meta.RESTMapper, fieldManager string, obj *unstructured.Unstructured) outcome {
	resource, err := resourceFor(client, mapper, obj)
	if err != nil {
		return outcome{failed: err}
	}
	desired := obj.DeepCopy()
	unstructured.RemoveNestedField(desired.Object, "metadata", "managedFields")
	unstructured.RemoveNestedField(desired.Object, "metadata", "resourceVersion")
	_, err = resource.Apply(ctx, obj.GetName(), desired, metav1.ApplyOptions{FieldManager: fieldManager, Force: true, DryRun: []string{metav1.DryRunAll}})
	if isNamespaceNotFound(err) {
		return outcome{}
	}
	return answer("apply", obj, err)
}

func prune(ctx context.Context, client dynamic.Interface, mapper meta.RESTMapper, obj *unstructured.Unstructured) outcome {
	resource, err := resourceFor(client, mapper, obj)
	if err != nil {
		return outcome{failed: err}
	}
	err = resource.Delete(ctx, obj.GetName(), metav1.DeleteOptions{DryRun: []string{metav1.DryRunAll}})
	if apierrors.IsNotFound(err) {
		return outcome{}
	}
	return answer("prune", obj, err)
}

func answer(action string, obj *unstructured.Unstructured, err error) outcome {
	switch {
	case err == nil:
		return outcome{}
	case apierrors.IsForbidden(err) || apierrors.IsInvalid(err):
		return outcome{refused: fmt.Errorf("%s %s: %w", action, describe(obj), err)}
	default:
		return outcome{failed: fmt.Errorf("dry run %s %s: %w", action, describe(obj), err)}
	}
}

// resourceFor is the client for obj's resource, in obj's namespace when the
// resource is namespaced.
func resourceFor(client dynamic.Interface, mapper meta.RESTMapper, obj *unstructured.Unstructured) (dynamic.ResourceInterface, error) {
	if obj == nil {
		return nil, errors.New("dry run: nil object")
	}
	kind := obj.GroupVersionKind()
	if kind.Kind == "" || kind.Version == "" || obj.GetName() == "" {
		return nil, fmt.Errorf("dry run: object %q has no apiVersion, kind or name", obj.GetName())
	}
	mapping, err := mapper.RESTMapping(kind.GroupKind(), kind.Version)
	if err != nil {
		return nil, fmt.Errorf("dry run: map %s: %w", kind, err)
	}
	if mapping.Scope.Name() != meta.RESTScopeNameNamespace {
		return client.Resource(mapping.Resource), nil
	}
	if obj.GetNamespace() == "" {
		return nil, fmt.Errorf("dry run: %s has no namespace", describe(obj))
	}
	return client.Resource(mapping.Resource).Namespace(obj.GetNamespace()), nil
}

// isNamespaceNotFound reports a write refused because its namespace does not
// exist, as opposed to a resource the server does not serve.
func isNamespaceNotFound(err error) bool {
	var status apierrors.APIStatus
	if !apierrors.IsNotFound(err) || !errors.As(err, &status) {
		return false
	}
	details := status.Status().Details
	return details != nil && details.Kind == "namespaces"
}

func describe(obj *unstructured.Unstructured) string {
	if obj.GetNamespace() == "" {
		return fmt.Sprintf("%s %q", obj.GetKind(), obj.GetName())
	}
	return fmt.Sprintf("%s %s/%s", obj.GetKind(), obj.GetNamespace(), obj.GetName())
}
