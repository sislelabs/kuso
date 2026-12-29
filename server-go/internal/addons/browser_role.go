package addons

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"sync"

	"github.com/lib/pq"
)

// BrowserRole is the dedicated NOSUPERUSER login role the SQL browser
// connects as, instead of the addon's admin user (which the stock
// postgres image makes a superuser). A superuser can run
// `COPY … TO PROGRAM` (shell exec inside the pod) and pg_read_file
// regardless of any query denylist; this role cannot, because it lacks
// pg_execute_server_program / pg_read_server_files membership.
const BrowserRole = "kuso_browser"

// browserRoleProvisioned memoizes which addon releases already have the
// browser role so we don't re-run the DDL on every browser request.
// Keyed by browserRoleKey: the database (grants are per database) and a
// hash of the password (a re-added or repaired addon has a new one the role
// must pick up). A miss just re-runs the idempotent DDL.
var (
	browserRoleProvisioned   = map[string]struct{}{}
	browserRoleProvisionedMu sync.Mutex
)

// EnsureBrowserRole provisions the NOSUPERUSER kuso_browser login role in
// the addon's postgres, idempotently, via pod-exec as the admin user over
// the local trust socket (same mechanism as RepairPassword). It grants
// read+DML on the public schema and sets default privileges so future app
// tables (created by the admin user) are readable too. Safe to re-run.
// Covers both new and already-deployed addons — no separate migration.
//
// adminUser/pass/dbName come from the addon's -conn Secret; releaseName is
// the addon CR name (StatefulSet pod is <release>-0).
func (s *Service) EnsureBrowserRole(ctx context.Context, ns, releaseName, adminUser, pass, dbName string) error {
	if adminUser == "" || dbName == "" {
		return fmt.Errorf("browser role: missing admin user or db name")
	}
	key := browserRoleKey(ns, releaseName, dbName, pass)
	browserRoleProvisionedMu.Lock()
	_, done := browserRoleProvisioned[key]
	browserRoleProvisionedMu.Unlock()
	if done {
		return nil
	}

	// Passwords are generated alnum/hex, but escape defensively (mirrors
	// RepairPassword).
	escPass := strings.ReplaceAll(pass, "'", "''")

	// SECURITY: dbName and adminUser originate from the addon's -conn
	// Secret, which is populated from user-supplied CR spec fields
	// (KusoAddon.spec.database). They are NOT trustworthy here — an
	// earlier version of this comment claimed they were "validated
	// upstream", which was false: addons.Add copied req.Database
	// verbatim into the spec. This whole DDL string is executed by
	// `psql -c` as the addon's SUPERUSER, so an unquoted identifier
	// reaches `COPY … TO PROGRAM` (shell execution inside the addon
	// pod). Quote every interpolated identifier — pq.QuoteIdentifier
	// wraps in double quotes and doubles embedded ones, which is what
	// makes `db"; COPY …` inert.
	//
	// The API boundary now validates spec.database as well (see
	// addons.validDatabaseName); this is the second layer, kept because
	// CRs can also be applied directly with kubectl, bypassing it.
	qDB := pq.QuoteIdentifier(dbName)
	qAdmin := pq.QuoteIdentifier(adminUser)
	qRole := pq.QuoteIdentifier(BrowserRole)
	// %[1]s = quoted role ident, %[2]s = escaped password literal,
	// %[3]s = quoted db ident, %[4]s = quoted admin ident,
	// %[5]s = role name as a STRING LITERAL for the pg_roles lookup
	// (that one is a value comparison, not an identifier, so it takes
	// single quotes — BrowserRole is a compile-time constant, not user
	// input, so it needs no escaping).
	ddl := fmt.Sprintf(`
DO $kuso$
BEGIN
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname='%[5]s') THEN
    ALTER ROLE %[1]s LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION PASSWORD '%[2]s';
  ELSE
    CREATE ROLE %[1]s LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION PASSWORD '%[2]s';
  END IF;
END
$kuso$;
GRANT CONNECT ON DATABASE %[3]s TO %[1]s;
GRANT USAGE ON SCHEMA public TO %[1]s;
GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA public TO %[1]s;
GRANT SELECT, USAGE ON ALL SEQUENCES IN SCHEMA public TO %[1]s;
ALTER DEFAULT PRIVILEGES FOR ROLE %[4]s IN SCHEMA public GRANT SELECT, INSERT, UPDATE, DELETE ON TABLES TO %[1]s;
ALTER DEFAULT PRIVILEGES FOR ROLE %[4]s IN SCHEMA public GRANT SELECT, USAGE ON SEQUENCES TO %[1]s;
`, qRole, escPass, qDB, qAdmin, BrowserRole)

	return s.ensurePGRole(ctx, ns, releaseName, adminUser, dbName, key, ddl, pass, escPass)
}

// ReaderRole is the SELECT-only login role the read paths of the SQL
// browser (sql/query, tables, columns, rows) connect as. kuso_browser keeps
// DML for the row editor; this one has none, so a write fails on privileges
// even if the READ ONLY transaction were escaped.
const ReaderRole = "kuso_reader"

// EnsureReaderRole provisions ReaderRole the same way EnsureBrowserRole
// provisions kuso_browser (pod-exec as the superuser, same password).
func (s *Service) EnsureReaderRole(ctx context.Context, ns, releaseName, adminUser, pass, dbName string) error {
	if adminUser == "" || dbName == "" {
		return fmt.Errorf("reader role: missing admin user or db name")
	}
	key := ReaderRole + "/" + browserRoleKey(ns, releaseName, dbName, pass)
	browserRoleProvisionedMu.Lock()
	_, done := browserRoleProvisioned[key]
	browserRoleProvisionedMu.Unlock()
	if done {
		return nil
	}
	escPass := strings.ReplaceAll(pass, "'", "''")
	ddl := readerRoleDDL(ReaderRole, escPass, dbName, adminUser)
	return s.ensurePGRole(ctx, ns, releaseName, adminUser, dbName, key, ddl, pass, escPass)
}

// readerRoleDDL grants SELECT per schema rather than pg_read_all_data: that
// role also reads pg_authid (every role's SCRAM verifier) and doesn't exist
// on PG13. Every non-system schema is covered, not just public, and default
// privileges for adminUser (the conn role, which runs the app's migrations)
// make its later tables, sequences and schemas readable. Tables another role
// creates later are picked up when the DDL next runs (a new kuso-server
// process). The REVOKE strips DML someone granted by hand.
func readerRoleDDL(role, escPass, dbName, adminUser string) string {
	qRole := pq.QuoteIdentifier(role)
	return fmt.Sprintf(`
DO $kuso$
DECLARE s text;
BEGIN
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname=%[5]s) THEN
    ALTER ROLE %[1]s LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS PASSWORD '%[2]s';
  ELSE
    CREATE ROLE %[1]s LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS PASSWORD '%[2]s';
  END IF;
  FOR s IN SELECT nspname FROM pg_namespace
            WHERE nspname NOT IN ('pg_catalog', 'information_schema') AND nspname NOT LIKE 'pg\_%%'
  LOOP
    EXECUTE format('GRANT USAGE ON SCHEMA %%I TO %[1]s', s);
    EXECUTE format('GRANT SELECT ON ALL TABLES IN SCHEMA %%I TO %[1]s', s);
    EXECUTE format('GRANT SELECT ON ALL SEQUENCES IN SCHEMA %%I TO %[1]s', s);
    EXECUTE format('REVOKE INSERT, UPDATE, DELETE, TRUNCATE, REFERENCES, TRIGGER ON ALL TABLES IN SCHEMA %%I FROM %[1]s', s);
    EXECUTE format('REVOKE USAGE, UPDATE ON ALL SEQUENCES IN SCHEMA %%I FROM %[1]s', s);
  END LOOP;
END
$kuso$;
GRANT CONNECT ON DATABASE %[3]s TO %[1]s;
ALTER DEFAULT PRIVILEGES FOR ROLE %[4]s GRANT USAGE ON SCHEMAS TO %[1]s;
ALTER DEFAULT PRIVILEGES FOR ROLE %[4]s GRANT SELECT ON TABLES TO %[1]s;
ALTER DEFAULT PRIVILEGES FOR ROLE %[4]s GRANT SELECT ON SEQUENCES TO %[1]s;
`, qRole, escPass, pq.QuoteIdentifier(dbName), pq.QuoteIdentifier(adminUser), pq.QuoteLiteral(role))
}

// ensurePGRole runs a role-provisioning DDL in the addon's postgres pod and
// memoizes success under key. secrets are redacted from psql's error echo.
func (s *Service) ensurePGRole(ctx context.Context, ns, releaseName, adminUser, dbName, key, ddl string, secrets ...string) error {
	podName, psqlUser, err := s.postgresExecTarget(ctx, ns, releaseName, adminUser)
	if err != nil {
		return fmt.Errorf("provision role: %w", err)
	}
	// psql over the local trust socket as the admin OS user — no password
	// needed (upstream postgres image enables `local trust` for the
	// postgres OS user). Try -h /var/run/postgresql first, then the plain
	// form, matching RepairPassword's fallback.
	argv := func(hostFlag bool) []string {
		// Not -d: a name with a "=" in it is read as connection settings.
		a := []string{"env", pinnedSearchPath, "PGDATABASE=" + dbName, "psql", "-v", "ON_ERROR_STOP=1", "-U", psqlUser}
		if hostFlag {
			a = append(a, "-h", "/var/run/postgresql")
		}
		return append(a, "-1", "-f", "-")
	}
	_, stderr, err := s.execInPodStdin(ctx, ns, podName, "postgres", argv(true), ddl)
	if err != nil {
		_, stderr2, err2 := s.execInPodStdin(ctx, ns, podName, "postgres", argv(false), ddl)
		if err2 != nil {
			// psql echoes the failing statement ("LINE 1: …"), which
			// carries the password literal.
			return fmt.Errorf("provision role: %v: %s (fallback: %v: %s)",
				err, redactSecret(stderr, secrets...), err2, redactSecret(stderr2, secrets...))
		}
	}
	browserRoleProvisionedMu.Lock()
	browserRoleProvisioned[key] = struct{}{}
	browserRoleProvisionedMu.Unlock()
	return nil
}

func browserRoleKey(ns, release, dbName, pass string) string {
	sum := sha256.Sum256([]byte(pass))
	return ns + "/" + release + "/" + dbName + "/" + hex.EncodeToString(sum[:8])
}

// redactSecret blanks every occurrence of the given secrets in s.
func redactSecret(s string, secrets ...string) string {
	for _, sec := range secrets {
		if sec != "" {
			s = strings.ReplaceAll(s, sec, "[redacted]")
		}
	}
	return s
}
