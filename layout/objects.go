package layout

import (
	"bytes"
	"errors"
	"fmt"
	"io"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	kubeyaml "k8s.io/apimachinery/pkg/util/yaml"
	sigsyaml "sigs.k8s.io/yaml"

	"github.com/giantswarm/gitops-commit/manifest"
)

// ErrDuplicateFile is returned when two objects of a change map to the same
// file.
var ErrDuplicateFile = errors.New("two objects map to one file")

// FileOf is the path of obj's file in the directory, as ObjectFiles names
// it: dir.ObjectFile of obj's kind and the name name returns, obj's own name
// when name is nil.
func (d Directory) FileOf(obj *unstructured.Unstructured, name func(*unstructured.Unstructured) string) (string, error) {
	if obj == nil || obj.GetAPIVersion() == "" || obj.GetKind() == "" || obj.GetName() == "" {
		return "", errors.New("layout: an object of the change has no apiVersion, kind or name")
	}
	if name == nil {
		name = (*unstructured.Unstructured).GetName
	}
	n := name(obj)
	if !segment(n) {
		return "", fmt.Errorf("layout: the file name %q of %s %q is not one path segment", n, obj.GetKind(), obj.GetName())
	}
	return d.ObjectFile(obj.GetKind(), n), nil
}

// ErrObjectFileMismatch refuses a file without one explicitly matching object.
var ErrObjectFileMismatch = errors.New("the file does not hold one matching object")

// CheckObjectFile requires one document with obj's API group, kind, name and
// namespace. An encrypted, substituted or incomplete identity is refused.
func CheckObjectFile(content []byte, obj *unstructured.Unstructured) error {
	if obj == nil || obj.GetAPIVersion() == "" || obj.GetKind() == "" || obj.GetName() == "" {
		return ErrObjectFileMismatch
	}
	decoder := kubeyaml.NewYAMLOrJSONDecoder(bytes.NewReader(content), 4096)
	var docs []map[string]any
	for {
		var doc map[string]any
		err := decoder.Decode(&doc)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("%w: it does not parse", ErrObjectFileMismatch)
		}
		if doc != nil {
			docs = append(docs, doc)
		}
	}
	switch {
	case len(docs) != 1:
		return fmt.Errorf("%w: it holds %d documents", ErrObjectFileMismatch, len(docs))
	case !explicitIdentity(docs[0], obj) || docs[0]["items"] != nil:
		return fmt.Errorf("%w: its document is not %s %s", ErrObjectFileMismatch, obj.GetKind(), obj.GetName())
	}
	return nil
}

func explicitIdentity(document map[string]any, object *unstructured.Unstructured) bool {
	manifest := &unstructured.Unstructured{Object: document}
	apiVersion := manifest.GetAPIVersion()
	groupVersion, err := schema.ParseGroupVersion(apiVersion)
	if err != nil || apiVersion == "" {
		return false
	}
	for _, value := range []string{apiVersion, manifest.GetKind(), manifest.GetName(), manifest.GetNamespace()} {
		if opaque(value) {
			return false
		}
	}
	return groupVersion.Group == object.GroupVersionKind().Group && manifest.GetKind() == object.GetKind() && manifest.GetName() == object.GetName() && manifest.GetNamespace() == object.GetNamespace()
}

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
	seen := map[string]string{}
	file := func(obj *unstructured.Unstructured) (string, error) {
		p, err := dir.FileOf(obj, name)
		if err != nil {
			return "", err
		}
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
