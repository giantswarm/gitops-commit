// Package flux resolves the commit target of an object a Flux Kustomization
// applies from a GitRepository, and holds the Flux objects and names the
// resolution reads. Resolver implements target.Resolver: NewResolver for
// objects on the cluster Flux runs on, NewRemoteResolver for objects on a
// cluster Flux applies to through a Kustomization's spec.kubeConfig.
package flux

import (
	"errors"
	"fmt"
	"strings"

	"github.com/giantswarm/gitops-commit/provenance"
	"github.com/giantswarm/gitops-commit/target"
)

// KindGitRepository is the only Flux source kind a commit can target.
const KindGitRepository = "GitRepository"

var (
	// ErrNotFound is returned when the named Kustomization or the
	// GitRepository it references is not among the Flux objects.
	ErrNotFound = errors.New("flux object not found")
	// ErrNotGit is returned when a Kustomization builds from a source that is
	// not a GitRepository; there is no repository to commit to.
	ErrNotGit = errors.New("kustomization source is not a GitRepository")
	// ErrNotBranch is returned when Flux checks out a GitRepository at
	// something else than a branch: spec.ref.commit, spec.ref.semver,
	// spec.ref.tag, or a spec.ref.name that is not refs/heads/<branch>. A
	// merge into spec.ref.branch, when it is set too, does not change what
	// Flux applies. It is a provenance.ErrNoBranch.
	ErrNotBranch = fmt.Errorf("%w: spec.ref is not a branch", provenance.ErrNoBranch)
)

// headsPrefix is the prefix of a branch's full Git reference name.
const headsPrefix = "refs/heads/"

// SourceRef names the Flux source a Kustomization builds from.
type SourceRef struct {
	Kind string
	Name string
	// Namespace is empty when the source lives next to the Kustomization.
	Namespace string
}

// Kustomization is the part of a Flux Kustomization the resolution reads.
type Kustomization struct {
	Name      string
	Namespace string
	SourceRef SourceRef
	// Path is spec.path as Flux carries it ("./management-clusters/x").
	Path string
	// ServiceAccountName, Interval and Timeout are spec.serviceAccountName,
	// spec.interval and spec.timeout as Flux carries them ("1m"); empty when
	// unset.
	ServiceAccountName string
	Interval           string
	Timeout            string
	// Prune is spec.prune: whether Flux removes what leaves the directory.
	Prune bool
	// Decryption is spec.decryption, nil when no decryption provider is set.
	Decryption *Decryption
}

// Decryption holds the provider, key Secret reference and KMS identity from
// a Kustomization's spec.decryption.
type Decryption struct {
	Provider           string
	SecretRef          string
	ServiceAccountName string
}

// GitRepository is the part of a Flux GitRepository the resolution reads.
type GitRepository struct {
	Name      string
	Namespace string
	URL       string
	// Branch, Tag, SemVer, RefName and Commit are spec.ref's branch, tag,
	// semver, name and commit, each empty when unset. Flux checks out the
	// first one set of Commit, RefName, SemVer, Tag and Branch.
	Branch  string
	Tag     string
	SemVer  string
	RefName string
	Commit  string
}

// checkout returns the field of spec.ref that Flux checks out, by Flux's
// precedence, and its value: "" when spec.ref sets none.
func (r GitRepository) checkout() (field, value string) {
	switch {
	case r.Commit != "":
		return "commit", r.Commit
	case r.RefName != "":
		return "name", r.RefName
	case r.SemVer != "":
		return "semver", r.SemVer
	case r.Tag != "":
		return "tag", r.Tag
	case r.Branch != "":
		return "branch", r.Branch
	}
	return "", ""
}

// branch returns the branch Flux follows for the GitRepository namespace/name
// r: spec.ref.branch, or the branch a spec.ref.name of refs/heads/<branch>
// names. A spec.ref that sets nothing is provenance.ErrNoBranch, one that
// makes Flux check out anything else is ErrNotBranch.
func (r GitRepository) branch(namespace string) (string, error) {
	field, value := r.checkout()
	switch field {
	case "":
		return "", fmt.Errorf("%w: gitrepository %s/%s", provenance.ErrNoBranch, namespace, r.Name)
	case "branch":
		return value, nil
	case "name":
		if branch, ok := strings.CutPrefix(value, headsPrefix); ok && branch != "" {
			return branch, nil
		}
	}
	err := fmt.Errorf("%w: gitrepository %s/%s checks out spec.ref.%s %q", ErrNotBranch, namespace, r.Name, field, value)
	if r.Branch != "" {
		return "", fmt.Errorf("%w, which takes precedence over spec.ref.branch %q: a merge into %s does not change what Flux applies", err, r.Branch, r.Branch)
	}
	return "", err
}

// Objects is a cluster's Flux objects as the caller read them.
type Objects struct {
	Kustomizations  []Kustomization
	GitRepositories []GitRepository
}

// Resolve returns the location the Kustomization namespace/name builds from:
// the GitHub repository and branch of its GitRepository and its spec.path as
// the directory. The branch is the one Flux checks out: a GitRepository
// whose spec.ref sets no field is provenance.ErrNoBranch, and one whose
// spec.ref makes Flux check out a commit, a semver range, a tag or a
// reference name other than refs/heads/<branch> is ErrNotBranch.
func (f Objects) Resolve(namespace, name string) (provenance.Location, error) {
	ks, ok := f.kustomization(namespace, name)
	if !ok {
		return provenance.Location{}, fmt.Errorf("%w: kustomization %s/%s", ErrNotFound, namespace, name)
	}
	if ks.SourceRef.Kind != KindGitRepository {
		return provenance.Location{}, fmt.Errorf("%w: kustomization %s/%s builds from %s %q", ErrNotGit, namespace, name, ks.SourceRef.Kind, ks.SourceRef.Name)
	}
	sourceNamespace := ks.SourceRef.Namespace
	if sourceNamespace == "" {
		sourceNamespace = namespace
	}
	repo, ok := f.gitRepository(sourceNamespace, ks.SourceRef.Name)
	if !ok {
		return provenance.Location{}, fmt.Errorf("%w: gitrepository %s/%s referenced by kustomization %s/%s", ErrNotFound, sourceNamespace, ks.SourceRef.Name, namespace, name)
	}
	branch, err := repo.branch(sourceNamespace)
	if err != nil {
		return provenance.Location{}, err
	}
	repository, err := provenance.ParseRepositoryURL(repo.URL)
	if err != nil {
		return provenance.Location{}, fmt.Errorf("gitrepository %s/%s: %w", sourceNamespace, repo.Name, err)
	}
	loc, err := provenance.Explicit(repository.String(), branch, ks.Path)
	if err != nil {
		return provenance.Location{}, fmt.Errorf("kustomization %s/%s: %w", namespace, name, err)
	}
	return loc, nil
}

// FindKustomization returns the Kustomization namespace/name, and whether
// the Flux objects hold it.
func (f Objects) FindKustomization(namespace, name string) (Kustomization, bool) {
	return f.kustomization(namespace, name)
}

func (f Objects) kustomization(namespace, name string) (Kustomization, bool) {
	for _, ks := range f.Kustomizations {
		if ks.Namespace == namespace && ks.Name == name {
			return ks, true
		}
	}
	return Kustomization{}, false
}

func (f Objects) gitRepository(namespace, name string) (GitRepository, bool) {
	for _, repo := range f.GitRepositories {
		if repo.Namespace == namespace && repo.Name == name {
			return repo, true
		}
	}
	return GitRepository{}, false
}

// KustomizationOf returns the Flux Kustomization a target's controller is,
// as a Resolver from this package read it. ErrUnknownObject when the
// controller is not a Flux Kustomization.
func KustomizationOf(controller target.Controller) (Kustomization, error) {
	if controller.Object == nil {
		return Kustomization{}, fmt.Errorf("%w: the controller has no object", ErrUnknownObject)
	}
	var objects Objects
	if err := objects.Add(controller.Object.Object); err != nil {
		return Kustomization{}, err
	}
	if len(objects.Kustomizations) != 1 {
		return Kustomization{}, fmt.Errorf("%w: %s %s/%s is not a Kustomization", ErrUnknownObject, controller.Object.GetKind(), controller.Object.GetNamespace(), controller.Object.GetName())
	}
	return objects.Kustomizations[0], nil
}
