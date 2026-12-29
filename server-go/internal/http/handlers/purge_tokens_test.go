package handlers

import (
	"context"
	"testing"
	"time"

	"kuso/server/internal/db"
	"kuso/server/internal/db/dbtest"
)

// r9b:L9: purging a project revokes the tokens limited to it alone; a token
// that also reaches another project, or every project, keeps working.
func TestPurgeProjectRowsRevokesItsTokens(t *testing.T) {
	t.Parallel()
	d := dbtest.Open(t)
	seedUserNoGroup(t, d, "owner")
	ctx := context.Background()
	for id, scope := range map[string]string{
		"only":  `{"access":"full","projects":["p1"]}`,
		"both":  `{"access":"full","projects":["p1","p2"]}`,
		"other": `{"access":"read","projects":["p2"]}`,
		"all":   ``,
	} {
		if err := d.CreateToken(ctx, &db.Token{ID: id, UserID: "owner", IsActive: true, ExpiresAt: time.Now().Add(time.Hour), Scope: scope}); err != nil {
			t.Fatal(err)
		}
	}
	if err := PurgeProjectRows(ctx, d, quietLogger(), "p1"); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]bool{"only": true, "both": false, "other": false, "all": false} {
		revoked, err := d.IsTokenRevoked(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if revoked != want {
			t.Errorf("token %s revoked = %v, want %v", id, revoked, want)
		}
	}
}
