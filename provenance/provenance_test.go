package provenance

import (
	"errors"
	"testing"
)

const (
	testNamespace = "flux-system"
	testCMCRepo   = "example-org/example-management-clusters"
	mainBranch    = "main"
	exampleOrg    = "example-org"
	exampleRepo   = "example-org/repo"
	configName    = "config"
	taggedName    = "tagged"
	pathX         = "./x"
	mc1Dir        = "management-clusters/mc1"
)

func TestPathRefusesEscapes(t *testing.T) {
	loc := Location{Directory: mc1Dir}
	for _, name := range []string{"", "/etc/passwd", "../other/secret.yaml", "..", "a/../../x"} {
		if _, err := loc.Path(name); !errors.Is(err, ErrInvalidPath) {
			t.Errorf("Path(%q) error = %v, want ErrInvalidPath", name, err)
		}
	}
	root := Location{}
	if _, err := root.Path("../x"); !errors.Is(err, ErrInvalidPath) {
		t.Errorf("root Path(../x) error = %v, want ErrInvalidPath", err)
	}
}

func TestExplicit(t *testing.T) {
	loc, err := Explicit("example-org/teleport-fleet", mainBranch, "./clusters/hub/")
	if err != nil {
		t.Fatalf("Explicit: %v", err)
	}
	want := Location{Repository: Repository{Owner: exampleOrg, Name: "teleport-fleet"}, Branch: mainBranch, Directory: "clusters/hub"}
	if loc != want {
		t.Fatalf("Explicit = %+v, want %+v", loc, want)
	}
	if loc, err := Explicit(exampleRepo, mainBranch, "."); err != nil || loc.Directory != "" {
		t.Fatalf("Explicit root = %+v, %v", loc, err)
	}
	for _, tc := range []struct {
		repo, branch, dir string
		want              error
	}{
		{"no-slash", mainBranch, "", ErrNotGitHub},
		{"a/b/c", mainBranch, "", ErrNotGitHub},
		{exampleRepo, "", "", ErrNoBranch},
		{exampleRepo, mainBranch, "/abs", ErrInvalidPath},
		{exampleRepo, mainBranch, "../up", ErrInvalidPath},
	} {
		if _, err := Explicit(tc.repo, tc.branch, tc.dir); !errors.Is(err, tc.want) {
			t.Errorf("Explicit(%q, %q, %q) error = %v, want %v", tc.repo, tc.branch, tc.dir, err, tc.want)
		}
	}
}

func TestParseRepositoryURL(t *testing.T) {
	want := Repository{Owner: exampleOrg, Name: "example-config"}
	for _, raw := range []string{
		"https://github.com/example-org/example-config",
		"https://github.com/example-org/example-config.git",
		"ssh://git@github.com/example-org/example-config.git",
		"git@github.com:example-org/example-config.git",
		"https://GitHub.com/example-org/example-config/",
		"ssh://git@ssh.github.com:443/example-org/example-config.git",
	} {
		got, err := ParseRepositoryURL(raw)
		if err != nil || got != want {
			t.Errorf("ParseRepositoryURL(%q) = %+v, %v", raw, got, err)
		}
	}
	for _, raw := range []string{
		"https://gitlab.com/example-org/example-config.git",
		"ssh://git@ssh.gitlab.com:443/example-org/example-config.git",
		"https://github.com/example-org",
		"https://github.com/example-org/repo/extra",
		"not-a-url",
		"ssh://git@github.com/",
	} {
		if _, err := ParseRepositoryURL(raw); !errors.Is(err, ErrNotGitHub) {
			t.Errorf("ParseRepositoryURL(%q) error = %v, want ErrNotGitHub", raw, err)
		}
	}
}
