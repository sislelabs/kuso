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
	t.Parallel()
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
getent() { [ "$1" = hosts ] || printf '%s\n' "203.0.113.5 STREAM kuso.example.com" "203.0.113.5 DGRAM"; }`
	if out, err := run(firstServiceDown); err != nil || !strings.Contains(out, "DNS check OK") || !strings.Contains(out, "REACHED") {
		t.Errorf("first IP service down: err=%v\n%s", err, out)
	}
	const ipv6First = `curl() { echo 203.0.113.5; }
getent() { case "$1" in hosts) echo "2001:db8::5 kuso.example.com" ;; ahostsv4) echo "203.0.113.5 STREAM kuso.example.com" ;; esac; }`
	if out, err := run(ipv6First); err != nil || !strings.Contains(out, "DNS check OK") {
		t.Errorf("AAAA record next to the right A record: err=%v\n%s", err, out)
	}
	const elsewhere = `curl() { echo 203.0.113.5; }
getent() { [ "$1" = hosts ] || printf '%s\n' "198.51.100.1 STREAM a" "198.51.100.2 STREAM"; }`
	if out, err := run(elsewhere); err != nil || !strings.Contains(out, "resolves to 198.51.100.1, 198.51.100.2 but this host is 203.0.113.5") {
		t.Errorf("another host: err=%v\n%s", err, out)
	}
	const allDown = `curl() { return 28; }
getent() { return 2; }`
	if out, err := run(allDown); err != nil || !strings.Contains(out, "skipping DNS check") || !strings.Contains(out, "REACHED") {
		t.Errorf("no IP service: err=%v\n%s", err, out)
	}
}

// On a re-run after CNPG rebuilt the first instance, there is no
// kuso-postgres-1: the installer waited five minutes and warned.
func TestInstallerWaitsForThePrimaryUnderAnyName(t *testing.T) {
	t.Parallel()
	block := section(t, "install.sh", "log \"waiting for kuso-postgres Cluster primary", "# Wait for the dsn-stamp Job")
	out, err := sh(t, shStubs+`sleep() { echo SLEPT; }
kubectl() {
  case "$*" in
    *"-l cnpg.io/cluster=kuso-postgres,cnpg.io/instanceRole=primary"*) echo pod/kuso-postgres-2 ;;
    *) return 1 ;;
  esac
}
log "waiting`+block)
	if err != nil || strings.Contains(out, "SLEPT") || strings.Contains(out, "WARN") {
		t.Errorf("err=%v\n%s", err, out)
	}
}

// Re-running with a new KUSO_ADMIN_PASSWORD used to print it as the password
// while the old one kept working.
func TestInstallerAdminPasswordRerun(t *testing.T) {
	t.Parallel()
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

// L-3: a 6Gi buildkitd limit on a 4 GB host never fires before the host
// OOM-kills something else.
func TestBuildkitdMemLimit(t *testing.T) {
	t.Parallel()
	fn := shellFunc(t, "install.sh", "buildkitd_mem_limit")
	for _, c := range []struct{ in, want string }{
		{"3880200Ki", "2084Mi"},            // 4 GB VPS
		{"7895000Ki\n3880200Ki", "2084Mi"}, // smallest build node wins
		{"16Gi", "6Gi"},
		{"11170Mi", "6143Mi"},
		{"11200Mi", "6Gi"},
		{"1Gi", "1024Mi"},
		{"", "6Gi"},
	} {
		out, err := sh(t, fn+"\nprintf '%s\\n' '"+c.in+"' | buildkitd_mem_limit")
		if err != nil || strings.TrimSpace(out) != c.want {
			t.Errorf("%q: %q %v, want %s", c.in, out, err, c.want)
		}
	}
}

// L9k-M1: k3s and containerd use ~1Gi with no pod request. Before the
// reserve, allocatable == capacity and both the buildkitd limit and the
// "Room for apps" line counted that memory as free.
func TestAppMemMib(t *testing.T) {
	t.Parallel()
	fns := shellFunc(t, "install.sh", "system_reserved_mib") + "\n" +
		shellFunc(t, "install.sh", "mem_mib") + "\n" +
		shellFunc(t, "install.sh", "app_mem_mib") + "\n" +
		shellFunc(t, "install.sh", "buildkitd_mem_limit") + "\n"
	for _, c := range []struct{ in, want, bk string }{
		{"true|3880200Ki|3880200Ki", "3021Mi", "1661Mi"},       // 4 GB server, no reserve: 3789 - 768
		{"true|3880200Ki|3093768Ki", "3021Mi", "1661Mi"},       // same node reserved at install: not taken twice
		{"true|8025284Ki|8025284Ki", "6836Mi", "3759Mi"},       // 7837 - (512 + 7837/16)
		{"true|16Gi|16Gi", "15360Mi", "6Gi"},                   // cap 1Gi
		{"|8025284Ki|8025284Ki", "7209Mi", "3964Mi"},           // agent: 7837 - (384 + 7837/32)
		{"|3880200Ki|3880200Ki\ntrue|16Gi|16Gi", "", "1802Mi"}, // smallest build node wins
		{"true|3880200Ki|3880200Ki|2", "3021Mi|2", ""},         // extra field kept
	} {
		if c.want != "" {
			out, err := sh(t, fns+"printf '%s\\n' '"+c.in+"' | app_mem_mib")
			if err != nil || strings.TrimSpace(out) != c.want {
				t.Errorf("app_mem_mib %q: %q %v, want %s", c.in, out, err, c.want)
			}
		}
		if c.bk != "" {
			out, err := sh(t, fns+"printf '%s\\n' '"+c.in+"' | app_mem_mib | buildkitd_mem_limit")
			if err != nil || strings.TrimSpace(out) != c.bk {
				t.Errorf("buildkitd limit %q: %q %v, want %s", c.in, out, err, c.bk)
			}
		}
	}
}

func TestClusterHeadroomLeavesSystemReserve(t *testing.T) {
	t.Parallel()
	fns := shellFunc(t, "install.sh", "system_reserved_mib") + "\n" +
		shellFunc(t, "install.sh", "mem_mib") + "\n" +
		shellFunc(t, "install.sh", "app_mem_mib") + "\n" +
		shellFunc(t, "install.sh", "cluster_headroom") + "\n"
	stub := `kubectl() { case "$*" in *pods*) printf 'R|100m|256Mi\nR||\n' ;; *) printf 'true|3880200Ki|3880200Ki|2\n' ;; esac; }` + "\n"
	out, err := sh(t, stub+fns+"cluster_headroom")
	if err != nil || strings.TrimSpace(out) != "2000 3021 100 256" {
		t.Errorf("cluster_headroom: %q %v, want 2000 3021 100 256", out, err)
	}
}

// A fresh k3s install writes the reserve as a kubelet drop-in before k3s
// starts; an existing k3s is left alone (changing it means a restart).
func TestFreshK3sReservesSystemMemory(t *testing.T) {
	t.Parallel()
	block := section(t, "install.sh", "# -------- 1. k3s", "K3S_FRESH=1")
	drop := strings.Index(block, "/var/lib/rancher/k3s/agent/etc/kubelet.conf.d/50-kuso-system-reserved.conf")
	if drop < 0 || drop > strings.Index(block, `sh "$k3s_installer"`) {
		t.Error("the fresh k3s install no longer writes the system-reserved drop-in before running the installer")
	}
	if !strings.Contains(block, `systemReserved:\n  memory: %sMi`) || !strings.Contains(block, `system_reserved_mib true "$host_mem_mib"`) {
		t.Error("the drop-in no longer sets systemReserved from system_reserved_mib")
	}
}

// install.sh's sed rewrites this exact line; reformatting it would ship
// the 6Gi limit to every host again.
func TestBuildkitdMemLimitLineIsRewritable(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "deploy", "buildkitd.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(raw), "\n              memory: 6Gi\n"); n != 1 {
		t.Errorf("deploy/buildkitd.yaml has %d '              memory: 6Gi' lines, install.sh's sed needs exactly 1", n)
	}
	if !strings.Contains(section(t, "install.sh", "# -------- 8a2. buildkitd", "\n# -------- "), `s/^              memory: 6Gi\$/`) {
		t.Error("install.sh no longer rewrites the buildkitd memory limit")
	}
}

// r9h L-5: the default disk sizes add up to 48G, more than a 40GB VPS
// has free, so a fresh install sizes them from the free disk.
func TestDiskSizes(t *testing.T) {
	t.Parallel()
	fn := shellFunc(t, "install.sh", "disk_sizes")
	for _, c := range []struct{ in, want string }{
		{"", "16GB 20Gi 10Gi 2GB"},
		{"x", "16GB 20Gi 10Gi 2GB"},
		{"104857600", "16GB 20Gi 10Gi 2GB"},  // 100 GiB free
		{"67108864", "10GB 13Gi 6Gi 1365MB"}, // 64 GiB free
		{"33554432", "5GB 6Gi 3Gi 682MB"},    // 32 GiB free: a 40GB VPS
		{"8388608", "4GB 5Gi 2Gi 512MB"},     // floors
	} {
		out, err := sh(t, fn+"\nprintf '%s\\n' '"+c.in+"' | disk_sizes")
		if err != nil || strings.TrimSpace(out) != c.want {
			t.Errorf("%q: %q %v, want %s", c.in, out, err, c.want)
		}
	}
}

// install.sh's seds rewrite these exact lines; reformatting one would
// ship the full default size to every host again.
func TestDiskSizeLinesAreRewritable(t *testing.T) {
	for _, c := range []struct{ file, line, sed string }{
		{"buildkitd.yaml", "\n      maxUsedSpace = \"16GB\"\n", `s|^      maxUsedSpace = "16GB"$|`},
		{"registry.yaml", "\n      storage: 20Gi\n", `s|^( +storage:) 20Gi$|`},
		{"postgres.yaml", "\n    size: 10Gi\n", `s|^    size: 10Gi\$|`},
		{"prometheus.yaml", "\n            - --storage.tsdb.retention.size=2GB\n", `s|retention\.size=2GB$|`},
	} {
		raw, err := os.ReadFile(filepath.Join("..", "..", "..", "deploy", c.file))
		if err != nil {
			t.Fatal(err)
		}
		if n := strings.Count(string(raw), c.line); n != 1 {
			t.Errorf("deploy/%s has %d %q lines, install.sh's sed needs exactly 1", c.file, n, strings.TrimSpace(c.line))
		}
		if !strings.Contains(section(t, "install.sh", "# -------- 8. registry", "# -------- 9. "), c.sed) {
			t.Errorf("install.sh no longer rewrites the size in deploy/%s", c.file)
		}
	}
}

// The old check compared the Secret with one this install never creates, so a
// kuso-postgres-conn holding the wrong password went unnoticed.
func TestInstallerTriesTheDatabasePassword(t *testing.T) {
	t.Parallel()
	block := section(t, "install.sh", "# The role keeps the password it was created with;", "# Recovery hint for the rare case")
	run := func(answer string) string {
		t.Helper()
		out, err := sh(t, shStubs+`PG_PRIMARY=role=primary
kubectl() { case "$*" in
  *"get pod"*) echo kuso-postgres-4 ;;
  *"get secret"*) printf 'c2VjcmV0' ;;
  *"exec -i kuso-postgres-4"*) read -r pw; [ "$pw" = secret ] || { echo "got password $pw"; return 1; }; `+answer+` ;;
esac; }
#`+block)
		if err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		return out
	}
	if out := run(`echo 'psql: error: FATAL:  password authentication failed for user "kuso"'; return 2`); !strings.Contains(out, "WARN the password in kuso-postgres-conn is not the one the database expects") {
		t.Errorf("wrong password: no warning\n%s", out)
	}
	for _, answer := range []string{"echo 1", "echo 'error: unable to upgrade connection'; return 1"} {
		if out := run(answer); strings.Contains(out, "WARN") {
			t.Errorf("%s: %s", answer, out)
		}
	}
}

// With the chart's default policy traefik sees a node's address, so all
// clients share one login limit. Local is only safe with one node.
func TestInstallerKeepsClientAddressesOnOneNode(t *testing.T) {
	t.Parallel()
	args := section(t, "install.sh", "# Local keeps the client's address;", "# Request log (docs/REQUEST_LOG.md)")
	install := section(t, "install.sh", `|| die "could not fetch a verified traefik chart;`, `  log "traefik already installed; skipping"`)
	_, install, _ = strings.Cut(install, "\n")
	run := func(nodes string) string {
		out, err := sh(t, shStubs+`helm() { echo "HELM $*"; }
TRAEFIK_CHART=c; KUSO_NODE_COUNT=`+nodes+`
TRAEFIK_HA_ARGS=(--ha) TRAEFIK_HEADER_ARGS=(--h) TCP_POOL_ARGS=(--p)
#`+args+strings.Replace(strings.TrimSuffix(strings.TrimSpace(install), "else"), "--wait --timeout=180s >/dev/null", "--wait", 1))
		if err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		_, helm, _ := strings.Cut(out, "HELM ")
		if (nodes == "1") == strings.Contains(out, "WARN") {
			t.Errorf("%s nodes:\n%s", nodes, out)
		}
		return helm
	}
	const local = "service.spec.externalTrafficPolicy=Local"
	if !strings.Contains(run("1"), local) || strings.Contains(run("3"), local) {
		t.Errorf("1 node: %s\n3 nodes: %s", run("1"), run("3"))
	}
}

// Without a digest the installer would run whatever the tag points at now.
func TestInstallerWantsASignedDigest(t *testing.T) {
	t.Parallel()
	block := section(t, "install.sh", "# tag@digest. Run exactly those bytes when the tags match what we install.\n  local ref\n", "# kuso_manifest <repo path>")
	run := func(version, server, operator string) (string, error) {
		dir := t.TempDir()
		release := `{
  "version": "` + version + `",
  "components": {
    "server": { "image": "ghcr.io/sislelabs/kuso-server-go:` + server + `" },
    "operator": { "image": "ghcr.io/sislelabs/kuso-operator:` + operator + `" }
  }
}`
		if err := os.WriteFile(filepath.Join(dir, "release.json"), []byte(release), 0o600); err != nil {
			t.Fatal(err)
		}
		return sh(t, shStubs+`KUSO_SERVER_VERSION=v1.2.3 KUSO_VERSION=v1.2.0 unverified_hint=hint
f() { local dir="`+dir+`" ref got
`+block+`
f; echo "RUNS $KUSO_SERVER_IMAGE_REF"`)
	}
	const digest = "@sha256:abc"
	if out, err := run("v1.2.3", "v1.2.3"+digest, "v1.2.0"+digest); err != nil || !strings.Contains(out, "RUNS v1.2.3"+digest) || strings.Contains(out, "WARN") {
		t.Errorf("signed release: %v\n%s", err, out)
	}
	if out, err := run("v1.2.3", "v1.2.3"+digest, "v1.1.0"+digest); err != nil || !strings.Contains(out, "WARN") {
		t.Errorf("operator from another version should only warn: %v\n%s", err, out)
	}
	for _, r := range [][2]string{{"v1.2.3", "v1.2.3"}, {"v1.2.2", "v1.2.3" + digest}, {"v1.2.3", "v1.2.2" + digest}} {
		if out, err := run(r[0], r[1], "v1.2.0"+digest); err == nil {
			t.Errorf("version %s, server %s: installed\n%s", r[0], r[1], out)
		}
	}
}
