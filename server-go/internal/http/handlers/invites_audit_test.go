package handlers

import (
	"testing"

	"kuso/server/internal/db"
)

func TestInviteAuditMessageReadsAsASentence(t *testing.T) {
	t.Parallel()
	got := inviteAuditMessage(5, []db.InviteProject{{Project: "shop"}, {Project: "blog"}})
	if want := "created an invite for up to 5 sign-ups to shop, blog"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	if got, want := inviteAuditMessage(1, nil), "created an invite for one sign-up"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}
