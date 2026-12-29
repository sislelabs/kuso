package handlers

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"kuso/server/internal/projects"
)

// A ${{ }} ref naming something that doesn't resolve is a client mistake — the
// user typed a name we can't find. It was falling through to the 500 default,
// so the CLI printed "server returned 500: internal" while the actual reason
// ("looked up \"db-staging\"") stayed in the server log, invisible to the
// person who made the typo.
func TestFail_UnknownVarRefIsClientError(t *testing.T) {
	t.Parallel()
	h := &ProjectsHandler{Logger: slog.Default()}
	rec := httptest.NewRecorder()

	err := fmt.Errorf("env var %q: %w (looked up %q)",
		"DATABASE_URL", projects.ErrUnknownVarRef, "db-staging")
	h.fail(rec, "set env-scoped var", err)

	if rec.Code != http.StatusBadRequest {
		t.Errorf("status = %d, want %d — an unresolvable ref is the caller's error",
			rec.Code, http.StatusBadRequest)
	}
	// The point of the 400 is that the caller learns WHICH name failed.
	if body := rec.Body.String(); !strings.Contains(body, "db-staging") {
		t.Errorf("body = %q, want it to name the ref that failed", body)
	}
}

// Genuine internal failures must still be 500 with an opaque body.
func TestFail_UnknownErrorStaysInternal(t *testing.T) {
	t.Parallel()
	h := &ProjectsHandler{Logger: slog.Default()}
	rec := httptest.NewRecorder()

	h.fail(rec, "set env-scoped var", fmt.Errorf("connection reset by peer"))

	if rec.Code != http.StatusInternalServerError {
		t.Errorf("status = %d, want %d", rec.Code, http.StatusInternalServerError)
	}
	if body := rec.Body.String(); strings.Contains(body, "connection reset") {
		t.Errorf("body = %q leaked an internal error to the client", body)
	}
}

// Saved but not on every env yet: the caller must hear it, without the kube
// detail.
func TestFail_PropagationPendingTellsTheCaller(t *testing.T) {
	t.Parallel()
	h := &ProjectsHandler{Logger: slog.Default()}
	rec := httptest.NewRecorder()
	h.fail(rec, "patch service", fmt.Errorf("%w: update env alpha-web-production: 409", projects.ErrPropagationPending))
	if body := rec.Body.String(); rec.Code != http.StatusServiceUnavailable || !strings.Contains(body, "saved") || strings.Contains(body, "alpha-web-production") {
		t.Errorf("got %d %q", rec.Code, body)
	}
}

// A write the apiserver didn't answer in time is not a save.
func TestFail_TimedOutSaveSaysNotSaved(t *testing.T) {
	t.Parallel()
	log := slog.New(slog.DiscardHandler)
	err := fmt.Errorf("update service: %w", context.DeadlineExceeded)
	for name, fail := range map[string]func(http.ResponseWriter, string, error){
		"projects":        (&ProjectsHandler{Logger: log}).fail,
		"addons":          (&AddonsHandler{Logger: log}).fail,
		"secrets":         (&SecretsHandler{Logger: log}).fail,
		"project secrets": (&ProjectSecretsHandler{Logger: log}).fail,
		"shared secrets":  (&InstanceSecretsHandler{Logger: log}).fail,
		"crons":           (&CronsHandler{Logger: log}).fail,
	} {
		rec := httptest.NewRecorder()
		fail(rec, "patch", err)
		if body := rec.Body.String(); rec.Code != http.StatusGatewayTimeout || !strings.Contains(body, "not saved") {
			t.Errorf("%s: got %d %q", name, rec.Code, body)
		}
	}
	rec := httptest.NewRecorder()
	(&ProjectsHandler{Logger: log}).fail(rec, "patch", fmt.Errorf("%w: %w", projects.ErrPropagationPending, context.DeadlineExceeded))
	if rec.Code != http.StatusServiceUnavailable {
		t.Errorf("saved but not applied everywhere: got %d %q", rec.Code, rec.Body.String())
	}
}
