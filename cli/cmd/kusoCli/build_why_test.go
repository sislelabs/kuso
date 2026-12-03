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

// A failing staging rollout's hints must name staging: run as printed,
// "build rollback --previous" rolled production back.
func TestBuildWhyHintsNameTheEnvironment(t *testing.T) {
	staging := `[{"metadata":{"name":"p-web-staging","labels":{"kuso.sislelabs.com/env":"staging"}},"spec":{"service":"p-web","kind":"staging"},"status":{"state":"rollout_failing","stateDetail":"exit code 1"}},` +
		`{"metadata":{"name":"p-web-production","labels":{"kuso.sislelabs.com/env":"production"}},"spec":{"service":"p-web","kind":"production"},"status":{"state":"running"}}]`
	builds := `[{"id":"b2","status":"succeeded","branch":"main","imageTag":"t2","liveEnvs":["staging"]},{"id":"b1","status":"succeeded","branch":"main","imageTag":"t1"}]`
	scriptedServer(t, []scriptedResp{{200, builds}, {200, staging}})
	out := captureStdout(t, func() {
		if _, err := runRoot(t, "build", "why", "p", "web"); err != nil {
			t.Fatal(err)
		}
	})
	for _, want := range []string{"kuso service crash p web --env staging", "kuso build rollback p web --previous --env staging"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	for _, rt := range []string{"", "image", "dockerfile"} {
		for _, group := range []string{"staging", "preview-pr-7"} {
			look, back := failingRolloutHints("p", "web", group, rt, true)
			if !strings.HasSuffix(look, "--env "+group) || !strings.Contains(back, "--env "+group) {
				t.Errorf("%s/%s: %q, %q", rt, group, look, back)
			}
		}
	}
	if _, back := failingRolloutHints("p", "web", "production", "image", false); back != "kuso rollout revert p web" {
		t.Errorf("image service: %q", back)
	}

	// A first deploy has no earlier build: --previous would only fail.
	scriptedServer(t, []scriptedResp{{200, `[{"id":"b1","status":"succeeded","branch":"main","imageTag":"t1","liveEnvs":["staging"]}]`}, {200, staging}})
	out = captureStdout(t, func() {
		if _, err := runRoot(t, "build", "why", "p", "web"); err != nil {
			t.Fatal(err)
		}
	})
	if strings.Contains(out, "--previous") || !strings.Contains(out, "kuso service crash p web --env staging") {
		t.Errorf("first deploy hints:\n%s", out)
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
