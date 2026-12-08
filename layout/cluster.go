package layout

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/giantswarm/gitops-commit/forge"
	"github.com/giantswarm/gitops-commit/manifest"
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
	// Objects are the objects the plan's own files apply and remove, for the
	// dry run (dryrun.Checker): the cluster's Kustomization as BuildCluster
	// writes it, or the one RemoveCluster removes with Objects.Prune set to
	// Prune. The
	// caller adds its objects to Apply and, where Prune holds, the objects the
	// cluster's Kustomization applies (flux.Resolver.Applied) to Remove: the
	// Kustomization's own pruning deletes them with it.
	Objects manifest.Change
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
	old, err := b.read(c.KustomizationPath())
	if err != nil {
		return nil, err
	}
	b.put(c.KustomizationPath(), old, ks)
	if err := b.clusterEntry(c, true); err != nil {
		return nil, err
	}
	obj, err := object(ks)
	if err != nil {
		return nil, err
	}
	plan := c.plan(b.done())
	plan.Objects.Apply = []*unstructured.Unstructured{obj}
	return plan, nil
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
	ks, err := b.read(c.KustomizationPath())
	if err != nil {
		return nil, err
	}
	if ks != nil {
		files = append(files, c.KustomizationPath())
	}
	for _, p := range files {
		b.plan.changes[p] = nil
		b.plan.Files = append(b.plan.Files, File{Path: p, Action: Remove})
	}
	if err := b.clusterEntry(c, false); err != nil {
		return nil, err
	}
	plan := c.plan(b.done())
	plan.Objects.Prune = plan.Prune
	if ks != nil {
		plan.Objects.Remove = []*unstructured.Unstructured{c.kustomizationObject()}
	}
	return plan, nil
}

// kustomizationObject identifies the cluster's Flux Kustomization.
func (c Cluster) kustomizationObject() *unstructured.Unstructured {
	namespace, name, _ := strings.Cut(c.Kustomization(), "/")
	obj := &unstructured.Unstructured{}
	obj.SetAPIVersion(flux.KustomizationGVR.GroupVersion().String())
	obj.SetKind("Kustomization")
	obj.SetNamespace(namespace)
	obj.SetName(name)
	return obj
}

// object is the object a rendered manifest holds.
func object(raw []byte) (*unstructured.Unstructured, error) {
	var content map[string]any
	if err := yaml.Unmarshal(raw, &content); err != nil {
		return nil, fmt.Errorf("layout: read a rendered manifest: %w", err)
	}
	return &unstructured.Unstructured{Object: content}, nil
}

func (c Cluster) plan(p *Plan) *ClusterPlan {
	return &ClusterPlan{Plan: p, Kustomization: c.Kustomization(), Prune: c.Owner.Prune}
}

// clusterEntry lists the cluster's Kustomization file in the organization's
// workload-clusters/kustomization.yaml (creating it when absent), or takes
// the entry out; the file stays when its last entry goes.
func (b *builder) clusterEntry(c Cluster, listed bool) error {
	kpath := path.Join(c.Directory().Directory, KustomizationFile)
	existing, err := b.kustomizationOf(c.Directory().Directory)
	if err != nil {
		return err
	}
	var old []byte
	if existing != nil {
		kpath, old = existing.path, existing.content
	}
	entries, err := Resources(old)
	if err != nil {
		return fmt.Errorf("%s in %s: %w", kpath, c.Repository, err)
	}
	entry := c.Name + ".yaml"
	isEntry := func(r string) bool { return path.Clean(r) == entry }
	if slices.ContainsFunc(entries, isEntry) == listed {
		return nil
	}
	if listed {
		entries = append(entries, entry)
	} else {
		entries = slices.DeleteFunc(entries, isEntry)
	}
	updated, err := WithResources(old, entries)
	if err != nil {
		return fmt.Errorf("%s in %s: %w", kpath, c.Repository, err)
	}
	b.put(kpath, old, updated)
	return nil
}

// fluxKustomization renders the cluster's Flux Kustomization: it builds the
// cluster's directory from the Organization's source with its service
// account, interval, timeout and decryption configuration, prunes, and
// substitutes nothing because postBuild would rewrite ${…} in the caller's values.
func (c Cluster) fluxKustomization() ([]byte, error) {
	type decryption struct {
		Provider           string            `yaml:"provider"`
		SecretRef          map[string]string `yaml:"secretRef,omitempty"`
		ServiceAccountName string            `yaml:"serviceAccountName,omitempty"`
	}
	type sourceRef struct {
		Kind      string `yaml:"kind"`
		Name      string `yaml:"name"`
		Namespace string `yaml:"namespace,omitempty"`
	}
	type spec struct {
		Decryption         *decryption `yaml:"decryption,omitempty"`
		Interval           string      `yaml:"interval,omitempty"`
		Path               string      `yaml:"path"`
		Prune              bool        `yaml:"prune"`
		ServiceAccountName string      `yaml:"serviceAccountName,omitempty"`
		SourceRef          sourceRef   `yaml:"sourceRef"`
		Timeout            string      `yaml:"timeout,omitempty"`
	}
	type metadata struct {
		Name      string `yaml:"name"`
		Namespace string `yaml:"namespace"`
	}
	namespace, name, _ := strings.Cut(c.Kustomization(), "/")
	s := spec{
		Interval:           c.Owner.Interval,
		Path:               "./" + c.Directory().Path(),
		Prune:              true,
		ServiceAccountName: c.Owner.ServiceAccountName,
		SourceRef:          sourceRef{Kind: c.Owner.SourceRef.Kind, Name: c.Owner.SourceRef.Name, Namespace: c.Owner.SourceRef.Namespace},
		Timeout:            c.Owner.Timeout,
	}
	if configuration := c.Owner.Decryption; configuration != nil {
		s.Decryption = &decryption{Provider: configuration.Provider, ServiceAccountName: configuration.ServiceAccountName}
		if configuration.SecretRef != "" {
			s.Decryption.SecretRef = map[string]string{"name": configuration.SecretRef}
		}
	}
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	err := enc.Encode(struct {
		APIVersion string   `yaml:"apiVersion"`
		Kind       string   `yaml:"kind"`
		Metadata   metadata `yaml:"metadata"`
		Spec       spec     `yaml:"spec"`
	}{"kustomize.toolkit.fluxcd.io/v1", "Kustomization", metadata{name, namespace}, s})
	if err != nil {
		return nil, err
	}
	if err := enc.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// segment reports whether s is one path segment.
func segment(s string) bool {
	return s != "" && s != "." && s != ".." && !strings.Contains(s, "/")
}
