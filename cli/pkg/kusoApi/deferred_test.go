package kusoApi

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestExtraQueryAndDeferred(t *testing.T) {
	var gotQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotQuery = r.URL.RawQuery
		switch r.URL.Path {
		case "/proposed":
			w.WriteHeader(http.StatusAccepted)
			_, _ = w.Write([]byte(`{"changeRequest":{"id":"c1"},"message":"m"}`))
		case "/binned":
			_, _ = w.Write([]byte(`{"inBin":true,"message":"m"}`))
		default:
			_, _ = w.Write([]byte(`{"ok":true}`))
		}
	}))
	defer srv.Close()
	k := &KusoClient{}
	k.Init(srv.URL, "t")
	k.ExtraQuery = func(method string) map[string]string {
		if method == http.MethodDelete {
			return map[string]string{"now": "true"}
		}
		return nil
	}
	var seen []string
	k.OnDeferred = func(body []byte) { seen = append(seen, string(body)) }

	if _, err := k.client.Delete("/plain?confirm=x"); err != nil {
		t.Fatal(err)
	}
	if gotQuery != "confirm=x&now=true" {
		t.Errorf("DELETE query: %q", gotQuery)
	}
	if _, err := k.client.Get("/plain"); err != nil || gotQuery != "" {
		t.Errorf("GET query: %q, %v", gotQuery, err)
	}
	for _, p := range []string{"/proposed", "/binned"} {
		if _, err := k.client.Post(p); err != nil {
			t.Fatal(err)
		}
	}
	if len(seen) != 2 {
		t.Errorf("deferred answers seen: %v", seen)
	}
}
