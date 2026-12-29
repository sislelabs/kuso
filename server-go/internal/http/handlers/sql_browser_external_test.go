package handlers

import (
	"database/sql"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/lib/pq"

	"kuso/server/internal/kube"
)

// The SQL browser provisions a NOSUPERUSER kuso_browser role and refuses to
// fall back to the addon's own account. That guard exists because the addon
// chart's `kuso` user IS a superuser on the stock postgres image, where a
// browser session could reach COPY … TO PROGRAM.
//
// A managed provider inverts both halves: the credentials kuso holds are an
// ordinary non-superuser (so there is nothing to escalate away from) and they
// lack CREATEROLE (so the role can never be provisioned). Fail-closed there
// means the browser is permanently unavailable for a database that was never
// dangerous. Skip provisioning for external addons; keep it everywhere else.

func TestNeedsBrowserRole(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		external *kube.KusoAddonExternal
		want     bool
		why      string
	}{
		{"InClusterAddonStillProvisions", nil, true,
			"in-cluster postgres must still use the restricted role — its admin user is a superuser"},
		{"ExternalAddonSkips", &kube.KusoAddonExternal{SecretName: "gadgets-psdb-external"}, false,
			"external addons cannot CREATE ROLE and hold no superuser; provisioning can only fail"},
		// An external addon whose secret names no source is not external in practice.
		{"EmptyExternalSecretStillProvisions", &kube.KusoAddonExternal{}, true,
			"an external block with no secretName is not an external addon"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			addon := &kube.KusoAddon{Spec: kube.KusoAddonSpec{Kind: "postgres", External: tc.external}}
			if got := needsBrowserRole(addon); got != tc.want {
				t.Errorf("needsBrowserRole = %v, want %v: %s", got, tc.want, tc.why)
			}
		})
	}
}

// Managed providers reject plaintext. The in-cluster addon serves plaintext by
// default, so the sslmode has to follow the addon rather than be hardcoded.
func TestBrowserSSLMode(t *testing.T) {
	t.Parallel()
	inCluster := &kube.KusoAddon{Spec: kube.KusoAddonSpec{Kind: "postgres"}}
	if got := browserSSLMode(inCluster); got != "disable" {
		t.Errorf("in-cluster sslmode = %q, want disable", got)
	}

	tlsAddon := &kube.KusoAddon{Spec: kube.KusoAddonSpec{Kind: "postgres", TLS: "require"}}
	if got := browserSSLMode(tlsAddon); got != "require" {
		t.Errorf("tls=require addon sslmode = %q, want require", got)
	}

	external := &kube.KusoAddon{Spec: kube.KusoAddonSpec{
		Kind:     "postgres",
		External: &kube.KusoAddonExternal{SecretName: "s"},
	}}
	if got := browserSSLMode(external); got != "require" {
		t.Errorf("external sslmode = %q, want require — managed providers refuse plaintext", got)
	}
}

func TestPgOpenAsDSN_CarriesSSLMode(t *testing.T) {
	t.Parallel()
	dsn := pgDSN("h", "5432", "u", "p", "db", "require")
	if !strings.Contains(dsn, "sslmode=require") {
		t.Errorf("dsn = %q, want sslmode=require", dsn)
	}
	if strings.Contains(dsn, "sslmode=disable") {
		t.Errorf("dsn = %q still pins sslmode=disable", dsn)
	}
}

// Every part of the DSN is a value from the addon's Secret.
func TestPgDSN_QuotesValues(t *testing.T) {
	t.Parallel()
	for _, v := range []string{"plain", "two words", "it's", `back\slash`, `x' sslmode='disable`, ""} {
		cfg, err := pq.NewConfig(pgDSN("h", "5432", "u"+v, v, "d"+v, "require"))
		if err != nil {
			t.Errorf("%q: %v", v, err)
			continue
		}
		if cfg.Password != v || cfg.User != "u"+v || cfg.Database != "d"+v || cfg.SSLMode != pq.SSLModeRequire {
			t.Errorf("%q read back as user %q, password %q, database %q, sslmode %q", v, cfg.User, cfg.Password, cfg.Database, cfg.SSLMode)
		}
	}
}

// The database name is the caller's: it must stay one value of the DSN.
func TestPgOpenAs_OddDatabaseName(t *testing.T) {
	t.Parallel()
	raw := os.Getenv("KUSO_TEST_PG_DSN")
	if raw == "" {
		t.Skip("KUSO_TEST_PG_DSN not set")
	}
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	pass, _ := u.User.Password()
	open := func(name string) *sql.DB {
		conn, err := pgOpenAsWithSSL(u.Hostname(), u.Port(), u.User.Username(), pass, name, "disable")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		return conn
	}
	admin := open(strings.TrimPrefix(u.Path, "/"))
	const name = `kuso_odd' host=evil \ клиент@1`
	if _, err := admin.Exec("CREATE DATABASE " + pq.QuoteIdentifier(name)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = admin.Exec("DROP DATABASE " + pq.QuoteIdentifier(name) + " WITH (FORCE)") })
	var got string
	if err := open(name).QueryRow("SELECT current_database()").Scan(&got); err != nil || got != name {
		t.Errorf("connected to %q, %v; want %q", got, err, name)
	}
}
