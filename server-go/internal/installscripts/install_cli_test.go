package installscripts

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"kuso/server/internal/testsh"
)

// install-cli.sh, run for real against a fake GitHub: curl is a stub that
// serves files from a directory.
func TestInstallCLI(t *testing.T) {
	t.Parallel()
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	if os.Getuid() == 0 {
		t.Skip("as root the script installs to /usr/local/bin")
	}
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	src, err := os.ReadFile("scripts/install-cli.sh")
	if err != nil {
		t.Fatal(err)
	}
	const line = `RELEASE_PUBKEY="`
	i := strings.Index(string(src), line) + len(line)
	// Two trusted keys, the signer second.
	keys := strings.Repeat("A", 43) + "= " + base64.StdEncoding.EncodeToString(pub)
	script := string(src[:i]) + keys + string(src[i+strings.IndexByte(string(src[i:]), '"'):])

	arch := map[string]string{"arm64": "arm64", "amd64": "amd64"}[runtime.GOARCH]
	asset, mcp := "kuso-"+runtime.GOOS+"-"+arch, "kuso-mcp-"+runtime.GOOS+"-"+arch
	sum := func(s string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(s))) }
	cli, mcpBin := "#!/bin/sh\necho 'Version: v0.60.0'\n", "#!/bin/sh\necho v0.60.0\n"
	goodSums := sum(cli) + "  " + asset + "\n" + sum(mcpBin) + "  " + mcp + "\n"
	sign := func(s string) string { return base64.StdEncoding.EncodeToString(ed25519.Sign(priv, []byte(s))) + "\n" }
	out, _ := exec.Command("openssl", "version").Output()
	openssl3 := strings.HasPrefix(string(out), "OpenSSL 3") || strings.HasPrefix(string(out), "OpenSSL 4")

	for _, c := range []struct {
		name, version string
		files         map[string]string
		env           []string
		fail          string
		wantMCP       bool
		needsOpenSSL  bool
	}{
		{"new release", "v0.60.0", map[string]string{asset: cli, mcp: mcpBin, "SHA256SUMS": goodSums, "SHA256SUMS.sig": sign(goodSums)}, nil, "", true, false},
		{"mcp skipped", "v0.60.0", map[string]string{asset: cli, mcp: mcpBin, "SHA256SUMS": goodSums, "SHA256SUMS.sig": sign(goodSums)}, []string{"KUSO_CLI_SKIP_MCP=1"}, "", false, false},
		{"old release without a signature", "v0.53.1", map[string]string{asset: cli, "SHA256SUMS": goodSums}, nil, "no SHA256SUMS.sig", false, false},
		{"old release accepted", "v0.53.1", map[string]string{asset: cli, "SHA256SUMS": goodSums}, []string{"KUSO_CLI_ALLOW_UNVERIFIED=1"}, "", false, false},
		{"older signed files under a new tag", "v0.61.0", map[string]string{asset: cli, mcp: mcpBin, "SHA256SUMS": goodSums, "SHA256SUMS.sig": sign(goodSums)}, nil, "say they are 0.60.0", false, true},
		{"new release without a signature", "v0.60.0", map[string]string{asset: cli, "SHA256SUMS": goodSums}, nil, "no SHA256SUMS.sig", false, false},
		{"unsigned accepted", "v0.60.0", map[string]string{asset: cli, mcp: mcpBin, "SHA256SUMS": goodSums}, []string{"KUSO_CLI_ALLOW_UNVERIFIED=1"}, "", true, false},
		{"forged signature", "v0.60.0", map[string]string{asset: cli, "SHA256SUMS": goodSums, "SHA256SUMS.sig": sign("other")}, nil, "not signed by the kuso release key", false, true},
		{"cli swapped", "v0.60.0", map[string]string{asset: "evil", "SHA256SUMS": goodSums, "SHA256SUMS.sig": sign(goodSums)}, nil, "checksum mismatch", false, false},
		{"mcp swapped", "v0.60.0", map[string]string{asset: cli, mcp: "evil", "SHA256SUMS": goodSums, "SHA256SUMS.sig": sign(goodSums)}, nil, "checksum mismatch for " + mcp, false, false},
		{"no sums", "v0.60.0", map[string]string{asset: cli}, nil, "has no SHA256SUMS", false, false},
		// S8-1: macOS's LibreSSL can't check the signature, which used to
		// install anyway.
		{"no OpenSSL 3", "v0.60.0", map[string]string{asset: cli, mcp: mcpBin, "SHA256SUMS": goodSums, "SHA256SUMS.sig": sign(goodSums)}, []string{"KUSO_CLI_OPENSSL=libressl"}, "without OpenSSL 3", false, false},
		{"no OpenSSL 3, accepted", "v0.60.0", map[string]string{asset: cli, mcp: mcpBin, "SHA256SUMS": goodSums, "SHA256SUMS.sig": sign(goodSums)}, []string{"KUSO_CLI_OPENSSL=libressl", "KUSO_CLI_ALLOW_UNVERIFIED=1"}, "", true, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if c.needsOpenSSL && !openssl3 {
				t.Skip("needs OpenSSL 3")
			}
			dir := t.TempDir()
			write := func(path, body string, mode os.FileMode) {
				t.Helper()
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(body), mode); err != nil {
					t.Fatal(err)
				}
			}
			for name, body := range c.files {
				write(filepath.Join(dir, "assets", name), body, 0o644)
			}
			write(filepath.Join(dir, "install.sh"), script, 0o755)
			testsh.Stub(t, filepath.Join(dir, "bin", "libressl"), "#!/bin/sh\necho 'LibreSSL 3.3.6'\n")
			testsh.Stub(t, filepath.Join(dir, "bin", "curl"), `#!/bin/sh
while [ $# -gt 0 ]; do case "$1" in -o) out="$2"; shift ;; http*) url="$1" ;; esac; shift; done
case "$url" in */releases/download/`+c.version+`/*) ;; *) exit 22 ;; esac
[ -f "`+dir+`/assets/${url##*/}" ] || exit 22
cp "`+dir+`/assets/${url##*/}" "$out"
`)
			cmd := exec.Command(sh, filepath.Join(dir, "install.sh"))
			cmd.Env = append([]string{"HOME=" + filepath.Join(dir, "home"), "PATH=" + filepath.Join(dir, "bin") + ":" + os.Getenv("PATH"),
				"KUSO_CLI_VERSION=" + c.version, "TMPDIR=" + dir}, c.env...)
			raw, err := cmd.CombinedOutput()
			if c.fail != "" {
				if err == nil || !strings.Contains(string(raw), c.fail) {
					t.Fatalf("err=%v, want %q in:\n%s", err, c.fail, raw)
				}
				if strings.HasPrefix(c.name, "mcp") {
					return
				}
				if _, err := os.Stat(filepath.Join(dir, "home/.local/bin/kuso")); err == nil {
					t.Error("a refused kuso was installed")
				}
				return
			}
			if err != nil {
				t.Fatalf("%v\n%s", err, raw)
			}
			if b, _ := os.ReadFile(filepath.Join(dir, "home/.local/bin/kuso")); string(b) != cli {
				t.Errorf("kuso = %q", b)
			}
			if b, _ := os.ReadFile(filepath.Join(dir, "home/.local/bin/kuso-mcp")); (string(b) == mcpBin) != c.wantMCP {
				t.Errorf("kuso-mcp = %q, want installed=%v\n%s", b, c.wantMCP, raw)
			}
			if c.name == "new release" && openssl3 && !strings.Contains(string(raw), "signature verified") {
				t.Errorf("signature not checked:\n%s", raw)
			}
		})
	}
}

// The scripts carry their own copy of the release key.
func TestInstallScriptsCarryTheReleaseKey(t *testing.T) {
	t.Parallel()
	key, err := os.ReadFile("../updater/releasekey.pub")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"scripts/install.sh", "scripts/install-cli.sh"} {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(b), `RELEASE_PUBKEY="`+strings.Join(strings.Fields(string(key)), " ")+`"`) {
			t.Errorf("%s does not carry releasekey.pub", f)
		}
	}
}
