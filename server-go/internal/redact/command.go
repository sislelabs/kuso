package redact

// mcp/redact/command.go is a copy of this file: that module can't import
// this one. TestMCPCopyMatches compares them.

import (
	"regexp"
	"slices"
	"strings"
)

// Mask replaces a redacted value. It equals the env mask the API uses.
const Mask = "••••••••"

// secretKeyRE finds a name that may say its value is a credential, after a
// word break, a quote, a URL or list separator, or another key's "="
// (--header=Authorization: x). keyValue drops the ones secretName doesn't
// confirm.
var secretKeyRE = regexp.MustCompile(
	`(?i)[\s'"?&;:,({=#]([\w.-]*(?:passw(?:or)?d|passphrase|secret|token|api[_-]?key|access[_-]?key|auth|cookie|pass|pwd|key|cred|sig)[\w.-]*)`)

var (
	// strongNameRE names a credential wherever it stands in a name.
	strongNameRE = regexp.MustCompile(`(?i)passw(?:or)?d|passphrase|secret|token|api[_-]?key|access[_-]?key|auth|cookie`)
	// notStrongRE is what only looks like one of those.
	notStrongRE = regexp.MustCompile(`(?i)tokeni[sz](?:e[ds]?|ers?|ing|ations?)|authors?\b|authored`)
	// settingWordRE ends the name of a setting about a credential
	// (--token-ttl), which holds none itself.
	settingWordRE = regexp.MustCompile(`^(?i:ttl|mode|expiry|expires|expiration|lifetime|timeout)$`)
	// urlKeyRE is a query parameter that signs or opens the address.
	urlKeyRE   = regexp.MustCompile(`(?i)^(?:key|sig|(?:[\w.-]+-)?signature)$`)
	nameWordRE = regexp.MustCompile(`[A-Z]?[a-z]+|[A-Z]+|\d+`)
	// plainKeyRE is the word before "key" in names that hold no credential.
	plainKeyRE = regexp.MustCompile(`^(?:sort|primary|foreign|partition|cache|public|publishable|group|order|unique|idempotency|row|index|shard|routing|object|range|by)$`)
)

// secretName reports whether a name says its value is a credential. weak: it
// is one of the short words (pass, pwd, key, credentials), which say so only
// at the end of a name and are common in prose.
func secretName(name string) (ok, weak bool) {
	words := nameWordRE.FindAllString(name, -1)
	for len(words) > 1 && words[len(words)-1][0] <= '9' {
		words = words[:len(words)-1] // DB_PASS2
	}
	if len(words) == 0 || settingWordRE.MatchString(words[len(words)-1]) {
		return false, false
	}
	if strongNameRE.MatchString(notStrongRE.ReplaceAllString(name, "")) {
		return true, false
	}
	prev := ""
	if len(words) > 1 {
		prev = strings.ToLower(words[len(words)-2])
	}
	switch strings.ToLower(words[len(words)-1]) {
	case "pass", "dbpass", "smtppass", "userpass", "storepass", "keypass", "creds", "credential", "credentials":
		return true, true
	case "pwd":
		return name != "PWD", true // the shell's own
	case "key":
		return prev != "" && !plainKeyRE.MatchString(prev) || name == "--key" || name == "KEY", true
	}
	return false, false
}

// shortFlagCredentialREs cover clients that take a password in a short
// flag, where the flag alone says nothing (psql -p is a port). Case
// matters: mysql -P is a port too. The group is the value's first character.
var shortFlagCredentialREs = []*regexp.Regexp{
	regexp.MustCompile(`\b(?:mysql|mariadb)[\w-]*\b` + sameCommand + `\s-p(\S)`),
	regexp.MustCompile(`\b(?:sshpass|mongo|mongosh|mongodump|mongorestore|mongoexport|mongoimport)\b` + sameCommand + `\s-p\s*(\S)`),
	regexp.MustCompile(`\b(?:redis|valkey|keydb)-(?:cli|benchmark)\b` + sameCommand + `\s-a\s*(\S)`),
	regexp.MustCompile(`\bcurl\b` + sameCommand + `\s(?:-u\s*|--user[=\s])(\S)`),
	regexp.MustCompile(`\s--pass(?:phrase)?[=\s](\S)`),
	regexp.MustCompile(`\b(?:docker|podman|nerdctl|buildah|skopeo|oras|crane|helm\s+registry)(?:\s+-\S+(?:\s+[^\s-]\S*)?)*?\s+login\b` + sameCommand + `\s-p\s*(\S)`),
	// Without a "=" it names a cookie file.
	regexp.MustCompile(`\bcurl\b` + sameCommand + `\s(?:-b\s*|--cookie[=\s])(["']?[^\s=;&|"']+=)`),
	regexp.MustCompile(`\bopenssl\b` + sameCommand + `\s-(?:[kK]|hmac)\s+(\S)`),
	regexp.MustCompile(`--password-stdin\b` + sameCommand + `<<<\s*(\S)`),
}

// echoedRE finds a credential printed into a command that reads it from
// stdin; the group is all of what is printed.
var echoedRE = regexp.MustCompile(`\b(?:echo|printf)\s+((?:'[^']*'|"[^"]*"|[^|;&\n'"])*?)\s*\|` + sameCommand + `\s--(?:password-stdin|with-token)\b`)

const sameCommand = `(?:'[^']*'|"[^"]*"|[^|;&\n])*?`

var (
	// The user may be empty and the password hold an unescaped @.
	userinfoRE = regexp.MustCompile(`(//[^/\s:@?#]*:)([^@\s]+(?:@[^@/\s]*)*)@`)
	userRE     = regexp.MustCompile(`//[^/\s:@?#]*:`)
	// http://host:3000/a@b has a port there, not a password.
	portRE = regexp.MustCompile(`^\d{1,5}[/?#]`)
	// A lone http(s) user is where a token goes. Other schemes put a login
	// name there (ssh://git@host, postgres://app@db).
	tokenUserRE = regexp.MustCompile(`(?i)(https?://)([^/\s:@?#'"]+)@`)
	// Webhooks whose path is the credential.
	pathSecretRE  = regexp.MustCompile(`(?i)(//hooks\.slack(?:-gov)?\.com/(?:services|workflows|triggers)/|//api\.telegram\.org/(?:file/)?bot|//(?:\w+\.)?discord(?:app)?\.com/api/(?:v\d+/)?webhooks/|//hooks\.zapier\.com/hooks/|//[\w-]+\.webhook\.office\.com/webhookb2/|//outlook\.office(?:365)?\.com/webhook/|//hc-ping\.com/)([^\s?#'"&;|<>)\x60\x{e000}-\x{e00b}]+)`)
	opensslPassRE = regexp.MustCompile(`\s--?(?:[\w-]+-)?pass(?:in|out)?\s+["']?pass:(\S)`)
	// openssl's -pass also takes where to read the password from.
	passSourceRE = regexp.MustCompile(`^["']?(?:pass:|env:|file:|fd:|stdin\b)`)
	// What follows a bare word like "password" and is no value of it: a flag,
	// the end of a ${{ db.PASSWORD }}, or the rest of a sentence.
	notValueRE = regexp.MustCompile(`^(?:\}\}|--[a-zA-Z]|-[a-zA-Z](?:\s|$)|(?:reset|changed?|rotated?|rotation|updated?|expired)(?:\s|$))`)
	// The argument after this is a script, not a value.
	scriptFlagRE = regexp.MustCompile(`(?:^|\s)-[a-zA-Z]*c\s*$`)
)

// maxLen bounds the time taken: finding where quotes and $(...) end is
// quadratic on hostile text. Anything longer is masked whole.
const maxLen = 64 << 10

// Command redacts a command line given as one string. Only the
// credential-shaped parts are replaced.
func Command(cmd string) string {
	if len(cmd) > maxLen {
		return Mask
	}
	return maskSpans(cmd, commandSpans(cmd, keyValue))
}

// commandSpans finds what to mask; named returns the span of the value of a
// name that says it is a credential. Every rule reads the original text and
// what any of them finds is masked: run one after another, one's mask hid the
// next one's match.
func commandSpans(cmd string, named func(s string, m []int, outer string) (int, int)) []span {
	var spans []span
	for _, re := range shortFlagCredentialREs {
		spans = append(spans, valueSpans(cmd, re, func(s string, m []int, outer string) (int, int) {
			return m[2], wordEnd(s, m[2], outer)
		})...)
	}
	spans = append(spans, valueSpans(cmd, opensslPassRE, func(s string, m []int, outer string) (int, int) {
		if q := quoteAt(s, m[2]-len(`"pass:`)); q != "" && q == outer {
			return m[2], closing(s, m[2], q, "")
		}
		return m[2], wordEnd(s, m[2], outer)
	})...)
	spans = append(spans, valueSpans(cmd, echoedRE, func(_ string, m []int, _ string) (int, int) {
		return m[2], m[3]
	})...)
	spans = append(spans, valueSpans(cmd, secretKeyRE, named)...)
	spans = append(spans, pathSecretSpans(cmd)...)
	for _, m := range userinfoRE.FindAllStringSubmatchIndex(cmd, -1) {
		// A port isn't a password, but a later URL in the same word may hold
		// one: http://h:80/,postgres://u:p@db
		for from := m[4]; ; {
			if !portRE.MatchString(cmd[from:m[5]]) {
				spans = append(spans, span{from, m[5]})
				break
			}
			next := userRE.FindStringIndex(cmd[from:m[5]])
			if next == nil {
				break
			}
			from += next[1]
		}
	}
	for _, m := range tokenUserRE.FindAllStringSubmatchIndex(cmd, -1) {
		if cmd[m[4]:m[5]] != "git" {
			spans = append(spans, span{m[4], m[5]})
		}
	}
	return spans
}

type span struct{ from, to int }

// pathSecretSpans finds the secret part of webhook addresses, leaving the
// Telegram method after it.
func pathSecretSpans(s string) []span {
	var spans []span
	for _, m := range pathSecretRE.FindAllStringSubmatchIndex(s, -1) {
		from, to := m[4], m[5]
		if strings.HasSuffix(strings.ToLower(s[m[2]:m[3]]), "bot") {
			to = min(to, until(s, from, "/"))
		}
		spans = append(spans, span{from, to})
	}
	return spans
}

func maskSpans(s string, spans []span) string {
	slices.SortFunc(spans, func(a, b span) int { return a.from - b.from })
	var out strings.Builder
	done := 0
	for i := 0; i < len(spans); {
		from, to := spans[i].from, spans[i].to
		for i++; i < len(spans) && spans[i].from <= to; i++ {
			to = max(to, spans[i].to)
		}
		out.WriteString(s[done:from] + Mask)
		done = to
	}
	return out.String() + s[done:]
}

// valueSpans collects the span value returns for each match of re; an empty
// one is left out. outer is the quote the match ends inside of, or "".
func valueSpans(cmd string, re *regexp.Regexp, value func(s string, m []int, outer string) (from, to int)) []span {
	s := " " + cmd // so a name at the start has a character before it
	var spans []span
	outer, scanned := "", 0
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
		spans = append(spans, span{from - 1, to - 1})
		pos = to
	}
	return spans
}

// keyValue is the span of the value of the name a secretKeyRE match found.
func keyValue(s string, m []int, outer string) (int, int) {
	name, end := strings.ToLower(s[m[2]:m[3]]), m[3]
	ok, weak := secretName(s[m[2]:m[3]])
	before := s[m[2]-1]
	inURL := before == '?' || before == '&' || before == '#'
	if !ok && !(inURL && urlKeyRE.MatchString(name)) {
		return 0, 0
	}
	flag := strings.HasPrefix(name, "-")
	quote := quoteAt(s, m[2]-1)
	if quote == `"` && s[m[2]-2] == '\\' {
		quote = `\"`
	}
	rest := s[end:]
	spaces := func(i int) int { return i + len(s[i:]) - len(strings.TrimLeft(s[i:], " \t"+litSpace)) }

	header := strings.HasPrefix(rest, ":") && !(weak && !strings.ContainsAny(name, "_-."))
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
	case inURL && strings.HasPrefix(rest, "="):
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
	case rest != "" && isSpace(rest[0]) && (isSpace(before) && (flag || !weak) || before == ':' && name[0] == '_'):
		if weak && passSourceRE.MatchString(strings.TrimSpace(rest)) {
			return 0, 0
		}
		if !flag && notValueRE.MatchString(rest[1:]) {
			return 0, 0
		}
		return end + 1, wordEnd(s, end+1, outer)
	}
	return 0, 0
}

// wordEnd is the end of the shell word that starts at start, inside outer.
func wordEnd(s string, start int, outer string) int {
	i := start
	for i < len(s) && !isSpace(s[i]) && (outer == "" || !strings.HasPrefix(s[i:], outer)) {
		if to := substitutionEnd(s, i, outer); to > i {
			i = to
			continue
		}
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

// substitutionEnd is where the $(...), ${...} or `...` that starts at i ends,
// or i when none does. One that is never closed ends with its line or
// argument, or at outer.
func substitutionEnd(s string, i int, outer string) int {
	var open, shut byte
	start := i
	switch {
	case strings.HasPrefix(s[i:], "$("):
		open, shut, i = '(', ')', i+2
	case strings.HasPrefix(s[i:], "${"):
		open, shut, i = '{', '}', i+2
	case s[i] == '`':
		shut, i = '`', i+1
	default:
		return start
	}
	// "$(...)" starts its quotes over; in '...' the ' ends it.
	lineEnd, lastShut := i, 0
	for depth := 1; i < len(s) && s[i] != '\n' && s[i] != argvSep[0]; i++ {
		if i >= lineEnd { // the first line, or past an escaped newline
			lineEnd = until(s, i, "\n"+argvSep)
			lastShut = i + strings.LastIndexByte(s[i:lineEnd], shut)
		}
		switch q := quoteAt(s, i); {
		case q != "":
			to := -1
			if i+1 < lineEnd {
				to = strings.Index(s[i+1:lineEnd], q)
			}
			if to >= 0 && (q != outer || q == `"` && lastShut > i) {
				i += 1 + to
			} else if q == outer {
				return i
			}
		case s[i] == '\\':
			i++
		case s[i] == shut:
			if depth--; depth == 0 {
				return i + 1
			}
		case s[i] == open:
			depth++
		}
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
		if q == `"` {
			if to := substitutionEnd(s, i, q); to > i {
				i = to - 1
			} else if s[i] == '\\' {
				i++
			}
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
	joined := strings.Join(args, argvSep)
	if len(joined) > maxLen {
		for i := range args {
			args[i] = Mask
		}
		return args
	}
	out := strings.Split(Command(joined), argvSep)
	for i := range out {
		if s, ok := scripts[i]; ok && out[i] == "script" {
			out[i] = s
			continue
		}
		out[i] = unliteral.Replace(out[i])
	}
	return out
}
