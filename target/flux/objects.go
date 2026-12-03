// Package flux resolves GitOps targets through Flux Kustomizations and GitRepositories.
package flux

import (
	"fmt"

	"github.com/giantswarm/gitops-commit/internal/fluxobjects"
	target "github.com/giantswarm/gitops-commit/internal/targetmodel"
)

type Objects = fluxobjects.Objects
type Kustomization = fluxobjects.Kustomization
type GitRepository = fluxobjects.GitRepository
type SourceRef = fluxobjects.SourceRef
type Keys = fluxobjects.Keys

const KindGitRepository = fluxobjects.KindGitRepository

var (
	ErrNotFound      = fluxobjects.ErrNotFound
	ErrNotGit        = fluxobjects.ErrNotGit
	ErrUnknownObject = fluxobjects.ErrUnknownObject
)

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
