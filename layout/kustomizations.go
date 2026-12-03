package layout

import (
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
)

// KustomizationFiles are the names Kustomize reads a directory's
// kustomization from.
var KustomizationFiles = []string{KustomizationFile, "kustomization.yml", "Kustomization"}

// KeepFile keeps a directory in Git when its last file goes, so the merge
// does not remove a path a Flux Kustomization builds.
const KeepFile = ".gitkeep"

// keepContent is KeepFile's content.
const keepContent = "# Keeps this path in git when it has no other file: Flux generates its kustomization and prunes what left it.\n"

// ErrKustomizationFile is returned for a directory whose kustomization files
// Build cannot keep correct: more than one (Kustomize refuses the directory),
// another name in the writer's directory (Build writes a kustomization.yaml
// beside it), or another name in its parent that does not list the writer's
// directory (Flux would not apply it).
var ErrKustomizationFile = errors.New("kustomization file Build cannot keep correct")

// kustomizationFile is a directory's kustomization file on the base branch.
type kustomizationFile struct {
	path    string
	content []byte
}

// kustomizationOf returns dir's one kustomization file on the base branch,
// nil when it has none, and ErrKustomizationFile when it has more than one.
func (b *builder) kustomizationOf(dir string) (*kustomizationFile, error) {
	var found []kustomizationFile
	for _, name := range KustomizationFiles {
		p := path.Join(dir, name)
		raw, err := b.read(p)
		if err != nil {
			return nil, err
		}
		if raw != nil {
			found = append(found, kustomizationFile{path: p, content: raw})
		}
	}
	switch len(found) {
	case 0:
		return nil, nil
	case 1:
		return &found[0], nil
	}
	paths := make([]string, len(found))
	for i, k := range found {
		paths[i] = k.path
	}
	return nil, fmt.Errorf("%w: %s in %s has %s; Kustomize refuses a directory with more than one, so Flux applies nothing of it: keep one, named %s", ErrKustomizationFile, where(dir), b.dir.Repository, strings.Join(paths, ", "), KustomizationFile)
}

// kustomizations checks the writer's directory and its parent before the
// plan. It returns whether the parent has a kustomization file of another
// name that lists the writer's directory: the directory then stays, with an
// empty kustomization.yaml, when its last file goes.
func (b *builder) kustomizations() (keepDirectory bool, err error) {
	own, err := b.kustomizationOf(b.dir.Path())
	if err != nil {
		return false, err
	}
	if own != nil && path.Base(own.path) != KustomizationFile {
		return false, fmt.Errorf("%w: %s in %s has %s and no %s; Build writes a %s beside it, which Kustomize refuses: rename it to %s", ErrKustomizationFile, where(b.dir.Path()), b.dir.Repository, own.path, KustomizationFile, KustomizationFile, KustomizationFile)
	}
	parent, err := b.kustomizationOf(b.dir.Directory)
	if err != nil || parent == nil || path.Base(parent.path) == KustomizationFile {
		return false, err
	}
	entries, err := Resources(parent.content)
	if err != nil {
		return false, fmt.Errorf("%w: %s in %s does not parse as a kustomization: %w", ErrKustomizationFile, parent.path, b.dir.Repository, err)
	}
	if slices.ContainsFunc(entries, b.isDirectory) {
		return true, nil
	}
	return false, fmt.Errorf("%w: %s in %s has %s and no %s, and it does not list %s: Flux builds only what it lists, and Build lists a directory only in a %s; rename it to %s, or add %s/ to its resources", ErrKustomizationFile, where(b.dir.Directory), b.dir.Repository, parent.path, KustomizationFile, b.dir.Name, KustomizationFile, KustomizationFile, b.dir.Name)
}

// isDirectory reports whether a kustomization resource is the writer's
// directory.
func (b *builder) isDirectory(resource string) bool {
	return strings.TrimSuffix(strings.TrimPrefix(resource, "./"), "/") == b.dir.Name
}

// keepParent adds KeepFile to a parent without any kustomization file when
// the plan empties the writer's directory: Flux generates the parent's
// kustomization, and the merge would otherwise remove a path a Kustomization
// builds. The repository's root, and a parent that already holds KeepFile,
// need none.
func (b *builder) keepParent() error {
	if b.dir.Directory == "" {
		return nil
	}
	parent, err := b.kustomizationOf(b.dir.Directory)
	if err != nil || parent != nil {
		return err
	}
	marker := path.Join(b.dir.Directory, KeepFile)
	old, err := b.read(marker)
	if err != nil || old != nil {
		return err
	}
	b.put(marker, nil, []byte(keepContent))
	return nil
}

func where(dir string) string {
	if dir == "" {
		return "the repository root"
	}
	return dir
}
