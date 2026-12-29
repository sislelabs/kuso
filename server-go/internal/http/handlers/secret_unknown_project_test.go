package handlers

import (
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"kuso/server/internal/projects"
)

func TestSecretInUnknownProjectIsNotFound(t *testing.T) {
	t.Parallel()
	err := fmt.Errorf("%w: project nope", projects.ErrNotFound)
	for name, fail := range map[string]func(http.ResponseWriter, string, error){
		"service": (&SecretsHandler{Logger: slog.Default()}).fail,
		"shared":  (&ProjectSecretsHandler{Logger: slog.Default()}).fail,
	} {
		w := httptest.NewRecorder()
		if fail(w, "set secret", err); w.Code != http.StatusNotFound {
			t.Errorf("%s: %d %s, want 404", name, w.Code, w.Body)
		}
	}
}
