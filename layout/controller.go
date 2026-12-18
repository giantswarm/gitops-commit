package layout

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"path"
	"reflect"
	"slices"

	yamlv3 "gopkg.in/yaml.v3"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// Controller places a manifest beside the directory it reconciles. The parent
// Kustomization lists the controller file, and the controller owns the directory.
func Controller(manifest []byte) Option {
	return func(options *options) { options.controller = append([]byte{}, manifest...) }
}

func (b *builder) controller(content []byte, emptied, clusterLayout bool) error {
	var desired unstructured.Unstructured
	if !clusterLayout || !emptied {
		var err error
		desired, err = decodeController(content)
		if err != nil {
			return fmt.Errorf("layout: decode %s controller: %w", b.dir.Path(), err)
		}
	}
	entry := b.dir.Name + ".yaml"
	filePath := path.Join(b.dir.Directory, entry)
	old, err := b.read(filePath)
	if err != nil {
		return err
	}
	var same bool
	if old != nil && !clusterLayout {
		current, err := decodeController(old)
		if err != nil {
			return fmt.Errorf("layout: decode %s: %w", filePath, err)
		}
		if current.GroupVersionKind().GroupKind() != desired.GroupVersionKind().GroupKind() ||
			current.GetName() != desired.GetName() || current.GetNamespace() != desired.GetNamespace() {
			return fmt.Errorf("layout: %s belongs to a different controller", filePath)
		}
		same = reflect.DeepEqual(current.Object, desired.Object)
	}
	parent, err := b.kustomizationOf(b.dir.Directory)
	if err != nil {
		return err
	}
	if parent == nil {
		if emptied && old == nil {
			return nil
		}
		if !clusterLayout {
			return fmt.Errorf("layout: %s needs a parent Kustomization to list %s", b.dir.Path(), entry)
		}
		parent = &kustomizationFile{path: path.Join(b.dir.Directory, KustomizationFile)}
	}
	resources, err := Resources(parent.content)
	if err != nil {
		return fmt.Errorf("layout: %s: %w", parent.path, err)
	}
	bases, err := listOf(parent.content, basesKey)
	if err != nil {
		return fmt.Errorf("layout: %s: %w", parent.path, err)
	}
	if !clusterLayout && (slices.ContainsFunc(resources, b.isDirectory) || slices.ContainsFunc(bases, b.isDirectory)) {
		return fmt.Errorf("layout: %s already lists %s directly", parent.path, b.dir.Name)
	}
	isEntry := func(resource string) bool { return path.Clean(resource) == entry }
	switch {
	case emptied:
		if old != nil {
			b.plan.changes[filePath] = nil
			b.plan.Files = append(b.plan.Files, File{Path: filePath, Action: Remove})
		}
		if !slices.ContainsFunc(resources, isEntry) && !slices.ContainsFunc(bases, isEntry) {
			return nil
		}
		updated, err := WithResources(parent.content, slices.DeleteFunc(resources, isEntry))
		if err != nil {
			return err
		}
		if slices.ContainsFunc(bases, isEntry) {
			updated, err = withList(updated, basesKey, slices.DeleteFunc(bases, isEntry))
			if err != nil {
				return err
			}
		}
		b.put(parent.path, parent.content, updated)
	default:
		if same || clusterLayout && equivalentFluxKustomizations(old, content) {
			content = old
		}
		b.put(filePath, old, content)
		if slices.ContainsFunc(resources, isEntry) || slices.ContainsFunc(bases, isEntry) {
			return nil
		}
		updated, err := WithResources(parent.content, append(resources, entry))
		if err != nil {
			return err
		}
		b.put(parent.path, parent.content, updated)
	}
	return nil
}

func decodeController(content []byte) (unstructured.Unstructured, error) {
	decoder := yamlv3.NewDecoder(bytes.NewReader(content))
	var object unstructured.Unstructured
	if err := decoder.Decode(&object.Object); err != nil {
		return object, err
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return object, errors.New("expected one manifest")
	}
	if object.GetAPIVersion() == "" || object.GetKind() == "" || object.GetName() == "" {
		return object, errors.New("apiVersion, kind and metadata.name are required")
	}
	return object, nil
}
