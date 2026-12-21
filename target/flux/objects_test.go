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
	pathX         = "./x"
	mc1Dir        = "management-clusters/mc1"
)

func fixtureObjects() Objects {
	return Objects{
		Kustomizations: []Kustomization{
			{Name: "flux", Namespace: testNamespace, SourceRef: SourceRef{Kind: KindGitRepository, Name: "management-clusters"}, Path: "./management-clusters/mc1"},
			{Name: configName, Namespace: testNamespace, SourceRef: SourceRef{Kind: KindGitRepository, Name: configName, Namespace: "other"}, Path: "./"},
			{Name: "oci", Namespace: testNamespace, SourceRef: SourceRef{Kind: "OCIRepository", Name: "charts"}, Path: pathX},
			{Name: "orphan", Namespace: testNamespace, SourceRef: SourceRef{Kind: KindGitRepository, Name: "missing"}, Path: pathX},
		},
		GitRepositories: []GitRepository{
			{Name: "management-clusters", Namespace: testNamespace, URL: "ssh://git@github.com/" + testCMCRepo + ".git", Branch: mainBranch},
			{Name: configName, Namespace: "other", URL: "https://github.com/example-org/example-config", Branch: "mc1-config"},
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

// Resolve commits only to the branch Flux checks out, by Flux's precedence
// (commit, name, semver, tag, branch): a GitRepository that Flux checks out
// at anything else would take a merge that changes nothing Flux applies. Its
// refusal stays a provenance.ErrNoBranch, which callers read as a source
// that gives no commit target.
func TestResolveFollowsTheBranchFluxChecksOut(t *testing.T) {
	const pinned = "pinned"
	for _, tc := range []struct {
		name string
		// ref is the GitRepository's spec.ref, as JSON.
		ref        string
		wantBranch string
		wantErr    error
		// wantField is the spec.ref field the ErrNotBranch message names.
		wantField string
	}{
		{name: "a branch", ref: `{"branch":"main"}`, wantBranch: mainBranch},
		{name: "a name refs/heads/<branch> is that branch, over spec.ref.branch", ref: `{"branch":"other","name":"refs/heads/main"}`, wantBranch: mainBranch},
		{name: "a name refs/heads/<branch> takes precedence over a tag", ref: `{"name":"refs/heads/main","tag":"v1.0.0"}`, wantBranch: mainBranch},
		{name: "a commit with a branch", ref: `{"branch":"main","commit":"0123456789abcdef0123456789abcdef01234567"}`, wantErr: ErrNotBranch, wantField: "commit"},
		{name: "a commit takes precedence over a name refs/heads/<branch>", ref: `{"name":"refs/heads/main","commit":"0123456789abcdef0123456789abcdef01234567"}`, wantErr: ErrNotBranch, wantField: "commit"},
		{name: "a tag with a branch", ref: `{"branch":"main","tag":"v1.0.0"}`, wantErr: ErrNotBranch, wantField: "tag"},
		{name: "a semver range with a branch and a tag", ref: `{"branch":"main","tag":"v1.0.0","semver":">=1.0.0"}`, wantErr: ErrNotBranch, wantField: "semver"},
		{name: "a name refs/tags/v1 with a branch", ref: `{"branch":"main","name":"refs/tags/v1"}`, wantErr: ErrNotBranch, wantField: "name"},
		{name: "no ref", ref: `{}`, wantErr: provenance.ErrNoBranch},
	} {
		t.Run(tc.name, func(t *testing.T) {
			flux := Objects{Kustomizations: []Kustomization{{Name: pinned, Namespace: testNamespace, SourceRef: SourceRef{Kind: KindGitRepository, Name: pinned}, Path: pathX}}}
			var repo map[string]any
			raw := `{"apiVersion":"source.toolkit.fluxcd.io/v1","kind":"GitRepository","metadata":{"name":"pinned","namespace":"flux-system"},"spec":{"url":"https://github.com/example-org/pinned","ref":` + tc.ref + `}}`
			if err := json.Unmarshal([]byte(raw), &repo); err != nil {
				t.Fatal(err)
			}
			if err := flux.Add(repo); err != nil {
				t.Fatalf("Add: %v", err)
			}
			loc, err := flux.Resolve(testNamespace, pinned)
			if tc.wantErr == nil {
				if err != nil || loc.Branch != tc.wantBranch {
					t.Fatalf("Resolve = %+v, %v, want branch %s", loc, err, tc.wantBranch)
				}
				return
			}
			if !errors.Is(err, tc.wantErr) || !errors.Is(err, provenance.ErrNoBranch) {
				t.Fatalf("Resolve error = %v, want %v, a provenance.ErrNoBranch", err, tc.wantErr)
			}
			if tc.wantErr == provenance.ErrNoBranch && errors.Is(err, ErrNotBranch) {
				t.Fatalf("Resolve error = %v, want no ErrNotBranch for a spec.ref that sets nothing", err)
			}
			if msg := err.Error(); tc.wantField != "" && (!strings.Contains(msg, "spec.ref."+tc.wantField+" ") || !strings.Contains(msg, "flux-system/pinned")) {
				t.Fatalf("Resolve error = %q, want it to name gitrepository flux-system/pinned and spec.ref.%s", msg, tc.wantField)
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
		`{"apiVersion":"kustomize.toolkit.fluxcd.io/v1","kind":"Kustomization","metadata":{"name":"flux","namespace":"flux-system"},"spec":{"path":"./management-clusters/mc1","sourceRef":{"kind":"GitRepository","name":"management-clusters","namespace":"sources"},"serviceAccountName":"automation","interval":"1m","timeout":"2m","prune":true,"decryption":{"provider":"sops","secretRef":{"name":"sops-keys"},"serviceAccountName":"decryptor"}}}`,
		`{"apiVersion":"source.toolkit.fluxcd.io/v1beta2","kind":"GitRepository","metadata":{"name":"management-clusters","namespace":"sources"},"spec":{"url":"https://github.com/example-org/example-management-clusters","ref":{"branch":"main"}}}`,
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
		ks.Decryption == nil || *ks.Decryption != (Decryption{Provider: "sops", SecretRef: "sops-keys", ServiceAccountName: "decryptor"}) {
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
