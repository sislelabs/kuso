package kusoclient

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sislelabs/kuso/mcp/internal/config"
)

func newTestClient(t *testing.T, h http.HandlerFunc) (*Client, *httptest.Server) {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	c := New(&config.Config{URL: srv.URL, Token: "tok"})
	return c, srv
}

func TestGetJSONHappyPath(t *testing.T) {
	type appsResp struct {
		Apps []struct {
			Name string `json:"name"`
		} `json:"apps"`
	}

	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer tok" {
			t.Errorf("Authorization = %q, want %q", got, "Bearer tok")
		}
		if r.URL.Path != "/api/apps" {
			t.Errorf("path = %q, want /api/apps", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"apps": []map[string]string{{"name": "analiz"}, {"name": "tickets"}},
		})
	})

	var out appsResp
	if err := c.GetJSON(context.Background(), "/api/apps", &out); err != nil {
		t.Fatalf("GetJSON: %v", err)
	}
	if len(out.Apps) != 2 || out.Apps[0].Name != "analiz" {
		t.Errorf("unexpected apps: %+v", out.Apps)
	}
}

func TestGetJSONReturnsAPIError(t *testing.T) {
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":"bad token"}`))
	})

	err := c.GetJSON(context.Background(), "/api/apps", nil)
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("expected *APIError, got %T: %v", err, err)
	}
	if apiErr.Status != http.StatusUnauthorized {
		t.Errorf("Status = %d, want 401", apiErr.Status)
	}
	if !strings.Contains(apiErr.Body, "bad token") {
		t.Errorf("Body missing payload: %q", apiErr.Body)
	}
	// Error() must surface the envelope's message, not raw JSON braces.
	if !strings.Contains(apiErr.Error(), "bad token") || strings.Contains(apiErr.Error(), `{"error"`) {
		t.Errorf("Error() should unwrap the envelope: %q", apiErr.Error())
	}
}

func TestAPIErrorEnvelopeUnwrap(t *testing.T) {
	cases := []struct {
		body string
		want string
	}{
		{`{"error":"service not found","code":"gone"}`, "returned 404 gone: service not found"},
		{"plain text body", "returned 404 not_found: plain text body"},
		{`{"message":"no error field"}`, `{"message":"no error field"}`},
		{"", "returned 404 not_found: "},
	}
	for _, tc := range cases {
		e := &APIError{Status: 404, Path: "/api/x", Body: tc.body}
		if !strings.Contains(e.Error(), tc.want) {
			t.Errorf("Error() = %q, want it to contain %q", e.Error(), tc.want)
		}
	}
}

// The ingress answers a restarting server with an HTML 502/504: that is a
// retry, as the CLI's -o json error says.
func TestIngressGatewayErrorIsUnavailable(t *testing.T) {
	for _, status := range []int{502, 503, 504} {
		e := &APIError{Status: status, Body: "<html>Bad Gateway</html>"}
		if got := e.Envelope().Code; got != "unavailable" {
			t.Errorf("%d: code %q, want unavailable", status, got)
		}
	}
	if got := (&APIError{Status: 500}).Envelope().Code; got != "internal" {
		t.Errorf("500: code %q, want internal", got)
	}
}

func TestPostJSONReadOnlyRefused(t *testing.T) {
	c := New(&config.Config{URL: "http://example.invalid", Token: "tok", ReadOnly: true})
	err := c.PostJSON(context.Background(), "/api/apps", map[string]string{"name": "x"}, nil)
	if err == nil || !strings.Contains(err.Error(), "read-only") {
		t.Fatalf("expected read-only refusal, got %v", err)
	}
}

func TestGetJSONIgnoresBodyWhenOutNil(t *testing.T) {
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"hello":"world"}`))
	})
	if err := c.GetJSON(context.Background(), "/api/whatever", nil); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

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
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		code := http.StatusMovedPermanently
		if strings.HasPrefix(r.URL.Path, "/308") {
			code = http.StatusPermanentRedirect
		}
		w.Header().Set("Location", target.URL+r.URL.Path)
		w.WriteHeader(code)
	})
	for _, tc := range []struct {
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
		err := c.doJSON(context.Background(), tc.method, tc.path, nil, nil)
		if (err == nil) != tc.ok || err != nil && !errors.Is(err, ErrNotKuso) {
			t.Errorf("%s %s: err = %v", tc.method, tc.path, err)
		}
		if tc.ok && (len(got) != 1 || got[0] != tc.method+" "+tc.path) {
			t.Errorf("%s %s reached the server as %v", tc.method, tc.path, got)
		}
	}
	if err := c.PostJSONTimeout(context.Background(), "/301/x", nil, nil, 0); !errors.Is(err, ErrNotKuso) {
		t.Errorf("a POST with its own timeout: err = %v", err)
	}
}
