package installscripts

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const issuerVars = "KUSO_LE_ENV=prod KUSO_EMAIL=ops@example.com\nsleep() { SECONDS=$((SECONDS + 30)); }\n"

// Applying an existing issuer whole replaced its solvers, so a DNS-01 solver
// an admin had added was gone and its wildcard stopped renewing.
func TestInstallerKeepsExistingIssuers(t *testing.T) {
	t.Parallel()
	block := section(t, "install.sh", "# -------- 6. ClusterIssuer --------", "# -------- 7. CRDs --------")
	calls := filepath.Join(t.TempDir(), "calls")
	run := func(kubectl string) (string, string, error) {
		_ = os.Remove(calls)
		out, err := sh(t, shStubs+issuerVars+"CALLS="+calls+"\nkubectl() { echo \"$*\" >> \"$CALLS\"; "+kubectl+"; }\n"+block+"\necho REACHED")
		raw, _ := os.ReadFile(calls)
		return out, string(raw), err
	}

	out, got, err := run(`case "$1" in get) echo "clusterissuer/$3" ;; esac`)
	if err != nil || !strings.Contains(out, "REACHED") {
		t.Fatalf("re-run: %v\n%s", err, out)
	}
	if strings.Contains(got, "apply") || strings.Contains(got, "create") {
		t.Errorf("an existing issuer was rewritten:\n%s", got)
	}
	if want := `patch clusterissuer letsencrypt-prod --type=merge -p {"spec":{"acme":{"email":"ops@example.com"}}}`; !strings.Contains(got, want) {
		t.Errorf("email not updated:\n%s", got)
	}

	if out, got, err = run(`case "$1" in create) cat >> "$CALLS" ;; esac`); err != nil {
		t.Fatalf("fresh: %v\n%s", err, out)
	}
	for _, want := range []string{"name: letsencrypt-staging\n", "name: letsencrypt-prod\n", "server: https://acme-v02.api.letsencrypt.org/directory", "email: ops@example.com", "class: traefik"} {
		if !strings.Contains(got, want) {
			t.Errorf("fresh install: missing %q in\n%s", want, got)
		}
	}
}

// The issuer loop used to retry for ever with the error hidden.
func TestInstallerIssuerLoopGivesUpWithTheError(t *testing.T) {
	t.Parallel()
	block := section(t, "install.sh", "# -------- 6. ClusterIssuer --------", "# -------- 7. CRDs --------")
	out, err := sh(t, shStubs+issuerVars+`kubectl() { [ "$1" = get ] || { echo 'failed calling webhook "webhook.cert-manager.io"' >&2; return 1; }; }`+"\n"+block)
	if err == nil || !strings.Contains(out, "DIE could not create the ClusterIssuer letsencrypt-staging") || !strings.Contains(out, "failed calling webhook") {
		t.Errorf("err=%v\n%s", err, out)
	}
}

// A first run that died on the webhook asks for a re-run, which skipped the
// wait because the namespace exists.
func TestInstallerWaitsForWebhookOnRerun(t *testing.T) {
	t.Parallel()
	block := section(t, "install.sh", "# -------- 5. cert-manager --------", "# -------- 6. ClusterIssuer --------")
	const stubs = "sleep() { SECONDS=$((SECONDS + 30)); }\n"
	out, err := sh(t, shStubs+stubs+`kubectl() { [ "$1" != wait ]; }`+"\n"+block)
	if err == nil || !strings.Contains(out, "DIE cert-manager-webhook never became Available") {
		t.Errorf("stuck webhook: err=%v\n%s", err, out)
	}
	// cert-manager under another release name has no such Deployment.
	if out, err := sh(t, shStubs+stubs+`kubectl() { [ "$2" = ns ]; }`+"\n"+block); err != nil {
		t.Errorf("other release name: %v\n%s", err, out)
	}
}

func TestReplicasSurviveRerun(t *testing.T) {
	t.Parallel()
	fns := shellFunc(t, "install.sh", "keep_replicas") + "\n" + shellFunc(t, "install.sh", "platform_replicas") + "\n"
	for _, c := range []struct{ live, vars, call, want string }{
		{"", "", "keep_replicas kuso-server 1", "1"},
		{"2", "", "keep_replicas kuso-server 1", "2"},
		{"0", "", "keep_replicas kuso-server 1", "1"},
		{"3", "PLATFORM_REPLICAS=2", "platform_replicas kuso-activator", "3"},
		{"1", "PLATFORM_REPLICAS=2", "platform_replicas kuso-activator", "2"},
		{"2", "PLATFORM_REPLICAS=1", "platform_replicas kuso-activator", "1"},
		{"3", "PLATFORM_REPLICAS=2 KUSO_PLATFORM_REPLICAS=2", "platform_replicas kuso-activator", "2"},
	} {
		out, err := sh(t, "kubectl() { [ -n '"+c.live+"' ] && echo '"+c.live+"'; }\n"+fns+c.vars+"\n"+c.call)
		if err != nil || strings.TrimSpace(out) != c.want {
			t.Errorf("live=%q %s %s: %q %v, want %s", c.live, c.vars, c.call, out, err, c.want)
		}
	}
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "deploy", "server-go.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(raw), "\n  replicas: 1\n"); n != 1 {
		t.Errorf("deploy/server-go.yaml has %d replicas lines, install.sh's sed needs exactly 1", n)
	}
	if !strings.Contains(section(t, "install.sh", "# -------- 11. server --------", "# Admission fences"), "keep_replicas kuso-server 1") {
		t.Error("install.sh no longer keeps kuso-server's replicas")
	}
}
