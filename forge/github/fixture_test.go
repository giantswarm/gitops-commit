package github

import (
	"testing"

	"github.com/giantswarm/gitops-commit/forge"
	"github.com/giantswarm/gitops-commit/forge/forgetest"
	"github.com/giantswarm/gitops-commit/provenance"
)

var (
	repoA = forge.Repository{Owner: "acme", Name: "management-clusters"}
	repoB = forge.Repository{Owner: "acme", Name: "shared-configs"}
)

const (
	mainBranch        = "main"
	kustomizationPath = "a/kustomization.yaml"
	poolPath          = "a/pool.yaml"
	shaKey            = "sha"
	headSHA           = "head"
	refKey            = "ref"
	repoKey           = "repo"
	stateKey          = "state"
	generatedContent  = "gen-3f9a1c7e-not-for-logs"
	actionID          = "action 0f6b2d; approved in the team review"
)

func fixture(t *testing.T) (*forgetest.Remote, forge.Request, []forge.Change) {
	t.Helper()
	f := forgetest.NewRemote()
	f.AddBranch(repoA, mainBranch, map[string][]byte{readme: []byte("hello")})
	f.AddBranch(repoB, mainBranch, nil)
	locA1 := location(t, repoA, mainBranch, "management-clusters/example/dex")
	locA2 := location(t, repoA, mainBranch, "management-clusters/example/portal")
	locB := location(t, repoB, mainBranch, "")
	changes := []forge.Change{
		{Location: locA1, Files: map[string][]byte{path(t, locA1, "kustomization.yaml"): []byte("resources: [a]"), path(t, locA1, "secret.enc.yaml"): []byte(generatedContent)}},
		{Location: locA2, Files: map[string][]byte{path(t, locA2, "values.yaml"): []byte("portal: on")}},
		{Location: locB, Files: map[string][]byte{path(t, locB, "clients.yaml"): []byte("client: portal")}},
	}
	return f, forge.Request{Branch: "capability/dex-0f6b2d", Title: "Enable Dex on example", Body: actionID}, changes
}

func location(t *testing.T, repo forge.Repository, branch, dir string) provenance.Location {
	t.Helper()
	loc, err := provenance.Explicit(repo.String(), branch, dir)
	if err != nil {
		t.Fatal(err)
	}
	return loc
}

func path(t *testing.T, loc provenance.Location, name string) string {
	t.Helper()
	p, err := loc.Path(name)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

const (
	readme        = "README.md"
	oneFile       = "a.yaml"
	oldFile       = "old.yaml"
	bothFile      = "both.yaml"
	sopsConfig    = ".sops.yaml"
	featureBranch = "feature"
	laterFile     = "later.yaml"
	laterContent  = "later"
)
