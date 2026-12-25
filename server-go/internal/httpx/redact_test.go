package httpx

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestErrorsDoNotQuoteTheURL(t *testing.T) {
	t.Setenv("KUSO_ALLOW_PRIVATE_OUTBOUND", "")
	const secret = "s3cr3t"
	for name, target := range map[string]string{
		"refused dial":  "http://127.0.0.1:1/hook/" + secret,
		"unparsable":    "http://host/hook/" + secret + "%zz",
		"unknown proto": "gopher://host/" + secret,
	} {
		resp, err := SSRFSafeNoRedirectClient(0).Post(target, "", nil)
		if err == nil {
			resp.Body.Close()
			t.Fatalf("%s: no error", name)
		}
		if got := WithoutURL(err).Error(); strings.Contains(got, secret+"%zz") || strings.Contains(got, "/"+secret) {
			t.Errorf("%s: %s", name, got)
		}
	}
}

// A receiver that moves to https redirects to the same secret path.
func TestRefusedRedirectNamesOnlyTheHost(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://hooks.example/services/s3cr3t?key=s3cr3t", http.StatusFound)
	}))
	defer srv.Close()
	c := SSRFSafeNoRedirectClient(0)
	c.Transport = srv.Client().Transport
	_, err := c.Get(srv.URL)
	if err == nil {
		t.Fatal("redirect followed")
	}
	if msg := WithoutURL(err).Error(); strings.Contains(msg, "s3cr3t") || !strings.Contains(msg, "https://hooks.example") {
		t.Errorf("err = %s", msg)
	}
}

func TestHideURL(t *testing.T) {
	const target = "https://logs.example/v1/input/s3cr3t?dd-api-key=k3y"
	for _, reply := range []string{"Cannot POST /v1/input/s3cr3t", "no route /v1/input/s3cr3t?dd-api-key=k3y", "bad query dd-api-key=k3y"} {
		if got := HideURL(reply, target); strings.Contains(got, "s3cr3t") || strings.Contains(got, "k3y") {
			t.Errorf("%q", got)
		}
	}
	if got := HideURL("bad token / retry", "https://logs.example/"); got != "bad token / retry" {
		t.Errorf("a bare host changed the reply: %q", got)
	}
}
