// Package commit plans Kubernetes object changes and opens pull requests in
// their GitOps repositories with the caller's identity.
//
// A Committer resolves where each object's file lives (target.Resolver), asks
// the cluster whether it accepts the change from the caller (dryrun.Check),
// renders and plans the files in the writer's directory (layout), and opens
// a pull request after checking for branch-prefix conflicts (forge.OpenOne).
// Refusals are *Error; transport and resolver failures preserve their causes.
package commit

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/giantswarm/gitops-commit/dryrun"
	"github.com/giantswarm/gitops-commit/forge"
	"github.com/giantswarm/gitops-commit/internal/describe"
	"github.com/giantswarm/gitops-commit/layout"
	"github.com/giantswarm/gitops-commit/manifest"
	"github.com/giantswarm/gitops-commit/provenance"
	"github.com/giantswarm/gitops-commit/target"
)

// Forge is the Git host used to read, plan and open a pull request.
type Forge interface {
	forge.OneRemote
	forge.Reader
	forge.HeadReader
	forge.RepositoryAccess
}

// Config supplies a Committer's resolver and the caller's cluster and Git host.
//
// Cluster and Forge must act as the same caller: the dry run proves that the
// cluster accepts the change from the identity Cluster carries, and says
// nothing about a commit made with another one. Resolver normally reads with
// the manager's own ServiceAccount (target/flux).
type Config struct {
	// Resolver finds where each object's file lives.
	Resolver target.Resolver
	// Cluster dry-runs each part as the caller on the cluster the objects
	// live on (dryrun.NewChecker).
	Cluster dryrun.Checker
	// Forge is the Git host with the caller's identity.
	Forge Forge
}

// Committer plans and opens pull requests for Kubernetes object changes.
type Committer struct {
	config Config
}

// New returns a Committer; every field of config is required.
func New(config Config) (*Committer, error) {
	if config.Resolver == nil || config.Forge == nil {
		return nil, errors.New("commit: resolver and forge are required")
	}
	if err := config.Cluster.Validate(); err != nil {
		return nil, fmt.Errorf("commit: %w", err)
	}
	return &Committer{config: config}, nil
}

// Part groups manifest changes under one resolved target and writer directory.
type Part struct {
	// Object is the live object the part changes, read from the cluster:
	// its file is where the commit goes. Namespace is set instead for new
	// objects: the directory that applies the namespace.
	Object    *unstructured.Unstructured
	Namespace string
	// Location is where the commit goes when no GitOps controller applies
	// Object or Namespace from a file; zero when the caller names none. It
	// is refused when a controller applies them from another location.
	// A named fallback must be trusted configuration for a controller that
	// does not transform submitted objects.
	Location provenance.Location
	// Directory is the writer's directory name under the location, one path
	// segment ("agent-manager").
	Directory string
	// Change is the objects to write and remove. Its Prune is set from the
	// resolved controller.
	Change manifest.Change
	// FileName returns one path segment before the kind-specific suffix;
	// nil uses the object's name. It must be stable for each object.
	FileName func(*unstructured.Unstructured) string
}

// Request groups parts for one pull request against one repository and branch.
type Request struct {
	Parts []Part
	// BranchPrefix is the stable branch-name prefix without underscores used
	// to find competing pull requests. Requests that must not overlap must
	// use the same prefix.
	BranchPrefix string
	Title        string
	Body         string
	// DryRun resolves, checks and plans everything and writes nothing to
	// Git. The repository must be readable all the same.
	DryRun bool
}

// Result contains the planned files and any pull request opened or found.
type Result struct {
	// Parts are the request's parts in order.
	Parts []PartResult
	// PullRequest is the opened or existing pull request; zero on a dry run
	// and when no part changes a file. After a competing creation, it is this
	// call's pull request; Error.PullRequest identifies the older competitor.
	PullRequest forge.PullRequest
}

// PartResult is one part's location and plan.
type PartResult struct {
	// Target is where the part goes; its Controller is zero when the
	// request named the location.
	Target target.Target
	Plan   *layout.Plan
}

// Commit commits request: it resolves every part's location, refuses parts that
// do not land in one repository and branch, checks that the caller can read
// the repository, dry-runs every part on the cluster as the caller, plans
// the files and refuses a plan that would change what the writer does not
// own, then opens the pull request.
//
// A part's location is the one the resolver finds; the named Location only
// when nothing applies the object (target.ErrNotApplied, a controller that
// is not found, or a namespace moved by spec.targetNamespace). An object the
// resolver cannot confirm, or one a release renders, is refused even with a
// named location.
//
// Refusals are *Error. On an error after the pull request was opened, the
// Result carries it.
func (c *Committer) Commit(ctx context.Context, request Request) (Result, error) {
	if err := validate(request); err != nil {
		return Result{}, err
	}
	targets := make([]target.Target, len(request.Parts))
	for i, part := range request.Parts {
		resolvedTarget, err := c.locate(ctx, part)
		if err != nil {
			return Result{}, err
		}
		targets[i] = resolvedTarget
	}
	location := targets[0].Location
	for _, resolvedTarget := range targets[1:] {
		if !strings.EqualFold(resolvedTarget.Repository.String(), location.Repository.String()) || resolvedTarget.Branch != location.Branch {
			return Result{}, refuse(ReasonLocationConflict, http.StatusConflict, nil, "the parts land on %s@%s and %s@%s: one pull request takes one repository and branch", location.Repository, location.Branch, resolvedTarget.Repository, resolvedTarget.Branch)
		}
	}
	readable, err := c.config.Forge.CanReadRepository(ctx, location.Repository)
	if err != nil {
		return Result{}, fromForge(err)
	}
	if !readable {
		return Result{}, refuse(ReasonRepositoryUnreadable, http.StatusPreconditionFailed, nil, "the caller's identity cannot read repository %s on the Git host", location.Repository)
	}
	baseSHA, err := c.config.Forge.Head(ctx, location.Repository, location.Branch)
	if err != nil {
		return Result{}, fromForge(err)
	}
	result := Result{Parts: make([]PartResult, len(request.Parts))}
	for i, part := range request.Parts {
		part.Change.Prune = targets[i].Controller.Prunes
		if err := c.config.Cluster.Check(ctx, part.Change); err != nil {
			return Result{}, fromDryRun(err)
		}
		plan, err := c.plan(ctx, part, targets[i], baseSHA)
		if err != nil {
			return Result{}, err
		}
		result.Parts[i] = PartResult{Target: targets[i], Plan: plan}
	}
	changes, err := disjoint(result.Parts)
	if err != nil || request.DryRun || len(changes) == 0 {
		return result, err
	}
	pr, err := forge.OpenOne(ctx, c.config.Forge, request.BranchPrefix, forge.Request{Title: request.Title, Body: request.Body}, changes)
	result.PullRequest = pr
	return result, fromForge(err)
}

func validate(request Request) error {
	switch {
	case len(request.Parts) == 0:
		return invalid("the request has no part")
	case request.BranchPrefix == "" || strings.Contains(request.BranchPrefix, "_"):
		return invalid("branch %q is not a branch-name prefix without underscores", request.BranchPrefix)
	case request.Title == "":
		return invalid("the request has no title")
	}
	for i, part := range request.Parts {
		if (part.Object == nil) == (part.Namespace == "") {
			return invalid("part %d needs an object or a namespace, not both", i)
		}
		for _, object := range slices.Concat(part.Change.Apply, part.Change.Remove) {
			if object.GetAPIVersion() == "v1" && object.GetKind() == "Secret" {
				return invalid("part %d changes Secret %s/%s: Secrets are written by the party that holds their values, through sopsenc and layout", i, object.GetNamespace(), object.GetName())
			}
		}
		if part.Location != (provenance.Location{}) {
			named, err := provenance.Explicit(part.Location.Repository.String(), part.Location.Branch, part.Location.Directory)
			if err != nil || named != part.Location {
				return invalid("part %d names location %s@%s:%s, which provenance.Explicit does not return as it is", i, part.Location.Repository, part.Location.Branch, part.Location.Directory)
			}
		}
	}
	return nil
}

func (c *Committer) locate(ctx context.Context, part Part) (target.Target, error) {
	what := "namespace " + part.Namespace
	var found target.Target
	var err error
	if part.Object != nil {
		what = describe.Object(part.Object)
		found, err = c.config.Resolver.ForObject(ctx, part.Object)
	} else {
		found, err = c.config.Resolver.ForNamespace(ctx, part.Namespace)
	}
	named := part.Location != (provenance.Location{})
	switch {
	case err == nil && named && !sameLocation(found.Location, part.Location):
		return target.Target{}, refuse(ReasonLocationConflict, http.StatusConflict, nil, "%s is applied from %s by %s, not from the named %s: name that location or none", what, where(found.Location), controller(found), where(part.Location))
	case err == nil && found.Controller.Transforms:
		return target.Target{}, invalid("%s transforms manifests before apply; render its output before authorizing a change", controller(found))
	case err == nil:
		if object := renamespaced(part.Change.Apply, found.Controller.TargetNamespace); object != nil {
			return target.Target{}, invalid("%s sets namespace %s on %s before apply; write it in that namespace, with no binding subject named default in another", controller(found), found.Controller.TargetNamespace, describe.Object(object))
		}
		return found, nil
	case errors.Is(err, target.ErrControllerNotFound):
	case errors.Is(err, target.ErrUnconfirmed):
		return target.Target{}, refuse(ReasonNotGitOpsApplied, http.StatusConflict, err, "%v: commit once the GitOps controller applied it", err)
	case errors.Is(err, target.ErrRendered):
		return target.Target{}, refuse(ReasonNotGitOpsApplied, http.StatusConflict, err, "%v: change the release that renders it", err)
	case errors.Is(err, target.ErrAmbiguous):
		return target.Target{}, refuse(ReasonLocationConflict, http.StatusConflict, err, "%v: a new object there has no single directory", err)
	case errors.Is(err, target.ErrNotApplied), errors.Is(err, target.ErrTargetNamespace):
	default:
		return target.Target{}, err
	}
	if !named {
		return target.Target{}, refuse(ReasonNotGitOpsApplied, http.StatusConflict, err, "%v: name a location to commit it to", err)
	}
	return target.Target{Location: part.Location}, nil
}

func (c *Committer) plan(ctx context.Context, part Part, resolvedTarget target.Target, baseSHA string) (*layout.Plan, error) {
	dir := layout.Directory{Location: resolvedTarget.Location, Name: part.Directory}
	write, remove, err := layout.ObjectFiles(dir, part.Change, part.FileName)
	if err != nil {
		return nil, invalid("%v", err)
	}
	objects := map[string]*unstructured.Unstructured{}
	for _, object := range slices.Concat(part.Change.Apply, part.Change.Remove) {
		file, _ := dir.FileOf(object, part.FileName)
		objects[file] = object
	}
	plan, err := layout.Build(ctx, c.config.Forge, dir, write, remove, layout.AtRevision(baseSHA), layout.WithoutTransformations())
	if err != nil {
		if errors.Is(err, layout.ErrUnsupportedKustomization) {
			refusal := invalid("%v", err)
			refusal.Err = err
			return nil, refusal
		}
		return nil, fromForge(err)
	}
	for _, file := range plan.Files {
		object, ok := objects[file.Path]
		if !ok {
			continue
		}
		if part.Namespace != "" && (file.Action == layout.Update || file.Action == layout.Unchanged) {
			return nil, fromForge(fmt.Errorf("%w: %s on %s", forge.ErrFileExists, file.Path, where(resolvedTarget.Location)))
		}
		switch file.Action {
		case layout.Add:
			if resolvedTarget.Controller.Object != nil && part.Object != nil && sameObject(object, part.Object) {
				return nil, appliedElsewhere(object, resolvedTarget, file.Path)
			}
		case layout.Missing:
			return nil, c.missing(ctx, object, resolvedTarget, file.Path)
		case layout.Update, layout.Remove:
			if err := c.checkObjectFile(ctx, resolvedTarget.Location, baseSHA, file.Path, object); err != nil {
				return nil, err
			}
		}
	}
	return plan, nil
}

func (c *Committer) missing(ctx context.Context, object *unstructured.Unstructured, resolvedTarget target.Target, file string) error {
	found, err := c.config.Resolver.ForObject(ctx, object)
	switch {
	case err == nil:
		return appliedElsewhere(object, found, file)
	case errors.Is(err, target.ErrNotPruned):
		return refuse(ReasonKeptByController, http.StatusConflict, err, "%v: %s on %s is gone and the controller does not prune it, so no commit deletes it", err, file, where(resolvedTarget.Location))
	case errors.Is(err, target.ErrUnconfirmed) && !errors.Is(err, target.ErrControllerNotFound):
		return refuse(ReasonNotGitOpsApplied, http.StatusConflict, err, "%v: commit once the GitOps controller applied it", err)
	case errors.Is(err, target.ErrNotApplied):
		return refuse(ReasonNotGitOpsApplied, http.StatusConflict, err, "%s has no file at %s on %s, and no GitOps controller applies it: %v", describe.Object(object), file, where(resolvedTarget.Location), err)
	}
	return err
}

func (c *Committer) checkObjectFile(ctx context.Context, location provenance.Location, baseSHA, file string, object *unstructured.Unstructured) error {
	content, err := c.config.Forge.ReadFile(ctx, location.Repository, baseSHA, file)
	if err != nil {
		return fromForge(err)
	}
	if err := layout.CheckObjectFile(content, object); err != nil {
		return refuse(ReasonObjectFileMismatch, http.StatusConflict, err, "%s on %s: %v: use a file that explicitly defines only this object", file, where(location), err)
	}
	return nil
}

func disjoint(parts []PartResult) ([]forge.Change, error) {
	owner := map[string]int{}
	var changes []forge.Change
	for i, part := range parts {
		if !part.Plan.Changed() {
			continue
		}
		change := part.Plan.Change()
		for file := range change.Files {
			if j, ok := owner[file]; ok {
				return nil, invalid("parts %d and %d both change %s", j, i, file)
			}
			owner[file] = i
		}
		changes = append(changes, change)
	}
	return changes, nil
}

func appliedElsewhere(object *unstructured.Unstructured, resolvedTarget target.Target, file string) *Error {
	return refuse(ReasonObjectFileMismatch, http.StatusConflict, nil, "%s is applied from %s by %s, but not from %s: change it in the file that defines it", describe.Object(object), where(resolvedTarget.Location), controller(resolvedTarget), file)
}

func controller(resolvedTarget target.Target) string {
	if resolvedTarget.Controller.Object == nil {
		return "its GitOps controller"
	}
	return describe.Object(resolvedTarget.Controller.Object)
}

func sameLocation(a, b provenance.Location) bool {
	return strings.EqualFold(a.Repository.String(), b.Repository.String()) && a.Branch == b.Branch && a.Directory == b.Directory
}

func sameObject(a, b *unstructured.Unstructured) bool {
	return a.GroupVersionKind().GroupKind() == b.GroupVersionKind().GroupKind() && a.GetNamespace() == b.GetNamespace() && a.GetName() == b.GetName()
}

func where(location provenance.Location) string {
	return fmt.Sprintf("%s@%s:%s", location.Repository, location.Branch, location.Directory)
}

// renamespaced returns the first of objects whose manifest a controller that
// sets namespace on what it applies (target.Controller.TargetNamespace)
// changes, as kustomize's namespace transformer does: one of another
// namespace, and a RoleBinding or ClusterRoleBinding with a subject named
// default of another namespace. nil when namespace is empty or none is.
func renamespaced(objects []*unstructured.Unstructured, namespace string) *unstructured.Unstructured {
	if namespace == "" {
		return nil
	}
	for _, object := range objects {
		if object.GetNamespace() != "" && object.GetNamespace() != namespace {
			return object
		}
		if gvk := object.GroupVersionKind(); gvk.Group != rbacv1.GroupName || (gvk.Kind != "RoleBinding" && gvk.Kind != "ClusterRoleBinding") {
			continue
		}
		subjects, _, _ := unstructured.NestedSlice(object.Object, "subjects")
		for _, s := range subjects {
			subject, _ := s.(map[string]any)
			if name, _ := subject["name"].(string); name != "default" {
				continue
			}
			if ns, _ := subject["namespace"].(string); ns != namespace {
				return object
			}
		}
	}
	return nil
}
