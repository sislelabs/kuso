package handlers

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestTimed_EndsAReadThatHangs(t *testing.T) {
	old := readTimeout
	readTimeout = 10 * time.Millisecond
	t.Cleanup(func() { readTimeout = old })
	w := httptest.NewRecorder()
	timed(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
			writeErr(w, http.StatusInternalServerError, "timed out")
		case <-time.After(5 * time.Second):
		}
	})(w, httptest.NewRequest(http.MethodGet, "/", nil))
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("the read was not cut off: %d", w.Code)
	}
}
