// Package redact strips credentials typed inline on command lines, for
// every place a command is shown to someone who may not read secrets.
package redact

import (
	"regexp"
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
