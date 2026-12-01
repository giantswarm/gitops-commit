package layout

import (
	"errors"
	"strings"
	"testing"
)

func TestBuildRefusesUnversionedSecretsBeforeEncryption(t *testing.T) {
	for name, prefix := range map[string]string{
		"missing version": "",
		"empty version":   "apiVersion: \"\"\n",
	} {
		t.Run(name, func(t *testing.T) {
			configuration := strings.ReplaceAll(string(sopsYAML(t)), "^(data|stringData)$", "^unrelated$")
			reader := seed(t, map[string][]byte{SOPSConfigFile: []byte(configuration)})
			content := []byte(prefix + "kind: Secret\nmetadata:\n  name: qwen\ndata:\n  token: c3ludGhldGlj\n")
			plan, err := Build(t.Context(), reader, dir(), map[string][]byte{encFile: content}, nil)
			if !errors.Is(err, ErrNotSecret) {
				t.Fatalf("Build returned a plan with unversioned credential data: plan=%v, error=%v", plan != nil, err)
			}
			if plan != nil {
				t.Fatal("Build returned a plan for an invalid Secret")
			}
		})
	}
}
