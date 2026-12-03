// Package provenance describes repository locations for GitOps files.
package provenance

import (
	"github.com/giantswarm/gitops-commit/internal/fluxobjects"
	"github.com/giantswarm/gitops-commit/internal/location"
)

type Repository = location.Repository
type Location = location.Location

var (
	ErrNoBranch    = location.ErrNoBranch
	ErrNotGitHub   = location.ErrNotGitHub
	ErrInvalidPath = location.ErrInvalidPath
)

func Explicit(repository, branch, directory string) (Location, error) {
	return location.Explicit(repository, branch, directory)
}
func ParseRepositoryURL(raw string) (Repository, error) { return location.ParseRepositoryURL(raw) }

// Deprecated: use flux.Objects.
type Flux = fluxobjects.Objects

// Deprecated: use flux.Kustomization.
type Kustomization = fluxobjects.Kustomization

// Deprecated: use flux.GitRepository.
type GitRepository = fluxobjects.GitRepository

// Deprecated: use flux.SourceRef.
type SourceRef = fluxobjects.SourceRef

// Deprecated: use flux.Keys.
type Keys = fluxobjects.Keys

// Deprecated: use flux.KindGitRepository.
const KindGitRepository = fluxobjects.KindGitRepository

// Deprecated: use flux.ErrNotFound.
var ErrNotFound = fluxobjects.ErrNotFound

// Deprecated: use flux.ErrNotGit.
var ErrNotGit = fluxobjects.ErrNotGit

// Deprecated: use flux.ErrUnknownObject.
var ErrUnknownObject = fluxobjects.ErrUnknownObject
