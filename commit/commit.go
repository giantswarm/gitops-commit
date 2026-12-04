// Package commit lands Kubernetes object changes in the GitOps
// repository that applies them, as a pull request with the caller's identity.
//
// A Committer resolves where each object's file lives (target.Resolver), asks
// the cluster whether it accepts the change from the caller (dryrun.Check),
// renders and plans the files in the writer's directory (layout), and opens
// one pull request per object (forge.OpenOne). Domain refusals are *Error;
// transport and resolver failures preserve their causes.
package commit

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/dynamic"

	"github.com/giantswarm/gitops-commit/dryrun"
	"github.com/giantswarm/gitops-commit/forge"
	"github.com/giantswarm/gitops-commit/internal/describe"
	"github.com/giantswarm/gitops-commit/layout"
	"github.com/giantswarm/gitops-commit/manifest"
	"github.com/giantswarm/gitops-commit/provenance"
	"github.com/giantswarm/gitops-commit/target"
)

// Forge is the Git host as a Committer uses it: github.Remote and
// forgetest.Remote implement it.
type Forge interface {
	forge.OneRemote
	forge.Reader
	forge.HeadReader
	forge.RepositoryAccess
}

// Config is what a Committer acts with.
//
// Cluster and Forge must act as the same caller: the dry run proves that the
// cluster accepts the change from the identity Cluster carries, and says
// nothing about a commit made with another one. Resolver normally reads with
// the manager's own ServiceAccount (target/flux).
type Config struct {
	// Resolver finds where each object's file lives.
	Resolver target.Resolver
	// Cluster is the caller's dynamic client of the cluster the objects live
	// on, and Mapper maps their kinds to resources.
	Cluster dynamic.Interface
	Mapper  meta.RESTMapper
	// Forge is the Git host with the caller's identity.
	Forge Forge
	// FieldManager names the dry run's server-side apply.
	FieldManager string
}

// Committer plans and opens pull requests for Kubernetes object changes.
type Committer struct {
	config Config
}

// New returns a Committer; every field of config is required.
func New(config Config) (*Committer, error) {
	if config.Resolver == nil || config.Cluster == nil || config.Mapper == nil || config.Forge == nil || config.FieldManager == "" {
		return nil, errors.New("commit: resolver, cluster client, REST mapper, forge and field manager are required")
	}
	return &Committer{config: config}, nil
}

// Part is the change to one object, or to new objects in one namespace, in
// the writer's directory of the location that applies it.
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

// Request is one commit: its parts, which land in one repository and
// branch, and its pull request.
type Request struct {
	Parts []Part
	// BranchPrefix identifies the object the pull request is about, as
	// forge.OpenOne takes it: a stable branch-name prefix without
	// underscores. The object gets one open pull request at a time.
	BranchPrefix string
	Title        string
	Body         string
	// DryRun resolves, checks and plans everything and writes nothing to
	// Git. The repository must be readable all the same.
	DryRun bool
}

// Result is what Commit decided and opened.
type Result struct {
	// Parts are the request's parts in order.
	Parts []PartResult
	// PullRequest is the opened pull request; zero on a dry run and when no
	// part changes a file.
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
		return Result{}, refuse(ReasonRepositoryUnreachable, http.StatusPreconditionFailed, nil, "the caller's identity cannot read repository %s on the Git host", location.Repository)
	}
	baseSHA, err := c.config.Forge.Head(ctx, location.Repository, location.Branch)
	if err != nil {
		return Result{}, fromForge(err)
	}
	result := Result{Parts: make([]PartResult, len(request.Parts))}
	for i, part := range request.Parts {
		part.Change.Prune = targets[i].Controller.Prunes
		if err := dryrun.Check(ctx, c.config.Cluster, c.config.Mapper, c.config.FieldManager, part.Change); err != nil {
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
	for i := range changes {
		changes[i].BaseSHA = baseSHA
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
		if part.Location != (provenance.Location{}) {
			named, err := provenance.Explicit(part.Location.Repository.String(), part.Location.Branch, part.Location.Directory)
			if err != nil || named != part.Location {
				return invalid("part %d names location %s@%s:%s, which provenance.Explicit does not return as it is", i, part.Location.Repository, part.Location.Branch, part.Location.Directory)
			}
		}
	}
	return nil
}

// locate returns where part goes: the resolved target, or the named location
// when nothing applies part's object or namespace from a file.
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
		return found, nil
	case errors.Is(err, target.ErrControllerNotFound):
	case errors.Is(err, target.ErrUnconfirmed):
		return target.Target{}, refuse(ReasonNotGitOpsApplied, http.StatusConflict, err, "%v: commit once the GitOps controller applied it", err)
	case errors.Is(err, target.ErrRendered):
		return target.Target{}, refuse(ReasonNotGitOpsApplied, http.StatusConflict, err, "%v: change the release that renders it", err)
	case errors.Is(err, target.ErrNotApplied), errors.Is(err, target.ErrTargetNamespace):
	default:
		return target.Target{}, err
	}
	if !named {
		return target.Target{}, refuse(ReasonNotGitOpsApplied, http.StatusConflict, err, "%v: name a location to commit it to", err)
	}
	return target.Target{Location: part.Location}, nil
}

// plan renders part in the writer's directory of resolvedTarget and refuses a plan that
// changes what the writer does not own.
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
	plan, err := layout.Build(ctx, revisionReader{Reader: c.config.Forge, revision: baseSHA}, dir, write, remove, layout.WithoutTransformations())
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

// missing is the refusal of a removal of object's file, which the base does not
// carry: why object is on the cluster all the same.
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

// checkObjectFile refuses to rewrite or remove file unless it holds object alone.
func (c *Committer) checkObjectFile(ctx context.Context, location provenance.Location, baseSHA, file string, object *unstructured.Unstructured) error {
	content, err := c.config.Forge.ReadFile(ctx, location.Repository, baseSHA, file)
	if err != nil {
		return fromForge(err)
	}
	if err := layout.CheckObjectFile(content, object); err != nil {
		return refuse(ReasonOutsideDirectory, http.StatusConflict, err, "%s on %s: %v: use a file that explicitly defines only this object", file, where(location), err)
	}
	return nil
}

type revisionReader struct {
	forge.Reader
	revision string
}

func (r revisionReader) ReadFile(ctx context.Context, repository provenance.Repository, _, file string) ([]byte, error) {
	return r.Reader.ReadFile(ctx, repository, r.revision, file)
}

// disjoint is the changes of the parts that change a file, refusing a path
// two parts change: written by one and removed by another, or written twice.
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
	return refuse(ReasonOutsideDirectory, http.StatusConflict, nil, "%s is applied from %s by %s, but not from %s: change it in the file that defines it", describe.Object(object), where(resolvedTarget.Location), controller(resolvedTarget), file)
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
