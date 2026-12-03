package sopsenc

import (
	"encoding/base64"
	"errors"
	"strings"
	"testing"

	yamlv3 "gopkg.in/yaml.v3"
)

const (
	fixtureSecretName = "tenant-credential-claude-anthropic" // #nosec G101 -- a Secret name, not a value
	fixtureNamespace  = "org-acme"
	fixtureOperation  = "0123abcd"
)

func credential() Secret {
	return Secret{
		Name:        fixtureSecretName,
		Namespace:   fixtureNamespace,
		Labels:      map[string]string{"credential.giantswarm.io/credential": "true"},
		Annotations: map[string]string{"credential.giantswarm.io/operation": fixtureOperation},
		Data:        map[string][]byte{"apiKey": []byte("sk-not-a-real-key"), "region": []byte("eu")},
	}
}

// manifest is a decrypted file read back as a generic document.
func manifest(t *testing.T, doc []byte) map[string]any {
	t.Helper()
	var parsed map[string]any
	if err := yamlv3.Unmarshal(doc, &parsed); err != nil {
		t.Fatalf("not a YAML document: %v\n%s", err, doc)
	}
	return parsed
}

func TestEncryptSecretDecryptsToTheSecretWithPlainMetadata(t *testing.T) {
	fx := newFixture(t)

	out, err := EncryptSecret(credential(), []string{fx.identity.Recipient().String()})
	if err != nil {
		t.Fatalf("EncryptSecret: %v", err)
	}

	text := string(out)
	for _, clear := range []string{"sk-not-a-real-key", base64.StdEncoding.EncodeToString([]byte("sk-not-a-real-key"))} {
		if strings.Contains(text, clear) {
			t.Fatalf("encrypted file carries the value in clear text:\n%s", out)
		}
	}
	encrypted := manifest(t, out)
	metadata, _ := encrypted["metadata"].(map[string]any)
	if encrypted["apiVersion"] != "v1" || encrypted["kind"] != "Secret" || encrypted["type"] != "Opaque" || metadata["name"] != fixtureSecretName || metadata["namespace"] != fixtureNamespace {
		t.Fatalf("apiVersion, kind, type and metadata must stay plain for Flux:\n%s", out)
	}
	labels, _ := metadata["labels"].(map[string]any)
	plainAnnotations, _ := metadata["annotations"].(map[string]any)
	if labels["credential.giantswarm.io/credential"] != "true" || len(labels) != 1 || plainAnnotations["credential.giantswarm.io/operation"] != fixtureOperation {
		t.Fatalf("labels and annotations must stay plain for the reviewer: labels %v, annotations %v\n%s", labels, plainAnnotations, out)
	}

	plain := manifest(t, decrypt(t, out, fx.identity))
	data, _ := plain["data"].(map[string]any)
	if data["apiKey"] != base64.StdEncoding.EncodeToString([]byte("sk-not-a-real-key")) || data["region"] != base64.StdEncoding.EncodeToString([]byte("eu")) || len(data) != 2 {
		t.Fatalf("decrypted data = %v", data)
	}
	annotations, _ := plain["metadata"].(map[string]any)["annotations"].(map[string]any)
	if annotations["credential.giantswarm.io/operation"] != fixtureOperation {
		t.Fatalf("annotations = %v", annotations)
	}
}

func TestInspectSecretReadsTheIdentityWithoutDecrypting(t *testing.T) {
	fx := newFixture(t)
	recipients := []string{fx.other.Recipient().String(), fx.identity.Recipient().String()}
	out, err := EncryptSecret(credential(), recipients)
	if err != nil {
		t.Fatalf("EncryptSecret: %v", err)
	}

	got, err := InspectSecret(out)
	if err != nil {
		t.Fatalf("InspectSecret: %v", err)
	}
	if got.Name != fixtureSecretName || got.Namespace != fixtureNamespace {
		t.Fatalf("identity = %s/%s", got.Namespace, got.Name)
	}
	if strings.Join(got.Keys, ",") != "apiKey,region" {
		t.Fatalf("keys = %v, want apiKey,region", got.Keys)
	}
	if len(got.Recipients) != 2 || !slicesEqualAsSets(got.Recipients, recipients) {
		t.Fatalf("recipients = %v, want %v", got.Recipients, recipients)
	}
}

func slicesEqualAsSets(a, b []string) bool {
	seen := map[string]int{}
	for _, v := range a {
		seen[v]++
	}
	for _, v := range b {
		seen[v]--
	}
	for _, n := range seen {
		if n != 0 {
			return false
		}
	}
	return true
}

func TestInspectSecretRefuses(t *testing.T) {
	fx := newFixture(t)
	out, err := EncryptSecret(credential(), []string{fx.identity.Recipient().String()})
	if err != nil {
		t.Fatalf("EncryptSecret: %v", err)
	}
	encrypted := string(out)
	plaintextManifest := "apiVersion: v1\nkind: Secret\nmetadata:\n  name: a\n  namespace: b\ndata:\n  region: ZXU=\n"

	for name, tc := range map[string]struct {
		raw  string
		want error
	}{
		"a plaintext Secret":       {plaintextManifest, ErrNotEncrypted},
		"one clear data value":     {strings.Replace(encrypted, "\ndata:\n", "\ndata:\n    leaked: c2VjcmV0\n", 1), ErrNotEncrypted},
		"a clear stringData value": {strings.Replace(encrypted, "\ndata:\n", "\nstringData:\n    leaked: secret\ndata:\n", 1), ErrNotEncrypted},
		"no sops metadata":         {encrypted[:strings.Index(encrypted, "sops:")], ErrNotEncrypted},
		"another kind":             {strings.Replace(encrypted, "kind: Secret", "kind: ConfigMap", 1), ErrInvalidSecret},
		"two documents":            {encrypted + "---\n" + encrypted, ErrInvalidSecret},
		"no age recipient":         {strings.Replace(encrypted, "recipient: "+fx.identity.Recipient().String(), "recipient: \"\"", 1), ErrNotEncrypted},
		"not YAML":                 {"{", ErrInvalidSecret},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := InspectSecret([]byte(tc.raw)); !errors.Is(err, tc.want) {
				t.Fatalf("InspectSecret = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestEncryptSecretRefuses(t *testing.T) {
	fx := newFixture(t)
	recipient := []string{fx.identity.Recipient().String()}
	noData := credential()
	noData.Data = nil
	noName := credential()
	noName.Name = ""
	for name, tc := range map[string]struct {
		secret     Secret
		recipients []string
		want       error
	}{
		"no recipients": {credential(), nil, ErrNoRecipients},
		"no data":       {noData, recipient, ErrInvalidSecret},
		"no name":       {noName, recipient, ErrInvalidSecret},
		"a non-age key": {credential(), []string{"not-an-age-recipient"}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			out, err := EncryptSecret(tc.secret, tc.recipients)
			if err == nil || (tc.want != nil && !errors.Is(err, tc.want)) {
				t.Fatalf("EncryptSecret = %v, want %v", err, tc.want)
			}
			if out != nil {
				t.Fatalf("a refused Secret still returned a file:\n%s", out)
			}
		})
	}
}

// TestEncryptRefusesASecretItsRuleLeavesInPlaintext covers every caller of
// Encrypt: a creation rule whose encrypted_regex misses data would commit
// the Secret's values in clear text.
func TestEncryptRefusesASecretItsRuleLeavesInPlaintext(t *testing.T) {
	fx := newFixture(t)
	sopsYAML := []byte("creation_rules:\n  - age: " + fx.identity.Recipient().String() + "\n    path_regex: .*secret.*\n    encrypted_regex: ^spec$\n")
	encryptor, err := New(sopsYAML)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	out, err := encryptor.Encrypt([]File{{Path: consumerSecretPath, Content: secretYAML("mcp", "token", "clear-text")}}, nothingExists)
	if !errors.Is(err, ErrNotEncrypted) {
		t.Fatalf("Encrypt = %v, want ErrNotEncrypted", err)
	}
	if out != nil {
		t.Fatalf("a refused fileset still returned files: %v", out)
	}

	values := []byte("dex:\n  clientSecret: in-a-values-file\n")
	if _, err := encryptor.Encrypt([]File{{Path: dexSecretPath, Content: values}}, nothingExists); err != nil {
		t.Fatalf("a secret file that is not a Secret follows its rule as before: %v", err)
	}
}

func TestEncryptorRecipientsAreTheMatchingRules(t *testing.T) {
	fx := newFixture(t)
	got, err := fx.encryptor.Recipients(consumerSecretPath)
	if err != nil || strings.Join(got, ",") != fx.identity.Recipient().String() {
		t.Fatalf("Recipients(mc1) = %v, %v", got, err)
	}
	got, err = fx.encryptor.Recipients("management-clusters/other/apps/secret.yaml")
	if err != nil || strings.Join(got, ",") != fx.other.Recipient().String() {
		t.Fatalf("Recipients(other) = %v, %v", got, err)
	}
	if _, err := fx.encryptor.Recipients("elsewhere/secret.yaml"); !errors.Is(err, ErrNoRule) {
		t.Fatalf("Recipients(uncovered) = %v, want ErrNoRule", err)
	}
}

func TestEncryptSecretWithoutLabelsWritesNoLabelsKey(t *testing.T) {
	fx := newFixture(t)
	secret := credential()
	secret.Labels = nil

	out, err := EncryptSecret(secret, []string{fx.identity.Recipient().String()})
	if err != nil {
		t.Fatalf("EncryptSecret: %v", err)
	}
	metadata, _ := manifest(t, out)["metadata"].(map[string]any)
	if _, ok := metadata["labels"]; ok {
		t.Fatalf("a Secret without labels must not carry a labels key:\n%s", out)
	}
}
