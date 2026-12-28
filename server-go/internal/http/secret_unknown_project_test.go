package http

import (
	"net/http"
	"testing"

	"kuso/server/internal/auth"
)

func TestSecretInUnknownProjectIsNotFound(t *testing.T) {
	g, _, _ := binRig(t)
	admin, err := g.iss.Sign(auth.Claims{UserID: "root", Username: "root", Permissions: []string{string(auth.PermSettingsAdmin)}})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range [][2]string{
		{http.MethodPost, "/api/projects/nope1/services/web/secrets"},
		{http.MethodPut, "/api/projects/nope1/shared-secrets"},
	} {
		if w := call(g.r, admin, c[0], c[1], `{"key":"K","value":"v"}`); w.Code != http.StatusNotFound {
			t.Errorf("%s %s: %d %s, want 404", c[0], c[1], w.Code, w.Body)
		}
	}
}
