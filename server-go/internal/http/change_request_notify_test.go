package http

import (
	"net/http"
	"testing"

	"kuso/server/internal/notify"
)

// The bell feed's link for a change request opens the project settings
// page, whose "requests" section holds ChangeRequestsCard.
func TestChangeRequestNotificationLinksToSettings(t *testing.T) {
	t.Parallel()
	g, d := personRigWith(t, func(deps *Deps) { deps.Notify = notify.New(deps.DB, nil, 0) })
	if _, err := d.ExecContext(t.Context(), `TRUNCATE "ChangeRequest", "NotificationEvent"`); err != nil {
		t.Fatal(err)
	}
	editor := g.session(t, "editor", nil)
	g.writes()
	cr := propose(t, g, editor, http.MethodPost, "/api/projects/alpha/services/web/stop?propose=1", "")
	var url string
	if err := d.QueryRowContext(t.Context(), `SELECT "url" FROM "NotificationEvent" WHERE "type" = $1 AND "extra"::jsonb->>'changeRequest' = $2`, string(notify.EventChangeRequest), cr.ID).Scan(&url); err != nil {
		t.Fatal(err)
	}
	if url != "/projects/alpha/settings#requests" {
		t.Errorf("notification url %q", url)
	}
}
