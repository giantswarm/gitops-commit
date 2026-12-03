package layout

import (
	"bytes"
	"errors"
	"maps"
	"strings"
	"testing"

	"filippo.io/age"

	"github.com/giantswarm/gitops-commit/sopsenc"
)

const preEncryptedKey = "fake-pre-encrypted-key-not-a-secret"

// preEncrypted is qwen's Secret encrypted by another party for recipient,
// the way a credential service hands it to a manager.
func preEncrypted(t *testing.T, name string, recipients ...*age.HybridIdentity) []byte {
	t.Helper()
	keys := make([]string, len(recipients))
	for i, r := range recipients {
		keys[i] = r.Recipient().String()
	}
	out, err := sopsenc.EncryptSecret(sopsenc.Secret{Name: name, Namespace: "org-acme", Data: map[string][]byte{"OPENAI_API_KEY": []byte(preEncryptedKey)}}, keys)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func encryptedWrite(file []byte) map[string][]byte {
	return map[string][]byte{plainFile: write()[plainFile], encFile: file}
}

func TestBuildEncryptedLandsTheFileAsGiven(t *testing.T) {
	cfg, identity := sopsYAMLWithIdentity(t, "clusters/.*(secret|credential|secrets/).*")
	file := preEncrypted(t, "qwen", identity)
	fake := seed(t, map[string][]byte{SOPSConfigFile: cfg, parentPath: []byte(parentKustomization)})

	plan, err := Build(t.Context(), fake, dir(), encryptedWrite(file), nil, Encrypted(encFile))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]Action{plainFile: Add, encFile: Add, dirKustomization: Add, parentPath: Update}
	if got := actions(plan); !maps.Equal(got, want) {
		t.Fatalf("actions = %v, want %v", got, want)
	}
	if got := plan.Change().Files[encFile]; !bytes.Equal(got, file) {
		t.Fatalf("the encrypted file was changed on its way into the plan:\n%s", got)
	}
	if plain := decrypt(t, plan.Change().Files[encFile], identity); !bytes.Contains(plain, []byte("OPENAI_API_KEY:")) {
		t.Fatalf("the landed file does not decrypt with the repository's key:\n%s", plain)
	}
}

func TestBuildEncryptedReplacesOnlyWhenAsked(t *testing.T) {
	cfg, identity := sopsYAMLWithIdentity(t, "clusters/.*(secret|credential|secrets/).*")
	base := landed(t, cfg)
	file := preEncrypted(t, "qwen", identity)

	kept, err := Build(t.Context(), seed(t, base), dir(), encryptedWrite(file), nil, Encrypted(encFile))
	if err != nil {
		t.Fatal(err)
	}
	if got := actions(kept)[encFile]; got != Unchanged {
		t.Fatalf("without ReplaceSecrets %s is %s, want unchanged", encFile, got)
	}

	replaced, err := Build(t.Context(), seed(t, base), dir(), encryptedWrite(file), nil, Encrypted(encFile), ReplaceSecrets(encFile))
	if err != nil {
		t.Fatal(err)
	}
	if got := actions(replaced)[encFile]; got != Update || !bytes.Equal(replaced.Change().Files[encFile], file) {
		t.Fatalf("with ReplaceSecrets %s is %s, want the given file as an update", encFile, got)
	}
}

func TestBuildEncryptedRefuses(t *testing.T) {
	cfg, identity := sopsYAMLWithIdentity(t, "clusters/.*(secret|credential|secrets/).*")
	stranger, err := age.GenerateHybridIdentity()
	if err != nil {
		t.Fatal(err)
	}
	plain := []byte("apiVersion: v1\nkind: Secret\nmetadata:\n  name: qwen\n  namespace: org-acme\nstringData:\n  OPENAI_API_KEY: " + preEncryptedKey + "\n")
	for name, tc := range map[string]struct {
		base  map[string][]byte
		write map[string][]byte
		opt   Option
		want  error
	}{
		"plaintext":                         {write: encryptedWrite(plain), want: sopsenc.ErrNotEncrypted},
		"a recipient outside the rule":      {write: encryptedWrite(preEncrypted(t, "qwen", identity, stranger)), want: ErrEncryptedFile},
		"only another recipient":            {write: encryptedWrite(preEncrypted(t, "qwen", stranger)), want: ErrEncryptedFile},
		"a Secret named for another file":   {write: encryptedWrite(preEncrypted(t, "llama", identity)), want: ErrEncryptedFile},
		"a path that is not a secret file":  {write: map[string][]byte{plainFile: preEncrypted(t, "qwen", identity)}, opt: Encrypted(plainFile)},
		"a path that is not written":        {write: map[string][]byte{plainFile: write()[plainFile]}},
		"a repository without a .sops.yaml": {base: map[string][]byte{parentPath: []byte(parentKustomization)}, write: encryptedWrite(preEncrypted(t, "qwen", identity))},
	} {
		t.Run(name, func(t *testing.T) {
			base := tc.base
			if base == nil {
				base = map[string][]byte{SOPSConfigFile: cfg, parentPath: []byte(parentKustomization)}
			}
			opt := tc.opt
			if opt == nil {
				opt = Encrypted(encFile)
			}
			plan, err := Build(t.Context(), seed(t, base), dir(), tc.write, nil, opt)
			if err == nil || (tc.want != nil && !errors.Is(err, tc.want)) {
				t.Fatalf("Build = %v, want %v", err, tc.want)
			}
			if plan != nil {
				t.Fatal("a refused write returned a plan")
			}
			if strings.Contains(err.Error(), preEncryptedKey) {
				t.Fatalf("the refusal repeats the value: %v", err)
			}
		})
	}
}
