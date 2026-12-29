package addons

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	kubefake "k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/kube"
)

// Converts a database made the way old addons were, with what apps leave in
// one, and checks that the app keeps working, can't reach the shell any more,
// and gets everything back with undo.
func TestHardenRole_Docker(t *testing.T) {
	t.Parallel()
	if os.Getenv("KUSO_TEST_DOCKER") != "1" {
		t.Skip("set KUSO_TEST_DOCKER=1")
	}
	for _, image := range []string{"postgres:15-alpine", "postgres:16-alpine", "postgres:18"} {
		t.Run(image, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			box := fmt.Sprintf("kuso-harden-%d", rand.Int64())
			if out, err := exec.Command("docker", "run", "-d", "--name", box, "-e", "POSTGRES_USER=kuso", "-e", "POSTGRES_PASSWORD=app pw'1", "-e", "POSTGRES_DB=shop", image).CombinedOutput(); err != nil {
				t.Fatalf("docker run: %v\n%s", err, out)
			}
			t.Cleanup(func() { _ = exec.Command("docker", "rm", "-fv", box).Run() })
			// login signs in like another pod does: the image trusts 127.0.0.1.
			login := func(user, pw, db, sql string) *exec.Cmd {
				return exec.Command("docker", "exec", "-e", "PGPASSWORD="+pw, box, "sh", "-c",
					`exec psql -h "$(hostname -i)" -U "$1" -d "$2" -XqAt -v ON_ERROR_STOP=1 -c "$3"`, "sh", user, db, sql)
			}
			app := func(db, sql string) (string, error) {
				out, err := login("kuso", "app pw'1", db, sql).CombinedOutput()
				return strings.TrimSpace(string(out)), err
			}
			must := func(db, sql, want string) {
				t.Helper()
				if out, err := app(db, sql); err != nil || want != "" && out != want {
					t.Fatalf("%s: %s: %q (%v), want %q", db, sql, out, err, want)
				}
			}
			for i := 0; ; i++ {
				if _, err := app("shop", "SELECT 1"); err == nil {
					break
				} else if i == 120 {
					t.Fatal("database never came up")
				}
				time.Sleep(500 * time.Millisecond)
			}
			must("shop", `CREATE EXTENSION pageinspect; CREATE EXTENSION hstore;
				CREATE TYPE state AS ENUM ('new'); CREATE DOMAIN zip AS text; CREATE TYPE pair AS (a int, b int);
				CREATE SCHEMA billing; CREATE TABLE billing.invoices (id serial PRIMARY KEY, s state DEFAULT 'new', tags hstore) PARTITION BY RANGE (id);
				CREATE TABLE billing.invoices_1 PARTITION OF billing.invoices FOR VALUES FROM (1) TO (100);
				CREATE TABLE "Odd Name" (id int GENERATED ALWAYS AS IDENTITY); INSERT INTO billing.invoices DEFAULT VALUES;
				CREATE VIEW v AS SELECT count(*) n FROM billing.invoices; CREATE MATERIALIZED VIEW mv AS SELECT 1 x; CREATE SEQUENCE loose;
				CREATE FUNCTION f(int) RETURNS int LANGUAGE sql AS 'SELECT $1 + 1'; CREATE FUNCTION def() RETURNS int LANGUAGE sql SECURITY DEFINER AS 'SELECT 1';
				CREATE AGGREGATE total(int) (SFUNC = int4pl, STYPE = int, INITCOND = '0'); CREATE STATISTICS st ON id, s FROM billing.invoices_1;
				CREATE PUBLICATION pubone FOR TABLE "Odd Name"; SELECT lo_create(4242);
				CREATE ROLE reader LOGIN; ALTER DEFAULT PRIVILEGES IN SCHEMA billing GRANT SELECT ON TABLES TO reader;
				ALTER ROLE kuso SET search_path = billing, public; ALTER ROLE kuso IN DATABASE shop SET work_mem = '7MB'`, "")
			// Clients that can't do SCRAM sign in with an md5 password.
			md5 := strings.Contains(image, ":15")
			if md5 {
				must("shop", `SET password_encryption = md5; ALTER ROLE kuso PASSWORD 'app pw''1'; COPY (SELECT 1) TO PROGRAM 'sed -i "s/scram-sha-256/md5/" "$PGDATA/pg_hba.conf"'; SELECT pg_reload_conf()`, "t")
			}
			must("shop", `ALTER SYSTEM SET log_statement = 'all'`, "")
			must("shop", `SELECT pg_reload_conf()`, "t")
			must("shop", `CREATE DATABASE second`, "")
			must("second", `CREATE TABLE other (id int)`, "")

			addon := &kube.KusoAddon{ObjectMeta: metav1.ObjectMeta{Name: "alpha-db", Labels: map[string]string{kube.LabelProject: "alpha"}},
				Spec: kube.KusoAddonSpec{Project: "alpha", Kind: "postgres", Database: "shop"}}
			s := fakeService(t, seedProj("alpha"), typedSeed(kube.GVRAddons, "KusoAddon", addon))
			s.Kube.Clientset = kubefake.NewClientset(&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "alpha-db-conn", Namespace: "kuso"},
				Data: map[string][]byte{"POSTGRES_DB": []byte("shop"), "POSTGRES_PASSWORD": []byte("app pw'1")}})
			s.execStdinFn = func(_ context.Context, _, _, _ string, argv []string, stdin string) (string, string, error) {
				var out, stderr bytes.Buffer
				cmd := exec.Command("docker", append([]string{"exec", "-i", box}, argv...)...)
				cmd.Stdin, cmd.Stdout, cmd.Stderr = strings.NewReader(stdin), &out, &stderr
				err := cmd.Run()
				return out.String(), stderr.String(), err
			}
			harden := func(o HardenRoleOptions) *HardenRoleReport {
				t.Helper()
				r, err := s.HardenRole(ctx, "alpha", "db", o)
				if err != nil {
					t.Fatal(err)
				}
				return r
			}
			shell := func() bool {
				_, err := app("shop", `COPY (SELECT 1) TO PROGRAM 'cat > /dev/null'`)
				return err == nil
			}

			// Ways an app that is superuser today could keep the rights.
			must("shop", `CREATE ROLE kuso_app_new SUPERUSER LOGIN PASSWORD 'planted'; GRANT pg_execute_server_program TO kuso_app_new;
				CREATE ROLE kuso_harden_tmp SUPERUSER LOGIN PASSWORD 'planted'; CREATE ROLE side; GRANT pg_execute_server_program TO side; GRANT side TO kuso; ALTER ROLE kuso SET log_duration = off;
				CREATE FUNCTION trg() RETURNS event_trigger LANGUAGE plpgsql AS 'BEGIN END'; CREATE EVENT TRIGGER et ON ddl_command_end EXECUTE FUNCTION trg();
				CREATE ROLE backdoor SUPERUSER LOGIN PASSWORD 'x'; CREATE ROLE runner LOGIN; GRANT side TO runner; CREATE ROLE maker CREATEROLE;
				CREATE ROLE heir LOGIN; GRANT kuso TO heir`, "")
			if r := harden(HardenRoleOptions{DryRun: true}); !strings.Contains(r.Blocked, "et") || !strings.Contains(r.Blocked, "backdoor") ||
				!strings.Contains(r.Blocked, "runner") || strings.Contains(r.Blocked, "maker") != strings.Contains(image, ":15") {
				t.Fatalf("blocked = %q", r.Blocked)
			}
			if _, err := s.HardenRole(ctx, "alpha", "db", HardenRoleOptions{}); !errors.Is(err, ErrConflict) || !shell() {
				t.Fatalf("converted next to an event trigger and a second superuser: %v", err)
			}
			must("shop", `ALTER EVENT TRIGGER et DISABLE; DROP ROLE backdoor, runner, maker, side`, "")

			dry := harden(HardenRoleOptions{DryRun: true})
			named := fmt.Sprint(dry.Loses)
			if dry.Changed || dry.State != "superuser" || dry.Objects < 15 || !strings.Contains(named, "pageinspect") || strings.Contains(named, "hstore") ||
				!strings.Contains(named, "public.def()") || !strings.Contains(named, "reader") {
				t.Fatalf("dry run: %+v", dry)
			}
			if !shell() {
				t.Fatal("the dry run changed the role")
			}

			// A session from before the switch stays superuser until it ends.
			old := exec.Command("docker", "exec", "-e", "PGPASSWORD=app pw'1", box, "psql", "-h", "127.0.0.1", "-U", "kuso", "-d", "dbname=shop replication=database", "-c", "SELECT pg_sleep(600)")
			// This one gives the superuser a password as soon as there is one.
			thief := login("kuso", "app pw'1", "shop", `DO $$ BEGIN LOOP BEGIN ALTER ROLE postgres PASSWORD 'stolen'; EXCEPTION WHEN OTHERS THEN NULL; END; COMMIT; PERFORM pg_sleep(0.01); END LOOP; END $$`)
			for _, c := range []*exec.Cmd{old, thief} {
				if err := c.Start(); err != nil {
					t.Fatal(err)
				}
			}
			time.Sleep(time.Second)
			if r := harden(HardenRoleOptions{}); !r.Changed {
				t.Fatalf("%+v", r)
			}
			if old.Wait() == nil || thief.Wait() == nil {
				t.Fatal("an old session ran on")
			}
			if login("postgres", "stolen", "shop", "SELECT 1").Run() == nil {
				t.Fatal("an old session's password for the superuser works")
			}
			must("shop", `SET ROLE kuso; SELECT current_user`, "kuso")
			if out, err := exec.Command("docker", "exec", box, "psql", "-U", "postgres", "-d", "shop", "-XqAtc", `SELECT rolpassword LIKE 'md5%' FROM pg_authid WHERE rolname = 'kuso'`).CombinedOutput(); err != nil || (strings.TrimSpace(string(out)) == "t") != md5 {
				t.Fatalf("app password stored as md5 = %s, want %t (%v)", out, md5, err)
			}
			if shell() {
				t.Fatal("the app can still run programs in the database pod")
			}
			if out, err := app("shop", `CREATE OR REPLACE FUNCTION billing.trg() RETURNS event_trigger LANGUAGE plpgsql AS 'BEGIN END'`); err == nil {
				t.Fatalf("the app owns an event trigger's function: %s", out)
			}
			must("shop", `SELECT rolsuper OR rolcreaterole OR rolcreatedb OR pg_has_role('pg_execute_server_program', 'MEMBER') FROM pg_roles WHERE rolname = current_user`, "f")
			must("shop", `SELECT pg_has_role('heir', 'postgres', 'MEMBER'), pg_has_role('heir', 'kuso', 'MEMBER')`, "f|t")
			must("shop", `SHOW search_path`, "billing, public")
			must("shop", `SHOW work_mem`, "7MB")
			must("shop", `ALTER TABLE invoices ADD COLUMN note text; ALTER TABLE "Odd Name" ADD x int; ALTER TYPE state ADD VALUE 'paid'`, "")
			must("shop", `INSERT INTO invoices DEFAULT VALUES; CREATE OR REPLACE VIEW v AS SELECT count(*) n FROM billing.invoices; REFRESH MATERIALIZED VIEW mv; SELECT n FROM v`, "2")
			must("shop", `CREATE TABLE fresh (id int); SELECT has_table_privilege('reader', 'billing.fresh', 'SELECT')`, "t")
			must("shop", `DROP FUNCTION public.f(int); DROP AGGREGATE public.total(int); DROP DOMAIN public.zip; DROP TYPE public.pair; DROP SEQUENCE public.loose; DROP PUBLICATION pubone; SELECT lo_unlink(4242)`, "1")
			must("shop", `CREATE EXTENSION IF NOT EXISTS pageinspect; SELECT count(*) FROM pg_class WHERE relowner = 10 AND oid >= 16384 AND relkind = 'r'`, "")
			must("second", `ALTER TABLE other ADD y int; CREATE TABLE more (id int)`, "")

			cur, err := s.GetOwned(ctx, "alpha", "db")
			if err != nil || !cur.Spec.AppRole || cur.Annotations[AnnAppRoleSince] == "" {
				t.Fatalf("addon after: %+v %v", cur, err)
			}
			adminPw := string(s.secretValue(ctx, "kuso", "alpha-db-admin", "ADMIN_PASSWORD"))
			if out, err := login("postgres", adminPw, "shop", `SELECT rolsuper, (SELECT count(*) FROM pg_roles WHERE rolname LIKE 'kuso\_%') FROM pg_roles WHERE rolname = current_user`).CombinedOutput(); err != nil || strings.TrimSpace(string(out)) != "t|0" {
				t.Fatalf("the superuser in alpha-db-admin: %v %s", err, out)
			}
			if logs, err := exec.Command("docker", "logs", box).CombinedOutput(); err != nil || !bytes.Contains(logs, []byte("ALTER ROLE postgres PASSWORD 'SCRAM-")) ||
				bytes.Contains(logs, []byte("app pw")) || bytes.Contains(logs, []byte(adminPw)) {
				t.Errorf("statement log: %v, or it holds a password", err)
			}
			if r := harden(HardenRoleOptions{}); r.Changed {
				t.Errorf("a second run changed something: %+v", r)
			}
			// As a run leaves it that stopped before its last check.
			if out, err := exec.Command("docker", "exec", box, "psql", "-U", "postgres", "-d", "shop", "-c", "CREATE ROLE kuso_harden_tmp").CombinedOutput(); err != nil {
				t.Fatalf("%v %s", err, out)
			}
			if r := harden(HardenRoleOptions{}); !r.Changed {
				t.Errorf("an unfinished run was taken for done: %+v", r)
			}
			if r := harden(HardenRoleOptions{Undo: true}); !r.Changed || !shell() {
				t.Fatalf("undo: %+v", r)
			}
			must("shop", `GRANT pg_execute_server_program TO kuso; GRANT postgres TO heir`, "")
			if r := harden(HardenRoleOptions{}); !r.Changed || shell() {
				t.Fatalf("hardening again: %+v", r)
			}
			must("shop", `SELECT pg_has_role('heir', 'postgres', 'MEMBER')`, "f")
		})
	}
}
