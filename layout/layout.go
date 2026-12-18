// Package layout is where a writer's files go in a GitOps repository and
// what one write changes there: every writer (a manager, a CLI) owns one
// directory under the directory a Flux Kustomization builds from, holding
// one file per object and a Kustomize file that lists them. A parent
// Kustomize file lists the writer's directory when present; otherwise Flux
// generates one. All three Kustomize filenames are recognized.
//
// Build decides a write against the base branch — which files are added,
// updated, removed or already there — encrypts new secret files for the
// repository's .sops.yaml recipients and never re-encrypts one that exists,
// unless the caller asks for it by path (ReplaceSecrets). A secret file
// another party encrypted lands as given once checked against the
// repository's recipients for its path (Encrypted).
// The plan's Change is what forge.Open lands with the caller's identity.
package layout

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"path"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/giantswarm/gitops-commit/forge"
	"github.com/giantswarm/gitops-commit/provenance"
	"github.com/giantswarm/gitops-commit/sopsenc"
)

// KustomizationFile is the default filename for newly created Kustomize files.
const KustomizationFile = "kustomization.yaml"

// SOPSConfigFile is the repository's encryption rules, read at its root.
const SOPSConfigFile = ".sops.yaml"

// Action is what a write does to one file.
type Action string

// The actions of a plan's files.
const (
	Add       Action = "add"
	Update    Action = "update"
	Remove    Action = "remove"
	Unchanged Action = "unchanged"
	// Missing is a removal of a file the base does not carry: reported,
	// nothing changed.
	Missing Action = "missing"
)

// Directory is a writer's directory: Name under the directory of Location,
// on its repository and branch.
type Directory struct {
	provenance.Location
	// Name is the writer's directory name, one path segment
	// ("cluster-manager", "model-manager").
	Name string
}

// Path is the directory, repository-relative.
func (d Directory) Path() string {
	return path.Join(d.Directory, d.Name)
}

// ObjectFile is the path of an object's file in the directory: named after
// the object, a Secret in a secret file of its own (sopsenc's naming
// convention), so it is encrypted and never written in plaintext.
func (d Directory) ObjectFile(kind, name string) string {
	if kind == "Secret" {
		return path.Join(d.Path(), name+"-secret.enc.yaml")
	}
	return path.Join(d.Path(), name+".yaml")
}

func (d Directory) validate() error {
	if !segment(d.Name) {
		return fmt.Errorf("layout: directory name %q is not one path segment", d.Name)
	}
	return nil
}

// within reports whether p is a file inside the directory.
func (d Directory) within(p string) bool {
	return path.Clean(p) == p && strings.HasPrefix(p, d.Path()+"/")
}

// File is one file of a plan. Content is the new content of an added or
// updated plain file, for a dry run to show; a secret file's content is
// never carried.
type File struct {
	Path    string
	Action  Action
	Content []byte
}

// Plan is the change set of one write in a directory.
type Plan struct {
	Directory Directory
	// Files are every file the write decided on, sorted by path — unchanged
	// ones included, so a dry run shows the whole directory the write owns.
	Files []File

	changes map[string][]byte
	// revision is the commit Build read, AtRevision's; empty for the
	// branch's head when Build ran.
	revision string
}

// Changed reports whether the plan writes or removes anything.
func (p *Plan) Changed() bool { return len(p.changes) > 0 }

// Change is the plan as forge.Open takes it: the written files with their
// content, the removed ones nil, and the added ones in Added, so that a file
// that landed on the base since Build read it is not overwritten. A plan
// built AtRevision sets BaseSHA to that commit, so its branch starts where
// the plan read and a change the base got meanwhile is a conflict in the
// pull request, never overwritten.
func (p *Plan) Change() forge.Change {
	var added []string
	for _, f := range p.Files {
		if f.Action == Add {
			added = append(added, f.Path)
		}
	}
	return forge.Change{Location: p.Directory.Location, Files: maps.Clone(p.changes), Added: added, BaseSHA: p.revision}
}

// SecretError refuses secret files the repository cannot take encrypted:
// no .sops.yaml, one that does not parse, or no creation rule with
// recipients for their paths. They are never written in plaintext; the
// caller names its way out.
type SecretError struct {
	Paths  []string
	Reason string
}

func (e *SecretError) Error() string {
	return fmt.Sprintf("%s: %s", strings.Join(e.Paths, ", "), e.Reason)
}

// Option changes how Build decides a write.
type Option func(*options)

type options struct {
	replace      map[string]bool
	encrypted    map[string]bool
	noTransforms bool
	revision     string
	controller   []byte
}

// ErrUnsupportedKustomization refuses settings outside the resource-only
// Kustomization subset supported by direct-object authorization.
var ErrUnsupportedKustomization = errors.New("Kustomization settings are unsupported for direct-object authorization")

// WithoutTransformations requires both the writer's and parent's
// Kustomization to contain only resource entries and document metadata.
func WithoutTransformations() Option {
	return func(options *options) { options.noTransforms = true }
}

// AtRevision makes Build read every file at sha, a commit of the directory's
// branch (forge.HeadReader.Head), instead of the branch's head when each read
// runs, and Plan.Change carry sha as forge.Change.BaseSHA. A caller planning
// several directories of one repository resolves the head once and passes it
// to each: forge.Open takes one BaseSHA per repository.
func AtRevision(sha string) Option {
	return func(options *options) { options.revision = sha }
}

// ErrEncryptedFile refuses a ready-encrypted file that does not fit its
// path: its age recipients are not exactly those the repository's .sops.yaml
// names for the path, or its Secret is not the one the path is named after.
var ErrEncryptedFile = errors.New("encrypted file does not fit its path")

// ErrNotSecret refuses a written file at a secret file's path that holds
// anything but v1 Secrets: it would be encrypted, and since Build leaves an
// existing secret file as it is, never updated again.
var ErrNotSecret = errors.New("only v1 Secrets may be written to a secret file")

// onlySecrets reports why content is not one or more v1 Secret documents.
func onlySecrets(content []byte) error {
	decoder := yaml.NewDecoder(bytes.NewReader(content))
	documents := 0
	for {
		var doc struct {
			APIVersion string `yaml:"apiVersion"`
			Kind       string `yaml:"kind"`
		}
		err := decoder.Decode(&doc)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("%w: not YAML", ErrNotSecret)
		}
		if doc.Kind != "Secret" || doc.APIVersion != "v1" {
			return fmt.Errorf("%w: it holds a %s %s", ErrNotSecret, doc.APIVersion, doc.Kind)
		}
		documents++
	}
	if documents == 0 {
		return fmt.Errorf("%w: it holds no object", ErrNotSecret)
	}
	return nil
}

// Encrypted makes Build take the named files as already encrypted, by a
// party that held the value when the caller does not: each is one
// SOPS-encrypted v1 Secret (sopsenc.InspectSecret) at a secret file named
// after it (Directory.ObjectFile), encrypted for exactly the recipients of
// the repository's .sops.yaml for its path. It lands byte for byte, never
// re-encrypted. Like any secret file it is left as it is where the base
// carries it, unless ReplaceSecrets names it too.
func Encrypted(paths ...string) Option {
	return func(o *options) {
		for _, p := range paths {
			o.encrypted[p] = true
		}
	}
}

// ReplaceSecrets makes Build replace the named secret files where the base
// carries them: the written content is encrypted for the recipients of the
// repository's .sops.yaml under the same path and lands as an Update, the old
// encrypted content gone. Without it an existing secret file is left as it is.
// Every path must be one of the written files and a secret file. A replaced
// file is always an Update: its old content is never decrypted to compare.
func ReplaceSecrets(paths ...string) Option {
	return func(o *options) {
		for _, p := range paths {
			o.replace[p] = true
		}
	}
}

// Build decides a write in dir against the base branch: write are the files
// to land by path, remove the paths to take away (a path the base does not
// carry is no change, reported as Missing); every path lies inside the
// directory. A plain file is
// added, updated or unchanged; a new secret file is encrypted for the
// recipients of the repository's .sops.yaml, one that exists is left as it
// is unless ReplaceSecrets names it. The directory's kustomization file
// lists every file it keeps and is removed with the last one; the parent's
// kustomization file, where there is one, lists the directory while it has
// files. A kustomization file is read as Kustomize reads it: where it repeats
// the resources key, the last one counts and is the one edited, and the
// parent's deprecated bases list counts as well. Both are edited on their
// YAML nodes: comments and every other key stay. Read errors from r are
// returned as they are (forge.AuthError included).
func Build(ctx context.Context, r forge.Reader, dir Directory, write map[string][]byte, remove []string, opts ...Option) (*Plan, error) {
	b, err := newBuilder(ctx, r, dir, write, remove)
	if err != nil {
		return nil, err
	}
	for _, opt := range opts {
		opt(&b.opts)
	}
	b.plan.revision = b.opts.revision
	if b.opts.noTransforms {
		if err := b.checkTransformations(); err != nil {
			return nil, err
		}
	}
	for p := range b.opts.replace {
		if _, ok := write[p]; !ok {
			return nil, fmt.Errorf("layout: %s is replaced but not written", p)
		}
	}
	for p := range b.opts.encrypted {
		if _, ok := write[p]; !ok {
			return nil, fmt.Errorf("layout: %s is encrypted but not written", p)
		}
	}
	emptied, err := b.directory(write, remove)
	if err != nil {
		return nil, err
	}
	if len(b.plan.Files) == 0 {
		return b.done(), nil
	}
	if b.opts.controller != nil {
		if err := b.controller(b.opts.controller, emptied, false); err != nil {
			return nil, err
		}
		return b.done(), nil
	}
	if err := b.parent(emptied); err != nil {
		return nil, err
	}
	if emptied {
		if err := b.keepParent(); err != nil {
			return nil, err
		}
	}
	return b.done(), nil
}

// newBuilder checks dir and that every path is an object file inside it.
func newBuilder(ctx context.Context, r forge.Reader, dir Directory, write map[string][]byte, remove []string) (*builder, error) {
	if err := dir.validate(); err != nil {
		return nil, err
	}
	for _, p := range slices.Concat(slices.Collect(maps.Keys(write)), remove) {
		if !dir.within(p) || isKustomizationFile(path.Base(p)) {
			return nil, fmt.Errorf("layout: %s is not an object file of %s", p, dir.Path())
		}
	}
	return &builder{ctx: ctx, r: r, dir: dir, base: map[string][]byte{}, plan: &Plan{Directory: dir, changes: map[string][]byte{}}, opts: options{replace: map[string]bool{}, encrypted: map[string]bool{}}}, nil
}

type builder struct {
	ctx  context.Context
	r    forge.Reader
	dir  Directory
	base map[string][]byte
	plan *Plan
	opts options
	// missing are the removed paths the base does not carry, kept out of
	// plan.Files until done so that they change no kustomization file.
	missing []File
}

// directory decides the object files and the directory's own
// kustomization file; emptied reports that it holds nothing after the write.
func (b *builder) directory(write map[string][]byte, remove []string) (emptied bool, err error) {
	if err := b.objects(write, remove); err != nil {
		return false, err
	}
	if len(b.plan.Files) == 0 {
		return false, nil
	}
	return b.kustomization()
}

// done is the plan with its files, the missing removals included, sorted by
// path.
func (b *builder) done() *Plan {
	b.plan.Files = append(b.plan.Files, b.missing...)
	slices.SortFunc(b.plan.Files, func(x, y File) int { return strings.Compare(x.Path, y.Path) })
	return b.plan
}

// read is a file at the base (AtRevision's commit, or the branch's head),
// nil when the base does not carry it.
func (b *builder) read(p string) ([]byte, error) {
	if raw, ok := b.base[p]; ok {
		return raw, nil
	}
	ref := b.dir.Branch
	if b.opts.revision != "" {
		ref = b.opts.revision
	}
	raw, err := b.r.ReadFile(b.ctx, b.dir.Repository, ref, p)
	if errors.Is(err, forge.ErrFileNotFound) {
		raw, err = nil, nil
	}
	if err != nil {
		return nil, err
	}
	b.base[p] = raw
	return raw, nil
}

// objects decides the written and removed object files.
func (b *builder) objects(write map[string][]byte, remove []string) error {
	sopsConfiguration, err := b.read(SOPSConfigFile)
	if err != nil {
		return err
	}
	// A .sops.yaml that does not parse refuses only a write with secret
	// files; the naming convention still tells them apart.
	var enc *sopsenc.Encryptor
	var encErr error
	if sopsConfiguration != nil {
		enc, encErr = sopsenc.New(sopsConfiguration)
	}
	isSecret := sopsenc.IsSecretFile
	if enc != nil {
		isSecret = enc.IsSecretFile
	}
	var secrets []sopsenc.File
	for _, p := range slices.Sorted(maps.Keys(write)) {
		if b.opts.replace[p] && !isSecret(p) {
			return fmt.Errorf("layout: %s is replaced but not a secret file", p)
		}
		if b.opts.encrypted[p] && !isSecret(p) {
			return fmt.Errorf("layout: %s is encrypted but not a secret file", p)
		}
		if isSecret(p) && !b.opts.encrypted[p] {
			if err := onlySecrets(write[p]); err != nil {
				return fmt.Errorf("layout: %s is a secret file by its name or %s: %w", p, SOPSConfigFile, err)
			}
		}
		old, err := b.read(p)
		if err != nil {
			return err
		}
		switch {
		case !isSecret(p):
			b.put(p, old, write[p])
		case old != nil && !b.opts.replace[p]:
			b.plan.Files = append(b.plan.Files, File{Path: p, Action: Unchanged})
		case b.opts.encrypted[p]:
			if err := b.encrypted(sopsConfiguration, enc, encErr, p, write[p]); err != nil {
				return err
			}
		default:
			secrets = append(secrets, sopsenc.File{Path: p, Content: write[p]})
		}
	}
	if len(secrets) > 0 {
		if err := b.encrypt(sopsConfiguration, enc, encErr, secrets); err != nil {
			return err
		}
	}
	for _, p := range slices.Sorted(slices.Values(remove)) {
		if _, done := b.plan.changes[p]; done {
			continue
		}
		old, err := b.read(p)
		if err != nil {
			return err
		}
		if old == nil {
			b.missing = append(b.missing, File{Path: p, Action: Missing})
			continue
		}
		b.plan.changes[p] = nil
		b.plan.Files = append(b.plan.Files, File{Path: p, Action: Remove})
	}
	return nil
}

// encrypt adds the new secret files and replaces the existing ones the
// caller named, encrypted for the recipients the repository's .sops.yaml
// names for their paths.
func (b *builder) encrypt(sopsConfiguration []byte, enc *sopsenc.Encryptor, encErr error, secrets []sopsenc.File) error {
	paths := make([]string, len(secrets))
	for i, f := range secrets {
		paths[i] = f.Path
	}
	if err := b.usableConfig(sopsConfiguration, encErr, paths); err != nil {
		return err
	}
	out, err := enc.Encrypt(secrets, func(string) bool { return false })
	if err != nil {
		return &SecretError{Paths: paths, Reason: fmt.Sprintf("its %s does not cover them (%v)", SOPSConfigFile, err)}
	}
	for _, f := range secrets {
		action := Add
		if b.base[f.Path] != nil {
			action = Update
		}
		b.plan.changes[f.Path] = out[f.Path]
		b.plan.Files = append(b.plan.Files, File{Path: f.Path, Action: action})
	}
	return nil
}

// usableConfig refuses secret files when the repository has no .sops.yaml or
// one that cannot be used.
func (b *builder) usableConfig(sopsConfiguration []byte, encErr error, paths []string) error {
	switch {
	case sopsConfiguration == nil:
		return &SecretError{Paths: paths, Reason: b.dir.Repository.String() + " has no " + SOPSConfigFile}
	case encErr != nil:
		return &SecretError{Paths: paths, Reason: fmt.Sprintf("its %s cannot be used (%v)", SOPSConfigFile, encErr)}
	}
	return nil
}

// encrypted checks a ready-encrypted secret file against the repository's
// .sops.yaml and the path, and lands it as given.
func (b *builder) encrypted(sopsConfiguration []byte, enc *sopsenc.Encryptor, encErr error, p string, content []byte) error {
	if err := b.usableConfig(sopsConfiguration, encErr, []string{p}); err != nil {
		return err
	}
	secret, err := sopsenc.InspectSecret(content)
	if err != nil {
		return fmt.Errorf("layout: %s: %w", p, err)
	}
	if b.dir.ObjectFile("Secret", secret.Name) != p {
		return fmt.Errorf("layout: %s holds Secret %s: %w", p, secret.Name, ErrEncryptedFile)
	}
	recipients, err := enc.Recipients(p)
	if err != nil {
		return &SecretError{Paths: []string{p}, Reason: fmt.Sprintf("its %s does not cover it (%v)", SOPSConfigFile, err)}
	}
	if !sameSet(secret.Recipients, recipients) {
		return fmt.Errorf("layout: %s is not encrypted for the recipients %s names for it: %w", p, SOPSConfigFile, ErrEncryptedFile)
	}
	action := Add
	if b.base[p] != nil {
		action = Update
	}
	b.plan.changes[p] = content
	b.plan.Files = append(b.plan.Files, File{Path: p, Action: action})
	return nil
}

// sameSet reports whether a and b hold the same strings, ignoring order and
// repetition.
func sameSet(a, b []string) bool {
	set := func(values []string) []string {
		out := slices.Clone(values)
		slices.Sort(out)
		return slices.Compact(out)
	}
	return slices.Equal(set(a), set(b))
}

// put records a written plain file against its base content.
func (b *builder) put(p string, old, content []byte) {
	switch {
	case old == nil:
		b.plan.changes[p] = content
		b.plan.Files = append(b.plan.Files, File{Path: p, Action: Add, Content: content})
	case bytes.Equal(old, content):
		b.plan.Files = append(b.plan.Files, File{Path: p, Action: Unchanged})
	default:
		b.plan.changes[p] = content
		b.plan.Files = append(b.plan.Files, File{Path: p, Action: Update, Content: content})
	}
}

// kustomization lists every file the directory keeps in its own
// kustomization file, or removes it with the last file; emptied reports
// that the directory holds nothing after the write.
func (b *builder) kustomization() (emptied bool, err error) {
	kpath := path.Join(b.dir.Path(), KustomizationFile)
	existing, err := b.kustomizationOf(b.dir.Path())
	if err != nil {
		return false, err
	}
	var old []byte
	if existing != nil {
		kpath, old = existing.path, existing.content
	}
	resources, err := Resources(old)
	if err != nil {
		return false, fmt.Errorf("%s in %s: %w", kpath, b.dir.Repository, err)
	}
	for _, f := range b.plan.Files {
		name := strings.TrimPrefix(f.Path, b.dir.Path()+"/")
		switch {
		case f.Action == Remove:
			resources = slices.DeleteFunc(resources, func(r string) bool { return path.Clean(r) == name })
		case !slices.ContainsFunc(resources, func(resource string) bool { return path.Clean(resource) == name }):
			resources = append(resources, name)
		}
	}
	slices.Sort(resources)
	if len(resources) == 0 {
		if old != nil {
			b.plan.changes[kpath] = nil
			b.plan.Files = append(b.plan.Files, File{Path: kpath, Action: Remove})
		}
		return true, nil
	}
	updated, err := WithResources(old, resources)
	if err != nil {
		return false, fmt.Errorf("%s in %s: %w", kpath, b.dir.Repository, err)
	}
	b.put(kpath, old, updated)
	return false, nil
}

// parent lists the directory in the parent's kustomization file, where
// there is one, while it has files, and takes the entry out with the last.
// It reads the file as Kustomize builds it: the last resources key and the
// deprecated bases list each list the directory. A new entry goes into the
// last resources key; the last file takes the entry out of both lists.
func (b *builder) parent(emptied bool) error {
	existing, err := b.kustomizationOf(b.dir.Directory)
	if err != nil || existing == nil {
		return err
	}
	ppath, parent := existing.path, existing.content
	resources, err := Resources(parent)
	if err != nil {
		return fmt.Errorf("%s in %s: %w", ppath, b.dir.Repository, err)
	}
	bases, err := listOf(parent, basesKey)
	if err != nil {
		return fmt.Errorf("%s in %s: %w", ppath, b.dir.Repository, err)
	}
	isDir := b.isDirectory
	inResources, inBases := slices.ContainsFunc(resources, isDir), slices.ContainsFunc(bases, isDir)
	var updated []byte
	switch {
	case !emptied && !inResources && !inBases:
		updated, err = WithResources(parent, append(resources, b.dir.Name))
	case emptied && (inResources || inBases):
		// The resources key is written also where only bases listed the
		// directory: Kustomize refuses a file whose only list is an empty
		// bases, and builds one with an empty resources list.
		updated, err = WithResources(parent, slices.DeleteFunc(resources, isDir))
		if err == nil && inBases {
			updated, err = withList(updated, basesKey, slices.DeleteFunc(bases, isDir))
		}
	default:
		return nil
	}
	if err != nil {
		return fmt.Errorf("%s in %s: %w", ppath, b.dir.Repository, err)
	}
	b.put(ppath, parent, updated)
	return nil
}
