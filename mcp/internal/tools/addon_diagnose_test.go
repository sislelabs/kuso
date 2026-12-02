package tools

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

// H1: an MCP-only agent can read why an addon is down.
func TestDiagnoseAddon(t *testing.T) {
	sess, reqs := fullSession(t, true, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/projects/shop/addons":
			_, _ = io.WriteString(w, `[{"metadata":{"name":"shop-db"},"spec":{"kind":"postgres","version":"16"},"status":{"state":"stuck","stateDetail":"pod not ready"}}]`)
		case "/api/projects/shop/addons/db/pods":
			_, _ = io.WriteString(w, `{"pods":[{"name":"shop-db-0","ready":false,"restarts":4,"summary":"no node has enough memory"}]}`)
		case "/api/projects/shop/addons/db/events":
			_, _ = io.WriteString(w, `{"events":[{"type":"Warning","reason":"FailedScheduling","message":"0/3 nodes are available"}]}`)
		case "/api/projects/shop/addons/db/logs":
			_, _ = io.WriteString(w, `{"logs":[{"pod":"shop-db-0","container":"postgres","previous":true,"lines":["FATAL: data directory has wrong ownership"]}]}`)
		default:
			http.Error(w, `{"error":"no"}`, http.StatusNotFound)
		}
	})
	text, isErr, err := callText(t, sess, "diagnose", map[string]any{"project": "shop", "addon": "db"})
	if err != nil || isErr {
		t.Fatal(text, err)
	}
	for _, want := range []string{"state=stuck", "restarts=4", "no node has enough memory", "FailedScheduling", "before its last restart", "wrong ownership", untrustedOpen} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q in:\n%s", want, text)
		}
	}
	for _, r := range reqs() {
		if strings.Contains(r.Path, "/services/") {
			t.Errorf("addon diagnose read a service: %s", r.Path)
		}
	}
	if text, isErr, _ := callText(t, sess, "diagnose", map[string]any{"project": "shop", "addon": "db", "service": "web"}); !isErr {
		t.Errorf("service and addon together: %s", text)
	}
}

// H1: an MCP agent can stop a runaway build without knowing its id.
func TestBuildCancelRunning(t *testing.T) {
	sess, reqs := fullSession(t, false, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_, _ = io.WriteString(w, `[{"id":"b3","status":"running"},{"id":"b2","status":"succeeded"}]`)
			return
		}
		_, _ = io.WriteString(w, `{}`)
	})
	args := map[string]any{"project": "shop", "service": "web", "cancel": "running"}
	if text, isErr, _ := callText(t, sess, "build", args); !isErr || !strings.Contains(text, "stops build b3") {
		t.Errorf("without confirm: %s", text)
	}
	args["confirm"] = true
	if text, isErr, _ := callText(t, sess, "build", args); isErr || !strings.Contains(text, "b3 cancelled") {
		t.Errorf("with confirm: %s", text)
	}
	last := reqs()[len(reqs())-1]
	if last.Method != http.MethodPost || last.Path != "/api/projects/shop/services/web/builds/b3/cancel" {
		t.Errorf("sent %s %s", last.Method, last.Path)
	}
}
