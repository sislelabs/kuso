package installscripts

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const shStubs = `log() { echo "LOG $*"; }
warn() { echo "WARN $*"; }
die() { echo "DIE $*"; exit 1; }
`

func section(t *testing.T, script, from, to string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "hack", script))
	if err != nil {
		t.Fatal(err)
	}
	_, rest, ok := strings.Cut(string(raw), from)
	if !ok {
		t.Fatalf("%q not found in %s", from, script)
	}
	body, _, ok := strings.Cut(rest, to)
	if !ok {
		t.Fatalf("%q not found in %s", to, script)
	}
	return body
}

// A fresh box with no DNS record, or with an IP-echo service down, used to
// end the installer with no message: the unguarded assignment tripped set -e.
func TestInstallerDNSPreflightExplainsItself(t *testing.T) {
	block := section(t, "install.sh", "# DNS pre-flight.", "# -------- 1. k3s")
	run := func(stubs string) (string, error) {
		return sh(t, shStubs+stubs+"\nKUSO_DOMAIN=kuso.example.com KUSO_LE_ENV=prod\n#"+block+"\necho REACHED")
	}
	const noRecord = `curl() { echo 203.0.113.5; }
getent() { return 2; }`
	if out, err := run(noRecord); err == nil || !strings.Contains(out, "Add an A record pointing kuso.example.com at 203.0.113.5") {
		t.Errorf("no DNS record: err=%v\n%s", err, out)
	}
	const firstServiceDown = `curl() { case "$*" in *ipify*) return 28 ;; *) echo 203.0.113.5 ;; esac; }
getent() { echo "203.0.113.5 kuso.example.com"; }`
	if out, err := run(firstServiceDown); err != nil || !strings.Contains(out, "DNS check OK") || !strings.Contains(out, "REACHED") {
		t.Errorf("first IP service down: err=%v\n%s", err, out)
	}
	const allDown = `curl() { return 28; }
getent() { return 2; }`
	if out, err := run(allDown); err != nil || !strings.Contains(out, "skipping DNS check") || !strings.Contains(out, "REACHED") {
		t.Errorf("no IP service: err=%v\n%s", err, out)
	}
}

// Re-running with a new KUSO_ADMIN_PASSWORD used to print it as the password
// while the old one kept working.
func TestInstallerAdminPasswordRerun(t *testing.T) {
	block := section(t, "install.sh", "# -------- 11c. admin password --------", "echo\nif [[ \"$KUSO_LE_ENV\" == \"staging\" ]]")
	const kubectl = `kubectl() {
  echo "kubectl $*" >> "$CALLS"
  case "$*" in
    *"rollout status"*) [[ "$ROLLOUT" == ok ]] ;;
    *" logs "*) echo "$LOGS" ;;
  esac
}
`
	run := func(env string) (string, string) {
		t.Helper()
		calls := filepath.Join(t.TempDir(), "calls")
		out, err := sh(t, shStubs+kubectl+"CALLS="+calls+" KUSO_DOMAIN=k.example ROLLOUT=ok LOGS='admin: KUSO_ADMIN_PASSWORD_FORCE_RESET applied'\n"+env+"\n#"+block)
		if err != nil {
			t.Fatalf("%s: %v\n%s", env, err, out)
		}
		b, _ := os.ReadFile(calls)
		return out, string(b)
	}

	out, calls := run("FRESH_SERVER=1 EXISTING_ADMIN= ADMIN_PASSWORD=gen1")
	if calls != "" || !strings.Contains(out, "Password:  gen1") {
		t.Errorf("fresh install: calls %q\n%s", calls, out)
	}
	out, calls = run("FRESH_SERVER=0 EXISTING_ADMIN=old ADMIN_PASSWORD=old")
	if calls != "" || !strings.Contains(out, "unchanged") {
		t.Errorf("plain re-run: calls %q\n%s", calls, out)
	}

	out, calls = run("FRESH_SERVER=0 EXISTING_ADMIN=old ADMIN_PASSWORD=new KUSO_ADMIN_PASSWORD=new")
	if !strings.Contains(calls, "KUSO_ADMIN_PASSWORD_FORCE_RESET=true") || !strings.Contains(calls, "KUSO_ADMIN_PASSWORD_FORCE_RESET-") || !strings.Contains(out, "Password:  new") {
		t.Errorf("rotation: calls %q\n%s", calls, out)
	}
	for _, broken := range []string{"ROLLOUT=no", "LOGS='admin: force reset password err=not found'"} {
		out, calls = run("FRESH_SERVER=0 EXISTING_ADMIN=old ADMIN_PASSWORD=new KUSO_ADMIN_PASSWORD=new " + broken)
		if !strings.Contains(calls, "KUSO_ADMIN_PASSWORD_FORCE_RESET-") || strings.Contains(out, "Password:  new") || !strings.Contains(out, "NOT CHANGED") {
			t.Errorf("failed rotation (%s): calls %q\n%s", broken, calls, out)
		}
	}

	// The credentials Secret was lost: the random value is not the password.
	out, calls = run("FRESH_SERVER=0 EXISTING_ADMIN= ADMIN_PASSWORD=gen2")
	if calls != "" || strings.Contains(out, "gen2") || !strings.Contains(out, "NOT CHANGED") {
		t.Errorf("lost Secret: calls %q\n%s", calls, out)
	}
}
