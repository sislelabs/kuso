package handlers

import "strings"

// sqlDialect is whose lexer sqlCode follows.
type sqlDialect int

const (
	dialectPostgres sqlDialect = iota
	dialectClickHouse
)

// sqlCode returns q as the statement filters read it, in one pass, so that a
// comment marker inside a string can't hide what follows it. Comments become
// a space. Postgres strings and quoted names stay as they are: a function
// may run the text of a string. ClickHouse strings become empty and quoted
// names `name`, with ? for a name that holds an escape. refused says why a
// query can't be read the same way on every server version.
func sqlCode(q string, d sqlDialect) (code, refused string) {
	var out strings.Builder
	ch := d == dialectClickHouse
	for i := 0; i < len(q); {
		rest := q[i:]
		switch c := q[i]; {
		case strings.HasPrefix(rest, "--"), ch && (strings.HasPrefix(rest, "#!") || strings.HasPrefix(rest, "# ")):
			n := strings.IndexByte(rest, '\n')
			if n < 0 {
				n = len(rest)
			}
			out.WriteByte(' ')
			i += n
		case strings.HasPrefix(rest, "/*"):
			n, nested := blockCommentLen(rest)
			if ch && nested {
				return "", "a comment inside a comment"
			}
			out.WriteByte(' ')
			i += n
		case c == '\'':
			escapes := ch || i > 0 && (q[i-1] == 'e' || q[i-1] == 'E') && (i == 1 || !isSQLWord(q[i-2]))
			n := quotedLen(rest, escapes)
			if ch {
				out.WriteString("''")
			} else {
				out.WriteString(rest[:n])
			}
			i += n
		case c == '"', ch && c == '`':
			n := quotedLen(rest, ch)
			switch name := strings.Trim(rest[:n], rest[:1]); {
			case !ch:
				out.WriteString(rest[:n])
			case strings.ContainsAny(name, "\\`\""):
				out.WriteString("`?`")
			default:
				out.WriteString("`" + name + "`")
			}
			i += n
		case c == '$':
			n := dollarQuotedLen(rest)
			switch {
			case n == 0:
				out.WriteByte(c)
				n = 1
			case ch:
				out.WriteString("''")
			default:
				out.WriteString(rest[:n])
			}
			i += n
		case isSQLWord(c):
			n := 1
			for n < len(rest) && (isSQLWord(rest[n]) || rest[n] == '$') {
				n++
			}
			out.WriteString(rest[:n])
			i += n
		case ch && (strings.HasPrefix(rest, "‘") || strings.HasPrefix(rest, "’") || strings.HasPrefix(rest, "“") || strings.HasPrefix(rest, "”")):
			return "", "a curly quote; use ' or \""
		default:
			out.WriteByte(c)
			i++
		}
	}
	return out.String(), ""
}

func isSQLWord(c byte) bool {
	return c == '_' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

// blockCommentLen is the length of the comment s starts with, nested ones
// included, and whether it holds any.
func blockCommentLen(s string) (n int, nested bool) {
	depth := 0
	for i := 0; i < len(s); {
		switch {
		case strings.HasPrefix(s[i:], "/*"):
			nested = nested || depth > 0
			depth++
			i += 2
		case strings.HasPrefix(s[i:], "*/"):
			depth--
			i += 2
			if depth == 0 {
				return i, nested
			}
		default:
			i++
		}
	}
	return len(s), nested
}

// quotedLen is the length of the quoted run s starts with. A doubled quote
// stays inside it.
func quotedLen(s string, backslash bool) int {
	for i := 1; i < len(s); i++ {
		switch {
		case s[i] == '\\' && backslash:
			i++
		case s[i] == s[0]:
			if i+1 < len(s) && s[i+1] == s[0] {
				i++
				continue
			}
			return i + 1
		}
	}
	return len(s)
}

// dollarQuotedLen is the length of the $tag$…$tag$ string s starts with, 0
// when it starts with none.
func dollarQuotedLen(s string) int {
	end := 1
	for end < len(s) && isSQLWord(s[end]) {
		end++
	}
	if end == len(s) || s[end] != '$' {
		return 0
	}
	tag := s[:end+1]
	n := strings.Index(s[len(tag):], tag)
	if n < 0 {
		return 0
	}
	return len(tag)*2 + n
}
