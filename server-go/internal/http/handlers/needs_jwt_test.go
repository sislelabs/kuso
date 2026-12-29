package handlers

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"

	"kuso/server/internal/db"
	"kuso/server/internal/db/dbtest"
	"kuso/server/internal/serverstate"
)

// An insecure JWT secret is one standing condition: one item however many
// boots alerted about it, gone once the secret is fixed.
func TestNeeds_InsecureJWTIsOneItem(t *testing.T) {
	d := dbtest.Open(t)
	ctx := context.Background()
	problem := "JWT_SECRET is the public dev secret from KUSO_INSECURE_SECRETS=1; anyone can forge admin tokens"
	for _, e := range []db.NotificationEvent{
		// Two boots before the alert carried a rule_id, one after.
		{Type: "alert.fired", Title: "⚠ Insecure JWT secret", Body: problem, Severity: "error"},
		{Type: "alert.fired", Title: "⚠ Insecure JWT secret", Body: problem, Severity: "error"},
		{Type: "alert.fired", Title: "⚠ Insecure JWT secret", Body: problem, Severity: "error", Extra: map[string]string{"rule_id": serverstate.InsecureJWTRuleID}},
		{Type: "alert.fired", Title: "⚠ Something else", Body: "other", Severity: "error"},
	} {
		if err := d.InsertNotificationEvent(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	h := &ProjectsHandler{DB: d, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	jwtItems := func() (ids []string, other int) {
		t.Helper()
		feed, err := h.needsFeed(ctx)
		if err != nil {
			t.Fatal(err)
		}
		platform, err := h.needsPlatform(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, it := range append(feed, platform...) {
			if strings.Contains(it.Title, "JWT") {
				ids = append(ids, it.ID)
			} else {
				other++
			}
		}
		return ids, other
	}

	serverstate.SetInsecureJWT(problem)
	t.Cleanup(func() { serverstate.SetInsecureJWT("") })
	if ids, other := jwtItems(); len(ids) != 1 || ids[0] != "platform:jwt-secret" || other != 1 {
		t.Errorf("with an insecure secret: JWT items %v, others %d; want [platform:jwt-secret] and 1", ids, other)
	}
	serverstate.SetInsecureJWT("")
	if ids, _ := jwtItems(); len(ids) != 0 {
		t.Errorf("after the secret is fixed: %v", ids)
	}
}
