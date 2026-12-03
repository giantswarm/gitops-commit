package sopsenc

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"

	"gopkg.in/yaml.v3"
)

const (
	// encryptedFields is what EncryptSecret encrypts: Flux's
	// kustomize-controller needs apiVersion, kind and metadata in plaintext.
	encryptedFields = "^(data|stringData)$"
	kindSecret      = "Secret"
	apiVersionV1    = "v1"
)

// ErrInvalidSecret is returned for a Secret EncryptSecret cannot render and
// for a file InspectSecret cannot read as one named v1 Secret.
var ErrInvalidSecret = errors.New("invalid Secret")

// Secret is a v1 Secret to encrypt for given recipients. Its labels and
// annotations stay plaintext in the encrypted file.
type Secret struct {
	Name        string
	Namespace   string
	Labels      map[string]string
	Annotations map[string]string
	Data        map[string][]byte
}

type secretManifest struct {
	APIVersion string            `yaml:"apiVersion"`
	Kind       string            `yaml:"kind"`
	Metadata   secretMetadata    `yaml:"metadata"`
	Type       string            `yaml:"type"`
	Data       map[string]string `yaml:"data"`
}

type secretMetadata struct {
	Name        string            `yaml:"name"`
	Namespace   string            `yaml:"namespace"`
	Labels      map[string]string `yaml:"labels,omitempty"`
	Annotations map[string]string `yaml:"annotations,omitempty"`
}

// EncryptSecret renders secret as an Opaque v1 Secret and encrypts its data
// for the age recipients, for a caller that holds the value but not the
// repository: the recipients are those of the creation rule that covers the
// file's path in the repository. Only data is encrypted; apiVersion, kind and
// metadata stay plaintext, as Flux requires.
func EncryptSecret(secret Secret, recipients []string) ([]byte, error) {
	if len(recipients) == 0 {
		return nil, ErrNoRecipients
	}
	if secret.Name == "" || secret.Namespace == "" || len(secret.Data) == 0 {
		return nil, fmt.Errorf("%w: a Secret needs a name, a namespace and data", ErrInvalidSecret)
	}
	data := make(map[string]string, len(secret.Data))
	for key, value := range secret.Data {
		data[key] = base64.StdEncoding.EncodeToString(value)
	}
	plain, err := yaml.Marshal(secretManifest{
		APIVersion: apiVersionV1,
		Kind:       kindSecret,
		Metadata:   secretMetadata{Name: secret.Name, Namespace: secret.Namespace, Labels: secret.Labels, Annotations: secret.Annotations},
		Type:       "Opaque",
		Data:       data,
	})
	if err != nil {
		return nil, fmt.Errorf("rendering Secret: %w", err)
	}
	return encrypt(plain, Rule{Recipients: recipients, EncryptedRegex: encryptedFields})
}

// ErrNotEncrypted is returned for a Secret that carries a value in plaintext,
// or no SOPS metadata with an age recipient.
var ErrNotEncrypted = errors.New("secret file holds a value that is not encrypted")

// EncryptedSecret is what an encrypted v1 Secret shows without decryption.
type EncryptedSecret struct {
	Name      string
	Namespace string
	// Keys are the data and stringData keys, sorted.
	Keys []string
	// Recipients are the age recipients the data key is encrypted for.
	Recipients []string
}

// InspectSecret reads one SOPS-encrypted v1 Secret. Every data and stringData
// value must be encrypted and the file must name at least one age recipient;
// it never decrypts.
func InspectSecret(raw []byte) (EncryptedSecret, error) {
	decoder := yaml.NewDecoder(bytes.NewReader(raw))
	var doc inspectedSecret
	if err := decoder.Decode(&doc); err != nil {
		return EncryptedSecret{}, fmt.Errorf("%w: not a YAML document", ErrInvalidSecret)
	}
	if decoder.Decode(new(any)) != io.EOF {
		return EncryptedSecret{}, fmt.Errorf("%w: more than one document", ErrInvalidSecret)
	}
	if doc.APIVersion != apiVersionV1 || doc.Kind != kindSecret || doc.Metadata.Name == "" {
		return EncryptedSecret{}, fmt.Errorf("%w: not a named v1 Secret", ErrInvalidSecret)
	}
	keys, err := secretKeys(doc)
	if err != nil {
		return EncryptedSecret{}, err
	}
	found := EncryptedSecret{Name: doc.Metadata.Name, Namespace: doc.Metadata.Namespace, Keys: keys}
	if doc.SOPS == nil || !encryptedValue.MatchString(doc.SOPS.MAC) {
		return EncryptedSecret{}, fmt.Errorf("%w: no SOPS metadata", ErrNotEncrypted)
	}
	for _, key := range doc.SOPS.Age {
		if key.Recipient == "" || key.Enc == "" {
			return EncryptedSecret{}, fmt.Errorf("%w: an age entry without recipient or data key", ErrNotEncrypted)
		}
		found.Recipients = append(found.Recipients, key.Recipient)
	}
	if len(found.Recipients) == 0 {
		return EncryptedSecret{}, fmt.Errorf("%w: no age recipient", ErrNotEncrypted)
	}
	return found, nil
}

// secretKeys returns the document's data and stringData keys, sorted, and
// refuses any value that is not encrypted.
func secretKeys(doc inspectedSecret) ([]string, error) {
	var keys []string
	for _, values := range []map[string]any{doc.Data, doc.StringData} {
		for key, value := range values {
			text, ok := value.(string)
			if !ok || !encryptedValue.MatchString(text) {
				return nil, fmt.Errorf("%w: %s", ErrNotEncrypted, key)
			}
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	return keys, nil
}

// encryptedValue is a value SOPS encrypted with AES-GCM.
var encryptedValue = regexp.MustCompile(`^ENC\[AES256_GCM,data:[A-Za-z0-9+/=]*,iv:[A-Za-z0-9+/=]+,tag:[A-Za-z0-9+/=]+,type:[a-z]+\]$`)

type inspectedSecret struct {
	APIVersion string         `yaml:"apiVersion"`
	Kind       string         `yaml:"kind"`
	Metadata   secretMetadata `yaml:"metadata"`
	Data       map[string]any `yaml:"data"`
	StringData map[string]any `yaml:"stringData"`
	SOPS       *struct {
		MAC string `yaml:"mac"`
		Age []struct {
			Recipient string `yaml:"recipient"`
			Enc       string `yaml:"enc"`
		} `yaml:"age"`
	} `yaml:"sops"`
}

// Recipients are the age recipients of the creation rule that covers the
// repository-relative path, ErrNoRule when none does.
func (e *Encryptor) Recipients(path string) ([]string, error) {
	rule, err := e.config.Rule(path)
	if err != nil {
		return nil, err
	}
	return slices.Clone(rule.Recipients), nil
}

// refuseClearSecrets refuses an encrypted file in which a v1 Secret document
// carries a data or stringData value in plaintext; other documents follow
// their creation rule as written.
func refuseClearSecrets(encrypted []byte) error {
	decoder := yaml.NewDecoder(bytes.NewReader(encrypted))
	for {
		var doc inspectedSecret
		err := decoder.Decode(&doc)
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return fmt.Errorf("reading the encrypted file: %w", err)
		}
		if doc.APIVersion != apiVersionV1 || doc.Kind != kindSecret {
			continue
		}
		if _, err := secretKeys(doc); err != nil {
			return err
		}
	}
}
