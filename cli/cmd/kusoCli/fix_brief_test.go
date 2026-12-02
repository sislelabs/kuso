package kusoCli

import (
	"strings"
	"testing"
)

// A deploy that serves but regressed has no failed build; `why` explains it
// with the fix brief.
func TestBuildWhyExplainsARegressedDeploy(t *testing.T) {
	t.Cleanup(func() { outputFormat = "table" })
	brief := `{"status":"failing","problem":"the deploy check found a regression: 12.0% of requests answered 5xx",
		"firstBad":{"id":"b2","status":"succeeded"},"lastGood":{"id":"b1","status":"succeeded"},"commitRange":"aaaaaaa..bbbbbbb",
		"commits":[{"sha":"bbbbbbbbbbbb","message":"Rewrite checkout","author":"ivo"}],"files":["src/checkout.ts"],
		"configChanges":[{"at":"2026-12-01T11:00:00Z","summary":"env set STRIPE_KEY (secret)","names":["STRIPE_KEY"],"actor":"ivo"}],
		"imageFrom":"t1","imageTo":"t2","addonUpdates":[],"nodes":["worker-2"],
		"next":{"kind":"rollback","command":"kuso build rollback p web --previous","why":"build b1 worked"}}`
	scriptedServer(t, []scriptedResp{
		{200, `[{"id":"b2","status":"succeeded"},{"id":"b1","status":"succeeded"}]`},
		{200, envsJSON(t, `{"state":"running"}`)},
		{200, brief},
	})
	out := captureStdout(t, func() {
		if _, err := runRoot(t, "build", "why", "p", "web"); err != nil {
			t.Fatal(err)
		}
	})
	for _, want := range []string{
		"the deploy check found a regression",
		"What changed since the last good build (b1 → b2):",
		"commits aaaaaaa..bbbbbbb: 1 commits, 1 files",
		"bbbbbbb Rewrite checkout (ivo)",
		"files: src/checkout.ts",
		"configuration: env set STRIPE_KEY (secret) by ivo",
		"image: t1 → t2",
		"nodes: worker-2",
		"Next: rollback",
		"run: kuso build rollback p web --previous",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
}
