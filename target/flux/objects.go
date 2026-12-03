// Package flux resolves the commit target of an object a Flux Kustomization
// applies from a GitRepository, and holds the Flux objects and names the
// resolution reads. Resolver implements target.Resolver: NewResolver for
// objects on the cluster Flux runs on, NewRemoteResolver for objects on a
// cluster Flux applies to through a Kustomization's spec.kubeConfig.
package flux

import (
	"errors"
	"fmt"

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
)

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
	// Branch is spec.ref.branch; empty when the source follows something else.
	Branch string
}

// Objects is a cluster's Flux objects as the caller read them.
type Objects struct {
	Kustomizations  []Kustomization
	GitRepositories []GitRepository
}

// Resolve returns the location the Kustomization namespace/name builds from:
// the GitHub repository and branch of its GitRepository and its spec.path as
// the directory.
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
	if repo.Branch == "" {
		return provenance.Location{}, fmt.Errorf("%w: gitrepository %s/%s", provenance.ErrNoBranch, sourceNamespace, repo.Name)
	}
	repository, err := provenance.ParseRepositoryURL(repo.URL)
	if err != nil {
		return provenance.Location{}, fmt.Errorf("gitrepository %s/%s: %w", sourceNamespace, repo.Name, err)
	}
	loc, err := provenance.Explicit(repository.String(), repo.Branch, ks.Path)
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
