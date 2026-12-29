package handlers

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"

	"kuso/server/internal/auth"
	"kuso/server/internal/db"
	"kuso/server/internal/db/dbtest"
	"kuso/server/internal/needs"
)

// r9:L10, ENVSCOPEMSG, CRTEXT: the caller's own items. A short-lived
// token isn't flagged from birth, an agent's self-renewing token never is,
// a token caller sees none of its owner's items, and pending change
// requests the caller decides are an item.
func TestPersonalNeeds(t *testing.T) {
	t.Parallel()
	d := dbtest.Open(t)
	seedInstanceAdmin(t, d, "root")
	seedUserNoGroup(t, d, "asker")
	ctx := context.Background()
	now := time.Now()
	for _, tok := range []db.Token{
		{ID: "month", Name: sql.NullString{String: "ci", Valid: true}, CreatedAt: now.Add(-27 * 24 * time.Hour), ExpiresAt: now.Add(3 * 24 * time.Hour)},
		{ID: "day", Name: sql.NullString{String: "short", Valid: true}, CreatedAt: now.Add(-time.Hour), ExpiresAt: now.Add(23 * time.Hour)},
		{ID: "agent", Name: sql.NullString{String: "agent:claude-code:p1", Valid: true}, CreatedAt: now.Add(-27 * 24 * time.Hour), ExpiresAt: now.Add(3 * 24 * time.Hour)},
	} {
		tok.UserID, tok.IsActive = "root", true
		if err := d.CreateToken(ctx, &tok); err != nil {
			t.Fatal(err)
		}
	}
	for _, cr := range []db.ChangeRequest{
		{Project: "p1", RequestedBy: "asker", RequesterName: "asker", Summary: "set variable FOO on web", CreatedAt: now.Add(-time.Hour), ExpiresAt: now.Add(6 * 24 * time.Hour)},
		{Project: "p1", RequestedBy: "asker", RequesterName: "asker", Summary: "stop web", ExpiresAt: now.Add(7 * 24 * time.Hour)},
		{Project: "p2", RequestedBy: "asker", RequesterName: "asker", Summary: "stop api", ExpiresAt: now.Add(7 * 24 * time.Hour)},
	} {
		cr.Method, cr.Route, cr.Path = "POST", "POST /x", "/x"
		if err := d.InsertChangeRequest(ctx, &cr); err != nil {
			t.Fatal(err)
		}
	}
	h := &ProjectsHandler{DB: d, Logger: quietLogger()}
	v := needs.Viewer{Self: "root", Projects: map[string]bool{"p1": true}}
	session := &auth.Claims{UserID: "root", Permissions: []string{string(auth.PermSettingsAdmin)}}
	got := map[string]needs.Item{}
	for _, it := range h.personalNeeds(auth.WithClaimsForTest(ctx, session), v) {
		got[it.ID] = it
	}
	if _, ok := got[needs.ID(needs.KindTokenExpiring, "month")]; !ok {
		t.Error("a month-long token 3 days from expiry isn't flagged")
	}
	for _, id := range []string{"day", "agent"} {
		if _, ok := got[needs.ID(needs.KindTokenExpiring, id)]; ok {
			t.Errorf("token %s flagged", id)
		}
	}
	cr, ok := got[needs.ID(needs.KindChangeRequest, "p1")]
	if !ok || !strings.HasPrefix(cr.Title, "2 change requests in p1") || cr.Cause != "asker asked to set variable FOO on web" || len(cr.Fixes) != 1 {
		t.Errorf("change request item = %+v", cr)
	}
	if _, ok := got[needs.ID(needs.KindChangeRequest, "p2")]; ok {
		t.Error("a project the caller doesn't see raised an item")
	}
	token := &auth.Claims{UserID: "root", Strategy: "token", Scope: &auth.TokenScope{Access: auth.AccessFull}}
	if items := h.personalNeeds(auth.WithClaimsForTest(ctx, token), v); len(items) != 0 {
		t.Errorf("an API token sees its owner's items: %+v", items)
	}
}
