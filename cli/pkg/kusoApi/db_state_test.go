package kusoApi

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// A list served while kuso's database is down answers 200 [] with
// X-Kuso-Db: unavailable. The client warns once per outage, on its warning
// writer, and reports the state so callers drop their empty-state hints.
func TestDBUnavailableHeaderWarnsOncePerOutage(t *testing.T) {
	var down atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if down.Load() {
			w.Header().Set("X-Kuso-Db", "unavailable")
		}
		_, _ = w.Write([]byte(`[]`))
	}))
	defer srv.Close()
	var warn bytes.Buffer
	k := &KusoClient{Warnings: &warn}
	k.Init(srv.URL, "t")
	get := func() {
		t.Helper()
		if _, err := k.GetProjects(); err != nil {
			t.Fatal(err)
		}
	}

	get()
	if k.DBUnavailable() || warn.Len() != 0 {
		t.Fatalf("healthy answer: DBUnavailable=%v warning=%q", k.DBUnavailable(), warn.String())
	}
	down.Store(true)
	get()
	get()
	if !k.DBUnavailable() || strings.Count(warn.String(), DBUnavailableWarning) != 1 {
		t.Fatalf("outage: DBUnavailable=%v warning=%q, want one warning", k.DBUnavailable(), warn.String())
	}
	down.Store(false)
	get()
	if k.DBUnavailable() {
		t.Fatal("database back, DBUnavailable still true")
	}
	down.Store(true)
	get()
	if strings.Count(warn.String(), DBUnavailableWarning) != 2 {
		t.Fatalf("second outage not warned: %q", warn.String())
	}
}
