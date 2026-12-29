package kube

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// repoUserinfoRe matches an optional scheme followed by a userinfo@
// segment: https://user:token@host/… or bare user:token@host/….
// (?i): git accepts case-insensitive schemes, and a case-SENSITIVE
// match let HTTPS://user:tok@… sail through every "redacted" read
// path verbatim. Userinfo is [^/]+ (not [^/@]+) so a password
// containing @ (user:p@ss@host) strips to the LAST @ before the path
// instead of leaving the credential tail in place.
var repoUserinfoRe = regexp.MustCompile(`(?i)^([a-z][a-z0-9+.-]*://)?([^/]+)@(.+)$`)

// scpPathRe recognises the rest-after-@ of scp-style SSH
// (git@host:org/repo): a host with a colon before any slash.
var scpPathRe = regexp.MustCompile(`^[^/:]+:`)

// StripRepoURLCredentials removes embedded credentials (userinfo) from
// a git clone URL. Users store deploy-token URLs like
//
//	https://kuso-deploy:gldt-xxxx@gitlab.com/org/repo.git
//
// so the builder can clone private repos — but the userinfo is a
// working credential and must never reach a caller without
// secrets:read.
//
// Colon-free userinfo is kept only under the SSH family — ssh://
// schemes and scp-style git@host:path — where it's a plain username.
// Under http(s) (or a schemeless slash-path form) a colon-free
// userinfo is a bare token (https://TOKEN@github.com/… is GitHub's
// documented PAT clone shape), so it strips like any other credential.
// Mirrors web/src/lib/format.ts stripRepoCredentials.
func StripRepoURLCredentials(raw string) string {
	if raw == "" {
		return ""
	}
	// Stray whitespace from a paste must not defeat the anchored
	// match — " https://user:tok@host/…" is a working clone URL to
	// git but was invisible to the redactor.
	m := repoUserinfoRe.FindStringSubmatch(strings.TrimSpace(raw))
	if m == nil {
		return raw
	}
	scheme, userinfo, rest := m[1], m[2], m[3]
	if !strings.Contains(userinfo, ":") {
		switch strings.ToLower(scheme) {
		case "ssh://", "git+ssh://", "git://":
			return raw // username, not a secret
		case "":
			if scpPathRe.MatchString(rest) {
				return raw // scp-style git@host:path — username only
			}
		}
	}
	return scheme + rest
}

// RepoURLHasCredentials reports whether the URL embeds credentials
// that StripRepoURLCredentials would remove.
func RepoURLHasCredentials(raw string) bool {
	return StripRepoURLCredentials(raw) != raw
}

// SplitRepoURLCredentials takes the credentials out of a clone URL. user is
// empty when the URL names none, or when what it names is the token itself
// (https://TOKEN@host and GitHub's https://TOKEN:x-oauth-basic@host). token
// is empty, and clean is raw, when the URL holds no credentials.
func SplitRepoURLCredentials(raw string) (clean, user, token string) {
	clean = StripRepoURLCredentials(raw)
	if clean == raw {
		return raw, "", ""
	}
	info := repoUserinfoRe.FindStringSubmatch(strings.TrimSpace(raw))[2]
	user, token, _ = strings.Cut(info, ":")
	if token == "" || token == "x-oauth-basic" {
		return clean, "", user
	}
	return clean, user, token
}

// RepoURLEchoesRedacted reports whether incoming is a redacted echo of
// stored: equal to stored minus its userinfo, under EITHER the current
// redaction (StripRepoURLCredentials) or the blanket strip-any-userinfo
// form older releases produced (they also stripped SSH usernames).
// Round-trip preservation must accept both — a client still holding a
// pre-upgrade redacted URL (React Query cache, older CLI) that saves
// it back would otherwise clobber the stored userinfo, e.g. rewriting
// ssh://git@host/r to the uncloneable ssh://host/r. Not for display —
// display always uses StripRepoURLCredentials.
func RepoURLEchoesRedacted(stored, incoming string) bool {
	// Whitespace-tolerant: a redacted echo that picked up (or lost) a
	// stray space is still an echo — clobbering stored creds over
	// invisible whitespace is the failure mode this exists to stop.
	stored, incoming = strings.TrimSpace(stored), strings.TrimSpace(incoming)
	if incoming == "" || incoming == stored {
		return false // nothing to preserve / plain overwrite-with-same
	}
	if StripRepoURLCredentials(stored) == incoming {
		return true
	}
	m := repoUserinfoRe.FindStringSubmatch(stored)
	return m != nil && m[1]+m[3] == incoming
}

var submodulePathRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*(/[A-Za-z0-9_][A-Za-z0-9._-]*)+$`)

// SubmoduleRepos checks the repos a build of repoURL may fetch as private
// submodules and returns them as "host/owner/name", sorted: whoever allowed
// one allowed it on that host, wherever the service's repo points later. They
// are given that way or as "owner/name", and must have the host and owner of
// repoURL, whose clone token reads them.
func SubmoduleRepos(repoURL string, repos []string) ([]string, error) {
	if len(repos) > 20 {
		return nil, fmt.Errorf("at most 20 private submodule repositories, got %d", len(repos))
	}
	host, own, owner := repoOwner(repoURL)
	if owner == "" && len(repos) > 0 {
		return nil, fmt.Errorf("private submodules need a repository on a git host")
	}
	var out []string
	for _, r := range repos {
		r = strings.TrimSuffix(strings.Trim(strings.TrimSpace(r), "/"), ".git")
		if len(r) > len(host) && strings.EqualFold(r[:len(host)+1], host+"/") {
			r = r[len(host)+1:]
		}
		if !submodulePathRe.MatchString(r) || strings.Contains(r, "..") {
			return nil, fmt.Errorf("%q is not a repository: write owner/name", r)
		}
		if first, _, _ := strings.Cut(r, "/"); !strings.EqualFold(first, owner) {
			return nil, fmt.Errorf("%s belongs to another host or owner than the service's repository (%s/%s), whose token can't read it", r, host, owner)
		}
		if full := host + "/" + r; !strings.EqualFold(r, own) && !slices.Contains(out, full) {
			out = append(out, full)
		}
	}
	slices.Sort(out)
	return out, nil
}

// SubmodulesOf is the part of a stored list that builds of repoURL may use:
// what was allowed on another host or for another owner is left out.
func SubmodulesOf(repoURL string, stored []string) []string {
	host, _, _ := repoOwner(repoURL)
	var out []string
	for _, r := range stored {
		if !strings.HasPrefix(r, host+"/") {
			continue // SubmoduleRepos would read it as one on this host
		}
		if ok, err := SubmoduleRepos(repoURL, []string{r}); err == nil {
			out = append(out, ok...)
		}
	}
	return out
}

// SubmodulePaths is SubmodulesOf without the host, as "owner/name".
func SubmodulePaths(repoURL string, stored []string) []string {
	out := SubmodulesOf(repoURL, stored)
	for i, r := range out {
		_, out[i], _ = strings.Cut(r, "/")
	}
	return out
}

// repoOwner splits repoURL's identity into its host, its path there and the
// path's first part; all "" when it is not a repository on a host.
func repoOwner(repoURL string) (host, path, owner string) {
	id := RepoIdentity(repoURL)
	if strings.HasPrefix(id, "invalid:") {
		return "", "", ""
	}
	host, path, _ = strings.Cut(id, "/")
	owner, _, ok := strings.Cut(path, "/")
	if host == "" || !ok || owner == "" {
		return "", "", ""
	}
	return host, path, owner
}

// RepoIdentity reduces a git remote to a comparable host/path key
// ("github.com/acme/web"): scheme, credentials, a trailing ".git" or "/"
// and case are dropped, and scp-style git@host:org/repo becomes
// host/org/repo. Two URLs with the same identity clone the same repo.
// Returns "" for an empty URL.
func RepoIdentity(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return ""
	}
	// Callers gate or bind on this key, so a URL git could resolve to a
	// different host than the slicing below sees must never reduce to a
	// real identity: "https://evil.com#@github.com/acme/web" clones
	// evil.com. Such URLs get a key that only matches the identical string.
	unmatchable := "invalid:" + s
	if strings.ContainsAny(s, "?#\\ \t\r\n") || strings.IndexFunc(s, func(r rune) bool { return r < 0x20 || r == 0x7f }) >= 0 {
		return unmatchable
	}
	s = strings.TrimPrefix(s, "git+")
	hasScheme := false
	if i := strings.Index(s, "://"); i >= 0 {
		s = s[i+3:]
		hasScheme = true
	}
	head := s
	if i := strings.IndexByte(s, '/'); i >= 0 {
		head = s[:i]
	}
	if strings.Count(head, "@") > 1 {
		return unmatchable
	}
	// scp-style user@host:path: git takes the host up to the first ':',
	// so a ':' before the '@' (evil.com:x@github.com:acme/web) means the
	// part after '@' is path, not host.
	if at := strings.IndexByte(head, '@'); at >= 0 && !hasScheme && strings.Contains(head[:at], ":") {
		return unmatchable
	}
	if at := strings.LastIndexByte(head, '@'); at >= 0 {
		s = s[at+1:]
		head = head[at+1:]
	}
	// scp-style host:org/repo; host:8443/org/repo is a port and stays.
	if host, rest, ok := strings.Cut(head, ":"); ok && !isAllDigits(rest) {
		s = host + "/" + strings.TrimPrefix(s[len(host)+1:], "/")
	}
	s = strings.TrimPrefix(s, "www.")
	s = strings.TrimRight(s, "/")
	s = strings.TrimSuffix(s, ".git")
	return strings.TrimRight(s, "/")
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// AnnotationGithubRepo, on the object that holds a repo URL (a service, or
// a project for its default repo), says which GitHub repository the URL
// stood for: "<owner>/<name>#<id>". GitHub keeps the id through a rename or
// transfer, and the name can go to another repository afterwards. It only
// counts while the URL still has that name.
const AnnotationGithubRepo = "kuso.sislelabs.com/github-repo"

// GithubFullName is the lower-case "owner/name" of a github.com repo URL,
// "" for any other.
func GithubFullName(repoURL string) string {
	name, ok := strings.CutPrefix(RepoIdentity(repoURL), "github.com/")
	if !ok || strings.Count(name, "/") != 1 {
		return ""
	}
	return name
}

var githubFullNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]*/[A-Za-z0-9._-]+$`)

// ValidGithubFullName reports whether s is an "owner/name" that is safe in a
// clone URL.
func ValidGithubFullName(s string) bool { return githubFullNameRe.MatchString(s) }

// BoundGithubRepoID is the GitHub id repoURL is bound to; 0 = none.
func BoundGithubRepoID(annotations map[string]string, repoURL string) int64 {
	name, id, ok := strings.Cut(annotations[AnnotationGithubRepo], "#")
	if !ok || name == "" || name != GithubFullName(repoURL) {
		return 0
	}
	n, err := strconv.ParseInt(id, 10, 64)
	if err != nil {
		return 0
	}
	return n
}

// BindGithubRepo records on o that repoURL is the GitHub repository id.
func BindGithubRepo(o metav1.Object, repoURL string, id int64) {
	name := GithubFullName(repoURL)
	if name == "" || id == 0 {
		return
	}
	a := maps.Clone(o.GetAnnotations())
	if a == nil {
		a = map[string]string{}
	}
	a[AnnotationGithubRepo] = name + "#" + strconv.FormatInt(id, 10)
	o.SetAnnotations(a)
}

// RenameGithubRepo is repoURL with fullName in place of its owner/name;
// scheme, credentials and a ".git" ending stay.
func RenameGithubRepo(repoURL, fullName string) string {
	old := GithubFullName(repoURL)
	i := strings.LastIndex(strings.ToLower(repoURL), old)
	if old == "" || i < 0 || i+len(old) > len(repoURL) {
		return repoURL
	}
	return repoURL[:i] + fullName + repoURL[i+len(old):]
}
