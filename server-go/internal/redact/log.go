package redact

import (
	"regexp"
	"strings"
)

var (
	// tokenShapeRE is credentials recognisable without a name beside them.
	tokenShapeRE = regexp.MustCompile(`\b(?:(?:sk|rk|whsec)_(?:live_|test_)?[A-Za-z0-9]{12,}|sk-[A-Za-z0-9_-]{20,}|gh[pousr]_[A-Za-z0-9]{20,}|github_pat_\w{20,}|glpat-[\w-]{16,}|npm_[A-Za-z0-9]{30,}|xox[a-z]-[\w-]{10,}|(?:AKIA|ASIA)[0-9A-Z]{16}|eyJ[\w-]{8,}\.[\w-]{8,}\.[\w-]*)`)
	bearerRE     = regexp.MustCompile(`(?i)\bbearer\s+([\w.~+/=-]{8,})`)
	privateKeyRE = regexp.MustCompile(`(?s)-----BEGIN [A-Z ]*PRIVATE KEY-----(.*?)(?:-----END|\z)`)
	// namedValueRE is "password: x" and { password: 'x' }. Prose follows the
	// colon too ("token: expired"), so an unquoted value has to hold a digit.
	namedValueRE = regexp.MustCompile(`(?i)(?:passw(?:or)?d|passphrase|secret|token|api[_-]?key|access[_-]?key):[ \t]+(?:'([^']+)'|"([^"]+)"|([^\s'",;)}\]]*\d[^\s'",;)}\]]*))`)
	// authHostRE is what follows the colon of a host or a source file.
	authHostRE = regexp.MustCompile(`^\d{1,5}(?::\d+)?(?:\W|$)`)
	passwordRE = regexp.MustCompile(`(?i)passw|passphrase|secret|key`)
)

// Log redacts application output. It finds what Command does, except that a
// word after a credential's name is prose here ("password authentication
// failed"), and also credentials known by their shape.
func Log(text string) string {
	if text == "" {
		return text
	}
	text = maskGroups(text, privateKeyRE)
	lines := strings.Split(text, "\n")
	for i, l := range lines {
		if len(l) > maxLen {
			lines[i] = Mask
			continue
		}
		l = maskSpans(l, commandSpans(l, logKeyValue))
		lines[i] = maskGroups(maskGroups(maskGroups(l, namedValueRE), bearerRE), tokenShapeRE)
	}
	return strings.Join(lines, "\n")
}

func logKeyValue(s string, m []int, outer string) (int, int) {
	name, rest := s[m[2]:m[3]], s[m[3]:]
	if rest != "" && isSpace(rest[0]) && !strings.HasPrefix(name, "-") && !strings.HasPrefix(strings.TrimLeft(rest, " \t"), "=") {
		return 0, 0
	}
	// auth:3000 is a host, auth.ts:12:3 a stack frame.
	if strings.HasPrefix(rest, ":") && !passwordRE.MatchString(name) && authHostRE.MatchString(rest[1:]) {
		return 0, 0
	}
	return keyValue(s, m, outer)
}

// maskGroups masks the capture group that matched, or all of a match
// without groups.
func maskGroups(s string, re *regexp.Regexp) string {
	var spans []span
	for _, m := range re.FindAllStringSubmatchIndex(s, -1) {
		from, to := m[0], m[1]
		for g := 2; g < len(m); g += 2 {
			if m[g] >= 0 {
				from, to = m[g], m[g+1]
			}
		}
		spans = append(spans, span{from, to})
	}
	return maskSpans(s, spans)
}
