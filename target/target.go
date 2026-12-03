// Package target resolves where GitOps file changes belong.
package target

import (
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"

	"github.com/giantswarm/gitops-commit/internal/targetmodel"
	"github.com/giantswarm/gitops-commit/target/flux"
)

type Target = targetmodel.Target
type Controller = targetmodel.Controller
type Resolver = targetmodel.Resolver

var (
	ErrNotApplied      = targetmodel.ErrNotApplied
	ErrUnconfirmed     = targetmodel.ErrUnconfirmed
	ErrTargetNamespace = targetmodel.ErrTargetNamespace
)

// Deprecated: use flux.Resolver.
type Flux = flux.Resolver

// Deprecated: use flux.NewResolver.
func NewFlux(client dynamic.Interface) *Flux { return flux.NewResolver(client) }

// Deprecated: use flux.NewRemoteResolver.
func NewFluxRemote(kustomizations, objects dynamic.Interface, kubeConfig types.NamespacedName) *Flux {
	return flux.NewRemoteResolver(kustomizations, objects, kubeConfig)
}

// Deprecated: use flux.LabelName.
const LabelName = flux.LabelName

// Deprecated: use flux.LabelNamespace.
const LabelNamespace = flux.LabelNamespace

// Deprecated: use flux.KustomizationGVR.
var KustomizationGVR = flux.KustomizationGVR

// Deprecated: use flux.GitRepositoryGVR.
var GitRepositoryGVR = flux.GitRepositoryGVR
