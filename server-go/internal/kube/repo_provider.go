package kube

import (
	"net/url"
	"regexp"
	"strings"
)

// RepoProvider identifies the VCS host a service's repo lives on.
type RepoProvider string

const (
	// ProviderGitHub — repos on github.com (or a GitHub Enterprise host).
	// Authenticates via the kuso GitHub App installation.
	ProviderGitHub RepoProvider = "github"
	// ProviderGitLab — repos on gitlab.com or a self-hosted GitLab.
	// Authenticates via a per-service stored token (KusoRepoRef.TokenSecret).
	ProviderGitLab RepoProvider = "gitlab"
)

// RepoTokenSecretKey is the key under which a private-repo clone token is
// stored in the Secret named by KusoRepoRef.TokenSecret.
const RepoTokenSecretKey = "TOKEN"

// RepoUserSecretKey is the user name the token goes with, when the user gave
// one: a GitLab deploy token is refused under any other name. Absent means
// the provider's usual name.
const RepoUserSecretKey = "USERNAME"

// RepoProviderForRef resolves the provider for a repo ref: an explicit
// spec.provider wins; otherwise it's inferred from the URL host. Defaults
// to GitHub when nothing indicates otherwise, so existing GitHub services
// (which never set provider) are unaffected.
func RepoProviderForRef(ref *KusoRepoRef) RepoProvider {
	if ref == nil {
		return ProviderGitHub
	}
	if p := RepoProvider(strings.ToLower(strings.TrimSpace(ref.Provider))); p == ProviderGitHub || p == ProviderGitLab {
		return p
	}
	return RepoProviderForURL(ref.URL)
}

// RepoProviderForURL infers the provider from a repo URL's host. Recognises
// github.com and gitlab.com (incl. subdomains). A host containing "gitlab"
// (self-hosted, e.g. gitlab.acme.com) is treated as GitLab. Everything else
// — including unknown self-hosted GitHub Enterprise hosts — defaults to
// GitHub, preserving today's behaviour for repos that don't set a provider.
func RepoProviderForURL(raw string) RepoProvider {
	host := repoHost(raw)
	switch {
	case host == "gitlab.com" || strings.HasSuffix(host, ".gitlab.com") || strings.Contains(host, "gitlab"):
		return ProviderGitLab
	default:
		return ProviderGitHub
	}
}

// repoHost extracts the lowercase host from a repo URL. Tolerates missing
// scheme (git@host:… and bare host/owner/repo) by best-effort parsing.
func repoHost(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	// scp-like git@host:owner/repo(.git)
	if strings.HasPrefix(raw, "git@") {
		rest := strings.TrimPrefix(raw, "git@")
		if i := strings.IndexByte(rest, ':'); i > 0 {
			return strings.ToLower(rest[:i])
		}
	}
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	if u, err := url.Parse(raw); err == nil {
		return strings.ToLower(u.Hostname())
	}
	return ""
}

// hostTokenRe matches the access tokens of GitHub, GitLab and Bitbucket,
// which a URL can carry in place of a user name.
var hostTokenRe = regexp.MustCompile(`^(gh[a-z]_|github_pat_|gl[a-z]+-|ATBB|ATATT|ATCTT)`)

// RepoLogin is what a private clone authenticates with.
type RepoLogin struct {
	User  string
	Token string
}

// OutOf returns repoURL without the credentials in it, and the login to use
// for it: the one the URL held, or l's token when it has one, under the
// URL's user name.
func (l RepoLogin) OutOf(repoURL string) (string, RepoLogin) {
	clean, user, token := SplitRepoURLCredentials(repoURL)
	switch {
	case l.Token == "":
		if token != "" {
			l = RepoLogin{User: user, Token: token}
		}
	case l.User == "" && user != "":
		l.User = user
	case l.User == "" && !hostTokenRe.MatchString(token) && !strings.Contains(repoURL, ":x-oauth-basic@"):
		// Next to a token, a lone name in the URL is the user.
		l.User = token
	}
	return clean, l
}

// Into returns repoURL with the login in it, for a client that takes only a
// URL. Without a user name the provider's own default applies, so the URL
// stays as it is and the token goes separately.
func (l RepoLogin) Into(repoURL string) (repoLoginURL, token string) {
	if l.User == "" || l.Token == "" {
		return repoURL, l.Token
	}
	scheme, rest, ok := strings.Cut(repoURL, "://")
	if !ok {
		return repoURL, l.Token
	}
	return scheme + "://" + l.User + ":" + l.Token + "@" + rest, ""
}

// SecretData is how a service's repo-token Secret stores the login.
func (l RepoLogin) SecretData() map[string][]byte {
	out := map[string][]byte{RepoTokenSecretKey: []byte(l.Token)}
	if l.User != "" {
		out[RepoUserSecretKey] = []byte(l.User)
	}
	return out
}
