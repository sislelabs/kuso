// Package redact strips credentials typed inline on command lines, for
// every place a command is shown to someone who may not read secrets.
package redact

import (
	"errors"
	"net/url"
	"regexp"
	"slices"
	"strings"
)

// Mask replaces a redacted value. It equals the env mask the API uses.
const Mask = "••••••••"

// credentialRE matches credentials commonly typed inline on a run
// command line: a URL userinfo section (postgres://user:pw@host) and
// --flag=value / KEY=value pairs whose key looks secret-ish.
var credentialRE = regexp.MustCompile(
	`(?i)(//[^/\s:]+:)[^@\s]+(@)` +
		`|((?:^|\s)(?:--)?[\w.-]*(?:passw(?:or)?d|secret|token|api[_-]?key|access[_-]?key|auth)[\w.-]*[=:\s])\S+`)

// shortFlagCredentialREs cover clients that take a password in a short
// flag, where the flag alone says nothing (psql -p is a port). Case
// matters: mysql -P is a port too.
var shortFlagCredentialREs = []*regexp.Regexp{
	regexp.MustCompile(`(\b(?:mysql|mariadb)[\w-]*\b[^|;&\n]*?\s-p)` + shellWord),
	regexp.MustCompile(`(\b(?:sshpass|mongo|mongosh|mongodump|mongorestore|mongoexport|mongoimport)\b[^|;&\n]*?\s-p\s*)` + shellWord),
	regexp.MustCompile(`(\b(?:redis|valkey|keydb)-(?:cli|benchmark)\b[^|;&\n]*?\s-a\s*)` + shellWord),
	regexp.MustCompile(`(\bcurl\b[^|;&\n]*?\s(?:-u\s*|--user[=\s]))` + shellWord),
	regexp.MustCompile(`(\s--pass(?:phrase)?[=\s])` + shellWord),
}

const shellWord = `(?:'[^']*'|"[^"]*"|\S+)`

// Command redacts a command line given as one string. Only the
// credential-shaped parts are replaced.
func Command(cmd string) string {
	for _, re := range shortFlagCredentialREs {
		cmd = re.ReplaceAllString(cmd, "${1}"+Mask)
	}
	return credentialRE.ReplaceAllString(cmd, "${1}${3}"+Mask+"${2}")
}

// argvSep is whitespace to the patterns above, so a flag and its value in
// separate arguments are matched, and it does not occur in real arguments.
const argvSep = "\f"

// Argv redacts a command given as separate arguments, in a new slice.
func Argv(argv []string) []string {
	if len(argv) == 0 {
		return argv
	}
	out := strings.Split(Command(strings.Join(argv, argvSep)), argvSep)
	if len(out) == len(argv) {
		return out
	}
	// A quoted value ran across arguments; the split no longer lines up.
	return []string{Command(strings.Join(argv, " "))}
}

// URL redacts the userinfo and every query value of an address. One that
// doesn't parse is masked whole.
func URL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return Mask
	}
	out := raw
	if u.User != nil {
		// Parse takes the authority up to the last @ before the path.
		start := strings.Index(out, "//") + 2
		end := start + strings.IndexAny(out[start:]+"/", "/?#")
		at := start + strings.LastIndex(out[start:end], "@")
		out = out[:start] + Mask + out[at:]
	}
	if u.RawQuery == "" {
		return out
	}
	head, query, _ := strings.Cut(out, "?")
	query, frag, hasFrag := strings.Cut(query, "#")
	pairs := strings.Split(query, "&")
	for i, p := range pairs {
		if k, v, ok := strings.Cut(p, "="); ok && v != "" {
			pairs[i] = k + "=" + Mask
		} else if !ok && p != "" {
			// A bare ?token has no name to keep.
			pairs[i] = Mask
		}
	}
	out = head + "?" + strings.Join(pairs, "&")
	if hasFrag {
		out += "#" + frag
	}
	return out
}

// ErrMasked is a value that still holds the mask and isn't the redacted
// form of what is stored, so writing it would store the mask.
var ErrMasked = errors.New("holds the masked placeholder " + Mask + "; send the real value")

// KeepArgv resolves a command read back redacted to the stored one.
func KeepArgv(in, stored []string) ([]string, error) {
	if !slices.ContainsFunc(in, masked) || slices.Equal(in, stored) {
		return in, nil
	}
	if slices.Equal(in, Argv(stored)) {
		return stored, nil
	}
	return nil, ErrMasked
}

// KeepURL resolves an address read back redacted to the stored one.
func KeepURL(in, stored string) (string, error) {
	switch {
	case !masked(in) || in == stored:
		return in, nil
	case in == URL(stored):
		return stored, nil
	}
	return "", ErrMasked
}

func masked(s string) bool { return strings.Contains(s, Mask) }
