package layout

import (
	"bytes"
	"errors"
	"fmt"
	"io"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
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

// ErrSharedFile refuses to rewrite or remove an object's file that holds
// more than that object: the other documents would go with it.
var ErrSharedFile = errors.New("the file holds more than the object")

// OwnFile returns nil when content, an object's file, holds one document and
// that document is obj or may be (see DefiningFiles), and ErrSharedFile
// otherwise: a writer that rewrites or removes the file then changes nothing
// but obj.
func OwnFile(content []byte, obj *unstructured.Unstructured) error {
	decoder := kubeyaml.NewYAMLOrJSONDecoder(bytes.NewReader(content), 4096)
	var docs []map[string]any
	for {
		var doc map[string]any
		err := decoder.Decode(&doc)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("%w: it does not parse", ErrSharedFile)
		}
		if doc != nil {
			docs = append(docs, doc)
		}
	}
	switch {
	case len(docs) != 1:
		return fmt.Errorf("%w: it holds %d documents", ErrSharedFile, len(docs))
	case !documentDefines(docs[0], obj) || docs[0]["items"] != nil:
		return fmt.Errorf("%w: its document is not %s %s", ErrSharedFile, obj.GetKind(), obj.GetName())
	}
	return nil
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
