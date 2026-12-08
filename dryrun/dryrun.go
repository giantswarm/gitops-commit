// Package dryrun asks the cluster whether it would accept a GitOps change from
// the caller, before the change goes to Git. Every object in Apply is server-side
// applied, and when Prune is true every object in Remove is deleted, both
// with DryRunAll and the caller's client: RBAC and
// admission decide for the caller's identity exactly as for a real write, and
// nothing is persisted. The change must be committed with the same identity,
// or the check proves nothing about the commit.
//
// The package reads no GitOps controller object, so it holds for Flux, Argo
// CD or any other controller.
package dryrun

import (
	"context"
	"errors"
	"fmt"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/discovery/cached/memory"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/restmapper"

	"github.com/giantswarm/gitops-commit/internal/describe"
	"github.com/giantswarm/gitops-commit/manifest"
)

// ErrRefused is the cluster refusing at least one object of a change for the
// caller's identity: RBAC (Forbidden), an admission policy (Forbidden or
// Invalid) or an admission webhook's denial (the code the webhook chose). The
// error Check returns also wraps each refusal, so apierrors.IsForbidden,
// apierrors.ReasonForError and apierrors.APIStatus read the first one.
var ErrRefused = errors.New("the cluster refuses the change")

// Checker asks one cluster whether it accepts changes from one caller.
type Checker struct {
	// Client is the caller's dynamic client.
	Client dynamic.Interface
	// Mapper maps the objects' kinds to resources.
	Mapper meta.RESTMapper
	// FieldManager names the server-side apply.
	FieldManager string
}

// NewChecker returns a Checker whose Mapper reads the cluster's discovery,
// cached for the Checker's lifetime and refreshed when a kind is not found.
func NewChecker(client dynamic.Interface, discoveryClient discovery.DiscoveryInterface, fieldManager string) Checker {
	return Checker{Client: client, Mapper: restmapper.NewDeferredDiscoveryRESTMapper(memory.NewMemCacheClient(discoveryClient)), FieldManager: fieldManager}
}

// Validate reports a Checker without its client, mapper or field manager.
func (c Checker) Validate() error {
	if c.Client == nil || c.Mapper == nil || c.FieldManager == "" {
		return errors.New("dry run: client, REST mapper and field manager are required")
	}
	return nil
}

// Check dry-runs change with the caller's client.
//
// It returns nil when the cluster accepts every object, and an error wrapping
// ErrRefused that names each refused object otherwise. A namespace that does
// not exist yet is an error: admission cannot validate its objects until the
// namespace exists. An object to prune that is already gone passes.
// A namespaced object without a namespace, a kind the mapper does not know
// and a request that fails are
// errors without ErrRefused: the cluster did not answer for the caller.
//
// Applied objects pass through manifest.Desired, as do the files rendered
// for Git. File removals are checked as deletions only when change.Prune is true.
func (c Checker) Check(ctx context.Context, change manifest.Change) error {
	if err := c.Validate(); err != nil {
		return err
	}
	var refusals, failures []error
	for _, obj := range change.Apply {
		collect(&refusals, &failures, apply(ctx, c.Client, c.Mapper, c.FieldManager, obj))
	}
	if change.Prune {
		for _, obj := range change.Remove {
			collect(&refusals, &failures, prune(ctx, c.Client, c.Mapper, obj))
		}
	}
	if len(failures) > 0 {
		return errors.Join(append(failures, refusals...)...)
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
	desired := manifest.Desired(obj)
	_, err = resource.Apply(ctx, obj.GetName(), desired, metav1.ApplyOptions{FieldManager: fieldManager, Force: true, DryRun: []string{metav1.DryRunAll}})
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
	case apierrors.IsForbidden(err) || apierrors.IsInvalid(err) || deniedByWebhook(err):
		return outcome{refused: fmt.Errorf("%s %s: %w", action, describe.Object(obj), err)}
	default:
		return outcome{failed: fmt.Errorf("dry run %s %s: %w", action, describe.Object(obj), err)}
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
		return nil, fmt.Errorf("dry run: %s has no namespace", describe.Object(obj))
	}
	return client.Resource(mapping.Resource).Namespace(obj.GetNamespace()), nil
}

// deniedByWebhook reports an admission webhook's denial. The API server keeps
// the code the webhook chose, at least 400, and prefixes the message with
// `admission webhook "<name>" denied the request` (k8s.io/apiserver's
// webhook errors.ToStatusErr); a webhook that does not support dry run is a
// 400 without that prefix, a failure to answer rather than a refusal.
func deniedByWebhook(err error) bool {
	var status apierrors.APIStatus
	if !errors.As(err, &status) {
		return false
	}
	message := status.Status().Message
	return strings.HasPrefix(message, `admission webhook "`) && strings.Contains(message, `" denied the request`)
}
