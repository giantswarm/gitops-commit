package flux

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/giantswarm/gitops-commit/provenance"
)

const (
	testNamespace = "flux-system"
	testCMCRepo   = "example-org/example-management-clusters"
	mainBranch    = "main"
	configName    = "config"
	taggedName    = "tagged"
	pathX         = "./x"
	mc1Dir        = "management-clusters/mc1"
)

func fixtureObjects() Objects {
	return Objects{
		Kustomizations: []Kustomization{
			{Name: "flux", Namespace: testNamespace, SourceRef: SourceRef{Kind: KindGitRepository, Name: "management-clusters"}, Path: "./management-clusters/mc1"},
			{Name: configName, Namespace: testNamespace, SourceRef: SourceRef{Kind: KindGitRepository, Name: configName, Namespace: "other"}, Path: "./"},
			{Name: "oci", Namespace: testNamespace, SourceRef: SourceRef{Kind: "OCIRepository", Name: "charts"}, Path: pathX},
			{Name: taggedName, Namespace: testNamespace, SourceRef: SourceRef{Kind: KindGitRepository, Name: taggedName}, Path: pathX},
			{Name: "orphan", Namespace: testNamespace, SourceRef: SourceRef{Kind: KindGitRepository, Name: "missing"}, Path: pathX},
		},
		GitRepositories: []GitRepository{
			{Name: "management-clusters", Namespace: testNamespace, URL: "ssh://git@github.com/" + testCMCRepo + ".git", Branch: mainBranch},
			{Name: configName, Namespace: "other", URL: "https://github.com/example-org/example-config", Branch: "mc1-config"},
			{Name: taggedName, Namespace: testNamespace, URL: "https://github.com/example-org/tagged.git"},
		},
	}
}

func TestResolveFollowsKustomizationToGitRepository(t *testing.T) {
	loc, err := fixtureObjects().Resolve(testNamespace, "flux")
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	want := provenance.Location{Repository: provenance.Repository{Owner: "example-org", Name: "example-management-clusters"}, Branch: mainBranch, Directory: mc1Dir}
	if loc != want {
		t.Fatalf("Resolve = %+v, want %+v", loc, want)
	}
	if got := loc.Repository.String(); got != testCMCRepo {
		t.Fatalf("Repository.String() = %q, want %q", got, testCMCRepo)
	}
	p, err := loc.Path("apps/dex/secret.yaml")
	if err != nil {
		t.Fatalf("Path: %v", err)
	}
	if want := "management-clusters/mc1/apps/dex/secret.yaml"; p != want {
		t.Fatalf("Path = %q, want %q", p, want)
	}
}

func TestResolveCrossNamespaceSourceAtRepositoryRoot(t *testing.T) {
	loc, err := fixtureObjects().Resolve(testNamespace, configName)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if loc.Directory != "" || loc.Branch != "mc1-config" || loc.Repository.Name != "example-config" {
		t.Fatalf("Resolve = %+v", loc)
	}
	p, err := loc.Path("installations/mc1/secret.yaml")
	if err != nil || p != "installations/mc1/secret.yaml" {
		t.Fatalf("Path = %q, %v", p, err)
	}
}

func TestResolveErrors(t *testing.T) {
	flux := fixtureObjects()
	cases := map[string]struct {
		name string
		want error
	}{
		"unknown kustomization": {name: "nope", want: ErrNotFound},
		"non-git source":        {name: "oci", want: ErrNotGit},
		"missing repository":    {name: "orphan", want: ErrNotFound},
		"no branch":             {name: taggedName, want: provenance.ErrNoBranch},
	}
	for label, tc := range cases {
		t.Run(label, func(t *testing.T) {
			_, err := flux.Resolve(testNamespace, tc.name)
			if !errors.Is(err, tc.want) {
				t.Fatalf("Resolve(%s) error = %v, want %v", tc.name, err, tc.want)
			}
		})
	}
}

// The managers show Resolve's error to callers who may not read the
// GitRepository: it names the host without the credential in the URL.
func TestResolveErrorLeavesOutURLCredential(t *testing.T) {
	flux := Objects{
		Kustomizations:  []Kustomization{{Name: configName, Namespace: testNamespace, SourceRef: SourceRef{Kind: KindGitRepository, Name: configName}, Path: pathX}},
		GitRepositories: []GitRepository{{Name: configName, Namespace: testNamespace, URL: "https://s3cr3t-token@git.example.com/team/config.git", Branch: mainBranch}},
	}
	_, err := flux.Resolve(testNamespace, configName)
	if !errors.Is(err, provenance.ErrNotGitHub) {
		t.Fatalf("Resolve error = %v, want ErrNotGitHub", err)
	}
	if msg := err.Error(); strings.Contains(msg, "s3cr3t") || !strings.Contains(msg, "git.example.com") {
		t.Fatalf("Resolve error = %q, want the host and no credential", msg)
	}
}

func TestAddDecodedObjects(t *testing.T) {
	objects := []string{
		`{"apiVersion":"kustomize.toolkit.fluxcd.io/v1","kind":"Kustomization","metadata":{"name":"flux","namespace":"flux-system"},"spec":{"path":"./management-clusters/mc1","sourceRef":{"kind":"GitRepository","name":"management-clusters"},"serviceAccountName":"automation","interval":"1m","timeout":"2m","prune":true,"decryption":{"provider":"sops","secretRef":{"name":"sops-keys"}}}}`,
		`{"apiVersion":"source.toolkit.fluxcd.io/v1","kind":"GitRepository","metadata":{"name":"management-clusters","namespace":"flux-system"},"spec":{"url":"https://github.com/example-org/example-management-clusters","ref":{"branch":"main"}}}`,
	}
	var flux Objects
	for _, raw := range objects {
		var obj map[string]any
		if err := json.Unmarshal([]byte(raw), &obj); err != nil {
			t.Fatal(err)
		}
		if err := flux.Add(obj); err != nil {
			t.Fatalf("Add: %v", err)
		}
	}
	loc, err := flux.Resolve(testNamespace, "flux")
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if loc.Repository.String() != testCMCRepo || loc.Directory != mc1Dir || loc.Branch != mainBranch {
		t.Fatalf("Resolve = %+v", loc)
	}
	ks, ok := flux.FindKustomization(testNamespace, "flux")
	if !ok || ks.ServiceAccountName != "automation" || ks.Interval != "1m" || ks.Timeout != "2m" || !ks.Prune ||
		ks.Decryption == nil || *ks.Decryption != (Decryption{Provider: "sops", SecretRef: "sops-keys"}) {
		t.Fatalf("FindKustomization = %+v, %v", ks, ok)
	}
	if _, ok := flux.FindKustomization(testNamespace, "missing"); ok {
		t.Fatal("FindKustomization(missing): want false")
	}

	var other map[string]any
	if err := json.Unmarshal([]byte(`{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"x","namespace":"y"}}`), &other); err != nil {
		t.Fatal(err)
	}
	if err := flux.Add(other); !errors.Is(err, ErrUnknownObject) {
		t.Fatalf("Add(ConfigMap) error = %v, want ErrUnknownObject", err)
	}
	if err := flux.Add(map[string]any{"apiVersion": "source.toolkit.fluxcd.io/v1", "kind": KindGitRepository}); err == nil {
		t.Fatal("Add without metadata: want error")
	}
}
