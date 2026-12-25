package activator

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"kuso/server/internal/kube"
)

// Requests with big headers share one byte budget, so thousands of them
// under MaxHeaderBytes can't add up past the pod's memory limit. Small
// requests are never refused by it.
func TestServe_BigHeaderBudget(t *testing.T) {
	t.Parallel()
	a := New(nil, slog.Default())
	a.hosts = &hostResolver{now: time.Now, list: func(context.Context) ([]kube.KusoEnvironment, error) { return nil, nil }}
	a.bigHeaderBudget = 40 << 10

	req := func(headerKiB int) *http.Request {
		r := httptest.NewRequest(http.MethodGet, "http://app.example.com/", nil)
		r.Header.Set("X-Big", strings.Repeat("a", headerKiB<<10))
		return r
	}
	tiny := func(n int) *http.Request {
		r := httptest.NewRequest(http.MethodGet, "http://app.example.com/", nil)
		for i := 0; i < n; i++ {
			r.Header.Set(fmt.Sprintf("h%d", i), "v")
		}
		return r
	}
	held, ok := a.reserveHeaderBytes(req(30))
	if !ok {
		t.Fatal("first big request refused with the budget empty")
	}

	rec := httptest.NewRecorder()
	a.Handler().ServeHTTP(rec, req(30))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("big request past the budget: status %d, want 503", rec.Code)
	}
	rec = httptest.NewRecorder()
	a.Handler().ServeHTTP(rec, req(1))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("small request with the budget spent: status %d, want 404 (unknown host)", rec.Code)
	}

	rec = httptest.NewRecorder()
	a.Handler().ServeHTTP(rec, tiny(1000))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("1000 one-byte headers past the budget: status %d, want 503 (each value costs far more than its bytes)", rec.Code)
	}

	held()
	rec = httptest.NewRecorder()
	a.Handler().ServeHTTP(rec, req(30))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("big request after release: status %d, want 404 (unknown host)", rec.Code)
	}
	if got := a.bigHeaderBytes.Load(); got != 0 {
		t.Errorf("budget in use after every request ended = %d, want 0", got)
	}
}
