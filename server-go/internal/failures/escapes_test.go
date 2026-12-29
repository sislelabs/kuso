package failures

import (
	"strings"
	"testing"
)

func TestStripEscapes(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"\x1b[31merror\x1b[0m: x":                     "error: x",
		"\x1b[38;2;1;2;3mrgb\x1b[39m":                 "rgb",
		"\x1b[2K\x1b[1Gdone":                          "done",
		"\x1b]8;;https://a.b\x07link\x1b]8;;\x1b\\ x": "link x",
		"bell\a nul\x00 del\x7f cr\r":                 "bell nul del cr",
		"a\n\tb ✅ [31m kept":                          "a\n\tb ✅ [31m kept",
	} {
		if got := StripEscapes(in); got != want {
			t.Errorf("StripEscapes(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestClassify_ColouredLine(t *testing.T) {
	t.Parallel()
	c := Classify([]string{"#12 \x1b[31mERROR: process \"/bin/sh -c npm run build\" did not complete successfully: exit code: 1\x1b[0m"}, Signal{})
	if c.LineHint == "" || strings.Contains(c.Summary+c.LineHint, "\x1b") {
		t.Errorf("summary %q, line %q keep the colour codes", c.Summary, c.LineHint)
	}
}
