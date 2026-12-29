# Developing on gitops-commit

## Packages

### `provenance`: resolve GitOps locations

`Location` is a directory on a branch of a `Repository`. `ParseRepositoryURL` reads a GitHub repository from a Git URL; `Explicit(repository, branch, directory)` builds a location the caller names, refusing a directory that leaves the repository. Each GitOps tool's resolver builds its locations with these. The package does not contact a cluster.

### `target`: resolve the commit target of a live object

A `Resolver` answers where a commit goes. `ForObject(ctx, obj)` returns the target of an object read from the cluster: where its file lives. `ForNamespace(ctx, namespace)` returns the target of a new object in a namespace: the directory that applies the Namespace, or, for a Namespace that something else created, the one directory that a Kustomization of the namespaces the caller names (`WithKustomizationNamespaces`) applies into it. A `Target` holds the `provenance.Location` and its `Controller`: the GitOps object that applies the location after the merge, as the resolver read it, and whether it prunes what leaves the location (a change prunes nothing through a controller that does not). The caller cannot name a repository: an explicit location is `provenance.Explicit`.

`target` holds no GitOps tool's code: each tool's resolver lives in its own package. Flux, in `target/flux`, is the only one.

### `target/flux`: resolve Flux targets

`flux.NewResolver(client)` reads with the Kubernetes dynamic client the caller passes in, normally authenticated as the manager's ServiceAccount, on the cluster Flux runs on; the module holds no Kubernetes credentials. These are provenance reads, separate from the caller's write authorization. It reads the object's `kustomize.toolkit.fluxcd.io/name` and `/namespace` labels, gets that Kustomization and its GitRepository, and resolves them with `provenance`.

`Resolver.Inventory(ctx, namespace, name)` returns the objects a Kustomization lists in its inventory, as kustomize-controller reads them to prune and garbage-collect (`inventory.ListMetaInventory`). Whether Flux deletes them is the Kustomization's `spec.prune`, `spec.deletionPolicy` and each object's `kustomize.toolkit.fluxcd.io/prune` marker, which the caller reads. A Kustomization that does not exist lists nothing; one that has recorded no inventory is `target.ErrUnconfirmed`; one that applies to another cluster than the resolver's (`spec.kubeConfig`) is `target.ErrNotApplied`, as for `ControllerOf`.

Labels can be set by whoever may write an object. An object therefore counts as applied, and its labels as its target, only when the named Kustomization lists the object in `status.inventory`. Forged labels return `ErrNotApplied`, never another target. An object a HelmRelease renders (`flux.LabelHelmReleaseName` and `LabelHelmReleaseNamespace`) returns `ErrRendered`. A Kustomization that does not list the object and does not prune it, by `spec.prune: false` or the object's `kustomize.toolkit.fluxcd.io/prune: disabled` label or annotation, kept it on the cluster: `ErrNotPruned`. A Kustomization that does not exist returns `ErrControllerNotFound`; one that has recorded no inventory yet, and an RBAC name with `__` in it (Flux's inventory writes a colon in an RBAC name as `__`, so the id is ambiguous), return `ErrUnconfirmed`. `ErrControllerNotFound` is an `ErrUnconfirmed`, and `ErrUnconfirmed`, `ErrNotPruned` and `ErrRendered` are each an `ErrNotApplied`: a caller tells them apart with `errors.Is`. The object must live on the cluster the client reads: an inventory names no cluster, so a Kustomization with `spec.kubeConfig` (a `secretRef` or a `configMapRef`) returns `ErrNotApplied`. `ForNamespace` applies the same rule to the Namespace object, and returns `ErrTargetNamespace` when the Kustomization sets `spec.targetNamespace` to another namespace. With `flux.WithKustomizationNamespaces(namespaces...)`, a Namespace without kustomize-controller or helm-controller labels, which something else created (an operator, a person), goes to the Kustomization of those namespaces whose `spec.targetNamespace` is that namespace and that applies to the objects' cluster: everything it applies lands there. Only those namespaces are read, so only who may write Kustomizations there decides where such a namespace's commits go; the client needs `list` on Kustomizations in each, and a refused list is an error, not `ErrNotApplied`. For `NewRemoteResolver` only the kubeconfig Secret's namespace can hold one. A suspended Kustomization, or one being deleted, applies no merge and does not count. None returns `ErrNotApplied`, more than one `ErrAmbiguous`, so another Kustomization never redirects a commit. Without the option, such a Namespace returns `ErrNotApplied`. `Controller.TargetNamespace` is the Kustomization's `spec.targetNamespace`. Equal to the objects' own namespace, it changes nothing in their manifests, so it does not set `Controller.Transforms`; any other value does. A Kustomization whose source is not a GitRepository on a branch returns the `provenance` error. The branch is the one Flux checks out, by Flux's precedence (`spec.ref.commit`, then `name`, `semver`, `tag` and `branch`): a `spec.ref.name` of `refs/heads/<branch>` is that branch, and a commit, a semver range, a tag or another name returns `flux.ErrNotBranch`, also when `spec.ref.branch` is set too, because a merge into that branch does not change what Flux applies. `ErrNotBranch` is a `provenance.ErrNoBranch`; a `spec.ref` that sets no field returns `provenance.ErrNoBranch` alone. `flux.Resolver.ControllerOf(ctx, obj)` answers only which Kustomization applies an object: the `target.Controller` `ForObject` would return, or the same error, without reading the Kustomization's source. A source that gives no commit target, or that cannot be read, does not change its answer.

`flux.KustomizationOf(t.Controller)` returns the Kustomization's fields: source, path, service account, interval, timeout, prune and `Decryption` configuration. `flux.Objects` holds Flux objects a caller read itself: `Add` records decoded objects, `Resolve(namespace, name)` follows a Kustomization to its GitRepository and the branch Flux checks out of it, with the same errors, and `FindKustomization` returns one. `LabelName`, `LabelNamespace`, `KustomizationGVR` and `GitRepositoryGVR` are exported for callers that read Flux objects themselves.

#### Objects on another cluster

`flux.NewRemoteResolver(kustomizations, objects, kubeConfig)` resolves objects on another cluster, which Flux, running on the cluster `kustomizations` reads, applies to through a Kustomization's `spec.kubeConfig`. It reads the Kustomization and its GitRepository with `kustomizations`, and the Namespace of `ForNamespace` with `objects`, the caller's client of the objects' cluster. `kubeConfig` names that cluster as the Kustomizations name it: the kubeconfig Secret, by namespace and name.

An inventory names no cluster. A Kustomization that applies to a third cluster can list an object of the same namespace, name and kind there, so it cannot confirm the labels. A Kustomization therefore counts only when it lives in the Secret's namespace and its `spec.kubeConfig.secretRef.name` is the Secret's name. A Kustomization without `spec.kubeConfig`, or one that names another Secret or a ConfigMap (`spec.kubeConfig.configMapRef`), returns `ErrNotApplied`. The key in the Secret (`secretRef.key`) is not compared. The other rules are those of `flux.NewResolver`: the inventory, `ErrUnconfirmed`, `ErrTargetNamespace` and the `provenance` errors.

### `manifest`: a change as objects

`manifest.Change{Apply, Remove, Prune}` holds a GitOps change as Kubernetes objects: what is written to and removed from Git. Set `Prune` from the resolved controller policy: removals delete live objects only when it is true. The same `Change` is checked with `dryrun` before it goes to Git.

### `dryrun`: ask the cluster before committing

A `dryrun.Checker{Client, Mapper, FieldManager}` asks the cluster whether it would accept a change from the caller's identity: `Checker.Check(ctx, change)`. `Client` is the caller's dynamic client and `Mapper` a RESTMapper; `dryrun.NewChecker(client, discoveryClient, fieldManager)` builds the Mapper from the cluster's discovery (`restmapper.NewDeferredDiscoveryRESTMapper`), cached for the Checker's lifetime. `commit.Committer` and every manager that checks a change before committing it use the same `Checker`, so what counts as a refusal is decided once. Every object of `Apply` is server-side applied, every object of `Remove` deleted when `Prune` is true, both with `DryRunAll`, so RBAC and admission policies decide as for a real write and nothing is persisted. Applied objects are sent without `metadata.managedFields` and `metadata.resourceVersion`, as a file in Git carries neither.

`Check` returns nil when every object is accepted, and an error wrapping `ErrRefused` that names each refused object otherwise; a refusal is RBAC's or an admission policy's Forbidden or Invalid, or an admission webhook's denial, which the API server returns with the webhook's code (400 when it sets none) and a message beginning `admission webhook "<name>" denied the request`. A webhook that does not support dry run, and any other Bad Request, is a failure: the cluster did not answer for the caller. The error's `apierrors.APIStatus` is the first refusal's. A pruned object that is already gone passes. A missing namespace is an error, even if a Namespace is included in the change: dry runs persist nothing, and Kubernetes cannot complete admission for objects in that namespace. Create the namespace before checking its objects. A namespaced object without a namespace, a kind the mapper does not know and a failed request are errors without `ErrRefused`; these errors retain any object refusals collected alongside them. The package reads no Flux or Argo CD object. Each request is checked independently against current cluster state, not as a transaction or a guarantee of later reconciliation. The manager must supply a client authenticated with the caller's identity, with credentials issued for the Kubernetes API; this library does not validate or exchange MCP bearer tokens.

What the change must hold: every object the merge applies (`Apply`), every object it deletes (`Remove`, with `Prune` true where the deletion takes effect), and the objects the caller writes or deletes live in the same call, checked before any of them is written. A merge that removes a Flux Kustomization deletes, where the Kustomization prunes, the objects its inventory lists: `flux.Resolver.Inventory` returns them.

`dryruntest.Answer(client)`, in `dryrun/dryruntest`, makes client-go's fake dynamic client answer dry runs as the API server does, and `dryruntest.Refuse(client, verb, resource)` refuses a verb as RBAC does, for the tests of callers.

`make test-envtest` runs the package against a real kube-apiserver with RBAC and a ValidatingAdmissionPolicy; the tests skip without `KUBEBUILDER_ASSETS` and with `-short`. CI runs the target in `.github/workflows/envtest.yaml`.

### `sopsenc`: encrypt and generate secrets

The repository's `.sops.yaml` determines which files need encryption. A file matching a creation rule's `path_regex` is encrypted for that rule's age recipients, regardless of its name. For example, a rule can cover every file under `secrets/`. A file whose name contains `secret` or `credential` is refused if no rule covers it, so it cannot be written in plaintext.

Only public recipient keys are needed. The module holds no private key and has no decryption code path; a test enforces this restriction. By default, secret files that already exist in the repository are left untouched. Callers can explicitly replace them through `layout.ReplaceSecrets`, described below.

A v1 Secret that a creation rule leaves with a plaintext `data` or `stringData` value, for example through an `encrypted_regex` that does not cover `data`, is refused with `ErrNotEncrypted` instead of being written.

#### Encrypting for given recipients

A caller that holds a value but not the repository, such as a credential service, uses `EncryptSecret`. It renders an Opaque v1 Secret and encrypts its `data` for the age recipients it is given. `apiVersion`, `kind` and `metadata` stay plaintext, as Flux's kustomize-controller requires. The party that holds the repository gets those recipients with `Encryptor.Recipients(path)`.

`InspectSecret` reads an encrypted Secret's name, namespace, keys and age recipients without decrypting it. It refuses any plaintext `data` or `stringData` value and any file without an age recipient (`ErrNotEncrypted`).

Flux does not verify the SOPS MAC, so the plaintext metadata of an encrypted file is protected only by pull request review, like any other file in the repository.

#### Generated values

Values declared as `Generated` are created with `crypto/rand` at commit time. Each name is generated once, so files sharing a name receive the same value. The declaration specifies whether its placeholder receives the raw value or its base64 encoding. Use the encoded form when the consumer decodes the value, such as a Kubernetes Secret's `data` field or a chart that copies the value into `data` without encoding it.

Three kinds are supported:

- `base64`: random bytes.
- `alphanumeric`: random characters.
- `keypair-es256`: an ECDSA P-256 key pair. The private key uses PKCS #8 PEM and the public key uses SubjectPublicKeyInfo PEM, both written as single-line YAML scalars. Each declaration selects which half its placeholder receives.

Generated secrets appear only in encrypted output. The public half of a key pair may also appear in plain files; the private half is allowed only in secret files. Existing secret files are not regenerated unless explicitly replaced.

### `layout`: plan file and cluster changes

#### Manifest normalization and object files

`manifest.Desired` copies a manifest without status, server-assigned metadata, kubectl's last-applied annotation, or known Flux and Argo CD tracking keys. It preserves user-authored pruning, drift-detection, synchronization, hook, and Secret configuration. It does not reconstruct the original source or remove every defaulted field from a live object.

`layout.ObjectFiles(directory, change, name)` returns writes for `change.Apply` and file removals for `change.Remove`, independently of `change.Prune`. The optional naming function preserves caller-specific filenames; nil uses the object's name. Duplicate paths and incomplete objects are refused. Returned Secret bytes remain plaintext in memory: pass these files through `layout.Build`, which performs SOPS encryption, before committing.

`Directory.FileOf(obj, name)` is the path `ObjectFiles` gives one object. `CheckObjectFile(content, obj)` returns `ErrObjectFileMismatch` unless an object's file holds one document and that document explicitly names the same API group, kind, name and namespace: a writer that rewrites or removes the file then changes nothing but the object.

The dry run and object rendering both use `manifest.Desired`, so both operate on the same normalized object.

#### Deleting an object in two steps

A pull request removes an object's file; once it merged, the caller deletes the live object when its controller does not prune, or confirms the deletion. Before that second step, `DefiningFiles(ctx, r, repo, ref, dir, obj)` returns every file under `dir` that still defines the object or may define it, so Flux would apply it again. Read `ref` once with `forge.HeadReader.Head` so the list and the reads see one revision, and check with `forge.MergedFilesLister.MergedFiles` and `forge.Removes` that this merge removed the file.

A file defines the object when one of its YAML or JSON documents, or an item of a List, has the object's API group, kind and name, and its namespace or none. A SOPS-encrypted or `${…}`-substituted apiVersion, kind, name or namespace may define it. A kustomization file may define it when it renames, patches or generates objects (`namespace`, `namePrefix`, `nameSuffix`, `patches`, `replacements`, `transformers`, `generators`, `helmCharts`, the generators of ConfigMaps and Secrets, `vars`), loads an entry from outside `dir`, holds an encrypted or substituted value, or does not parse. Any other file that does not parse defines nothing.

#### Writer directories

A `Directory` gives a writer its own directory, such as `cluster-manager` or `model-manager`, under the directory built by a Flux Kustomization. It contains one file per object and a `kustomization.yaml` listing those files. `ObjectFile` places each Secret in its own secret file. When a parent `kustomization.yaml` exists, it lists the writer's directory; the layout also works without a parent file.

`Build` compares the proposed files with the base branch and produces a plan of added, updated, removed and unchanged files. Its `Change` can be passed to `forge.Open`. Repeating a write whose files are already on the base branch produces no changes, unless it explicitly replaces a secret file.

A file at a secret path, by its name or a `.sops.yaml` `path_regex`, may hold only v1 Secrets; any other object there is refused with `ErrNotSecret`, since it would be encrypted and, left untouched afterwards, never updated again.

New secret files are encrypted for the recipients in `.sops.yaml`. Existing secret files are left untouched unless the caller passes `ReplaceSecrets(paths...)` to `Build`:

```go
layout.Build(ctx, r, dir, write, remove, layout.ReplaceSecrets(path))
```

Each replacement path must be a secret file included in `write`. Its new value is encrypted for the repository's recipients under the same path, replacing the old content. Replacing an existing secret is always an `Update`, even on repeated runs, because SOPS produces new ciphertext each time. The old content is never decrypted for comparison.

A file encrypted by another party, such as one collected from a credential service, is passed with `Encrypted(paths...)`:

```go
layout.Build(ctx, r, dir, write, remove, layout.Encrypted(path))
```

Each path must be a secret file included in `write`, named after its Secret (`ObjectFile`), and encrypted for exactly the recipients the repository's `.sops.yaml` names for that path. Otherwise `Build` returns `ErrEncryptedFile`, or `sopsenc.ErrNotEncrypted` for a plaintext value. The file lands unchanged and is never encrypted again. An existing file is left untouched unless `ReplaceSecrets` also names it.

If a new or replacement secret file cannot be encrypted for the repository, `Build` returns a `SecretError`, including the missing creation rule when applicable.

Both the writer's and parent's kustomization files are edited as YAML nodes to preserve comments. The writer's kustomization file and its parent entry are removed with the last file.

#### Kustomization files

`Build` and `BuildCluster` update the existing `kustomization.yaml`, `kustomization.yml`, or `Kustomization` file. Multiple recognized files in one directory return `ErrMultipleKustomizationFiles`, matching Kustomize. These filenames are reserved and cannot be supplied as object files. Parent resource paths are normalized before matching.

Pass `layout.Controller(manifest)` when a separate controller owns the writer's directory. The parent's existing Kustomization lists `<directory-name>.yaml`, which holds the controller manifest. The controller applies the files in the directory. Removing the last file removes the controller manifest and its entry from the parent. A directory already listed directly in the parent requires an explicit ownership migration.

A kustomization file is read as Kustomize reads it. Where a file repeats the `resources` key, only the last one counts: `Resources` reads it and `WithResources` edits it, and the other keys stay as they are. The parent lists the writer's directory when its last `resources` key or its deprecated `bases` list does, and then a write that keeps a file changes nothing in it. A new entry goes into the last `resources` key; removing the last object takes the entry out of each list that holds it, and leaves at least an empty `resources` list, which Kustomize builds where an empty `bases` list alone is refused. YAML aliases in these lists are resolved as Kustomize resolves them. Lists inherited through YAML merge keys follow yaml.v3 merge precedence: explicit keys override merged keys, and earlier mappings in a merge sequence win. Edits write explicit overrides without modifying the merged source. When an edit removes an anchored entry or replaces an anchored list, aliases to it become copies of their original values, so other keys keep their values. Errors while resolving merged lists name the kustomization file.

Removing the last object removes the writer's kustomization and its parent resource entry. If the parent has no kustomization file, an ordinary `.gitkeep` marker retains the Flux build path so auto-generation and pruning can still run. Empty changes and missing-file removals create no marker or other change. A removal of a file the base does not carry is reported in `Plan.Files` with the action `Missing`, so a caller can refuse it; it changes nothing.

#### Workload clusters

`NewCluster(owner, installation, organization, name)` creates a `Cluster` under `owner`, the target of the Organization object as `flux.Resolver.ForObject` resolves it, so the Organization counts only when its Kustomization lists it in its inventory. A target whose controller is not a Flux Kustomization is refused with `flux.ErrUnknownObject`. `BuildCluster` follows the gitops-template layout:

- Cluster objects and their `kustomization.yaml` go in `organizations/<org>/workload-clusters/<cluster>/`.
- A sibling `<cluster>.yaml` defines the Flux Kustomization `<installation>-clusters-<cluster>`.
- `workload-clusters/kustomization.yaml` lists the cluster's Flux Kustomization file and is created if absent.

The cluster's Flux Kustomization inherits the Organization's source, service account, interval, timeout and decryption configuration. It sets `prune: true` and omits `postBuild`, so `${…}` in user values stays as written. `BuildCluster` refuses a root that has no `organizations/<org>/` directory and includes the missing path in its error.

`RemoveCluster` removes the cluster directory, the Flux Kustomization file and its entry in the parent kustomization. `ClusterPlan.Prune` indicates whether merging alone removes the cluster. If it does not, the caller must also delete the live per-cluster Kustomization so Flux can collect the cluster.

A writer adding objects later, such as node pools, uses its own `Directory` under the cluster directory.

### `commit`: commit a change to live objects

`commit.New(commit.Config{Resolver, Cluster, Forge})` returns a `Committer`. `Resolver` finds where files live, normally with the manager's ServiceAccount (`target/flux`). `Cluster` is the caller's `dryrun.Checker`, and `Forge` is the Git host with the caller's identity (`forge/github`). `Cluster` and `Forge` must act as the same caller: the dry run says nothing about a commit made with another identity.

`Commit(ctx, commit.Request{Parts, BranchPrefix, Title, Body, DryRun})` plans every part and opens one pull request. A `Part` groups manifest changes under one resolved target and writer directory. Its live `Object`, or the `Namespace` of new objects, determines the target; it also carries an optional fallback `Location`, the writer's `Directory` name, and the `Change` as objects. `FileName` supplies one path segment before the kind-specific suffix (nil: the object's name). `BranchPrefix` is the stable branch-name prefix without underscores used by `forge.OpenOne` to find competing pull requests. Callers must use the same prefix for requests that must not overlap.

`Commit` runs in this order, and stops at the first refusal:

1. **Locate** each part with `Resolver.ForObject` or `ForNamespace`. A named `Location` is used only when nothing applies the object or namespace: `target.ErrNotApplied`, `ErrControllerNotFound`, or `ErrTargetNamespace`. A namespace that several Kustomizations apply into (`target.ErrAmbiguous`) is `LocationConflict`, even with a named location. A found location that differs from the named one is `LocationConflict`. Under a controller that sets `Controller.TargetNamespace`, an object of another namespace, and a RoleBinding or ClusterRoleBinding with a subject named `default` of another namespace, which kustomize's namespace transformer moves to that namespace, are `Invalid`. An unconfirmed object (`ErrUnconfirmed` other than `ErrControllerNotFound`) and a rendered one (`ErrRendered`) are `NotGitOpsApplied`, even with a named location; so is an object nothing applies when no location is named. On another cluster, `flux.NewRemoteResolver` confirms an object only through the one Kustomization that applies through the cluster's kubeconfig Secret and lists it.
2. **One base:** every part lands in one repository and branch, or `LocationConflict`.
3. **Readable:** `Forge.CanReadRepository`, even on a dry run, or `RepositoryUnreadable`. Transport failures remain errors. Resolve one base commit and use it for all planning and file checks; the new branch starts at that commit, with the original branch as the pull request target.
4. **Dry run** each part with `Cluster.Check` as the caller, its `Change.Prune` set from the resolved controller (false at a named location). The cluster's refusal is returned with the API server's own status (`Forbidden`, `Invalid`, ...), its message naming every refused object.
5. **Plan** each part with `layout.ObjectFiles` and `layout.Build` in the writer's directory, then refuse:
   - an existing object file for a namespace-based create (`AlreadyExists`), even if its content is identical;
   - a new file for the part's `Object` when a controller applies it: its file is elsewhere (`ObjectFileMismatch`);
   - a removal of a file the base does not carry (`layout.Missing`): `ObjectFileMismatch` when a controller applies the object from another file, `KeptByController` when its controller does not prune it (`target.ErrNotPruned`), `NotGitOpsApplied` otherwise;
   - an update or removal of an object's file without one explicitly matching object (`layout.CheckObjectFile`, `ObjectFileMismatch`);
   - a path that two parts change, written by one and removed by another or written twice (`Invalid`).
6. **Open** the pull request with `forge.OpenOne`, unless it is a dry run or nothing changes. An existing pull request for the branch prefix is `PullRequestOpen`. A competing pull request opened meanwhile causes this call to attempt to close its own: `PullRequestClosed` on successful closure, `PullRequestCloseFailed` when the close fails. All three carry the existing pull request in `Error.PullRequest`; `Result.PullRequest` carries the newly created one when there is one. A file the plan adds that is on the base with different content when the pull request is opened is `AlreadyExists`, and nothing is written to the Git host.

Every refusal is a `*commit.Error` implementing `apierrors.APIStatus`, so `apierrors.ReasonForError` reads its reason. A Git host that refuses the caller's identity is `Unauthorized` (401) or `Forbidden` (403); the message says whether a read or a write was refused, and the error unwraps to the `forge.AuthError`, whose `Write` tells them apart. Remediation, such as sign-in, stays with the caller. Errors that are no refusal, such as a failed read, are returned as they are.

`Committer` accepts Kubernetes objects through `manifest.Change`. The dry run authorizes submitted objects; controllers that render further objects from a HelmRelease or Kustomization need their own tenant identity and admission controls. Raw-file workflows use `layout.Build` and `forge.Open` with their own authorization contract.

`Committer` refuses a request that applies or removes a v1 Secret. Its dry run is a server-side apply, which needs `patch` on the Secret, and a `patch` response returns the stored values. A Secret's file is written and removed by the party that holds its values: it encrypts the Secret with `sopsenc` and plans the file with `layout.Build` (`Encrypted`, `ReplaceSecrets`).

`Committer` supports untransformed resource files. The writer and parent Kustomization may set only `apiVersion`, `kind`, `metadata` and `resources`; `layout.WithoutTransformations` enforces this at the pinned revision. The resolver reports controller-side transformations through `Controller.Transforms`; Flux reports `commonMetadata`, `postBuild`, name prefixes and suffixes, patches, images, target namespace, build metadata and components. These are refused rather than authorizing one raw object and changing another rendered object. A named fallback location must be trusted configuration for an untransformed controller; no inventory proves its controller configuration. Workflows using transformations must render and authorize the effective objects through their own flow.

### `forge`: write and merge changes on the Git host

#### Connect to GitHub

`forge` holds what every Git host shares: the `Remote` interface, `Open`, `Merge`, the pull request types and the errors. Each host's `Remote` lives in its own package. GitHub, in `forge/github`, is the only one: create it with `github.New` using the caller's token, or with `github.NewWithClient` using an HTTP client that already carries the intended identity, such as a GitHub App installation transport or a rotated token file. `github.WithBaseURL` points it at a GitHub Enterprise Server.

`ReadFile`, available through the `Reader` interface on the GitHub and test remotes, reads a file at a branch's head or at a commit. Callers use it to read files such as `kustomization.yaml` and `.sops.yaml`. A missing file returns `ErrFileNotFound`. `ListFiles`, available through the `Lister` interface, lists every file under a directory for operations such as removing a whole directory.

Both calls take a branch name or a full commit SHA as the ref. With a branch name, each call reads the head of the branch at the time of the call. A list and the reads after it can therefore see two revisions when a commit lands between them. To read one consistent revision, call `Head`, available through the `HeadReader` interface on the GitHub and test remotes, one time, and give the SHA it returns to every `ListFiles` and `ReadFile` call. A commit SHA that the repository does not have returns `ErrFileNotFound` from both calls. `layout.Build` takes the SHA as `layout.AtRevision(sha)`: it reads every file there, and `Plan.Change` sets `BaseSHA` to it.

After selecting paths from the pinned listing, use `forge.ReadFilesAt(ctx, r, repo, sha, paths, parallelism)`. It returns each file in input order and cancels outstanding reads on failure. Read errors name the failing path and wrap the underlying error.

`MergedFiles`, available through the `MergedFilesLister` interface on the GitHub and test remotes, lists the files a merged pull request added, modified, removed or renamed, with the previous path of a renamed file. A caller uses it to confirm that a specific merge removed a file, not only that the file is gone from the base. `Removes` reports whether a listing removes a path, either by deleting it or by renaming it. The test remote reports a moved file as a rename only when its content did not change. A pull request that is not merged returns `ErrNotMerged`. On GitHub, a listing that cannot hold every changed file, beyond GitHub's limit of 3000, returns an error instead of a partial list.

#### Read a GitLab repository

`forge/gitlab.New` takes the GitLab web URL and an HTTP client carrying credentials for that instance. Include the installation's base path where applicable. Set `forge.Repository.Owner` to the entire namespace (for example, `group/team`) and `Name` to the last segment of the canonical project path. Update the path when a project moves, since the client refuses redirects.

The GitLab reader implements `HeadReader`, `Reader`, `Lister`, and `Linker`. It pins the revision before paginating a repository tree. For a list followed by several reads, resolve the head once and pass the same SHA to all calls.

`ReadProject` accepts a numeric ID or a full path. It returns GitLab's project
metadata, including repository size in bytes when requested and available.
`ListGroupProjects` and `ListUserProjects` page through projects visible to
the caller. The group listing exposes subgroup and shared-project filters.
`CurrentUser`, `ListGroups`, and `ProjectLanguages` use the same configured API
endpoint and caller HTTP client. Use `ReadCommit` for the default branch's
commit date. `Project.LastActivityAt` describes activity on the project.

`ListBlobs` returns the paths and blob IDs of the files below a directory at a full commit SHA. GitLab serves a tree 100 entries at a time, so pass a limit when the repository is not yours to choose: `Tree.Truncated` reports that entries are left. `StatFile` reads a file's size and blob ID without its content. In both, `forge.ErrFileNotFound` is a commit, directory or file that does not exist.

A 401 or 403 is a `forge.AuthError`; any other unexpected answer is a `gitlab.StatusError` with the HTTP status, such as 429 when GitLab limits the rate.

`ReadCommit` retrieves the SHA and commit date for a ref by full project path or numeric GitLab project ID. Use `NewWithAPI` when the API has its own address or base path. Web links still use the configured web URL.

#### Open a pull request

`Open` takes a `Remote`, a `Request` containing the head branch, title and body, and one `Change` per location. For each repository it creates one branch, one commit containing all changes, and one pull request using the caller's title and body. A path with nil content is deleted.

`Change.Added` names the paths the change adds, absent from the base when the files were composed; `layout.Plan.Change` fills it with every `Add`. `Open` then reads the base's head once with `HeadReader.Head` and refuses with `ErrFileExists` when that commit carries one of them with other content, before it creates a branch or a commit, so a refusal leaves nothing on the Git host. The same content passes: the change landed already. Without `BaseSHA`, the branch is cut at that checked commit (`CreateBranch` takes a commit SHA as its base); `BaseSHA` pins the branch to the commit used for composing the files, so the check holds for what the commit sits on, and a file that lands on the base later is a conflict in the pull request, never overwritten. This needs a remote that implements `Reader` and `HeadReader`, as the GitHub and test remotes do.

An existing open pull request for the same branch is reused. If an earlier run left the branch behind its base, the base is merged into it using the caller's identity. The module never force-pushes. If the merge cannot be completed, `Open` returns `ErrStaleBranch` identifying the branch and its pull request. This ensures files prepared from the current base are committed to a branch that includes that base.

#### Merge and manage pull requests

`Merge` requires the caller's approval, passing statuses and check runs on the head, and a head commit matching the one the caller reviewed. GitHub also enforces the repository's branch protection and rulesets, including required approving reviews. The module provides no administrative bypass.

The `Remote` interface also supports the caller's pull request workflow:

- `FindPullRequest` finds the open pull request for a branch.
- `OpenDraftPullRequest` opens a draft.
- `EnableAutoMerge` enables GitHub auto-merge with the repository's merge method. The caller explicitly chooses whether to enable it.
- `Approve` submits an approving review using the caller's identity, pinned to the head the caller reviewed.
- `Close` closes a pull request and optionally deletes its head branch. An already closed pull request is left alone.
- `Revert` opens a pull request undoing a merged change. It removes added files, restores changed files and allows overrides for named paths. The revert branch starts at the base's tip or is brought up to date with it like any other branch. A repeated revert adds a commit to the open revert pull request; history is never rewritten.

`FindPullRequestsByPrefix`, available through the `PrefixFinder` interface on the GitHub and test remotes, finds every open pull request whose head branch starts with a prefix, sorted by number. A caller uses it when each write gets its own branch, a stable prefix and a suffix of its own, and a second write must wait while a pull request of the same family is open. It finds only branches in the repository itself, never a fork's branch of that name, and on GitHub it reads every page of the open pull requests. An empty prefix returns `ErrInvalidRequest`. A prefix matches every branch that starts with it, so end it with a separator that the family name cannot contain: `org-a-` must not also find the branches of `org-a-prod-`. The result is not a snapshot: when there is more than one page of open pull requests, a pull request that closes during the read can hide another one.

`FindLatestPullRequestForBranchFamily` is available through `BranchFamilyFinder` on GitHub and the test remote. Pass the same prefix as to `OpenOne`. It matches the exact head and the suffixed family in the same repository, in any pull request state. GitHub searches the 300 newest pull requests and returns `ErrPullRequestSearchLimit` if there is more history and no match. A merged `PullRequestRecord` carries GitHub's `merge_commit_sha`, which is the merge commit, the squash commit, or the updated base tip after a rebase.

`forgetest.NewRemote()`, in `forge/forgetest`, is an in-process remote for this module's tests and its callers' tests. It implements every remote operation.

`AuthError` reports an HTTP status without naming a specific host.

`Linker`, implemented by the GitHub and test remotes, links to the host's web interface: `CommitURL(repo, sha)` and `FileURL(repo, ref, path)`, with a commit SHA as `ref` for a link that never changes. A caller shows them next to the revision a GitOps controller applied. On GitHub the web root follows the API root: github.com for api.github.com, the host without `/api/v3/` for a GitHub Enterprise Server, the host without `api.` for GitHub Enterprise Cloud with data residency.

`forge.OpenOne(ctx, remote, branchPrefix, request, changes)` checks for open pull requests using a stable branch-name prefix without underscores, then opens a pull request on a branch with a unique suffix. It also checks the exact prefix as a branch name. An existing pull request is returned with `ErrPullRequestOpen` before any write, even if it targets another base. Callers must wait for or explicitly resolve it; already-rendered files cannot safely be joined onto a different source revision. All changes must target one repository and base branch. The caller chooses the prefix; the library does not derive it from Kubernetes object identity.

Creation and lookup are not atomic. A second lookup detects competing creates and closes the newly created pull request when an older one exists. `PullRequestConflictError` carries both handles and any cleanup failure. A failed verification returns the created handle with an error so callers can recover without opening another pull request blindly. This is conflict detection, not a distributed lock or a strict uniqueness guarantee.

`RepositoryAccess.CanReadRepository` checks whether the remote's identity can read a repository. GitHub's 404 returns false; refused credentials and request failures remain errors. `AuthError.Write()` recognizes the enumerated write operations; false for an unknown operation does not establish read access.

GitHub remotes also implement `RepositoryReader.ReadRepository`. It returns
the repository's canonical name, default branch, HTTPS clone URL, push time,
size, language, topics, and archive and fork status in the same request that
checks access. It uses the remote's caller credential and the same missing
repository and refusal behavior as `CanReadRepository`.

`forge.Change.BaseSHA` pins the commit used to compose a change. `commit.Committer` reads every part and validates file identities at that commit, then branches from it. Concurrent edits to the target branch remain changes for Git's three-way merge. The added-file preflight still checks the current base and refuses a create collision before writing a branch.
