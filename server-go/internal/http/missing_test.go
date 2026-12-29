package http

import (
	"kuso/server/internal/testsh"
	"net/http"
	"regexp"
	"strings"
	"testing"
)

// An empty list for a mistyped project reads as "nothing is wrong".
func TestReadsOfAMissingProjectAre404(t *testing.T) {
	t.Parallel()
	testsh.SkipUnderRace(t)
	g, d, _ := binRig(t)
	// A viewer of every project, by their instance role.
	owner := g.session(t, "owner", nil)
	viewer := g.session(t, "viewer", nil)
	paths := []string{
		"/api/needs?project=%", "/api/audit?project=%", "/api/audit/app/%/production/web",
	}
	for _, p := range []string{"uptime", "cost", "vulns", "sandboxes", "staged", "trash", "top", "metrics", "revisions/service/web", "crons", "grants", "previews", "errors/summary"} {
		paths = append(paths, "/api/projects/%/"+p)
	}
	for _, p := range paths {
		at := func(project string) string { return strings.ReplaceAll(p, "%", project) }
		if w := call(g.r, owner, http.MethodGet, at("shopp"), ""); w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), "not found") || strings.Contains(w.Body.String(), "no API route") {
			t.Errorf("GET %s as an admin: %d %.200s", at("shopp"), w.Code, w.Body)
		}
		requestID := regexp.MustCompile(`"requestId":"[^"]*"`)
		missing, hidden := call(g.r, viewer, http.MethodGet, at("shopp"), ""), call(g.r, viewer, http.MethodGet, at("beta"), "")
		if missing.Code != hidden.Code || requestID.ReplaceAllString(missing.Body.String(), "") != requestID.ReplaceAllString(hidden.Body.String(), "") {
			t.Errorf("GET %s tells a caller without access which projects exist: %d %.200s, for an existing one %d %.200s", p, missing.Code, missing.Body, hidden.Code, hidden.Body)
		}
		// The fake cluster has no metrics API to ask about a real project.
		if strings.HasSuffix(p, "/top") || strings.HasSuffix(p, "/metrics") {
			continue
		}
		if w := call(g.r, owner, http.MethodGet, at("alpha"), ""); w.Code == http.StatusNotFound {
			t.Errorf("GET %s: %d %.200s", at("alpha"), w.Code, w.Body)
		}
	}
	if _, err := d.Exec(`INSERT INTO "Audit" (timestamp, action, namespace, phase, pipeline, app, resource, message, "user", "createdAt", "updatedAt")
		VALUES (now(), 'project.delete', '', '', 'gone', '', 'kusoproject', 'deleted', 'owner', now(), now())`); err != nil {
		t.Fatal(err)
	}
	if w := call(g.r, owner, http.MethodGet, "/api/audit?project=gone", ""); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "project.delete") {
		t.Errorf("a deleted project's audit trail: %d %.200s", w.Code, w.Body)
	}
	if w := call(g.r, owner, http.MethodGet, "/api/kubernetes/nodes/nope/history", ""); w.Code != http.StatusNotFound {
		t.Errorf("history of a missing node: %d %.200s", w.Code, w.Body)
	}
}

func TestGithubReadsSayWhenThereIsNoApp(t *testing.T) {
	t.Parallel()
	g, _ := personRig(t)
	tok := g.session(t, "owner", nil)
	if w := call(g.r, tok, http.MethodGet, "/api/github/install-url", ""); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"configured":false`) {
		t.Errorf("install-url: %d %s", w.Code, w.Body)
	}
	if w := call(g.r, tok, http.MethodGet, "/api/github/webhook-health", ""); w.Code == http.StatusNotFound {
		t.Errorf("webhook-health: %d %s", w.Code, w.Body)
	}
}
