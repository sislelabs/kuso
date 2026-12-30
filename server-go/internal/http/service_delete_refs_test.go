package http

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"kuso/server/internal/projects"
)

// A delete says who still holds the service's address, when it goes to the
// recycle bin and when it is deleted for good. Nothing is refused.
func TestServiceDeleteNamesWhatStillUsesIt(t *testing.T) {
	t.Parallel()
	g, _, _ := binRig(t)
	admin := g.session(t, "padmin", nil)
	g.patchCR(t, "service", "alpha-worker", func(spec map[string]any) {
		spec["envVars"] = []any{
			map[string]any{"name": "API_URL", "value": "http://alpha-web-production:8080"},
			map[string]any{"name": "OTHER", "value": "http://example.com"},
		}
	})
	type answer struct {
		InBin      bool                 `json:"inBin"`
		Message    string               `json:"message"`
		References []projects.RenameRef `json:"references"`
	}
	check := func(path string, inBin bool) answer {
		t.Helper()
		w := call(g.r, admin, http.MethodDelete, path, "")
		var got answer
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &got) != nil || got.InBin != inBin {
			t.Fatalf("DELETE %s: %d %s", path, w.Code, w.Body)
		}
		if len(got.References) != 1 || got.References[0].Kind != "service" || got.References[0].Name != "worker" ||
			len(got.References[0].Vars) != 1 || got.References[0].Vars[0] != "API_URL" {
			t.Errorf("DELETE %s: references %+v, want service worker (API_URL)", path, got.References)
		}
		if !strings.Contains(got.Message, "service worker (API_URL)") {
			t.Errorf("DELETE %s: message %q doesn't name the variable", path, got.Message)
		}
		return got
	}
	kept := check("/api/projects/alpha/services/web", true)
	if !strings.Contains(kept.Message, "kuso trash restore") {
		t.Errorf("message %q lost the way back", kept.Message)
	}
	w := call(g.r, admin, http.MethodDelete, "/api/projects/alpha/services/web-staging", "")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"references":[]`) {
		t.Errorf("a service nobody uses: %d %s, want an empty references list", w.Code, w.Body)
	}
	check("/api/projects/alpha/services/web?now=true", false)
	if w := call(g.r, admin, http.MethodDelete, "/api/projects/alpha/services/worker?now=true", ""); w.Code != http.StatusNoContent {
		t.Errorf("deleting for good a service nobody uses: %d %s, want 204", w.Code, w.Body)
	}
}
