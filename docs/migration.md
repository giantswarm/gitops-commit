# Migration

## v0.17 to v0.18

| v0.17 | v0.18 |
| --- | --- |
| `dryrun.Check(ctx, client, mapper, fieldManager, change)` | `dryrun.Checker{Client, Mapper, FieldManager}.Check(ctx, change)`, or `dryrun.NewChecker(client, discoveryClient, fieldManager)` for a Mapper read from discovery |
| `commit.Config{Cluster, Mapper, FieldManager}` | `commit.Config{Cluster: dryrun.Checker{...}}` |

## v0.13 to v0.14

The module is below 1.0, so v0.14.0 renames and removes without deprecated copies. The Git host moved from `commit` to `forge`, so that `commit` can hold the GitOps commit flow. Update imports as follows:

| v0.13 | v0.14 |
| --- | --- |
| Import `github.com/giantswarm/gitops-commit/commit` | Import `github.com/giantswarm/gitops-commit/forge` |
| Import `github.com/giantswarm/gitops-commit/commit/github` | Import `github.com/giantswarm/gitops-commit/forge/github` |
| Import `github.com/giantswarm/gitops-commit/commit/committest` | Import `github.com/giantswarm/gitops-commit/forge/forgetest`; change the package qualifier to `forgetest` |
| `commit.Remote`, `Request`, `Change`, `PullRequest`, `Status` and the other types | `forge.Remote`, `Request`, `Change`, `PullRequest`, `Status` and so on |
| `commit.Open`, `OpenOne`, `Merge`, `Removes` | `forge.Open`, `OpenOne`, `Merge`, `Removes` |
| `commit.ErrAuth` and the other `Err*` values, `commit.Op*` constants | `forge.ErrAuth`, `forge.Op*` |
| `commit.AuthError` | `forge.AuthError` |
| `commit.NewGitHub`, `NewGitHubWithClient` | `github.New`, `github.NewWithClient` in `forge/github` |
| `commit.GitHub`, `GitHubOption`, `WithBaseURL`, `WithHTTPClient` | `github.Remote`, `Option`, `WithBaseURL`, `WithHTTPClient` in `forge/github` |
| `commit.NewFake`, `Fake`, `FakeCommit`, `FakePullRequest` | `forgetest.NewRemote`, `Remote`, `Commit`, `PullRequest` in `forge/forgetest` |
| `provenance.Flux`, `Kustomization`, `GitRepository`, `SourceRef`, `KindGitRepository`, `ErrNotFound`, `ErrNotGit`, `ErrUnknownObject` | `flux.Objects`, `Kustomization`, `GitRepository`, `SourceRef`, `KindGitRepository`, `ErrNotFound`, `ErrNotGit`, `ErrUnknownObject` in `target/flux` |
| `provenance.Keys` or `flux.Keys`, `Kustomization.Keys` | `flux.Decryption`, `Kustomization.Decryption`; these contain decryption configuration, not key material |
| `target.Flux`, `NewFlux`, `NewFluxRemote` | `flux.Resolver`, `NewResolver`, `NewRemoteResolver` |
| `target.LabelName`, `LabelNamespace`, `KustomizationGVR`, `GitRepositoryGVR` | `flux.LabelName`, `LabelNamespace`, `KustomizationGVR`, `GitRepositoryGVR` |
| `target.Target.Kustomization` | `target.Target.Controller`; `flux.KustomizationOf(t.Controller)` for the Flux Kustomization |
| `layout.NewCluster(objects, ownerNamespace, ownerName, installation, organization, name)` | `layout.NewCluster(owner, installation, organization, name)`, with `owner` the Organization's target from `flux.Resolver.ForObject` |
| `layout.NewClusterForTarget(owner, installation, organization, name)` | `layout.NewCluster(owner, installation, organization, name)` |
| `layout.ErrNotReconciled` | the resolver's `target.ErrNotApplied` |

For `Target.Kustomization`, read `Controller.Prunes` for the pruning policy and `Controller.Object.GetName()` / `GetNamespace()` for the applying object's identity. Only callers needing Flux-specific fields need `flux.KustomizationOf`.

The `forge`, `target`, and `provenance` names describe this library's GitOps model; they are not MCP or OAuth protocol types. `forge.OpenOne` detects competing pull requests but does not provide an atomic uniqueness guarantee.

### New in v0.14

- `commit.Committer` (`commit.New`, `Commit`) replaces each manager's own locate, dry-run, plan and open sequence; see the [development guide](development.md#commit-commit-a-change-to-live-objects).
- `target.ErrControllerNotFound` (an `ErrUnconfirmed`), `target.ErrNotPruned` and `target.ErrRendered` (each an `ErrNotApplied`): labels naming a Kustomization that does not exist were `ErrUnconfirmed` and still match it.
- `layout.Build` reports a removal of a file the base does not carry as `layout.Missing` in `Plan.Files`; code that reads every file as a change skips it.
- `forge.Change.Added`, filled by `layout.Plan.Change`: `forge.Open` refuses an added file the base carries with `forge.ErrFileExists` before it writes anything, cuts the branch at the commit it checked, and then needs a remote that implements `forge.Reader` and `forge.HeadReader`. `forge.Remote.CreateBranch` takes a commit SHA as well as a branch name as its base.
- `forge.Linker`, `layout.DefiningFiles`, `layout.Directory.FileOf`, `layout.CheckObjectFile`, `flux.LabelHelmReleaseName` and `LabelHelmReleaseNamespace`.
- `commit.Part` accepts object changes only; raw-file workflows use `layout.Build` and `forge.Open` with their own authorization checks.
- `forge.Change.BaseSHA` pins the branch cut to the commit used for planning.
- `Controller.Transforms` reports controller-side changes to manifest content or identity. `Committer` refuses them and Kustomize transformations instead of authorizing raw objects whose rendered output can differ.
