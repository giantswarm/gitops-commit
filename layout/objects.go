package layout

import (
	"errors"
	"fmt"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	sigsyaml "sigs.k8s.io/yaml"

	"github.com/giantswarm/gitops-commit/manifest"
)

// ErrDuplicateFile is returned when two objects of a change map to the same
// file.
var ErrDuplicateFile = errors.New("two objects map to one file")

// ObjectFiles turns change into the files Build takes: write holds each
// object of change.Apply as manifest.Desired renders it, at its file in dir,
// and remove holds the file of each object of change.Remove. name returns the
// name an object's file is named after, which dir.ObjectFile turns into the
// path (so a Secret still lands in a secret file); nil names each file after
// its object's name.
func ObjectFiles(dir Directory, change manifest.Change, name func(*unstructured.Unstructured) string) (write map[string][]byte, remove []string, err error) {
	if err := dir.validate(); err != nil {
		return nil, nil, err
	}
	if name == nil {
		name = (*unstructured.Unstructured).GetName
	}
	seen := map[string]string{}
	file := func(obj *unstructured.Unstructured) (string, error) {
		if obj == nil || obj.GetAPIVersion() == "" || obj.GetKind() == "" || obj.GetName() == "" {
			return "", errors.New("layout: an object of the change has no apiVersion, kind or name")
		}
		n := name(obj)
		if !segment(n) {
			return "", fmt.Errorf("layout: the file name %q of %s %q is not one path segment", n, obj.GetKind(), obj.GetName())
		}
		p := dir.ObjectFile(obj.GetKind(), n)
		what := obj.GetKind() + " " + obj.GetNamespace() + "/" + obj.GetName()
		if other, ok := seen[p]; ok {
			return "", fmt.Errorf("%w: %s and %s both map to %s", ErrDuplicateFile, other, what, p)
		}
		seen[p] = what
		return p, nil
	}
	write = make(map[string][]byte, len(change.Apply))
	for _, obj := range change.Apply {
		p, err := file(obj)
		if err != nil {
			return nil, nil, err
		}
		raw, err := sigsyaml.Marshal(manifest.Desired(obj).Object)
		if err != nil {
			return nil, nil, fmt.Errorf("layout: render %s %q: %w", obj.GetKind(), obj.GetName(), err)
		}
		write[p] = raw
	}
	for _, obj := range change.Remove {
		p, err := file(obj)
		if err != nil {
			return nil, nil, err
		}
		remove = append(remove, p)
	}
	return write, remove, nil
}
