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

// A 200 from a proxy that isn't a web page must not read as "deleted" either.
func TestWritesRefuseAnAnswerThatIsNotKusos(t *testing.T) {
	type answer struct {
		status            int
		ctype, body, kuso string
	}
	var a answer
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header()["Content-Type"] = nil // no sniffed type
		if a.ctype != "" {
			w.Header().Set("Content-Type", a.ctype)
		}
		if a.kuso != "" {
			w.Header().Set("X-Kuso-Server-Version", a.kuso)
		}
		w.WriteHeader(a.status)
		_, _ = w.Write([]byte(a.body))
	}))
	defer srv.Close()
	k := &KusoClient{}
	k.Init(srv.URL, "tok")
	for name, c := range map[string]struct {
		answer
		method string
		ok     bool
	}{
		"plain text":              {answer{200, "text/plain; charset=utf-8", "OK", ""}, "DELETE", false},
		"no content type":         {answer{200, "", "OK", ""}, "POST", false},
		"empty 200":               {answer{200, "", "", ""}, "DELETE", false},
		"accepted by a proxy":     {answer{202, "text/plain", "queued", ""}, "PUT", false},
		"read of text":            {answer{200, "text/plain", "OK", ""}, "GET", true},
		"json":                    {answer{200, "application/json", `{}`, ""}, "DELETE", true},
		"old server, sniffed":     {answer{200, "text/plain; charset=utf-8", `{"ok":true}`, ""}, "POST", true},
		"old server, 204":         {answer{204, "", "", ""}, "DELETE", true},
		"old server, bare 202":    {answer{202, "", "", ""}, "POST", true},
		"old server, a file":      {answer{200, "application/gzip", "\x1f\x8b", ""}, "POST", true},
		"kuso, bare 200":          {answer{200, "", "", "v0.58.0"}, "POST", true},
		"kuso, text":              {answer{200, "text/plain", "done", "v0.58.0"}, "POST", true},
		"kuso, shell script":      {answer{200, "text/x-shellscript; charset=utf-8", "#!/bin/sh", ""}, "POST", true},
		"error text stays itself": {answer{502, "text/plain", "bad gateway", ""}, "POST", true},
	} {
		a = c.answer
		if _, err := k.Raw(c.method, "/api/x", nil, nil); (err == nil) != c.ok || err != nil && !errors.Is(err, ErrNotKuso) {
			t.Errorf("%s: err = %v, want accepted = %v", name, err, c.ok)
		}
	}
}
