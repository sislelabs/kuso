package kusoApi

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestServerVersionFromHeader(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Kuso-Server-Version", "v0.60.0")
		_, _ = w.Write([]byte(`[]`))
	}))
	defer srv.Close()
	k := &KusoClient{}
	k.Init(srv.URL, "t")
	if _, err := k.GetProjects(); err != nil {
		t.Fatal(err)
	}
	if k.ServerVersion != "v0.60.0" {
		t.Fatalf("ServerVersion = %q", k.ServerVersion)
	}
}
