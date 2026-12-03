# Migration

## v0.13 to v0.14

The module is below 1.0, so v0.14.0 renames and removes without deprecated copies. The Git host moved from `commit` to `forge`, so that `commit` can hold the GitOps commit flow. Update imports as follows:

| v0.13 | v0.14 |
| --- | --- |
| `commit.Remote`, `Request`, `Change`, `PullRequest`, `Status` and the other types | `forge.Remote`, `Request`, `Change`, `PullRequest`, `Status` and so on |
| `commit.Open`, `Merge`, `Removes` | `forge.Open`, `Merge`, `Removes` |
| `commit.ErrAuth` and the other `Err*` values, `commit.Op*` constants | `forge.ErrAuth`, `forge.Op*` |
| `commit.AuthError` | `forge.AuthError` |
| `commit.NewGitHub`, `NewGitHubWithClient` | `github.New`, `github.NewWithClient` in `forge/github` |
| `commit.GitHub`, `GitHubOption`, `WithBaseURL`, `WithHTTPClient` | `github.Remote`, `Option`, `WithBaseURL`, `WithHTTPClient` in `forge/github` |
| `commit.NewFake`, `Fake`, `FakeCommit`, `FakePullRequest` | `forgetest.NewRemote`, `Remote`, `Commit`, `PullRequest` in `forge/forgetest` |
| `provenance.Flux`, `Kustomization`, `GitRepository`, `SourceRef`, `Keys`, `KindGitRepository`, `ErrNotFound`, `ErrNotGit`, `ErrUnknownObject` | `flux.Objects`, `Kustomization`, `GitRepository`, `SourceRef`, `Keys`, `KindGitRepository`, `ErrNotFound`, `ErrNotGit`, `ErrUnknownObject` in `target/flux` |
| `target.Flux`, `NewFlux`, `NewFluxRemote` | `flux.Resolver`, `NewResolver`, `NewRemoteResolver` |
| `target.LabelKustomizeName`, `LabelKustomizeNamespace`, `KustomizationGVR`, `GitRepositoryGVR` | `flux.LabelName`, `LabelNamespace`, `KustomizationGVR`, `GitRepositoryGVR` |
| `target.Target.Kustomization` | `target.Target.Controller`; `flux.KustomizationOf(t.Controller)` for the Flux Kustomization |
| `layout.NewCluster(objects, ownerNamespace, ownerName, installation, organization, name)` | `layout.NewCluster(owner, installation, organization, name)`, with `owner` the Organization's target from `flux.Resolver.ForObject` |
| `layout.ErrNotReconciled` | the resolver's `target.ErrNotApplied` |
