package kube

import (
	"slices"
	"testing"
)

func TestRepoIdentity(t *testing.T) {
	t.Parallel()
	cases := []struct{ in, want string }{
		{"", ""},
		{"https://github.com/Acme/Web.git", "github.com/acme/web"},
		{" https://x:tok@github.com/acme/web/ ", "github.com/acme/web"},
		{"git@github.com:acme/web.git", "github.com/acme/web"},
		{"github.com/acme/web", "github.com/acme/web"},
		{"https://www.github.com/acme/web", "github.com/acme/web"},
		{"git+https://gitlab.com/g/sub/r", "gitlab.com/g/sub/r"},
		{"https://git.example:8443/acme/web", "git.example:8443/acme/web"},
		{"https://attacker.example/acme/web", "attacker.example/acme/web"},
	}
	for _, c := range cases {
		if got := RepoIdentity(c.in); got != c.want {
			t.Errorf("RepoIdentity(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestStripRepoURLCredentials(t *testing.T) {
	t.Parallel()
	cases := []struct{ in, want string }{
		// deploy-token https form — the fieldshop leak shape (token
		// value is a FAKE placeholder; never commit a real one, GH push
		// protection rejects the push)
		{"https://kuso-deploy:gldt-FAKEFAKEFAKEFAKE@gitlab.com/o/r.git", "https://gitlab.com/o/r.git"},
		// bare (scheme-less) with creds
		{"kuso-deploy:gldt-x@gitlab.com/o/r.git", "gitlab.com/o/r.git"},
		// case-insensitive scheme: git clones HTTPS:// fine, so a
		// case-sensitive matcher was a storable redaction bypass
		{"HTTPS://user:gldt-x@gitlab.com/o/r.git", "HTTPS://gitlab.com/o/r.git"},
		// @ inside the password: strip to the LAST @ before the path,
		// not the first (no `ss@gitlab.com` credential tail)
		{"https://user:p@ss@gitlab.com/o/r.git", "https://gitlab.com/o/r.git"},
		// colon-free userinfo under httpS is GitHub's documented
		// PAT-as-username clone shape — a working credential
		{"https://ghp-FAKEFAKE@github.com/o/r.git", "https://github.com/o/r.git"},
		// …and its schemeless slash-path form
		{"x-access-token-gldt-x@gitlab.com/o/r", "gitlab.com/o/r"},
		// ssh:// userinfo is a plain username the clone NEEDS — kept
		// (stripping produced an unusable URL and leaked nothing)
		{"ssh://git@github.com/o/r.git", "ssh://git@github.com/o/r.git"},
		// …but an ssh password still strips
		{"ssh://git:hunter2@github.com/o/r.git", "ssh://github.com/o/r.git"},
		// scp-style SSH — username, not a secret; kept verbatim
		{"git@github.com:o/r.git", "git@github.com:o/r.git"},
		// no creds — unchanged
		{"https://github.com/o/r.git", "https://github.com/o/r.git"},
		{"github.com/o/r", "github.com/o/r"},
		{"", ""},
	}
	for _, c := range cases {
		if got := StripRepoURLCredentials(c.in); got != c.want {
			t.Errorf("StripRepoURLCredentials(%q) = %q, want %q", c.in, got, c.want)
		}
	}
	if !RepoURLHasCredentials("https://a:b@x.com/r") || RepoURLHasCredentials("https://x.com/r") {
		t.Error("RepoURLHasCredentials misclassified")
	}
}

// TestRepoURLEchoesRedacted pins round-trip echo detection, including
// the LEGACY redaction form: pre-rewrite releases stripped ssh://
// usernames too, so a client caching that output and saving it back
// must still be treated as an echo, not an intentional userinfo wipe.
func TestRepoURLEchoesRedacted(t *testing.T) {
	t.Parallel()
	cases := []struct {
		stored, incoming string
		want             bool
	}{
		// current redaction output
		{"https://u:tok@gitlab.com/o/r.git", "https://gitlab.com/o/r.git", true},
		// legacy redaction output: ssh username was stripped back then
		{"ssh://git@github.com/o/r.git", "ssh://github.com/o/r.git", true},
		// identical echo → nothing to preserve
		{"ssh://git@github.com/o/r.git", "ssh://git@github.com/o/r.git", false},
		// genuinely different URL → replace, don't preserve
		{"https://u:tok@gitlab.com/o/r.git", "https://gitlab.com/o/OTHER.git", false},
		{"ssh://git@github.com/o/r.git", "https://github.com/o/r.git", false},
		// empty incoming never preserves
		{"https://u:tok@gitlab.com/o/r.git", "", false},
	}
	for _, c := range cases {
		if got := RepoURLEchoesRedacted(c.stored, c.incoming); got != c.want {
			t.Errorf("RepoURLEchoesRedacted(%q, %q) = %v, want %v", c.stored, c.incoming, got, c.want)
		}
	}
}

// Stray whitespace must not defeat the anchored redaction match — a
// pasted " https://user:tok@host/…" is a working clone URL to git.
func TestStripRepoURLCredentials_Whitespace(t *testing.T) {
	t.Parallel()
	in := "  https://user:gldt-x@gitlab.com/o/r.git"
	if got := StripRepoURLCredentials(in); got != "https://gitlab.com/o/r.git" {
		t.Errorf("whitespace-prefixed URL not stripped: %q", got)
	}
	if !RepoURLHasCredentials(in) {
		t.Error("whitespace-prefixed credential URL not detected")
	}
}

// URLs git would resolve to another host than the naive slicing must
// never reduce to the bound repo's identity.
func TestRepoIdentity_AmbiguousURLsNeverMatch(t *testing.T) {
	t.Parallel()
	const bound = "github.com/acme/web"
	for _, in := range []string{
		"https://evil.com#@github.com/acme/web",
		"https://evil.com?@github.com/acme/web",
		"https://evil.com\\@github.com/acme/web",
		"https://a@evil.com@github.com/acme/web",
		"evil.com:x@github.com:acme/web",
		"https://evil.com/@github.com/acme/web",
		"https://git hub.com/acme/web",
	} {
		if got := RepoIdentity(in); got == bound {
			t.Errorf("RepoIdentity(%q) = %q, collides with the bound repo", in, got)
		}
	}
	for _, in := range []string{"git@github.com:acme/web.git", "https://u:p@github.com/acme/web", "ssh://git@github.com/acme/web"} {
		if got := RepoIdentity(in); got != bound {
			t.Errorf("RepoIdentity(%q) = %q, want %q", in, got, bound)
		}
	}
}

func TestSplitRepoURLCredentials(t *testing.T) {
	for raw, want := range map[string][3]string{
		"https://gitlab+deploy-token-1:gldt@gitlab.com/o/r": {"https://gitlab.com/o/r", "gitlab+deploy-token-1", "gldt"},
		"https://ghp_x@github.com/o/r":                      {"https://github.com/o/r", "", "ghp_x"},
		"https://ghp_x:x-oauth-basic@github.com/o/r":        {"https://github.com/o/r", "", "ghp_x"},
		"https://github.com/o/r":                            {"https://github.com/o/r", "", ""},
		"git@github.com:o/r":                                {"git@github.com:o/r", "", ""},
	} {
		c, u, tok := SplitRepoURLCredentials(raw)
		if got := [3]string{c, u, tok}; got != want {
			t.Errorf("%s: %q, want %q", raw, got, want)
		}
	}
}

func TestSubmoduleRepos(t *testing.T) {
	got, err := SubmoduleRepos("https://github.com/Acme/web.git", []string{"GitHub.com/acme/proto", "acme/lib.git", "acme/web", "acme/lib"})
	if err != nil || len(got) != 2 || got[0] != "github.com/acme/lib" || got[1] != "github.com/acme/proto" {
		t.Errorf("got %v, %v", got, err)
	}
	for _, bad := range []string{"other/lib", "lib", "acme/../other/lib", "acme/li'b", "https://github.com/acme/lib", "gitlab.com/acme/lib"} {
		if got, err := SubmoduleRepos("https://github.com/acme/web", []string{bad}); err == nil {
			t.Errorf("%q accepted as %v", bad, got)
		}
	}
	stored := []string{"acme/bare", "github.com/acme/lib", "gitlab.com/acme/lib", "github.com/other/lib"}
	if got := SubmodulePaths("git@github.com:acme/web.git", stored); !slices.Equal(got, []string{"acme/lib"}) {
		t.Errorf("a build of github.com/acme/web may read %v", got)
	}
	for _, url := range []string{"", "https://evil.example#@github.com/acme/web"} {
		if got := SubmodulePaths(url, stored); len(got) > 0 {
			t.Errorf("a build of %q may read %v", url, got)
		}
	}
}
