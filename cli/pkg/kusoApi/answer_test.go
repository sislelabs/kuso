package kusoApi

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// A front that turns http into https with a 301, or an auth page, must not
// make a write look done.
func TestWritesNeedAnAnswerFromKuso(t *testing.T) {
	var got []string
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.Method+" "+r.URL.Path)
		if strings.HasSuffix(r.URL.Path, "/wall") {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte("<html>sign in</html>"))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	}))
	defer target.Close()
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		code := http.StatusMovedPermanently
		if strings.HasPrefix(r.URL.Path, "/308") {
			code = http.StatusPermanentRedirect
		}
		w.Header().Set("Location", target.URL+r.URL.Path)
		w.WriteHeader(code)
	}))
	defer front.Close()

	k := &KusoClient{}
	k.Init(front.URL, "tok")
	for _, c := range []struct {
		method, path string
		ok           bool
	}{
		{"GET", "/301/x", true},
		{"DELETE", "/301/x", false},
		{"POST", "/301/x", false},
		{"DELETE", "/308/x", true},
		{"GET", "/301/wall", false},
		{"POST", "/308/wall", false},
	} {
		got = nil
		_, err := k.Raw(c.method, c.path, nil, nil)
		if (err == nil) != c.ok || err != nil && !errors.Is(err, ErrNotKuso) {
			t.Errorf("%s %s: err = %v", c.method, c.path, err)
		}
		if c.ok && (len(got) != 1 || got[0] != c.method+" "+c.path) {
			t.Errorf("%s %s reached the server as %v", c.method, c.path, got)
		}
	}
	if _, err := k.Download("/301/wall"); !errors.Is(err, ErrNotKuso) {
		t.Errorf("download of a web page: err = %v", err)
	}
	resp, err := k.Download("/301/x")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.RawBody().Close()
}
