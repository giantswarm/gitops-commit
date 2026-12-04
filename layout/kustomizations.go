package layout

import (
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
)

var kustomizationFiles = [...]string{KustomizationFile, "kustomization.yml", "Kustomization"}

const keepFile = ".gitkeep"

// ErrMultipleKustomizationFiles indicates an ambiguous Kustomize directory.
var ErrMultipleKustomizationFiles = errors.New("multiple kustomization files")

type kustomizationFile struct {
	path    string
	content []byte
}

func isKustomizationFile(name string) bool { return slices.Contains(kustomizationFiles[:], name) }

func (b *builder) checkTransformations() error {
	for _, directory := range []string{b.dir.Directory, b.dir.Path()} {
		file, err := b.kustomizationOf(directory)
		if err != nil {
			return err
		}
		if file == nil {
			continue
		}
		_, document, err := mapping(file.content)
		if err != nil {
			return err
		}
		for index := 0; index+1 < len(document.Content); index += 2 {
			key := document.Content[index].Value
			switch key {
			case "apiVersion", "kind", "metadata", resourcesKey:
			default:
				return fmt.Errorf("%w: %s sets %s", ErrUnsupportedKustomization, file.path, key)
			}
		}
	}
	return nil
}

func (b *builder) kustomizationOf(directory string) (*kustomizationFile, error) {
	var found []kustomizationFile
	for _, name := range kustomizationFiles {
		filePath := path.Join(directory, name)
		content, err := b.read(filePath)
		if err != nil {
			return nil, err
		}
		if content != nil {
			found = append(found, kustomizationFile{path: filePath, content: content})
		}
	}
	switch len(found) {
	case 0:
		return nil, nil
	case 1:
		return &found[0], nil
	}
	names := make([]string, len(found))
	for index, file := range found {
		names[index] = file.path
	}
	return nil, fmt.Errorf("%w: directory %q in %s contains %s", ErrMultipleKustomizationFiles, directory, b.dir.Repository, strings.Join(names, ", "))
}

func (b *builder) isDirectory(resource string) bool { return path.Clean(resource) == b.dir.Name }

// keepParent retains an auto-generated Flux build path after an actual
// removal. Git cannot represent an empty directory without a marker file.
func (b *builder) keepParent() error {
	if b.dir.Directory == "" {
		return nil
	}
	removed := slices.ContainsFunc(b.plan.Files, func(file File) bool {
		return file.Action == Remove && path.Dir(file.Path) == b.dir.Path() && isKustomizationFile(path.Base(file.Path))
	})
	if !removed {
		return nil
	}
	parent, err := b.kustomizationOf(b.dir.Directory)
	if err != nil || parent != nil {
		return err
	}
	marker := path.Join(b.dir.Directory, keepFile)
	old, err := b.read(marker)
	if err != nil || old != nil {
		return err
	}
	b.put(marker, nil, []byte{})
	return nil
}
