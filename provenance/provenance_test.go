package provenance

import (
	"errors"
	"fmt"
	"strings"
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
		// scp-like: the host ends at the first ":", as git reads it.
		"evil.example:x@github.com:example-org/example-config.git",
		"git@git.example.com:mirror@github.com:example-org/example-config.git",
	} {
		if _, err := ParseRepositoryURL(raw); !errors.Is(err, ErrNotGitHub) {
			t.Errorf("ParseRepositoryURL(%q) error = %v, want ErrNotGitHub", raw, err)
		}
	}
}

// An "@" after the host reads the same as one that ends a userinfo: the error
// leaves the host out and says why.
func TestNotGitHubErrorSaysWhyTheHostIsLeftOut(t *testing.T) {
	const why = `: host not quoted, the text before the last "@" can be userinfo`
	for _, tc := range []struct{ raw, quoted string }{
		{"https://git.example.com/mirror@github.com/example-org/example-config.git", "https://github.com/example-org/example-config.git"},
		{"https://user@git.example.com/team/conf@v2.git", "https://v2.git"},
	} {
		_, err := ParseRepositoryURL(tc.raw)
		if want := fmt.Sprintf("%v: %q%s", ErrNotGitHub, tc.quoted, why); !errors.Is(err, ErrNotGitHub) || err.Error() != want {
			t.Errorf("ParseRepositoryURL(%q) error = %v, want %s", tc.raw, err, want)
		}
	}
}

// A repository URL can carry a credential in its userinfo. The managers show
// these errors to callers who may not read the GitRepository, and log them:
// no error quotes the userinfo, and each still names the host.
func TestErrorsLeaveOutUserinfo(t *testing.T) {
	const (
		secret      = "s3cr3t"
		exampleHost = "git.example.com"
	)
	parse := func(raw string) error {
		_, err := ParseRepositoryURL(raw)
		return err
	}
	explicit := func(repository, branch string) error {
		_, err := Explicit(repository, branch, "")
		return err
	}
	for _, tc := range []struct {
		name string
		err  error
		want error
		host string
	}{
		{"https user and password", parse("https://s3cr3t-user:s3cr3t-token@git.example.com/team/config.git"), ErrNotGitHub, exampleHost},
		{"https token as user", parse("https://s3cr3t-token@git.example.com/team/config.git"), ErrNotGitHub, exampleHost},
		{"ssh user", parse("ssh://s3cr3t-user@git.example.com:2222/team/config.git"), ErrNotGitHub, exampleHost},
		{"scp-like user", parse("s3cr3t-token@git.example.com:team/config.git"), ErrNotGitHub, exampleHost},
		{"scp-like user and password", parse("s3cr3t-user:s3cr3t-token@git.example.com:team/config.git"), ErrNotGitHub, exampleHost},
		{"GitHub URL without owner/name", parse("https://s3cr3t-token@github.com/example-org"), ErrNotGitHub, gitHubHost},
		{"scp-like without a colon", parse("s3cr3t-token@git.example.com/team/config"), ErrNotGitHub, exampleHost},
		{"URL that does not parse", parse("https://s3cr3t-user:s3cr3t-token@git.example.com/team/%zz.git"), ErrNotGitHub, exampleHost},
		{"userinfo that does not parse", parse("https://s3cr3t-user:s3cr3t/token@git.example.com/team/config.git"), ErrNotGitHub, exampleHost},
		// The parser ends the host at an unescaped "/", "?" or "#" in the
		// userinfo, and takes a part of the credential for the host.
		{"token with a slash", parse("https://s3cr3t/token@git.example.com/team/config.git"), ErrNotGitHub, exampleHost},
		{"token with a question mark", parse("https://s3cr3t?token@git.example.com/team/config.git"), ErrNotGitHub, exampleHost},
		{"token with a hash", parse("https://s3cr3t#token@git.example.com/team/config.git"), ErrNotGitHub, exampleHost},
		{"password with digits before a slash", parse("https://s3cr3t-user:1234/token@git.example.com/team/config.git"), ErrNotGitHub, exampleHost},
		{"scp-like password with a scheme separator", parse("git:s3cr3t://token@git.example.com:team/config.git"), ErrNotGitHub, exampleHost},
		{"explicit URL", explicit("https://s3cr3t-token@github.com/example-org/example-config", mainBranch), ErrNotGitHub, gitHubHost},
		{"explicit password with a scheme separator", explicit("git:s3cr3t://token@git.example.com:team/config.git", mainBranch), ErrNotGitHub, exampleHost},
		{"explicit repository without branch", explicit("s3cr3t-user:s3cr3t-token@github.com/example-config", ""), ErrNoBranch, gitHubHost},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if !errors.Is(tc.err, tc.want) {
				t.Fatalf("error = %v, want %v", tc.err, tc.want)
			}
			if msg := tc.err.Error(); strings.Contains(msg, secret) || !strings.Contains(msg, tc.host) {
				t.Fatalf("error = %q, want host %q and no userinfo", msg, tc.host)
			}
		})
	}
}
