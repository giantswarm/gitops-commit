package layout

import (
	"bytes"
	"errors"
	"maps"
	"strings"
	"testing"

	"filippo.io/age"
	"github.com/getsops/sops/v3/aes"
	sopage "github.com/getsops/sops/v3/age"
	sopsyaml "github.com/getsops/sops/v3/stores/yaml"

	"github.com/giantswarm/gitops-commit/forge"
	"github.com/giantswarm/gitops-commit/forge/forgetest"
	"github.com/giantswarm/gitops-commit/provenance"
	"github.com/giantswarm/gitops-commit/sopsenc"
)

// acme owns the fixture repository and is the fixture organization.
const acme = "acme"

var repo = provenance.Repository{Owner: acme, Name: fleetName}

const (
	mainBranch          = "main"
	parentKustomization = "# the org's clusters\napiVersion: kustomize.config.k8s.io/v1beta1\nkind: Kustomization\nresources:\n  - cluster.yaml # the cluster\n"
	plainFile           = "clusters/org-acme/model-manager/qwen.yaml"
	encFile             = "clusters/org-acme/model-manager/qwen-secret.enc.yaml"
	dirKustomization    = "clusters/org-acme/model-manager/kustomization.yaml"
	parentPath          = "clusters/org-acme/kustomization.yaml"
)

func dir() Directory {
	return Directory{Location: provenance.Location{Repository: repo, Branch: mainBranch, Directory: "clusters/org-acme"}, Name: "model-manager"}
}

// sopsYAML encrypts every secret file under clusters/ for a fresh age key;
// no private key is checked in.
func sopsYAML(t *testing.T) []byte {
	return sopsYAMLFor(t, "clusters/.*(secret|credential|secrets/).*")
}

// sopsYAMLFor encrypts the secret files matching pathRegex for a fresh age key.
func sopsYAMLFor(t *testing.T, pathRegex string) []byte {
	t.Helper()
	cfg, _ := sopsYAMLWithIdentity(t, pathRegex)
	return cfg
}

// sopsYAMLWithIdentity is sopsYAMLFor with the fresh key's private half, for
// a test that decrypts what Build encrypted; the module itself never does.
func sopsYAMLWithIdentity(t *testing.T, pathRegex string) ([]byte, *age.HybridIdentity) {
	t.Helper()
	id, err := age.GenerateHybridIdentity()
	if err != nil {
		t.Fatal(err)
	}
	return []byte("creation_rules:\n  - age: " + id.Recipient().String() + "\n    path_regex: " + pathRegex + "\n    encrypted_regex: ^(data|stringData)$\n"), id
}

// decrypt is the test's own decryption with the fixture's private key, as
// sopsenc's tests do; the package under test has none.
func decrypt(t *testing.T, ciphertext []byte, identity *age.HybridIdentity) []byte {
	t.Helper()
	store := &sopsyaml.Store{}
	tree, err := store.LoadEncryptedFile(ciphertext)
	if err != nil {
		t.Fatalf("loading encrypted file: %v", err)
	}
	var ids sopage.ParsedIdentities
	if err := ids.Import(identity.String()); err != nil {
		t.Fatal(err)
	}
	var dataKey []byte
	for _, group := range tree.Metadata.KeyGroups {
		for _, key := range group {
			if mk, ok := key.(*sopage.MasterKey); ok {
				ids.ApplyToMasterKey(mk)
				if dk, err := mk.Decrypt(); err == nil {
					dataKey = dk
				}
			}
		}
	}
	if dataKey == nil {
		t.Fatal("fixture key cannot open the data key")
	}
	if _, err := tree.Decrypt(dataKey, aes.NewCipher()); err != nil {
		t.Fatalf("decrypting tree: %v", err)
	}
	plain, err := store.EmitPlainFile(tree.Branches)
	if err != nil {
		t.Fatal(err)
	}
	return plain
}

func seed(t *testing.T, files map[string][]byte) *forgetest.Remote {
	t.Helper()
	f := forgetest.NewRemote()
	f.AddBranch(repo, mainBranch, files)
	return f
}

func actions(p *Plan) map[string]Action {
	out := map[string]Action{}
	for _, f := range p.Files {
		out[f.Path] = f.Action
	}
	return out
}

func write() map[string][]byte {
	return map[string][]byte{
		plainFile: []byte("kind: ModelConfig\nmetadata:\n  name: qwen\n"),
		encFile:   []byte("apiVersion: v1\nkind: Secret\nmetadata:\n  name: qwen\nstringData:\n  OPENAI_API_KEY: placeholder\n"),
	}
}

func TestBuildCreate(t *testing.T) {
	fake := seed(t, map[string][]byte{SOPSConfigFile: sopsYAML(t), parentPath: []byte(parentKustomization)})
	plan, err := Build(t.Context(), fake, dir(), write(), nil)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]Action{plainFile: Add, encFile: Add, dirKustomization: Add, parentPath: Update}
	if got := actions(plan); !maps.Equal(got, want) {
		t.Fatalf("actions = %v, want %v", got, want)
	}
	change := plan.Change()
	if change.Location != dir().Location {
		t.Errorf("location = %v", change.Location)
	}
	if enc := change.Files[encFile]; !bytes.Contains(enc, []byte("sops:")) || bytes.Contains(enc, []byte("placeholder")) {
		t.Errorf("secret file not encrypted:\n%s", enc)
	}
	for _, f := range plan.Files {
		if f.Path == encFile && f.Content != nil {
			t.Error("a secret file's content is carried in the plan")
		}
	}
	res, err := Resources(change.Files[dirKustomization])
	if err != nil || strings.Join(res, ",") != "qwen-secret.enc.yaml,qwen.yaml" {
		t.Errorf("directory resources = %v, %v", res, err)
	}
	parent := string(change.Files[parentPath])
	for _, keep := range []string{"# the org's clusters", "cluster.yaml # the cluster", "- model-manager"} {
		if !strings.Contains(parent, keep) {
			t.Errorf("parent kustomization lost %q:\n%s", keep, parent)
		}
	}
}

func TestBuildRerunChangesNothing(t *testing.T) {
	base := map[string][]byte{SOPSConfigFile: sopsYAML(t), parentPath: []byte(parentKustomization)}
	first, err := Build(t.Context(), seed(t, base), dir(), write(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for p, c := range first.Change().Files {
		base[p] = c
	}
	again, err := Build(t.Context(), seed(t, base), dir(), write(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if again.Changed() {
		t.Fatalf("re-run changes %v", again.Change().Files)
	}
	for _, f := range again.Files {
		if f.Action != Unchanged {
			t.Errorf("%s: %s, want unchanged", f.Path, f.Action)
		}
	}
}

func TestBuildRemoveLast(t *testing.T) {
	base := map[string][]byte{SOPSConfigFile: sopsYAML(t), parentPath: []byte(parentKustomization)}
	first, err := Build(t.Context(), seed(t, base), dir(), write(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for p, c := range first.Change().Files {
		base[p] = c
	}
	plan, err := Build(t.Context(), seed(t, base), dir(), nil, []string{plainFile, encFile, plainFile, "clusters/org-acme/model-manager/gone.yaml"})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]Action{plainFile: Remove, encFile: Remove, dirKustomization: Remove, parentPath: Update, "clusters/org-acme/model-manager/gone.yaml": Missing}
	if got := actions(plan); !maps.Equal(got, want) {
		t.Fatalf("actions = %v, want %v", got, want)
	}
	if got := string(plan.Change().Files[parentPath]); got != parentKustomization {
		t.Errorf("parent kustomization = %q, want the original back", got)
	}
}

func TestBuildRemoveOneKeepsDirectory(t *testing.T) {
	base := map[string][]byte{SOPSConfigFile: sopsYAML(t)}
	first, err := Build(t.Context(), seed(t, base), dir(), write(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for p, c := range first.Change().Files {
		base[p] = c
	}
	plan, err := Build(t.Context(), seed(t, base), dir(), nil, []string{plainFile})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]Action{plainFile: Remove, dirKustomization: Update}
	if got := actions(plan); !maps.Equal(got, want) {
		t.Fatalf("actions = %v, want %v (no parent kustomization: none touched)", got, want)
	}
	if res, _ := Resources(plan.Change().Files[dirKustomization]); strings.Join(res, ",") != "qwen-secret.enc.yaml" {
		t.Errorf("directory resources = %v", res)
	}
}

func TestBuildSecretByDirectory(t *testing.T) {
	p := "clusters/org-acme/model-manager/secrets/token.yaml"
	plan, err := Build(t.Context(), seed(t, map[string][]byte{SOPSConfigFile: sopsYAML(t)}), dir(), map[string][]byte{p: []byte("apiVersion: v1\nkind: Secret\nmetadata:\n  name: token\nstringData:\n  token: t0p\n")}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sopsenc.InspectSecret(plan.Change().Files[p]); err != nil {
		t.Fatalf("secret selected by its directory is not fully encrypted: %v", err)
	}
}

func TestBuildRefusesSecretWithoutRecipients(t *testing.T) {
	for name, base := range map[string]map[string][]byte{
		"no .sops.yaml":  nil,
		"broken":         {SOPSConfigFile: []byte("creation_rules: [")},
		"no rule covers": {SOPSConfigFile: []byte("creation_rules:\n  - age: age1qyqszqgpqyqszqgpqyqszqgpqyqszqgpqyqszqgpqyqszqgpqyqszqgpqyqs3290gq\n    path_regex: other/.*\n")},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Build(t.Context(), seed(t, base), dir(), write(), nil)
			var se *SecretError
			if !errors.As(err, &se) || len(se.Paths) != 1 || se.Paths[0] != encFile {
				t.Fatalf("err = %v, want a SecretError naming %s", err, encFile)
			}
		})
	}
}

func TestBuildRefusesPathsOutsideTheDirectory(t *testing.T) {
	for _, p := range []string{"clusters/org-acme/other.yaml", "clusters/org-acme/model-manager/../x.yaml", dirKustomization} {
		if _, err := Build(t.Context(), seed(t, nil), dir(), map[string][]byte{p: []byte("x: 1\n")}, nil); err == nil {
			t.Errorf("%s accepted", p)
		}
	}
	if _, err := Build(t.Context(), seed(t, nil), Directory{Location: dir().Location, Name: "a/b"}, nil, nil); err == nil {
		t.Error("a directory name of two segments accepted")
	}
}

func TestBuildReturnsTheRemotesRefusal(t *testing.T) {
	fake := seed(t, nil)
	fake.Fail[forge.OpReadFile] = &forge.AuthError{Op: forge.OpReadFile, Status: 403}
	_, err := Build(t.Context(), fake, dir(), write(), nil)
	if !errors.Is(err, forge.ErrAuth) {
		t.Fatalf("err = %v, want ErrAuth", err)
	}
}

func TestObjectFile(t *testing.T) {
	if got := dir().ObjectFile("Secret", "qwen"); got != encFile {
		t.Errorf("Secret file = %s", got)
	}
	if got := dir().ObjectFile("ModelConfig", "qwen"); got != plainFile {
		t.Errorf("ModelConfig file = %s", got)
	}
}

func TestWithResources(t *testing.T) {
	for name, tc := range map[string]struct{ in, want string }{
		"new file":      {"", newKustomization + "resources:\n  - a.yaml\n"},
		"comments only": {"# managed by hand\n", "# managed by hand\nresources:\n  - a.yaml\n"},
		"null list":     {"kind: Kustomization\nresources:\n", "kind: Kustomization\nresources:\n  - a.yaml\n"},
		"kept keys":     {"# head\nkind: Kustomization\nnamespace: org-acme # ns\nresources: [a.yaml]\n", "# head\nkind: Kustomization\nnamespace: org-acme # ns\nresources: [a.yaml]\n"},
		"flow list":     {"kind: Kustomization\nnamespace: org-acme # ns\nresources: [b.yaml]\n", "kind: Kustomization\nnamespace: org-acme # ns\nresources: [a.yaml]\n"},
		"repeated key":  {"kind: Kustomization\nresources: [b.yaml]\nresources: [c.yaml]\n", "kind: Kustomization\nresources: [b.yaml]\nresources: [a.yaml]\n"},
	} {
		t.Run(name, func(t *testing.T) {
			var in []byte
			if tc.in != "" {
				in = []byte(tc.in)
			}
			out, err := WithResources(in, []string{"a.yaml"})
			if err != nil {
				t.Fatal(err)
			}
			if string(out) != tc.want {
				t.Errorf("got\n%s\nwant\n%s", out, tc.want)
			}
		})
	}
	if _, err := WithResources([]byte("- a\n"), nil); !errors.Is(err, errNoMapping) {
		t.Errorf("a list document: err = %v", err)
	}
}

// replacedKey is the new, obviously fake value a replacing write carries.
const replacedKey = "fake-replaced-key-not-a-secret"

// replacingWrite is write() with a new value in the secret file.
func replacingWrite() map[string][]byte {
	w := write()
	w[encFile] = []byte("apiVersion: v1\nkind: Secret\nmetadata:\n  name: qwen\nstringData:\n  OPENAI_API_KEY: " + replacedKey + "\n")
	return w
}

// landed is the base after a first write of write().
func landed(t *testing.T, sops []byte) map[string][]byte {
	t.Helper()
	base := map[string][]byte{SOPSConfigFile: sops, parentPath: []byte(parentKustomization)}
	first, err := Build(t.Context(), seed(t, base), dir(), write(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for p, c := range first.Change().Files {
		base[p] = c
	}
	return base
}

func TestBuildReplaceSecretLandsTheNewEncryptedContent(t *testing.T) {
	cfg, identity := sopsYAMLWithIdentity(t, "clusters/.*(secret|credential|secrets/).*")
	base := landed(t, cfg)
	fake := seed(t, base)
	plan, err := Build(t.Context(), fake, dir(), replacingWrite(), nil, ReplaceSecrets(encFile))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := actions(plan), map[string]Action{plainFile: Unchanged, encFile: Update, dirKustomization: Unchanged}; !maps.Equal(got, want) {
		t.Fatalf("actions = %v, want %v", got, want)
	}
	for _, f := range plan.Files {
		if f.Content != nil && bytes.Contains(f.Content, []byte(replacedKey)) {
			t.Errorf("%s carries the plaintext in the plan", f.Path)
		}
	}
	// The Fake lands the replacement like any other change.
	prs, err := forge.Open(t.Context(), fake, forge.Request{Branch: "replace-qwen", Title: "Replace qwen's key"}, []forge.Change{plan.Change()})
	if err != nil || len(prs) != 1 {
		t.Fatalf("Open = %v, %v", prs, err)
	}
	commits := fake.Commits(repo, "replace-qwen")
	if len(commits) != 1 {
		t.Fatalf("commits = %d, want 1", len(commits))
	}
	for p, c := range commits[0].Files {
		if bytes.Contains(c, []byte(replacedKey)) {
			t.Errorf("%s carries the plaintext in the commit", p)
		}
	}
	got := commits[0].Files[encFile]
	if !bytes.Contains(got, []byte("sops:")) || bytes.Equal(got, base[encFile]) {
		t.Errorf("secret file not replaced with new encrypted content:\n%s", got)
	}
	if plain := decrypt(t, got, identity); !bytes.Contains(plain, []byte("OPENAI_API_KEY: "+replacedKey)) {
		t.Errorf("the replaced file does not decrypt to the new value:\n%s", plain)
	}
	if !bytes.Equal(commits[0].Files[plainFile], base[plainFile]) {
		t.Error("the plain file changed")
	}
}

func TestBuildWithoutReplaceLeavesAnExistingSecret(t *testing.T) {
	base := landed(t, sopsYAML(t))
	plan, err := Build(t.Context(), seed(t, base), dir(), replacingWrite(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Changed() {
		t.Fatalf("a write without ReplaceSecrets changes %v", plan.Change().Files)
	}
	if got := actions(plan)[encFile]; got != Unchanged {
		t.Errorf("%s: %s, want unchanged", encFile, got)
	}
}

func TestBuildReplaceRefusesASecretWithoutARule(t *testing.T) {
	base := landed(t, sopsYAML(t))
	base[SOPSConfigFile] = sopsYAMLFor(t, "other/.*")
	_, err := Build(t.Context(), seed(t, base), dir(), replacingWrite(), nil, ReplaceSecrets(encFile))
	var se *SecretError
	if !errors.As(err, &se) || len(se.Paths) != 1 || se.Paths[0] != encFile {
		t.Fatalf("err = %v, want a SecretError naming %s", err, encFile)
	}
	if !strings.Contains(se.Reason, sopsenc.ErrNoRule.Error()) || strings.Contains(err.Error(), replacedKey) {
		t.Errorf("reason = %q, want the missing creation rule named and no plaintext", se.Reason)
	}
}

func TestBuildReplaceRefusesAPathNotWritten(t *testing.T) {
	base := landed(t, sopsYAML(t))
	if _, err := Build(t.Context(), seed(t, base), dir(), map[string][]byte{plainFile: write()[plainFile]}, nil, ReplaceSecrets(encFile)); err == nil {
		t.Error("a replaced path that is not written accepted")
	}
}

func TestBuildReplaceRefusesAPlainFile(t *testing.T) {
	base := landed(t, sopsYAML(t))
	if _, err := Build(t.Context(), seed(t, base), dir(), replacingWrite(), nil, ReplaceSecrets(plainFile)); err == nil {
		t.Error("a replaced path that is not a secret file accepted")
	}
}

func TestBuildRefusesAnotherObjectAtASecretPath(t *testing.T) {
	// #nosec G101 -- A file path whose name holds "secret", not a credential.
	externalSecret := "clusters/org-acme/model-manager/db-externalsecret.yaml"
	for name, written := range map[string]map[string][]byte{
		"a ConfigMap at a secret file":         {encFile: []byte("apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: qwen\ndata:\n  a: b\n")},
		"an object whose name makes it secret": {externalSecret: []byte("apiVersion: external-secrets.io/v1\nkind: ExternalSecret\nmetadata:\n  name: db\nspec:\n  data: []\n")},
		"a Secret beside another object":       {encFile: []byte("apiVersion: v1\nkind: Secret\nmetadata:\n  name: qwen\n---\nkind: ConfigMap\nmetadata:\n  name: qwen\n")},
		"a Secret of another API version":      {encFile: []byte("apiVersion: v2\nkind: Secret\nmetadata:\n  name: qwen\n")},
		"no object":                            {encFile: []byte("stringData:\n  token: t0p\n")},
	} {
		t.Run(name, func(t *testing.T) {
			fake := seed(t, map[string][]byte{SOPSConfigFile: sopsYAML(t), parentPath: []byte(parentKustomization)})
			_, err := Build(t.Context(), fake, dir(), written, nil)
			if !errors.Is(err, ErrNotSecret) {
				t.Fatalf("err = %v, want ErrNotSecret", err)
			}
		})
	}
}

func TestBuildAtRevisionReadsThatCommitAndPinsTheChange(t *testing.T) {
	ctx := t.Context()
	fake := seed(t, map[string][]byte{
		parentPath:       []byte("resources:\n  - model-manager\n"),
		dirKustomization: []byte("resources:\n  - other.yaml\n"),
	})
	planned, err := fake.Head(ctx, repo, mainBranch)
	if err != nil {
		t.Fatal(err)
	}
	if err := fake.Commit(ctx, repo, mainBranch, "merged meanwhile", map[string][]byte{dirKustomization: []byte("resources:\n  - other.yaml\n  - merged.yaml\n")}); err != nil {
		t.Fatal(err)
	}
	qwen := map[string][]byte{plainFile: write()[plainFile]}

	plan, err := Build(ctx, fake, dir(), qwen, nil, AtRevision(planned))
	if err != nil {
		t.Fatal(err)
	}
	change := plan.Change()
	if change.BaseSHA != planned {
		t.Errorf("BaseSHA = %q, want the planned commit %q", change.BaseSHA, planned)
	}
	res, err := Resources(change.Files[dirKustomization])
	if err != nil || strings.Join(res, ",") != "other.yaml,qwen.yaml" {
		t.Errorf("directory resources = %v, %v: want them read at the planned commit", res, err)
	}

	plan, err = Build(ctx, fake, dir(), qwen, nil)
	if err != nil {
		t.Fatal(err)
	}
	if base := plan.Change().BaseSHA; base != "" {
		t.Errorf("BaseSHA = %q without AtRevision, want empty", base)
	}
}
