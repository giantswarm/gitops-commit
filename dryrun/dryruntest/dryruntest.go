// Package dryruntest makes client-go's fake dynamic client answer the dry
// runs of dryrun.Checker as the API server does, for the tests of code that
// checks a change as the caller.
package dryruntest

import (
	"errors"
	"slices"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"
)

// Answer makes client answer a server-side apply and a delete sent with
// DryRunAll as the API server does: the apply returns the object it was
// sent, the delete removes nothing, and neither persists. Other requests
// reach the client's reactors as before.
func Answer(client *dynamicfake.FakeDynamicClient) {
	client.PrependReactor("patch", "*", func(action k8stesting.Action) (bool, runtime.Object, error) {
		patch, ok := action.(k8stesting.PatchActionImpl)
		if !ok || patch.PatchType != types.ApplyPatchType || !slices.Contains(patch.PatchOptions.DryRun, metav1.DryRunAll) {
			return false, nil, nil
		}
		obj := &unstructured.Unstructured{}
		if err := obj.UnmarshalJSON(patch.Patch); err != nil {
			return true, nil, err
		}
		return true, obj, nil
	})
	client.PrependReactor("delete", "*", func(action k8stesting.Action) (bool, runtime.Object, error) {
		del, ok := action.(k8stesting.DeleteActionImpl)
		if !ok || !slices.Contains(del.DeleteOptions.DryRun, metav1.DryRunAll) {
			return false, nil, nil
		}
		return true, nil, nil
	})
}

// Refuse makes client refuse every verb request on resource as RBAC refuses
// a caller without that verb: "patch" for the apply of a dry run, "delete"
// for its prune. It takes precedence over Answer.
func Refuse(client *dynamicfake.FakeDynamicClient, verb string, resource schema.GroupVersionResource) {
	client.PrependReactor(verb, resource.Resource, func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(resource.GroupResource(), "", errors.New("the caller may not "+verb+" "+resource.Resource))
	})
}
