package manifest

import "k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

// Desired copies obj without server metadata or known controller tracking
// keys. User-authored controller settings are preserved. It cannot reconstruct
// the original source manifest or distinguish defaulted fields in a live object.
func Desired(obj *unstructured.Unstructured) *unstructured.Unstructured {
	if obj == nil {
		return nil
	}
	desired := obj.DeepCopy()
	unstructured.RemoveNestedField(desired.Object, "status")
	for _, field := range []string{"uid", "resourceVersion", "generation", "creationTimestamp", "deletionTimestamp", "deletionGracePeriodSeconds", "managedFields", "selfLink"} {
		unstructured.RemoveNestedField(desired.Object, "metadata", field)
	}
	labels := desired.GetLabels()
	for _, key := range []string{
		"kustomize.toolkit.fluxcd.io/name", "kustomize.toolkit.fluxcd.io/namespace",
		"helm.toolkit.fluxcd.io/name", "helm.toolkit.fluxcd.io/namespace",
		"argocd.argoproj.io/instance",
	} {
		delete(labels, key)
	}
	if len(labels) == 0 {
		labels = nil
	}
	desired.SetLabels(labels)
	annotations := desired.GetAnnotations()
	for _, key := range []string{"kubectl.kubernetes.io/last-applied-configuration", "argocd.argoproj.io/tracking-id", "argocd.argoproj.io/installation-id"} {
		delete(annotations, key)
	}
	if len(annotations) == 0 {
		annotations = nil
	}
	desired.SetAnnotations(annotations)
	return desired
}
