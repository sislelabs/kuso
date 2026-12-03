package http

import (
	"net/http"
	"strings"
	"testing"
)

// TestEditorRollsProductionBackToItsOwnImage: docs/ROLES.md lets an editor
// put production back on an image it ran before. One from nowhere still
// needs a project admin.
func TestEditorRollsProductionBackToItsOwnImage(t *testing.T) {
	g, d := personRig(t)
	if _, err := d.ExecContext(t.Context(), `TRUNCATE "Revision"`); err != nil {
		t.Fatal(err)
	}
	do := func(who, method, path, body string) (int, string) {
		w := call(g.r, g.session(t, who, nil), method, "/api/projects/alpha/"+path, body)
		return w.Code, strings.TrimSpace(w.Body.String())
	}
	if code, b := do("padmin", "PATCH", "services/web", `{"runtime":"image","image":{"repository":"docker.io/acme/web","tag":"v0"}}`); code >= 300 {
		t.Fatalf("make web an image service: %d %s", code, b)
	}
	setImage := func(repo, tag string) string {
		t.Helper()
		if code, b := do("padmin", "PATCH", "services/web", `{"image":{"repository":"`+repo+`","tag":"`+tag+`"}}`); code >= 300 {
			t.Fatalf("set image %s: %d %s", tag, code, b)
		}
		var id string
		if err := d.QueryRowContext(t.Context(), `SELECT id FROM "Revision" WHERE project = 'alpha' ORDER BY "createdAt" DESC LIMIT 1`).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	old := setImage("docker.io/other/app", "v1")
	setImage("docker.io/acme/web", "v2")

	if code, b := do("editor", "POST", "revisions/"+old+"/revert?env=production", "{}"); code != http.StatusOK {
		t.Errorf("editor rollback to the image production ran before: %d %s", code, b)
	}
	if e := g.env(t, "alpha-web-production"); e.Spec.Image == nil || e.Spec.Image.Repository+":"+e.Spec.Image.Tag != "docker.io/other/app:v1" {
		t.Errorf("production after the rollback runs %+v, want docker.io/other/app:v1", e.Spec.Image)
	}

	if _, err := d.ExecContext(t.Context(), `UPDATE "Revision" SET snapshot = replace(snapshot::text, 'docker.io/other/app', 'docker.io/evil/web')::jsonb WHERE id = $1`, old); err != nil {
		t.Fatal(err)
	}
	if code, b := do("editor", "POST", "revisions/"+old+"/revert?env=production", "{}"); code != http.StatusForbidden {
		t.Errorf("editor rollback to an image production never ran: %d %s", code, b)
	}
}
