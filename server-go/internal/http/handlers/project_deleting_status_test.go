package handlers

import (
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"kuso/server/internal/kube"
)

// A create refused because its project is being deleted is the caller's
// conflict, not a server fault, on every route that can create something.
func TestProjectDeletingIsAConflict(t *testing.T) {
	t.Parallel()
	deleting := fmt.Errorf("clone service api: kube: create kusoservices in \"kuso\": %w", kube.ErrProjectDeleting)
	log := slog.Default()
	for name, fail := range map[string]func(http.ResponseWriter, string, error){
		"projects":        (&ProjectsHandler{Logger: log}).fail,
		"builds":          (&BuildsHandler{Logger: log}).fail,
		"crons":           (&CronsHandler{Logger: log}).fail,
		"runs":            (&RunsHandler{Logger: log}).fail,
		"secrets":         (&SecretsHandler{Logger: log}).fail,
		"project secrets": (&ProjectSecretsHandler{Logger: log}).fail,
	} {
		rr := httptest.NewRecorder()
		fail(rr, "create", deleting)
		if rr.Code != http.StatusConflict {
			t.Errorf("%s: status %d, want 409", name, rr.Code)
		}
	}
}
