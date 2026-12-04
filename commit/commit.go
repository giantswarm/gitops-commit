// Package commit lands a change to live Kubernetes objects in the GitOps
// repository that applies them, as a pull request with the caller's identity.
//
// A Committer resolves where each object's file lives (target.Resolver), asks
// the cluster whether it accepts the change from the caller (dryrun.Check),
// renders and plans the files in the writer's directory (layout), and opens
// one pull request per object (forge.OpenOne). Every refusal is an *Error
// with a fixed reason.
package commit

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"path"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/dynamic"

	"github.com/giantswarm/gitops-commit/dryrun"
	"github.com/giantswarm/gitops-commit/forge"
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

// Committer commits changes to live objects to Git.
type Committer struct {
	cfg Config
}

// New returns a Committer; every field of cfg is required.
func New(cfg Config) (*Committer, error) {
	if cfg.Resolver == nil || cfg.Cluster == nil || cfg.Mapper == nil || cfg.Forge == nil || cfg.FieldManager == "" {
		return nil, errors.New("commit: resolver, cluster client, REST mapper, forge and field manager are required")
	}
	return &Committer{cfg: cfg}, nil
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
	Location provenance.Location
	// Directory is the writer's directory name under the location, one path
	// segment ("agent-manager").
	Directory string
	// Change is the objects to write and remove. Its Prune is set from the
	// resolved controller.
	Change manifest.Change
	// Files are other files of the writer's directory by repository-relative
	// path, written as given; nil content removes the file.
	Files map[string][]byte
	// FileName names an object's file (layout.ObjectFiles); nil names it
	// after the object.
	FileName func(*unstructured.Unstructured) string
}

// Request is one commit: its parts, which land in one repository and
// branch, and its pull request.
type Request struct {
	Parts []Part
	// Branch identifies the object the pull request is about, as
	// forge.OpenOne takes it: a stable branch-name prefix without
	// underscores. The object gets one open pull request at a time.
	Branch string
	Title  string
	Body   string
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

// Commit commits req: it resolves every part's location, refuses parts that
// do not land in one repository and branch, checks that the caller can read
// the repository, dry-runs every part on the cluster as the caller, plans
// the files and refuses a plan that would change what the writer does not
// own, then opens the pull request.
//
// A part's location is the one the resolver finds; the named Location only
// when nothing applies the object (target.ErrNotApplied, a controller that
// is gone, or a namespace moved by spec.targetNamespace). An object the
// resolver cannot confirm, or one a release renders, is refused even with a
// named location.
//
// Refusals are *Error. On an error after the pull request was opened, the
// Result carries it.
func (c *Committer) Commit(ctx context.Context, req Request) (Result, error) {
	if err := validate(req); err != nil {
		return Result{}, err
	}
	targets := make([]target.Target, len(req.Parts))
	for i, p := range req.Parts {
		t, err := c.locate(ctx, p)
		if err != nil {
			return Result{}, err
		}
		targets[i] = t
	}
	loc := targets[0].Location
	for _, t := range targets[1:] {
		if !strings.EqualFold(t.Repository.String(), loc.Repository.String()) || t.Branch != loc.Branch {
			return Result{}, refuse(ReasonLocationConflict, http.StatusConflict, nil, "the parts land on %s@%s and %s@%s: one pull request takes one repository and branch", loc.Repository, loc.Branch, t.Repository, t.Branch)
		}
	}
	readable, err := c.cfg.Forge.CanReadRepository(ctx, loc.Repository)
	if err != nil {
		return Result{}, fromForge(err)
	}
	if !readable {
		return Result{}, refuse(ReasonRepositoryUnreachable, http.StatusPreconditionFailed, nil, "the caller's identity cannot read repository %s on the Git host", loc.Repository)
	}
	result := Result{Parts: make([]PartResult, len(req.Parts))}
	for i, p := range req.Parts {
		p.Change.Prune = targets[i].Controller.Prunes
		if err := dryrun.Check(ctx, c.cfg.Cluster, c.cfg.Mapper, c.cfg.FieldManager, p.Change); err != nil {
			return Result{}, fromDryRun(err)
		}
		plan, err := c.plan(ctx, p, targets[i])
		if err != nil {
			return Result{}, err
		}
		result.Parts[i] = PartResult{Target: targets[i], Plan: plan}
	}
	changes, err := disjoint(result.Parts)
	if err != nil || req.DryRun || len(changes) == 0 {
		return result, err
	}
	pr, err := forge.OpenOne(ctx, c.cfg.Forge, req.Branch, forge.Request{Title: req.Title, Body: req.Body}, changes)
	result.PullRequest = pr
	return result, fromForge(err)
}

func validate(req Request) error {
	switch {
	case len(req.Parts) == 0:
		return invalid("the request has no part")
	case req.Branch == "" || strings.Contains(req.Branch, "_"):
		return invalid("branch %q is not a branch-name prefix without underscores", req.Branch)
	case req.Title == "":
		return invalid("the request has no title")
	}
	for i, p := range req.Parts {
		if (p.Object == nil) == (p.Namespace == "") {
			return invalid("part %d needs an object or a namespace, not both", i)
		}
		if p.Location != (provenance.Location{}) {
			named, err := provenance.Explicit(p.Location.Repository.String(), p.Location.Branch, p.Location.Directory)
			if err != nil || named != p.Location {
				return invalid("part %d names location %s@%s:%s, which provenance.Explicit does not return as it is", i, p.Location.Repository, p.Location.Branch, p.Location.Directory)
			}
		}
	}
	return nil
}

// locate returns where p goes: the resolved target, or the named location
// when nothing applies p's object or namespace from a file.
func (c *Committer) locate(ctx context.Context, p Part) (target.Target, error) {
	what := "namespace " + p.Namespace
	var found target.Target
	var err error
	if p.Object != nil {
		what = describe(p.Object)
		found, err = c.cfg.Resolver.ForObject(ctx, p.Object)
	} else {
		found, err = c.cfg.Resolver.ForNamespace(ctx, p.Namespace)
	}
	named := p.Location != (provenance.Location{})
	switch {
	case err == nil && named && !sameLocation(found.Location, p.Location):
		return target.Target{}, refuse(ReasonLocationConflict, http.StatusConflict, nil, "%s is applied from %s by %s, not from the named %s: name that location or none", what, where(found.Location), describe(found.Controller.Object), where(p.Location))
	case err == nil:
		return found, nil
	case errors.Is(err, target.ErrControllerGone):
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
	return target.Target{Location: p.Location}, nil
}

// plan renders p in the writer's directory of t and refuses a plan that
// changes what the writer does not own.
func (c *Committer) plan(ctx context.Context, p Part, t target.Target) (*layout.Plan, error) {
	dir := layout.Directory{Location: t.Location, Name: p.Directory}
	write, remove, err := layout.ObjectFiles(dir, p.Change, p.FileName)
	if err != nil {
		return nil, invalid("%v", err)
	}
	objects := map[string]*unstructured.Unstructured{}
	for _, obj := range slices.Concat(p.Change.Apply, p.Change.Remove) {
		file, _ := dir.FileOf(obj, p.FileName)
		objects[file] = obj
	}
	for file, content := range p.Files {
		if _, ok := objects[file]; ok {
			return nil, invalid("%s is both an object's file and one of the part's files", file)
		}
		if content == nil {
			remove = append(remove, file)
		} else {
			write[file] = content
		}
	}
	plan, err := layout.Build(ctx, c.cfg.Forge, dir, write, remove)
	if err != nil {
		return nil, fromForge(err)
	}
	for _, f := range plan.Files {
		obj, ok := objects[f.Path]
		if !ok {
			continue
		}
		switch f.Action {
		case layout.Add:
			if t.Controller.Object != nil && p.Object != nil && sameObject(obj, p.Object) {
				return nil, refuse(ReasonOutsideDirectory, http.StatusConflict, nil, "%s is applied from %s by %s, but not from %s: change it in the file that defines it", describe(obj), where(t.Location), describe(t.Controller.Object), f.Path)
			}
		case layout.Missing:
			return nil, c.missing(ctx, obj, t, f.Path)
		case layout.Update, layout.Remove:
			if err := c.ownFile(ctx, t.Location, f.Path, obj); err != nil {
				return nil, err
			}
		}
	}
	return plan, nil
}

// missing is the refusal of a removal of obj's file, which the base does not
// carry: why obj is on the cluster all the same.
func (c *Committer) missing(ctx context.Context, obj *unstructured.Unstructured, t target.Target, file string) error {
	found, err := c.cfg.Resolver.ForObject(ctx, obj)
	switch {
	case err == nil:
		return refuse(ReasonOutsideDirectory, http.StatusConflict, nil, "%s is applied from %s by %s, but not from %s: change it in the file that defines it", describe(obj), where(found.Location), describe(found.Controller.Object), file)
	case errors.Is(err, target.ErrNotPruned):
		return refuse(ReasonKeptByController, http.StatusConflict, err, "%v: %s on %s is gone and the controller does not prune it, so no commit deletes it", err, file, where(t.Location))
	case errors.Is(err, target.ErrUnconfirmed) && !errors.Is(err, target.ErrControllerGone):
		return refuse(ReasonNotGitOpsApplied, http.StatusConflict, err, "%v: commit once the GitOps controller applied it", err)
	case errors.Is(err, target.ErrNotApplied):
		return refuse(ReasonNotGitOpsApplied, http.StatusConflict, err, "%s has no file at %s on %s, and no GitOps controller applies it: %v", describe(obj), file, where(t.Location), err)
	}
	return err
}

// ownFile refuses to rewrite or remove file unless it holds obj alone.
func (c *Committer) ownFile(ctx context.Context, loc provenance.Location, file string, obj *unstructured.Unstructured) error {
	content, err := c.cfg.Forge.ReadFile(ctx, loc.Repository, loc.Branch, file)
	if err != nil {
		return fromForge(err)
	}
	if err := layout.OwnFile(content, obj); err != nil {
		return refuse(ReasonOutsideDirectory, http.StatusConflict, err, "%s on %s: %v: move the other objects to files of their own", file, where(loc), err)
	}
	return nil
}

// disjoint is the changes of the parts that change a file, refusing a path
// two parts change: written by one and removed by another, or written twice.
func disjoint(parts []PartResult) ([]forge.Change, error) {
	owner := map[string]int{}
	var changes []forge.Change
	for i, p := range parts {
		if !p.Plan.Changed() {
			continue
		}
		change := p.Plan.Change()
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

func sameLocation(a, b provenance.Location) bool {
	return strings.EqualFold(a.Repository.String(), b.Repository.String()) && a.Branch == b.Branch && path.Clean(a.Directory) == path.Clean(b.Directory)
}

func sameObject(a, b *unstructured.Unstructured) bool {
	return a.GroupVersionKind().GroupKind() == b.GroupVersionKind().GroupKind() && a.GetNamespace() == b.GetNamespace() && a.GetName() == b.GetName()
}

func where(loc provenance.Location) string {
	return fmt.Sprintf("%s@%s:%s", loc.Repository, loc.Branch, loc.Directory)
}

func describe(obj *unstructured.Unstructured) string {
	if obj == nil {
		return "a GitOps controller"
	}
	if obj.GetNamespace() == "" {
		return fmt.Sprintf("%s %s", obj.GetKind(), obj.GetName())
	}
	return fmt.Sprintf("%s %s/%s", obj.GetKind(), obj.GetNamespace(), obj.GetName())
}
