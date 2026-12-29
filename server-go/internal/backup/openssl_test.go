package backup

import (
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
)

// requireOpenSSL returns the openssl binary when it is OpenSSL 3 or newer
// (the -pbkdf2 and dgst -mac the backup scripts use). Elsewhere it skips,
// except under CI, where a runner image without one must not turn these
// round trips silently green.
func requireOpenSSL(t *testing.T) string {
	t.Helper()
	skip := t.Skipf
	if os.Getenv("CI") != "" {
		skip = t.Fatalf
	}
	bin, err := exec.LookPath("openssl")
	if err != nil {
		skip("openssl not installed")
		return ""
	}
	out, _ := exec.Command(bin, "version").Output()
	if !openSSLAtLeast3(string(out)) {
		skip("need OpenSSL 3 or newer, have %q", out)
	}
	return bin
}

func openSSLAtLeast3(version string) bool {
	rest, ok := strings.CutPrefix(version, "OpenSSL ")
	if !ok {
		return false
	}
	major, _, _ := strings.Cut(rest, ".")
	n, err := strconv.Atoi(major)
	return err == nil && n >= 3
}

func TestOpenSSLAtLeast3(t *testing.T) {
	t.Parallel()
	for v, want := range map[string]bool{
		"OpenSSL 3.0.13 30 Jan 2024":  true,
		"OpenSSL 4.1.0 23 Oct 2026":   true,
		"OpenSSL 1.1.1w  11 Sep 2023": false,
		"LibreSSL 3.3.6":              false,
		"":                            false,
	} {
		if got := openSSLAtLeast3(v); got != want {
			t.Errorf("openSSLAtLeast3(%q) = %v, want %v", v, got, want)
		}
	}
}
