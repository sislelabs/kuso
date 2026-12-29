package http

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"kuso/server/internal/github"
	httphandlers "kuso/server/internal/http/handlers"
)

// GitHub sends up to 25 MB. The delivery passes the router's own body cap
// before it gets to the handler.
func TestGithubWebhookTakesWhatGithubSends(t *testing.T) {
	t.Parallel()
	r := chi.NewRouter()
	r.Use(maxBodyBytes(1 << 20))
	h := &httphandlers.GithubHandler{Cfg: &github.Config{WebhookSecret: "s3cret"}, Logger: slog.New(slog.DiscardHandler)}
	r.Post("/api/webhooks/github", h.Webhook)
	r.Post("/api/github/webhook", h.Webhook)
	for size, want := range map[int]int{100: http.StatusNoContent, 24 << 20: http.StatusNoContent, 26 << 20: http.StatusRequestEntityTooLarge} {
		body := `{"pad":"` + strings.Repeat("a", size) + `"}`
		mac := hmac.New(sha256.New, []byte("s3cret"))
		mac.Write([]byte(body))
		for _, path := range []string{"/api/webhooks/github", "/api/github/webhook"} {
			req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
			req.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
			req.Header.Set("X-GitHub-Event", "ping")
			rr := httptest.NewRecorder()
			r.ServeHTTP(rr, req)
			if rr.Code != want {
				t.Errorf("%s with %d bytes: HTTP %d %s, want %d", path, len(body), rr.Code, rr.Body, want)
			}
		}
	}
}
