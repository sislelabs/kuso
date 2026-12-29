package backup

import (
	"compress/gzip"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lib/pq"

	"kuso/server/internal/testsh"
)

const extensionDump = `SET client_min_messages = warning;
ALTER TABLE IF EXISTS ONLY public.t DROP CONSTRAINT IF EXISTS t_pkey;
DROP TABLE IF EXISTS public.t;
DROP EXTENSION IF EXISTS pg_stat_statements;
--
-- Name: pg_stat_statements; Type: EXTENSION; Schema: -; Owner: -
--

CREATE EXTENSION IF NOT EXISTS pg_stat_statements WITH SCHEMA public;


--
-- Name: EXTENSION pg_stat_statements; Type: COMMENT; Schema: -; Owner: 
--

COMMENT ON EXTENSION pg_stat_statements IS 'track planning and execution statistics of all SQL statements executed';

--
-- Name: t; Type: TABLE; Schema: public; Owner: kuso
--

CREATE TABLE public.t (id integer);

--
-- Data for Name: t; Type: TABLE DATA; Schema: public; Owner: kuso
--

COPY public.t (id) FROM stdin;
1
2
\.
`

// A dump with an extension only a superuser may create, going into a database
// whose own role is none and whose name a client could read as settings.
func TestPostgresRestore_UntrustedExtension(t *testing.T) {
	t.Parallel()
	raw := os.Getenv("KUSO_TEST_PG_DSN")
	psql, err := exec.LookPath("psql")
	if err != nil || raw == "" {
		t.Skip("needs psql and KUSO_TEST_PG_DSN")
	}
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	adminPw, _ := u.User.Password()
	sql := func(db string, stmts ...string) string {
		t.Helper()
		args := []string{"-X", "-qAt", "-v", "ON_ERROR_STOP=1", "-h", u.Hostname(), "-p", u.Port(), "-U", u.User.Username()}
		for _, s := range stmts {
			args = append(args, "-c", s)
		}
		cmd := exec.Command(psql, args...)
		cmd.Env = append(os.Environ(), "PGPASSWORD="+adminPw, "PGDATABASE="+db)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %v\n%s", stmts, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	main := strings.TrimPrefix(u.Path, "/")
	stamp := time.Now().UnixNano()
	role, db := fmt.Sprintf("kuso_ext_%d", stamp), fmt.Sprintf("dbname=postgres клиент@%d", stamp)
	sql(main, "CREATE ROLE "+role+" LOGIN PASSWORD 'pw'", "CREATE DATABASE "+pq.QuoteIdentifier(db)+" OWNER "+role)
	t.Cleanup(func() { sql(main, "DROP DATABASE "+pq.QuoteIdentifier(db)+" WITH (FORCE)", "DROP ROLE "+role) })

	dir := t.TempDir()
	testsh.Stub(t, filepath.Join(dir, "aws"), "#!/bin/sh\ncase \"$5\" in *.manifest.json) cat "+dir+"/manifest ;; *) cat "+dir+"/dump ;; esac > \"$6\"\n")
	store := func(sql string) {
		t.Helper()
		var dump strings.Builder
		gz := gzip.NewWriter(&dump)
		if _, err := gz.Write([]byte(sql)); err != nil {
			t.Fatal(err)
		}
		if err := gz.Close(); err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256([]byte(dump.String()))
		sha := hex.EncodeToString(sum[:])
		mac := hmac.New(sha256.New, []byte("k"))
		mac.Write([]byte("kuso-backup-mac:" + sha))
		for name, body := range map[string]string{
			"dump":     dump.String(),
			"manifest": fmt.Sprintf(`{"artifacts":[{"sha256":"%s","mac":"%s"}]}`, sha, hex.EncodeToString(mac.Sum(nil))),
		} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	store(extensionDump)
	restore := func(env ...string) (string, error) {
		work := t.TempDir()
		cmd := testsh.Command(t, strings.ReplaceAll(postgresProducer{}.RestoreScript(), "/tmp/", work+"/"))
		cmd.Env = append(append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"), "BUCKET=b", "KEY=k", "S3_ENDPOINT=e", "BACKUP_ENCRYPTION_KEY=k", "ALLOW_UNVERIFIED=1",
			"POSTGRES_HOST="+u.Hostname(), "PGPORT="+u.Port(), "POSTGRES_USER="+role, "POSTGRES_PASSWORD=pw", "POSTGRES_DB="+db, "RESTORE_DSN="), env...)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}

	if out, err := restore(); err == nil || !strings.Contains(out, "only a superuser may create that extension") {
		t.Errorf("without the admin: %v\n%s", err, out)
	}
	admin := []string{"POSTGRES_ADMIN_USER=" + u.User.Username(), "POSTGRES_ADMIN_PASSWORD=" + adminPw}
	// The app's own code in public could run in the extension's script.
	sql(db, "SET ROLE "+role, "CREATE FUNCTION public.f() RETURNS int LANGUAGE sql AS 'SELECT 1'")
	if out, err := restore(admin...); err == nil || !strings.Contains(out, "only a superuser may create that extension") {
		t.Errorf("with an app function in public: %v\n%s", err, out)
	}
	sql(db, "DROP FUNCTION public.f()")
	for _, run := range []string{"first", "again"} {
		if out, err := restore(admin...); err != nil {
			t.Fatalf("%s: %v\n%s", run, err, out)
		}
		if got := sql(db, "SELECT count(*), (SELECT count(*) FROM pg_extension WHERE extname = 'pg_stat_statements') FROM public.t"); got != "2|1" {
			t.Errorf("%s: rows|extensions = %s, want 2|1", run, got)
		}
	}
	sql(db, "ALTER TABLE public.t OWNER TO "+pq.QuoteIdentifier(u.User.Username()))
	if out, err := restore(admin...); err == nil || !strings.Contains(out, "does not own that object") {
		t.Errorf("a table of another role: %v\n%s", err, out)
	}
	store("CREATE TABLE public.u (id integer);\nALTER TABLE public.u OWNER TO " + pq.QuoteIdentifier(u.User.Username()) + ";\n")
	if out, err := restore(admin...); err == nil || !strings.Contains(out, "Restore it into an empty addon with --into") {
		t.Errorf("a backup that names another role: %v\n%s", err, out)
	}
}
