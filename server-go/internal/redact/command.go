package redact

// mcp/redact/command.go is a copy of this file: that module can't import
// this one. TestMCPCopyMatches compares them.

import (
	"regexp"
	"strings"
)

// Mask replaces a redacted value. It equals the env mask the API uses.
const Mask = "••••••••"

// secretKeyRE finds a name that says its value is a credential, after a word
// break, a quote, a URL or list separator, or another key's "="
// (--header=Authorization: x).
var secretKeyRE = regexp.MustCompile(
	`(?i)[\s'"?&;,({=]([\w.-]*(?:passw(?:or)?d|secret|token|api[_-]?key|access[_-]?key|auth|cookie)[\w.-]*)`)

// shortFlagCredentialREs cover clients that take a password in a short
// flag, where the flag alone says nothing (psql -p is a port). Case
// matters: mysql -P is a port too. The group is the value's first character.
var shortFlagCredentialREs = []*regexp.Regexp{
	regexp.MustCompile(`\b(?:mysql|mariadb)[\w-]*\b` + sameCommand + `\s-p(\S)`),
	regexp.MustCompile(`\b(?:sshpass|mongo|mongosh|mongodump|mongorestore|mongoexport|mongoimport)\b` + sameCommand + `\s-p\s*(\S)`),
	regexp.MustCompile(`\b(?:redis|valkey|keydb)-(?:cli|benchmark)\b` + sameCommand + `\s-a\s*(\S)`),
	regexp.MustCompile(`\bcurl\b` + sameCommand + `\s(?:-u\s*|--user[=\s])(\S)`),
	regexp.MustCompile(`\s--pass(?:phrase)?[=\s](\S)`),
}

const sameCommand = `(?:'[^']*'|"[^"]*"|[^|;&\n])*?`

var (
	// The user may be empty and the password hold an unescaped @.
	userinfoRE = regexp.MustCompile(`(//[^/\s:@?#]*:)([^@\s]+(?:@[^@/\s]*)*)@`)
	// http://host:3000/a@b has a port there, not a password.
	portRE = regexp.MustCompile(`^\d{1,5}[/?#]`)
	// A lone http(s) user is where a token goes. Other schemes put a login
	// name there (ssh://git@host, postgres://app@db).
	tokenUserRE = regexp.MustCompile(`(?i)(https?://)([^/\s:@?#'"]+)@`)
	// The argument after this is a script, not a value.
	scriptFlagRE = regexp.MustCompile(`(?:^|\s)-[a-zA-Z]*c\s*$`)
)

// Command redacts a command line given as one string. Only the
// credential-shaped parts are replaced.
func Command(cmd string) string {
	for _, re := range shortFlagCredentialREs {
		cmd = maskValues(cmd, re, func(s string, m []int, outer string) (int, int) {
			return m[2], wordEnd(s, m[2], outer)
		})
	}
	cmd = maskValues(cmd, secretKeyRE, keyValue)
	cmd = userinfoRE.ReplaceAllStringFunc(cmd, func(u string) string {
		m := userinfoRE.FindStringSubmatch(u)
		if portRE.MatchString(m[2]) {
			return u
		}
		return m[1] + Mask + "@"
	})
	return tokenUserRE.ReplaceAllStringFunc(cmd, func(u string) string {
		m := tokenUserRE.FindStringSubmatch(u)
		if m[2] == "git" {
			return u
		}
		return m[1] + Mask + "@"
	})
}

// maskValues masks the span value returns for each match of re; an empty
// span masks nothing. outer is the quote the match ends inside of, or "".
func maskValues(cmd string, re *regexp.Regexp, value func(s string, m []int, outer string) (from, to int)) string {
	s := " " + cmd // so a name at the start has a character before it
	var out strings.Builder
	outer, scanned, done := "", 0, 0
	for pos := 0; pos < len(s); {
		m := re.FindStringSubmatchIndex(s[pos:])
		if m == nil {
			break
		}
		for i := range m {
			m[i] += pos
		}
		for ; scanned < m[2]; scanned++ {
			switch c := s[scanned : scanned+1]; {
			case c == `\` && outer != "'":
				scanned++
			case c == outer:
				outer = ""
			case outer == "" && (c == "'" || c == `"`):
				outer = c
			}
		}
		from, to := value(s, m, outer)
		if to <= from {
			pos = m[1]
			continue
		}
		out.WriteString(s[done:from] + Mask)
		done, pos = to, to
	}
	return (out.String() + s[done:])[1:]
}

// keyValue is the span of the value of the name a secretKeyRE match found.
func keyValue(s string, m []int, outer string) (int, int) {
	name, end := strings.ToLower(s[m[2]:m[3]]), m[3]
	before := s[m[2]-1]
	quote := quoteAt(s, m[2]-1)
	if quote == `"` && s[m[2]-2] == '\\' {
		quote = `\"`
	}
	rest := s[end:]
	spaces := func(i int) int { return i + len(s[i:]) - len(strings.TrimLeft(s[i:], " \t"+litSpace)) }

	header := strings.HasPrefix(rest, ":")
	if strings.Contains(name, "cookie") && !header {
		return 0, 0
	}
	switch next := spaces(end); {
	case quote != "" && strings.HasPrefix(rest, quote):
		// "password": "x"
		colon := spaces(end + len(quote))
		if !strings.HasPrefix(s[colon:], ":") {
			return 0, 0
		}
		from := spaces(colon + 1)
		if q := quoteAt(s, from); q != "" {
			return from + len(q), closing(s, from+len(q), q, "")
		}
		if strings.HasPrefix(s[from:], `\"`) {
			return from + 2, closing(s, from+2, `\"`, "")
		}
		return from, until(s, from, ",} \t\n")
	case (before == '?' || before == '&') && strings.HasPrefix(rest, "="):
		return end + 1, until(s, end+1, "&# \t\n\f'\"")
	case quote != "" && (header || strings.HasPrefix(rest, "=") && !opensScript(s[:m[2]-1])):
		// 'X-Api-Key: x y', "TOKEN=x y"
		from := spaces(end + 1)
		return from, closing(s, from, quote, "")
	case strings.HasPrefix(rest, "="):
		return end + 1, wordEnd(s, end+1, outer)
	case header:
		from := spaces(end + 1)
		if !strings.Contains(name, "authorization") {
			// "secret: not found" is prose.
			if from > end+1 && !strings.HasPrefix(rest[1:], litSpace) {
				return 0, 0
			}
			return from, wordEnd(s, from, outer)
		}
		to := wordEnd(s, from, outer)
		if to < len(s) && s[to] == ' ' {
			to = wordEnd(s, to+1, outer) // Bearer x
		}
		return from, to
	case next > end && strings.HasPrefix(s[next:], "="):
		// PASSWORD = 'x'
		from := spaces(next + 1)
		return from, wordEnd(s, from, outer)
	case rest != "" && isSpace(rest[0]) && isSpace(before):
		return end + 1, wordEnd(s, end+1, outer)
	}
	return 0, 0
}

// wordEnd is the end of the shell word that starts at start, inside outer.
func wordEnd(s string, start int, outer string) int {
	i := start
	for i < len(s) && !isSpace(s[i]) && (outer == "" || !strings.HasPrefix(s[i:], outer)) {
		q := quoteAt(s, i)
		if q == "" && outer == `"` && strings.HasPrefix(s[i:], `\"`) {
			q = `\"`
		}
		if q == "" {
			if s[i] == '\\' {
				i++
			}
			i++
			continue
		}
		to := closing(s, i+len(q), q, outer)
		if to < len(s) {
			i = to + len(q)
			continue
		}
		if i == start && outer == "" {
			return until(s, i, "\n\f") // never closed, as in a cut-off message
		}
		i += len(q)
	}
	return min(i, len(s))
}

// closing is the index of the quote q that ends the text at i, or len(s)
// when there is none before outer.
func closing(s string, i int, q, outer string) int {
	for ; i < len(s); i++ {
		if strings.HasPrefix(s[i:], q) {
			return i
		}
		if outer != "" && strings.HasPrefix(s[i:], outer) {
			break
		}
		if q == `"` && s[i] == '\\' {
			i++
		}
	}
	return len(s)
}

// opensScript reports whether a quote after s starts a -c argument.
func opensScript(s string) bool {
	return scriptFlagRE.MatchString(strings.TrimSuffix(s[max(0, len(s)-32):], `\`))
}

func quoteAt(s string, i int) string {
	if i < len(s) && (s[i] == '\'' || s[i] == '"') {
		return s[i : i+1]
	}
	return ""
}

func until(s string, i int, chars string) int {
	if n := strings.IndexAny(s[i:], chars); n >= 0 {
		return i + n
	}
	return len(s)
}

func isSpace(c byte) bool { return strings.IndexByte(" \t\n\f\r\v", c) >= 0 }

// argvSep is whitespace to the patterns above, so a flag and its value in
// separate arguments are matched.
const argvSep = "\f"

// litSpace stands for a space inside an argument, which ends no word there.
const litSpace = "\ue000"

// literal hides from the patterns what a shell would act on and an argument
// of its own doesn't.
var (
	literalChars = []string{" ", litSpace, "\t", "\ue001", "\n", "\ue002", "\f", "\ue003", "\r", "\ue004", "\v", "\ue005",
		"'", "\ue006", `"`, "\ue007", `\`, "\ue008", ";", "\ue009", "|", "\ue00a", "&", "\ue00b"}
	literal   = strings.NewReplacer(literalChars...)
	unliteral = strings.NewReplacer(reversed(literalChars)...)
)

func reversed(in []string) []string {
	out := make([]string, len(in))
	for i, s := range in {
		out[len(in)-1-i] = s
	}
	return out
}

// Argv redacts a command given as separate arguments, in a new slice: what
// Command finds within each, and values that are the rest of an argument
// ("PASSWORD=two words") or the next one.
func Argv(argv []string) []string {
	if len(argv) == 0 {
		return argv
	}
	args := make([]string, len(argv))
	scripts := map[int]string{}
	for i, a := range argv {
		a = Command(a)
		if i > 0 && strings.Contains(a, " ") && scriptFlagRE.MatchString(argv[i-1]) {
			scripts[i], a = a, "script"
		}
		args[i] = literal.Replace(a)
	}
	out := strings.Split(Command(strings.Join(args, argvSep)), argvSep)
	for i := range out {
		if s, ok := scripts[i]; ok && out[i] == "script" {
			out[i] = s
			continue
		}
		out[i] = unliteral.Replace(out[i])
	}
	return out
}
