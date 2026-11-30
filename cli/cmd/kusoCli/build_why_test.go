package kusoCli

import (
	"encoding/json"
	"strings"
	"testing"
)

// A build that deployed but whose pods crash is explained, and -o json
// always prints an object.
func TestBuildWhyExplainsAFailingRollout(t *testing.T) {
	t.Cleanup(func() { outputFormat = "table" })
	why := func(script ...scriptedResp) map[string]any {
		scriptedServer(t, script)
		out := captureStdout(t, func() {
			if _, err := runRoot(t, "build", "why", "p", "web", "-o", "json"); err != nil {
				t.Fatal(err)
			}
		})
		var got map[string]any
		if err := json.Unmarshal([]byte(out), &got); err != nil {
			t.Fatalf("%v: %q", err, out)
		}
		return got
	}
	builds := scriptedResp{200, `[{"id":"b1","status":"succeeded"}]`}
	got := why(builds, scriptedResp{200, envsJSON(t, `{"state":"rollout_failing","stateDetail":"exit code 1"}`)})
	if b, _ := json.Marshal(got); got["status"] != "rollout_failing" || !strings.Contains(string(b), "Exit code 1") {
		t.Errorf("got %s", b)
	}
	if got := why(builds, scriptedResp{200, envsJSON(t, `{"state":"running"}`)}); got["status"] != "ok" {
		t.Errorf("got %v", got)
	}
}

func TestSlimJSONDropsClusterBookkeeping(t *testing.T) {
	in := map[string]any{"apiVersion": "v1", "metadata": map[string]any{"name": "a", "uid": "u", "managedFields": []any{1},
		"annotations": map[string]any{"meta.helm.sh/x": "1", "kuso.sislelabs.com/promoted-build": "b"}},
		"spec": map[string]any{"uid": "kept", "none": nil}, "status": map[string]any{"state": "running", "conditions": []any{1}}}
	b, _ := json.Marshal(slimJSON([]any{in}))
	want := `[{"metadata":{"annotations":{"kuso.sislelabs.com/promoted-build":"b"},"name":"a"},"spec":{"uid":"kept"},"status":{"state":"running"}}]`
	if string(b) != want {
		t.Errorf("got  %s\nwant %s", b, want)
	}
}

// F10: `build why` skipped release-failed builds ("no failed builds …
// nothing to explain") while the newest build was one.
func TestIsFailedStatus_IncludesReleaseFailed(t *testing.T) {
	for status, want := range map[string]bool{
		"failed":         true,
		"error":          true,
		"release-failed": true,
		"succeeded":      false,
		"cancelled":      false,
		"running":        false,
	} {
		if got := isFailedStatus(status); got != want {
			t.Errorf("isFailedStatus(%q) = %v, want %v", status, got, want)
		}
	}
}
