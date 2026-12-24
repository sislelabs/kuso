package failures

import (
	"regexp"
	"strings"
	"unicode"
)

// CSI (colours, cursor moves), OSC (titles, links), then any other
// two-character escape.
var escapeRE = regexp.MustCompile(`\x1b\[[0-9:;<=>?]*[ -/]*[@-~]|\x1b\][^\x07\x1b\n]*(?:\x07|\x1b\\)?|\x1b[ -/]*[0-~]`)

// StripEscapes removes terminal escape sequences and control characters
// from log text shown outside a terminal. Newlines and tabs stay.
func StripEscapes(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			return -1
		}
		return r
	}, escapeRE.ReplaceAllString(s, ""))
}

func stripLines(lines []string) []string {
	out := make([]string, len(lines))
	for i, l := range lines {
		out[i] = StripEscapes(l)
	}
	return out
}
