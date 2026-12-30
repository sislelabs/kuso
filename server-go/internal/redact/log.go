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
	cookieRE     = regexp.MustCompile(`(?i)\bcookie['"]?\s*[:=]\s*['"]?([^\s=;]+=.*)`)
	// namedValueRE is "password: x" and { password: 'x' }.
	namedValueRE = regexp.MustCompile(`([\w.-]+)['"]?:[ \t]+(?:'([^']+)'|"([^"]+)"|([^\s'",;)}\]]+))`)
	// quotedPasswordRE is a quoted value straight after a password's name:
	// password "x", ALTER ROLE app PASSWORD 'x'. Only passwords: a quoted word
	// after "secret" or "key" is mostly a name (secret "db-conn" not found).
	quotedPasswordRE = regexp.MustCompile(`(?i)\b[\w.-]*(?:passw|passphrase)[\w.-]*['"]?[ \t]+(?:'([^']+)'|"([^"]+)")`)
	// proseRE is what follows the colon of a message ("secret: not found").
	proseRE    = regexp.MustCompile(`(?i)^(?:not?|is|was|the|an?|for|in|must|cannot|can't|could|does|expired|missing|invalid|incorrect|wrong|required|failed|failure|unknown|empty|undefined|null|nil|true|false|error|unauthorized|forbidden|authentication|unable|too|value|at|string)$`)
	passwordRE = regexp.MustCompile(`(?i)passw|passphrase|secret`)
	// auth:3000 is a host, auth.ts:12:3 a stack frame.
	hostRE     = regexp.MustCompile(`^(?:[a-z][a-z0-9-]*|[\w.-]+\.(?:[cm]?[jt]sx?|vue|svelte|py|rb|go|php|java|kt|rs|cs|exs?))$`)
	hostPortRE = regexp.MustCompile(`^\d{1,5}(?::\d+)?(?:[\s/),;\]'"]|$)`)
	notHostRE  = regexp.MustCompile(`passw|passphrase|secret|token|cookie|key`)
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
		l = maskSpans(l, namedValues(l))
		for _, re := range []*regexp.Regexp{quotedPasswordRE, cookieRE, bearerRE, tokenShapeRE} {
			l = maskGroups(l, re)
		}
		lines[i] = l
	}
	return strings.Join(lines, "\n")
}

func logKeyValue(s string, m []int, outer string) (int, int) {
	name, rest := s[m[2]:m[3]], s[m[3]:]
	if rest != "" && isSpace(rest[0]) && !strings.HasPrefix(name, "-") && !strings.HasPrefix(strings.TrimLeft(rest, " \t"), "=") {
		return 0, 0
	}
	if strings.HasPrefix(rest, ":") && hostRE.MatchString(name) && hostPortRE.MatchString(rest[1:]) &&
		(strings.Contains(name, ".") || !notHostRE.MatchString(name)) {
		return 0, 0
	}
	return keyValue(s, m, outer)
}

// namedValues finds the values of "name: value". Without quotes that may be a
// sentence: a password is masked unless it reads like one, anything else only
// when it looks like a credential.
func namedValues(s string) []span {
	var spans []span
	for _, m := range namedValueRE.FindAllStringSubmatchIndex(s, -1) {
		name := s[m[2]:m[3]]
		if ok, _ := secretName(name); !ok {
			continue
		}
		for g := 4; g < len(m); g += 2 {
			if m[g] < 0 {
				continue
			}
			v := s[m[g]:m[g+1]]
			if g == 8 && (proseRE.MatchString(v) || !passwordRE.MatchString(name) && (len(v) < 6 || !strings.ContainsAny(v, "0123456789"))) {
				continue
			}
			spans = append(spans, span{m[g], m[g+1]})
		}
	}
	return spans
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
