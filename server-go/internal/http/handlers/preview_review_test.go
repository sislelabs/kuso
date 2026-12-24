package handlers_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"kuso/server/internal/db"
	httphandlers "kuso/server/internal/http/handlers"
)

// A preview where no service opted into reviewUrl must serialise
// services as [] — the public /r page calls .length/.map on it and
// crashed on null.
func TestPreviewReview_GetByToken_EmptyServicesIsArray(t *testing.T) {
	d := openHandlerTestDB(t)
	ctx := context.Background()
	if _, err := d.ExecContext(ctx, `TRUNCATE TABLE "PreviewReview" RESTART IDENTITY CASCADE`); err != nil {
		t.Fatalf("truncate PreviewReview: %v", err)
	}
	rev, _, err := d.CreatePreviewReview(ctx, db.PreviewReview{
		Project: "p1", PRNumber: 3, PRTitle: "x", HeadRef: "feat", BaseRef: "main",
	})
	if err != nil {
		t.Fatalf("CreatePreviewReview: %v", err)
	}

	h := &httphandlers.PreviewReviewHandler{DB: d}
	r := chi.NewRouter()
	h.Mount(r)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/reviews/"+rev.Token, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"services":[]`) {
		t.Fatalf("services not an empty array: %s", rec.Body.String())
	}
}

// The caps cut by bytes; a cut through a rune left invalid UTF-8 that
// Postgres refuses, so the decision answered 500.
func TestPreviewReview_DecisionCapsKeepUTF8(t *testing.T) {
	d := openHandlerTestDB(t)
	ctx := context.Background()
	if _, err := d.ExecContext(ctx, `TRUNCATE TABLE "PreviewReview" RESTART IDENTITY CASCADE`); err != nil {
		t.Fatal(err)
	}
	rev, _, err := d.CreatePreviewReview(ctx, db.PreviewReview{Project: "p1", PRNumber: 4, PRTitle: "x", HeadRef: "feat", BaseRef: "main"})
	if err != nil {
		t.Fatal(err)
	}
	r := chi.NewRouter()
	(&httphandlers.PreviewReviewHandler{DB: d}).Mount(r)
	body := `{"decision":"approved","comment":"` + strings.Repeat("a", 4095) + `é","reviewer":"` + strings.Repeat("b", 253) + `é"}`
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/reviews/"+rev.Token+"/decision", strings.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
}

func TestPreviewReview_DecisionIsAnnouncedOnce(t *testing.T) {
	d := openHandlerTestDB(t)
	ctx := context.Background()
	if _, err := d.ExecContext(ctx, `TRUNCATE TABLE "PreviewReview" RESTART IDENTITY CASCADE`); err != nil {
		t.Fatal(err)
	}
	rev, _, err := d.CreatePreviewReview(ctx, db.PreviewReview{Project: "p1", Repo: "github.com/a/b", PRNumber: 5})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	r := chi.NewRouter()
	(&httphandlers.PreviewReviewHandler{DB: d, Announce: func(rev db.PreviewReview) {
		got = append(got, rev.Repo+" "+rev.Decision+" "+rev.DecidedBy)
	}}).Mount(r)
	for _, decision := range []string{"approved", "approved", "nonsense", "denied"} {
		body := strings.NewReader(`{"decision":"` + decision + `","reviewer":"c"}`)
		r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/api/reviews/"+rev.Token+"/decision", body))
	}
	if want := []string{"github.com/a/b approved c", "github.com/a/b denied c"}; !slices.Equal(got, want) {
		t.Errorf("announced %q, want %q", got, want)
	}
}
