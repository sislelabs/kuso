package kusoCli

import (
	"strings"
	"testing"
)

// A finished pod of an earlier version is marked, so it doesn't read as
// one of the pods serving now (AG-13).
func TestServicePodsMarksPodsNotServing(t *testing.T) {
	t.Cleanup(func() { outputFormat = "table" })
	scriptedServer(t, []scriptedResp{{200, `{"namespace":"kuso","pods":[` +
		`{"name":"web-new","phase":"Running","ready":true,"current":true},` +
		`{"name":"web-old","phase":"Failed","ready":false,"current":false},` +
		`{"name":"web-legacy","phase":"Running","ready":true}]}`}})
	out, err := grabStdout(func() error { _, err := runRoot(t, "service", "pods", "shop", "web"); return err })
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(out, "\n") {
		old := strings.Contains(line, "(not current)")
		switch {
		case strings.Contains(line, "web-old") && !old, strings.Contains(line, "web-new") && old, strings.Contains(line, "web-legacy") && old:
			t.Errorf("line %q", line)
		}
	}
	if !strings.Contains(out, "web-old") {
		t.Errorf("the old pod is gone from the list:\n%s", out)
	}
}
