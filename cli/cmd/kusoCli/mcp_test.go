package kusoCli

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"kuso/cmd/kusoCli/version"
)

func TestReleaseKeyMatchesTheServers(t *testing.T) {
	want, err := os.ReadFile("../../../server-go/internal/updater/releasekey.pub")
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(want)) != strings.TrimSpace(releaseKey) {
		t.Error("cli/cmd/kusoCli/releasekey.pub differs from server-go/internal/updater/releasekey.pub; copy the server's")
	}
}

func TestInstallMCPVerifiesWhatItInstalls(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	origKey, origBase := releaseKey, releaseBase
	t.Cleanup(func() { releaseKey, releaseBase = origKey, origBase })
	releaseKey = base64.StdEncoding.EncodeToString(pub)

	asset := "kuso-mcp-" + runtime.GOOS + "-" + runtime.GOARCH
	if runtime.GOOS == "windows" {
		asset += ".exe"
	}
	bin := []byte("#!/bin/sh\necho " + version.GetVersion() + "\n")
	sum := sha256.Sum256(bin)
	sums := []byte(fmt.Sprintf("%s  other\n%s  %s\n", strings.Repeat("0", 64), hex.EncodeToString(sum[:]), asset))
	sig := func(b []byte) []byte {
		return []byte(base64.StdEncoding.EncodeToString(ed25519.Sign(priv, b)) + "\n")
	}
	for name, c := range map[string]struct {
		files map[string][]byte
		fail  string
	}{
		"good":             {map[string][]byte{asset: bin, "SHA256SUMS": sums, "SHA256SUMS.sig": sig(sums)}, ""},
		"unsigned":         {map[string][]byte{asset: bin, "SHA256SUMS": sums}, "HTTP 404"},
		"signature forged": {map[string][]byte{asset: bin, "SHA256SUMS": sums, "SHA256SUMS.sig": sig([]byte("x"))}, "bad signature"},
		"binary swapped":   {map[string][]byte{asset: []byte("evil"), "SHA256SUMS": sums, "SHA256SUMS.sig": sig(sums)}, "checksum mismatch"},
		"asset missing":    {map[string][]byte{"SHA256SUMS": []byte("a  b\n"), "SHA256SUMS.sig": sig([]byte("a  b\n"))}, "has no " + asset},
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				b, ok := c.files[strings.TrimPrefix(r.URL.Path, "/"+version.GetVersion()+"/")]
				if !ok {
					http.NotFound(w, r)
					return
				}
				_, _ = w.Write(b)
			}))
			defer srv.Close()
			releaseBase = srv.URL
			dest := filepath.Join(t.TempDir(), "bin", "kuso-mcp")
			err := installMCP(context.Background(), dest)
			if c.fail == "" {
				if err != nil {
					t.Fatal(err)
				}
				if runtime.GOOS != "windows" && mcpVersion(dest) != version.GetVersion() {
					t.Errorf("installed binary does not run: %q", mcpVersion(dest))
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), c.fail) {
				t.Errorf("err = %v, want %q", err, c.fail)
			}
			if _, serr := os.Stat(dest); serr == nil {
				t.Error("a refused binary was left in place")
			}
		})
	}
}

func TestWithoutEnv(t *testing.T) {
	got := withoutEnv([]string{"KUSO_TOKEN=x", "PATH=/bin", "KUSO_TOKENS=y"}, "KUSO_TOKEN")
	if strings.Join(got, " ") != "PATH=/bin KUSO_TOKENS=y" {
		t.Errorf("got %v", got)
	}
}
