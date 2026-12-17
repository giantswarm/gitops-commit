package flux

import (
	"errors"
	"fmt"
	"strings"

	kustomizev1 "github.com/fluxcd/kustomize-controller/api/v1"
	sourcev1 "github.com/fluxcd/source-controller/api/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
)

const kindKustomize = "Kustomization"

// ErrUnknownObject is returned by Add for an object that is neither a Flux
// Kustomization nor a Flux GitRepository, and by KustomizationOf for a
// controller that is not a Flux Kustomization.
var ErrUnknownObject = errors.New("not a flux kustomization or git repository")

// Add records one decoded Kubernetes object (the shape of `kubectl get -o
// json`, or an unstructured object's content) as a Kustomization or
// GitRepository. Any other apiVersion/kind is an error: the caller hands over
// the Flux objects it read, nothing else.
func (f *Objects) Add(obj map[string]any) error {
	object := unstructured.Unstructured{Object: obj}
	apiVersion := object.GetAPIVersion()
	group, _, _ := strings.Cut(apiVersion, "/")
	kind, name, namespace := object.GetKind(), object.GetName(), object.GetNamespace()
	if name == "" || namespace == "" {
		return fmt.Errorf("%s %s: metadata.name and metadata.namespace are required", apiVersion, kind)
	}
	switch {
	case group == kustomizev1.GroupVersion.Group && kind == kindKustomize:
		var decoded kustomizev1.Kustomization
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(obj, &decoded); err != nil {
			return fmt.Errorf("decode Kustomization %s/%s: %w", namespace, name, err)
		}
		spec := decoded.Spec
		// The layout uses the interval text as it appears in the parent object.
		interval, _, _ := unstructured.NestedString(obj, "spec", "interval")
		timeout, _, _ := unstructured.NestedString(obj, "spec", "timeout")
		f.Kustomizations = append(f.Kustomizations, Kustomization{
			Name:      name,
			Namespace: namespace,
			SourceRef: SourceRef{
				Kind:      spec.SourceRef.Kind,
				Name:      spec.SourceRef.Name,
				Namespace: spec.SourceRef.Namespace,
			},
			Path:               spec.Path,
			ServiceAccountName: spec.ServiceAccountName,
			Interval:           interval,
			Timeout:            timeout,
			Prune:              spec.Prune,
			Decryption:         decryptionFrom(spec.Decryption),
		})
	case group == sourcev1.GroupVersion.Group && kind == KindGitRepository:
		var decoded sourcev1.GitRepository
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(obj, &decoded); err != nil {
			return fmt.Errorf("decode GitRepository %s/%s: %w", namespace, name, err)
		}
		repo := GitRepository{Name: name, Namespace: namespace, URL: decoded.Spec.URL}
		if ref := decoded.Spec.Reference; ref != nil {
			repo.Branch = ref.Branch
			repo.Tag = ref.Tag
			repo.SemVer = ref.SemVer
			repo.RefName = ref.Name
			repo.Commit = ref.Commit
		}
		f.GitRepositories = append(f.GitRepositories, repo)
	default:
		return fmt.Errorf("%w: %s %s %s/%s", ErrUnknownObject, apiVersion, kind, namespace, name)
	}
	return nil
}

func decryptionFrom(source *kustomizev1.Decryption) *Decryption {
	if source == nil || source.Provider == "" {
		return nil
	}
	decryption := &Decryption{
		Provider:           source.Provider,
		ServiceAccountName: source.ServiceAccountName,
	}
	if source.SecretRef != nil {
		decryption.SecretRef = source.SecretRef.Name
	}
	return decryption
}
