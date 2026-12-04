package layout

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"path"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	kubeyaml "k8s.io/apimachinery/pkg/util/yaml"

	"github.com/giantswarm/gitops-commit/forge"
	"github.com/giantswarm/gitops-commit/provenance"
)

// RevisionReader lists and reads a repository's files at one revision.
type RevisionReader interface {
	forge.Lister
	forge.Reader
}

// kustomizeTransforms are the kustomization keys that rename, patch, generate
// or pull in objects, so that a file of the directory can define an object
// none of its documents names.
var kustomizeTransforms = []string{
	"namespace", "namePrefix", "nameSuffix", "patches", "patchesStrategicMerge", "patchesJson6902",
	"replacements", "transformers", "generators", "helmCharts", "vars",
	"configMapGenerator", "secretGenerator",
}

// kustomizeEntries are the kustomization keys whose entries load files.
var kustomizeEntries = []string{resourcesKey, basesKey, "components"}

// DefiningFiles returns the files under dir at ref that define obj or may
// define it, sorted by path; none when no file does. Pass a commit SHA as
// ref (forge.HeadReader) so the list and every read see one revision. It is
// the check before an object is deleted once the change removing its file
// merged: Flux applies the object again while any of these files is there.
//
// A file defines obj when one of its YAML or JSON documents, or an item of
// a List, has obj's API group, kind and name, and obj's namespace or none (a
// kustomization or the GitOps controller can set it). A document whose
// apiVersion, kind, name or namespace is SOPS-encrypted or holds a
// ${substitution} may define it. A kustomization file may define it when it
// renames, patches or generates objects, loads entries from outside dir, or
// does not parse. Every other file that does not parse defines nothing, as
// kustomize cannot build it.
func DefiningFiles(ctx context.Context, r RevisionReader, repo provenance.Repository, ref, dir string, obj *unstructured.Unstructured) ([]string, error) {
	if obj == nil || obj.GetKind() == "" || obj.GetName() == "" {
		return nil, errors.New("layout: the object has no kind or name")
	}
	paths, err := r.ListFiles(ctx, repo, ref, dir)
	if err != nil {
		return nil, err
	}
	var defining []string
	for _, p := range paths {
		content, err := r.ReadFile(ctx, repo, ref, p)
		if errors.Is(err, forge.ErrFileNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if isKustomizationFile(path.Base(p)) {
			if mayTransform(content, path.Dir(p), dir) {
				defining = append(defining, p)
			}
			continue
		}
		if defines(content, obj) {
			defining = append(defining, p)
		}
	}
	return defining, nil
}

// defines reports whether a document of content, or an item of a List in
// it, is obj or may be.
func defines(content []byte, obj *unstructured.Unstructured) bool {
	decoder := kubeyaml.NewYAMLOrJSONDecoder(bytes.NewReader(content), 4096)
	for {
		var doc map[string]any
		if err := decoder.Decode(&doc); err != nil {
			return false
		}
		if documentDefines(doc, obj) {
			return true
		}
	}
}

func documentDefines(doc map[string]any, obj *unstructured.Unstructured) bool {
	if doc == nil {
		return false
	}
	if items, ok := doc["items"].([]any); ok && strings.HasSuffix(fmt.Sprint(doc["kind"]), "List") {
		for _, item := range items {
			if m, ok := item.(map[string]any); ok && documentDefines(m, obj) {
				return true
			}
		}
		return false
	}
	u := unstructured.Unstructured{Object: doc}
	apiVersion, _ := doc["apiVersion"].(string)
	kind, _ := doc["kind"].(string)
	group := ""
	if gv, err := schema.ParseGroupVersion(apiVersion); err == nil {
		group = gv.Group
	}
	switch {
	case !opaque(apiVersion) && group != obj.GroupVersionKind().Group:
		return false
	case !opaque(kind) && kind != obj.GetKind():
		return false
	case !opaque(u.GetName()) && u.GetName() != obj.GetName():
		return false
	}
	namespace := u.GetNamespace()
	return namespace == "" || opaque(namespace) || namespace == obj.GetNamespace()
}

// opaque reports whether a value is SOPS-encrypted or holds a substitution,
// so what it is once applied is unknown.
func opaque(value string) bool {
	return strings.HasPrefix(value, "ENC[") || strings.Contains(value, "${")
}

// mayTransform reports whether the kustomization file content in kdir may
// make an object none of the documents of dir names: it renames, patches or
// generates objects, loads an entry from outside dir, holds a substitution or
// an encrypted value, or does not parse.
func mayTransform(content []byte, kdir, dir string) bool {
	if opaque(string(content)) {
		return true
	}
	var k map[string]any
	if err := kubeyaml.Unmarshal(content, &k); err != nil {
		return true
	}
	for _, key := range kustomizeTransforms {
		if v, ok := k[key]; ok && v != nil {
			return true
		}
	}
	for _, key := range kustomizeEntries {
		entries, ok := k[key]
		if !ok || entries == nil {
			continue
		}
		list, ok := entries.([]any)
		if !ok {
			return true
		}
		for _, e := range list {
			entry, ok := e.(string)
			if !ok || leaves(entry, kdir, dir) {
				return true
			}
		}
	}
	return false
}

// leaves reports whether the kustomization entry, relative to kdir, loads
// from outside dir: a URL, an absolute path or a path out of dir.
func leaves(entry, kdir, dir string) bool {
	if strings.Contains(entry, "://") || strings.HasPrefix(entry, "/") || strings.HasPrefix(entry, "git@") || strings.HasPrefix(entry, "github.com/") {
		return true
	}
	joined := path.Join(kdir, entry)
	if joined == ".." || strings.HasPrefix(joined, "../") {
		return true
	}
	return dir != "" && joined != dir && !strings.HasPrefix(joined, dir+"/")
}
