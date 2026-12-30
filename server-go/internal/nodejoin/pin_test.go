package nodejoin

import (
	"context"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

// The minted command runs under a real curl: the matching key registers, any
// other key stops before the token is sent.
func TestOneLiner_PinnedKey(t *testing.T) {
	if _, err := exec.LookPath("curl"); err != nil {
		t.Skip("no curl")
	}
	var registered atomic.Int32
	mux := http.NewServeMux()
	srv := httptest.NewTLSServer(mux)
	defer srv.Close()
	mux.HandleFunc("/bootstrap", func(w http.ResponseWriter, r *http.Request) {
		s, err := RenderScript(ScriptParams{PublicURL: srv.URL, JTI: r.URL.Query().Get("token")})
		if err != nil {
			t.Error(err)
		}
		_, _ = w.Write([]byte(s))
	})
	mux.HandleFunc("/bootstrap/register-node", func(w http.ResponseWriter, _ *http.Request) {
		registered.Add(1)
		w.WriteHeader(http.StatusGone)
	})

	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	pin := CertKeyPin(certPEM)
	other := "sha256//" + strings.Repeat("A", 43) + "="

	dir := t.TempDir()
	ca := filepath.Join(dir, "ca.pem")
	if err := os.WriteFile(ca, certPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "sudo"), []byte("#!/bin/sh\nexec \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	run := func(cmd string) string {
		c := exec.Command("sh", "-c", cmd)
		c.Env = append(os.Environ(), "CURL_CA_BUNDLE="+ca, "PATH="+dir+":"+os.Getenv("PATH"))
		out, _ := c.CombinedOutput()
		return string(out)
	}

	good := BuildOneLiner(srv.URL, "tok", pin)
	if out := run(good); registered.Load() != 1 {
		t.Fatalf("matching key: registered=%d\n%s", registered.Load(), out)
	}
	if out := run(strings.ReplaceAll(good, pin, other)); registered.Load() != 1 || !strings.Contains(out, "pinned public key") {
		t.Errorf("other key fetched the script: registered=%d\n%s", registered.Load(), out)
	}
	// The script's own call is pinned too.
	if out := run(strings.Replace(good, "-- '"+pin, "-- '"+other, 1)); registered.Load() != 1 || !strings.Contains(out, "different TLS key") {
		t.Errorf("other key got the token: registered=%d\n%s", registered.Load(), out)
	}
	if out := run(BuildOneLiner(srv.URL, "tok", "")); registered.Load() != 2 {
		t.Errorf("command without a pin: registered=%d\n%s", registered.Load(), out)
	}
}

func TestServesPin(t *testing.T) {
	srv := httptest.NewTLSServer(http.NotFoundHandler())
	defer srv.Close()
	own := keyPin(srv.Certificate())
	ctx := context.Background()
	if !ServesPin(ctx, srv.URL, own) {
		t.Error("the served key is not recognised")
	}
	if ServesPin(ctx, srv.URL, "sha256//proxy") {
		t.Error("a URL serving another key would be pinned to ours")
	}
	if ServesPin(ctx, strings.Replace(srv.URL, "https", "http", 1), own) {
		t.Error("plain http has no key to pin")
	}
}
