package handlers

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"kuso/server/internal/auth"
	"kuso/server/internal/instancepg"
)

// Erasing the shared server takes databases no project uses any more with
// it, so a query flag alone isn't enough.
func TestInstancePGPurgeNeedsConfirm(t *testing.T) {
	h := &InstancePGHandler{Svc: &instancepg.Service{}}
	for _, q := range []string{"?purgeData=true", "?purgeData=true&confirm=yes"} {
		req := httptest.NewRequest(http.MethodDelete, "/api/instance-pg"+q, nil)
		req = req.WithContext(auth.WithClaimsForTest(req.Context(), &auth.Claims{UserID: "a", Permissions: []string{string(auth.PermSettingsAdmin)}}))
		w := httptest.NewRecorder()
		h.Disable(w, req)
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "confirm=instance-pg") {
			t.Errorf("%s: %d %s", q, w.Code, w.Body)
		}
	}
}
