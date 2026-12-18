package layout

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"path"
	"reflect"
	"strings"
	"time"

	kustomizev1 "github.com/fluxcd/kustomize-controller/api/v1"
	fluxmeta "github.com/fluxcd/pkg/apis/meta"
	yamlv3 "gopkg.in/yaml.v3"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/yaml"

	"github.com/giantswarm/gitops-commit/forge"
	"github.com/giantswarm/gitops-commit/provenance"
	"github.com/giantswarm/gitops-commit/target"
	"github.com/giantswarm/gitops-commit/target/flux"
)

// A new workload cluster lives where a gitops-template repository keeps
// every cluster (the files `kubectl gs gitops add workload-cluster` writes),
// under the directory the Flux Kustomization of the cluster's Organization
// builds from:
//
//	organizations/<org>/workload-clusters/kustomization.yaml  lists <cluster>.yaml
//	organizations/<org>/workload-clusters/<cluster>.yaml      the cluster's Flux Kustomization
//	organizations/<org>/workload-clusters/<cluster>/          one file per object, its own kustomization.yaml
//
// The cluster's Kustomization builds <cluster>/, so the organization's
// Kustomization applies the Kustomization and never the cluster's objects.
// A writer that adds to an existing cluster later (node pools) takes its own
// Directory under <cluster>/, as for any cluster.

const (
	// OrganizationsDirectory holds the organizations under a root.
	OrganizationsDirectory = "organizations"
	// WorkloadClustersDirectory holds an organization's clusters.
	WorkloadClustersDirectory = "workload-clusters"
)

// ErrNoOrganization: the root has no directory for the organization.
var ErrNoOrganization = errors.New("no organization directory")

// ClusterReader is what a cluster's plan reads of the base branch: files,
// and the files under a directory.
type ClusterReader interface {
	forge.Reader
	forge.Lister
}

// Cluster is a new workload cluster's place in the repository that owns its
// Organization.
type Cluster struct {
	// Location is the root: the repository, branch and directory the
	// Organization's Kustomization builds from.
	provenance.Location
	// Owner is the Organization's Kustomization; the cluster's Kustomization
	// takes its source, service account, interval, timeout and keys.
	Owner flux.Kustomization
	// Installation names the cluster's Kustomization,
	// <installation>-clusters-<cluster>.
	Installation string
	Organization string
	Name         string
}

// NewCluster places the cluster name of organization on installation, under
// owner: the target of the Organization object, as a flux.Resolver resolves
// it. A target whose controller is not a Flux Kustomization is refused with
// flux.ErrUnknownObject.
func NewCluster(owner target.Target, installation, organization, name string) (Cluster, error) {
	for _, s := range []struct{ what, value string }{{"installation", installation}, {"organization", organization}, {"cluster", name}} {
		if !segment(s.value) {
			return Cluster{}, fmt.Errorf("layout: %s name %q is not one path segment", s.what, s.value)
		}
	}
	ks, err := flux.KustomizationOf(owner.Controller)
	if err != nil {
		return Cluster{}, fmt.Errorf("organization %s: %w", organization, err)
	}
	return Cluster{Location: owner.Location, Owner: ks, Installation: installation, Organization: organization, Name: name}, nil
}

// OrganizationPath is the organization's directory, repository-relative.
func (c Cluster) OrganizationPath() string {
	return path.Join(c.Location.Directory, OrganizationsDirectory, c.Organization)
}

// Directory is the cluster's own directory, <cluster>/ under the
// organization's workload-clusters/; its ObjectFile names the object files.
func (c Cluster) Directory() Directory {
	loc := c.Location
	loc.Directory = path.Join(c.OrganizationPath(), WorkloadClustersDirectory)
	return Directory{Location: loc, Name: c.Name}
}

// KustomizationPath is the file of the cluster's Flux Kustomization.
func (c Cluster) KustomizationPath() string {
	return path.Join(c.Directory().Directory, c.Name+".yaml")
}

// Kustomization is the cluster's Flux Kustomization, namespace/name, next
// to the Organization's.
func (c Cluster) Kustomization() string {
	return c.Owner.Namespace + "/" + c.Installation + "-clusters-" + c.Name
}

// ClusterPlan is the change set of a cluster's add or removal.
type ClusterPlan struct {
	*Plan
	// Kustomization is the cluster's Flux Kustomization, namespace/name.
	Kustomization string
	// Prune is the Organization's Kustomization's spec.prune. Without it a
	// removal's merge leaves the cluster's Kustomization on the installation:
	// deleting it is the live step, and Flux then removes the cluster.
	Prune bool
}

// BuildCluster decides a new cluster's files against the base branch: the
// objects in write (paths inside Directory, named by its ObjectFile, a new
// secret file encrypted as Build does), the directory's kustomization.yaml,
// the cluster's Flux Kustomization and its entry in the organization's
// workload-clusters/kustomization.yaml, created when absent. A root without
// the organization's directory is ErrNoOrganization, naming the path looked
// for. A re-run whose files are on the base changes nothing.
func BuildCluster(ctx context.Context, r ClusterReader, c Cluster, write map[string][]byte) (*ClusterPlan, error) {
	if len(write) == 0 {
		return nil, fmt.Errorf("layout: cluster %s has no object files", c.Name)
	}
	b, err := newBuilder(ctx, r, c.Directory(), write, nil)
	if err != nil {
		return nil, err
	}
	org, err := r.ListFiles(ctx, c.Repository, c.Branch, c.OrganizationPath())
	if err != nil {
		return nil, err
	}
	if len(org) == 0 {
		return nil, fmt.Errorf("%w: %s@%s has no %s/", ErrNoOrganization, c.Repository, c.Branch, c.OrganizationPath())
	}
	if _, err := b.directory(write, nil); err != nil {
		return nil, err
	}
	ks, err := c.fluxKustomization()
	if err != nil {
		return nil, err
	}
	if err := b.controller(ks, false, true); err != nil {
		return nil, err
	}
	return c.plan(b.done()), nil
}

// RemoveCluster decides a cluster's removal against the base branch: every
// file under its directory, its Flux Kustomization and the entry in the
// organization's workload-clusters/kustomization.yaml; what the base does
// not carry is no change.
func RemoveCluster(ctx context.Context, r ClusterReader, c Cluster) (*ClusterPlan, error) {
	b, err := newBuilder(ctx, r, c.Directory(), nil, nil)
	if err != nil {
		return nil, err
	}
	files, err := r.ListFiles(ctx, c.Repository, c.Branch, c.Directory().Path())
	if err != nil {
		return nil, err
	}
	for _, p := range files {
		b.plan.changes[p] = nil
		b.plan.Files = append(b.plan.Files, File{Path: p, Action: Remove})
	}
	if err := b.controller(nil, true, true); err != nil {
		return nil, err
	}
	return c.plan(b.done()), nil
}

func (c Cluster) plan(p *Plan) *ClusterPlan {
	return &ClusterPlan{Plan: p, Kustomization: c.Kustomization(), Prune: c.Owner.Prune}
}

// fluxKustomization renders the cluster's Flux Kustomization: it builds the
// cluster's directory from the Organization's source with its service
// account, interval, timeout and decryption configuration, prunes, and
// substitutes nothing because postBuild would rewrite ${…} in the caller's values.
func (c Cluster) fluxKustomization() ([]byte, error) {
	namespace, name, _ := strings.Cut(c.Kustomization(), "/")
	source := c.Owner.SourceRef
	spec := kustomizev1.KustomizationSpec{
		Path:               "./" + c.Directory().Path(),
		Prune:              true,
		ServiceAccountName: c.Owner.ServiceAccountName,
		SourceRef:          kustomizev1.CrossNamespaceSourceReference{Kind: source.Kind, Name: source.Name, Namespace: source.Namespace},
	}
	if c.Owner.Interval != "" {
		interval, err := time.ParseDuration(c.Owner.Interval)
		if err != nil {
			return nil, fmt.Errorf("layout: %s interval: %w", c.Kustomization(), err)
		}
		spec.Interval.Duration = interval
	}
	if c.Owner.Timeout != "" {
		timeout, err := time.ParseDuration(c.Owner.Timeout)
		if err != nil {
			return nil, fmt.Errorf("layout: %s timeout: %w", c.Kustomization(), err)
		}
		spec.Timeout = &metav1.Duration{Duration: timeout}
	}
	if decryption := c.Owner.Decryption; decryption != nil {
		spec.Decryption = &kustomizev1.Decryption{Provider: decryption.Provider, ServiceAccountName: decryption.ServiceAccountName}
		if decryption.SecretRef != "" {
			spec.Decryption.SecretRef = &fluxmeta.LocalObjectReference{Name: decryption.SecretRef}
		}
	}
	fields, err := runtime.DefaultUnstructuredConverter.ToUnstructured(&spec)
	if err != nil {
		return nil, fmt.Errorf("layout: render %s: %w", c.Kustomization(), err)
	}
	if c.Owner.Interval == "" {
		delete(fields, "interval")
	} else {
		fields["interval"] = c.Owner.Interval
	}
	if c.Owner.Timeout != "" {
		fields["timeout"] = c.Owner.Timeout
	}
	return yaml.Marshal(map[string]any{
		"apiVersion": kustomizev1.GroupVersion.String(),
		"kind":       "Kustomization",
		"metadata":   map[string]string{"name": name, "namespace": namespace},
		"spec":       fields,
	})
}

func equivalentFluxKustomizations(existing, rendered []byte) bool {
	if len(existing) == 0 {
		return false
	}
	var objects [2]map[string]any
	for index, content := range [][]byte{existing, rendered} {
		decoder := yamlv3.NewDecoder(bytes.NewReader(content))
		if err := decoder.Decode(&objects[index]); err != nil {
			return false
		}
		var extra any
		if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
			return false
		}
		spec, _ := objects[index]["spec"].(map[string]any)
		for _, field := range []string{"interval", "timeout"} {
			if value, ok := spec[field].(string); ok {
				if duration, err := time.ParseDuration(value); err == nil {
					spec[field] = duration.String()
				}
			}
		}
	}
	return reflect.DeepEqual(objects[0], objects[1])
}

// segment reports whether s is one path segment.
func segment(s string) bool {
	return s != "" && s != "." && s != ".." && !strings.Contains(s, "/")
}
