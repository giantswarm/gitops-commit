package layout

import (
	"errors"
	"path"
	"testing"
)

const (
	parentDir   = "clusters/org-acme"
	ownDir      = parentDir + "/model-manager"
	ownFile     = ownDir + "/llama.yaml"
	ownKust     = ownDir + "/" + KustomizationFile
	listsOwn    = "resources:\n  - model-manager/\n"
	listsOther  = "resources:\n  - other/\n"
	ownResource = "resources:\n  - llama.yaml\n"
)

func TestBuildRefusesKustomizationFilesItCannotKeepCorrect(t *testing.T) {
	for name, base := range map[string]map[string][]byte{
		"two kustomization files in the writer's directory": {ownKust: []byte(ownResource), ownDir + "/kustomization.yml": []byte(ownResource)},
		"another name in the writer's directory":            {ownDir + "/Kustomization": []byte(ownResource)},
		"two kustomization files in the parent":             {parentDir + "/" + KustomizationFile: []byte(listsOwn), parentDir + "/Kustomization": []byte(listsOwn)},
		"another name in the parent that does not list it":  {parentDir + "/kustomization.yml": []byte(listsOther)},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Build(t.Context(), seed(t, base), dir(), map[string][]byte{ownFile: []byte("kind: ConfigMap\n")}, nil)
			if !errors.Is(err, ErrKustomizationFile) {
				t.Fatalf("Build: %v, want ErrKustomizationFile", err)
			}
		})
	}
}

func TestBuildKeepsTheDirectoryAParentOfAnotherNameLists(t *testing.T) {
	base := map[string][]byte{
		parentDir + "/kustomization.yml": []byte(listsOwn),
		ownKust:                          []byte(ownResource),
		ownFile:                          []byte("kind: ConfigMap\n"),
	}
	plan, err := Build(t.Context(), seed(t, base), dir(), nil, []string{ownFile})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	change := plan.Change()
	kust, kept := change.Files[ownKust]
	if !kept || kust == nil {
		t.Fatalf("the writer's kustomization.yaml is removed (%q, %v), want it kept with no resources", kust, kept)
	}
	if resources, err := Resources(kust); err != nil || len(resources) != 0 {
		t.Errorf("kept kustomization.yaml lists %v (%v), want nothing", resources, err)
	}
	if _, touched := change.Files[parentDir+"/kustomization.yml"]; touched {
		t.Error("Build changed the parent's kustomization file of another name")
	}
}

func TestBuildKeepsAParentWithoutKustomizationFile(t *testing.T) {
	base := map[string][]byte{ownKust: []byte(ownResource), ownFile: []byte("kind: ConfigMap\n")}
	plan, err := Build(t.Context(), seed(t, base), dir(), nil, []string{ownFile})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	change := plan.Change()
	if content, ok := change.Files[ownKust]; !ok || content != nil {
		t.Errorf("the emptied directory's kustomization.yaml = %q, %v; want it removed", content, ok)
	}
	if content := change.Files[path.Join(parentDir, KeepFile)]; content == nil {
		t.Errorf("no %s in the parent: the merge could remove the path a Kustomization builds", KeepFile)
	}

	base[path.Join(parentDir, KeepFile)] = []byte("kept\n")
	plan, err = Build(t.Context(), seed(t, base), dir(), nil, []string{ownFile})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if _, ok := plan.Change().Files[path.Join(parentDir, KeepFile)]; ok {
		t.Errorf("Build rewrote the parent's existing %s", KeepFile)
	}
}

func TestBuildAddsNoKeepFileWhereNoneIsNeeded(t *testing.T) {
	for name, base := range map[string]map[string][]byte{
		"parent with a kustomization.yaml": {parentDir + "/" + KustomizationFile: []byte(listsOwn), ownKust: []byte(ownResource), ownFile: []byte("x")},
		"directory not emptied":            {ownKust: []byte("resources:\n  - llama.yaml\n  - other.yaml\n"), ownFile: []byte("x"), ownDir + "/other.yaml": []byte("y")},
	} {
		t.Run(name, func(t *testing.T) {
			plan, err := Build(t.Context(), seed(t, base), dir(), nil, []string{ownFile})
			if err != nil {
				t.Fatalf("Build: %v", err)
			}
			if _, ok := plan.Change().Files[path.Join(parentDir, KeepFile)]; ok {
				t.Errorf("Build added %s", KeepFile)
			}
		})
	}
}
