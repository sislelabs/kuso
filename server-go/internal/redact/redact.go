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

// URL redacts the userinfo and every query and fragment value of an address, and the path
// of a webhook whose path is the credential. One that
// doesn't parse is masked whole.
func URL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return Mask
	}
	out := maskSpans(raw, pathSecretSpans(raw))
	if u.User != nil {
		// Parse takes the authority up to the last @ before the path.
		start := strings.Index(out, "//") + 2
		end := start + strings.IndexAny(out[start:]+"/", "/?#")
		at := start + strings.LastIndex(out[start:end], "@")
		out = out[:start] + Mask + out[at:]
	}
	out, frag, hasFrag := strings.Cut(out, "#")
	if hasFrag && strings.Contains(frag, "=") {
		frag = maskPairs(frag) // #access_token=x
	}
	if head, query, ok := strings.Cut(out, "?"); ok && query != "" {
		out = head + "?" + maskPairs(query)
	}
	if hasFrag {
		out += "#" + frag
	}
	return out
}

// maskPairs masks the values of a query string.
func maskPairs(query string) string {
	pairs := strings.Split(query, "&")
	for i, p := range pairs {
		if k, v, ok := strings.Cut(p, "="); ok && v != "" {
			pairs[i] = k + "=" + Mask
		} else if !ok && p != "" {
			// A bare ?token has no name to keep.
			pairs[i] = Mask
		}
	}
	return strings.Join(pairs, "&")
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

// KeepCommand is KeepArgv for a command stored as one string.
func KeepCommand(in, stored string) (string, error) {
	switch {
	case !masked(in) || in == stored:
		return in, nil
	case strings.TrimSpace(in) == strings.TrimSpace(Command(stored)):
		return stored, nil
	}
	return "", ErrMasked
}

// Keeps reports whether an update sending in, nil to leave the command
// alone, keeps credentials of stored that a redacted read hides.
func Keeps(in, stored []string) bool {
	return (in == nil || slices.ContainsFunc(in, masked)) && !slices.Equal(Argv(stored), stored)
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

// refOnlyRE is a masked part that holds no credential: a reference the shell
// or kuso fills in, or the mask itself, with the user or scheme before it.
var refOnlyRE = regexp.MustCompile(`^["']*(?:(?i:bearer|basic|token)\s+|[\w.@-]+[:=])?(?:\$\w+|\$\{\w+\}|\$\{\{[^{}]*\}\}|` + Mask + `)+["']*$`)

// HoldsSecret reports whether a command has a credential typed in it, which
// a redacted read hides.
func HoldsSecret(argv []string) bool {
	for i, out := range Argv(argv) {
		in, shown := argv[i], strings.Split(out, Mask)
		rest, ok := strings.CutPrefix(in, shown[0])
		if !ok {
			return true
		}
		for j, next := range shown[1:] {
			at := strings.Index(rest, next)
			if j == len(shown)-2 {
				at = len(rest) - len(next)
			}
			if at < 0 || rest[at:at+len(next)] != next || !refOnlyRE.MatchString(rest[:at]) {
				return true
			}
			rest = rest[at+len(next):]
		}
		if rest != "" {
			return true
		}
	}
	return false
}

func masked(s string) bool { return strings.Contains(s, Mask) }
