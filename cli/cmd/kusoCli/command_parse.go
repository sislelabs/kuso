package kusoCli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"path"
	"regexp"
	"strings"
)

// parseCommand turns a command-line flag (--cmd, --release-cmd) into the
// argv kuso stores. Nothing is ever dropped: a plain command is split into
// words, and one that uses shell syntax (pipes, &&, ;, redirects, $VAR,
// $(…), a leading VAR=x) is stored as `sh -c '<line>'`, because the
// container runs an argv with no shell in between. An unbalanced quote is
// an error.
func parseCommand(flag, line string) ([]string, error) {
	line = strings.TrimSpace(line)
	if line == "" {
		return nil, fmt.Errorf("%s is empty", flag)
	}
	words, shell, err := splitWords(line)
	if err != nil {
		return nil, fmt.Errorf("%s: %w in %q", flag, err, line)
	}
	if shell {
		return []string{"sh", "-c", line}, nil
	}
	return words, nil
}

// parseArgvFlag reads a repeatable argv flag (--command): repeated values
// are the argv as is; a single value is a command line, or the older
// comma-separated argv. A lone "" means clear.
func parseArgvFlag(flag string, vals []string) ([]string, error) {
	if len(vals) != 1 {
		return append([]string{}, vals...), nil
	}
	v := strings.TrimSpace(vals[0])
	if v == "" {
		return []string{}, nil
	}
	if comma := strings.IndexByte(v, ','); comma > 0 && !strings.ContainsAny(v[:comma], " \t\n'\"") {
		return strings.Split(v, ","), nil
	}
	return parseCommand(flag, v)
}

// shellArgv renders an argv as JSON, so quoting is never ambiguous.
func shellArgv(argv []string) string {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(argv)
	return strings.TrimSpace(b.String())
}

var assignmentRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)

// shellBuiltins exist only inside a shell: as argv[0] there is no binary to
// run (`exit 3` fails to start instead of exiting 3).
var shellBuiltins = map[string]bool{
	"exit": true, "cd": true, "export": true, "source": true, ".": true, "exec": true, "set": true,
	"unset": true, "eval": true, "trap": true, "ulimit": true, "umask": true, "wait": true, "alias": true,
	"readonly": true, "shift": true, "return": true,
}

func isShellName(word string) bool {
	switch path.Base(word) {
	case "sh", "bash", "ash", "dash", "zsh", "ksh":
		return true
	}
	return false
}

// splitWords splits a line the way a POSIX shell does and reports whether
// it needs a shell to mean what it says. `$` and backticks inside double
// quotes don't count when the command already is a shell: they belong to
// the inner script.
func splitWords(line string) (words []string, shell bool, err error) {
	var cur strings.Builder
	inWord, dqExpand := false, false
	flush := func() {
		if inWord {
			words = append(words, cur.String())
			cur.Reset()
			inWord = false
		}
	}
	for i := 0; i < len(line); i++ {
		c := line[i]
		switch c {
		case ' ', '\t', '\r':
			flush()
		case '\n', ';', '&', '|', '<', '>':
			shell = true
			flush()
		case '(':
			if !inWord {
				shell = true
			}
			inWord = true
			cur.WriteByte(c)
		case '`':
			shell, inWord = true, true
			cur.WriteByte(c)
		case '$':
			if expands(line[i+1:]) {
				shell = true
			}
			inWord = true
			cur.WriteByte(c)
		case '\\':
			inWord = true
			if i+1 < len(line) {
				i++
				cur.WriteByte(line[i])
			}
		case '\'':
			end := strings.IndexByte(line[i+1:], '\'')
			if end < 0 {
				return nil, false, fmt.Errorf("unbalanced single quote")
			}
			inWord = true
			cur.WriteString(line[i+1 : i+1+end])
			i += end + 1
		case '"':
			inWord = true
			closed := false
			for i++; i < len(line); i++ {
				if line[i] == '"' {
					closed = true
					break
				}
				switch {
				case line[i] == '\\' && i+1 < len(line) && strings.IndexByte("\"\\$`", line[i+1]) >= 0:
					i++
				case line[i] == '`', line[i] == '$' && expands(line[i+1:]):
					dqExpand = true
				}
				cur.WriteByte(line[i])
			}
			if !closed {
				return nil, false, fmt.Errorf("unbalanced double quote")
			}
		default:
			inWord = true
			cur.WriteByte(c)
		}
	}
	flush()
	if len(words) > 0 {
		if assignmentRe.MatchString(words[0]) || shellBuiltins[words[0]] {
			shell = true
		}
		if dqExpand && !isShellName(words[0]) {
			shell = true
		}
	}
	return words, shell, nil
}

func expands(rest string) bool {
	if rest == "" {
		return false
	}
	c := rest[0]
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' ||
		strings.IndexByte("{(_?$@*", c) >= 0
}
