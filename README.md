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
- `commit`: resolve where each object's file lives, dry-run the change on the cluster as the caller, plan the files, and open a pull request while checking for competing requests with the same branch prefix.
- `forge`: the Git host: create commits and pull requests, then merge approved changes with the caller's identity on the Git host.
- `forge/github`: the GitHub implementation of the Remote interface.
- `forge/forgetest`: an in-process Remote for tests.
- `dryrun/dryruntest`: a fake dynamic client that answers dry runs as the API server does, for tests.

See the [development guide](docs/development.md) for package details and the [migration guide](docs/migration.md) for names that changed.

## Who imports it

[GitHub dependents](https://github.com/giantswarm/gitops-commit/network/dependents)

## Identity

The caller supplies the GitHub credential used for every operation. Commits, pull requests and merges use the identity associated with that credential. The module does not obtain credentials, persist tokens or private keys, or manage a GitHub App.

GitHub authentication and permission refusals return `forge.ErrAuth` with the status code. Callers distinguish 401 Unauthorized from 403 Forbidden when choosing a response; a permission refusal does not by itself require sign-in. Rate-limit errors retain their upstream types. The module never retries with a different identity.

An MCP server must supply a credential intended for GitHub, separate from the bearer token accepted by its MCP endpoint. MCP authorization and OAuth token acquisition remain the caller's responsibility; this module does not implement either protocol.
