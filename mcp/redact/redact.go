// Package redact strips credentials from a tool call before it is shown to
// a person. command.go is a copy of server-go/internal/redact/command.go,
// which this module can't import; the server's redact tests compare them.
package redact

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"
)

var (
	secretNameRE = regexp.MustCompile(`(?i)(passw|passphrase|secret|token|dsn|api[_-]?key|private[_-]?key|access[_-]?key|credential|authorization)`)
	queryValueRE = regexp.MustCompile(`(?i)([?&][^=\s&]*(?:passw|secret|token|key|sig|auth)[^=\s&]*=)[^&\s]+`)
	anyUserRE    = regexp.MustCompile(`(//)[^/\s@]+@`)
	tokenRE      = regexp.MustCompile(`^(?:(?:sk|rk|gh[opsu]|github_pat|xox[a-z]|glpat|kuso)[_-]\S+|AKIA\w+|eyJ\S+|[0-9a-f]{32,})$`)
	opaqueRE     = regexp.MustCompile(`^[A-Za-z0-9+_=-]{24,}$`)
)

// looksLikeToken: a known prefix, a hex digest, or a long run mixing cases
// and digits. Resource names are lower case and variable names upper.
func looksLikeToken(s string) bool {
	return tokenRE.MatchString(s) || opaqueRE.MatchString(s) &&
		strings.ContainsAny(s, "0123456789") && strings.ToLower(s) != s && strings.ToUpper(s) != s
}

// Text redacts a free-form string: a command, SQL or an address.
func Text(s string) string {
	if looksLikeToken(s) {
		return Mask
	}
	s = anyUserRE.ReplaceAllString(Command(s), "${1}"+Mask+"@")
	return queryValueRE.ReplaceAllString(s, "${1}"+Mask)
}

// Value redacts decoded JSON: anything under a secret-like key, the value of
// a {name, value} pair whose name is secret-like, and credentials inside the
// remaining strings. allValues masks every such pair's value.
func Value(v any, allValues bool) any {
	switch t := v.(type) {
	case string:
		return Text(t)
	case []any:
		argv := make([]string, 0, len(t))
		for _, e := range t {
			if s, ok := e.(string); ok {
				argv = append(argv, s)
			}
		}
		if len(argv) == len(t) {
			var out []any
			for _, s := range Argv(argv) {
				out = append(out, Text(s))
			}
			return out
		}
		out := make([]any, len(t))
		for i, e := range t {
			out[i] = Value(e, allValues)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(t))
		pairSecret := slices.ContainsFunc([]string{"name", "key"}, func(k string) bool {
			s, _ := t[k].(string)
			return secretNameRE.MatchString(s)
		})
		for k, e := range t {
			_, isBool := e.(bool)
			hide := secretNameRE.MatchString(k) || (k == "value" && (allValues || pairSecret))
			if hide && !isBool && !empty(e) {
				out[k] = Mask
				continue
			}
			out[k] = Value(e, allValues)
		}
		return out
	}
	return v
}

func empty(v any) bool {
	b, err := json.Marshal(v)
	return err == nil && slices.Contains([]string{"null", `""`, "[]", "{}"}, string(b))
}
