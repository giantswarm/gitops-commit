# gitops-commit

Go module that lands rendered files in GitOps repositories with the caller's identity: where a change goes (Flux today), SOPS encryption for the repository's recipients, branch, commit, pull request and merge.

## Packages

- `provenance`: the GitHub repository, branch and directory where GitOps files live.
- `target`: where a commit about a live object, or a new object in a namespace, goes, and which GitOps object applies it.
- `target/flux`: the Flux resolver: reads Flux objects with the manager's Kubernetes clients, also for an object on a cluster that Flux applies to through `spec.kubeConfig`.
- `manifest`: Kubernetes manifests to apply or remove, with the controller's pruning policy.
- `dryrun`: check Kubernetes RBAC and admission with the caller's client before committing.
- `sopsenc`: encrypt secret files for the repository's SOPS recipients and generate secret values.
- `layout`: organize files and plan changes to GitOps directories and workload clusters.
- `forge`: the Git host: create commits and pull requests, then merge approved changes with the caller's identity on the Git host.
- `forge/github`: the GitHub implementation of the Remote interface.
- `forge/forgetest`: an in-process Remote for tests.

See the [development guide](docs/development.md) for package details and the [migration guide](docs/migration.md) for names that changed.

## Who imports it

[GitHub dependents](https://github.com/giantswarm/gitops-commit/network/dependents)

## Identity

The caller supplies the GitHub token used for every operation. Commits, pull requests and merges use the identity associated with that token. The module does not store tokens or private keys, or manage a GitHub App.

If GitHub rejects the token with a 401 or 403 response, the module returns `forge.ErrAuth` with the status code. The caller handles sign-in. The module never retries with a different identity.
