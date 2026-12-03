# gitops-commit

Go module that lands rendered files in GitOps repositories with the caller's identity: Flux provenance, SOPS encryption for the repository's recipients, branch, commit, pull request and merge.

## Packages

- `provenance` — find the GitHub repository, branch and directory behind a Flux Kustomization.
- `target` — find where a commit about a live object, or a new object in a namespace, goes, reading Flux objects with the caller's Kubernetes clients, also for an object on a cluster that Flux applies to through `spec.kubeConfig`.
- `manifest` — a change as Kubernetes manifests to apply or remove, with the controller's pruning policy.
- `dryrun` — ask the cluster, with the caller's identity, whether it would accept a change, before it goes to Git.
- `sopsenc` — encrypt secret files for the repository's SOPS recipients and generate secret values.
- `layout` — organize files and plan changes to GitOps directories and workload clusters.
- `commit` — create commits and pull requests, then merge approved changes using the caller's identity, through a host-neutral `Remote`.
- `commit/github` — the `Remote` for GitHub.
- `commit/committest` — an in-process `Remote` for tests.

See the [development guide](docs/development.md) for package details.

## Who imports it

[GitHub dependents](https://github.com/giantswarm/gitops-commit/network/dependents)

## Identity

The caller supplies the GitHub token used for every operation. Commits, pull requests and merges use the identity associated with that token. The module does not store tokens or private keys, or manage a GitHub App.

If GitHub rejects the token with a 401 or 403 response, the module returns `commit.ErrAuth` with the status code. The caller handles sign-in. The module never retries with a different identity.
