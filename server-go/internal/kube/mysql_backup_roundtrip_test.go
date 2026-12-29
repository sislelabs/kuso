package kube

import (
	"fmt"
	"math/rand/v2"
	"os/exec"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"kuso/server/internal/backup"

	"kuso/server/internal/testsh"
)

// renderedCronJobScript returns the first container's shell of the backup
// CronJob the chart renders for kind.
func renderedCronJobScript(t *testing.T, kind string, sets ...string) string {
	t.Helper()
	out := helmTemplateAddon(t, kind, append([]string{"backup.schedule=0 3 * * *", "backup.retentionDays=0"}, sets...)...)
	for _, doc := range strings.Split(out, "\n---\n") {
		if !strings.Contains(doc, "kind: CronJob") {
			continue
		}
		var cj struct {
			Spec struct {
				JobTemplate struct {
					Spec struct {
						Template struct {
							Spec struct {
								Containers []struct {
									Args []string `yaml:"args"`
								} `yaml:"containers"`
							} `yaml:"spec"`
						} `yaml:"template"`
					} `yaml:"spec"`
				} `yaml:"jobTemplate"`
			} `yaml:"spec"`
		}
		if err := yaml.Unmarshal([]byte(doc), &cj); err != nil {
			t.Fatalf("decode CronJob: %v", err)
		}
		if cs := cj.Spec.JobTemplate.Spec.Template.Spec.Containers; len(cs) > 0 && len(cs[0].Args) > 0 {
			return cs[0].Args[0]
		}
	}
	t.Fatalf("no %s backup CronJob rendered", kind)
	return ""
}

// fakeS3Shell puts an `aws` on PATH that maps s3://<bucket>/<key> onto
// /store, enough for the backup and restore scripts' cp calls.
const fakeS3Shell = `mkdir -p /tmp/bin /store
cat > /tmp/bin/aws <<'AWS_EOF'
#!/bin/sh
shift 2
while [ "${1#--}" != "$1" ]; do shift 2; done
src=$1 dst=$2
map() { case "$1" in s3://*) echo "/store/${1#s3://}" ;; *) echo "$1" ;; esac; }
s=$(map "$src"); d=$(map "$dst")
[ -f "$s" ] || exit 1
mkdir -p "$(dirname "$d")" && cp "$s" "$d"
AWS_EOF
chmod +x /tmp/bin/aws
export PATH=/tmp/bin:$PATH
`

// The MySQL backup CronJob and the mysql restore script, run in the backup
// image built from this tree against a real mysql:8.4 (the default version):
// the dump must connect (TLS with a self-signed cert, caching_sha2_password),
// carry routines, events and triggers, and restore the data in place (DB-1,
// DB-2).
func TestMySQLBackupRestore_Docker(t *testing.T) {
	t.Parallel()
	docker := requireDocker(t)
	image := testsh.BackupImage(t, docker)
	const mysqlImage = "mysql:8.4"
	ensureImage(t, docker, mysqlImage)
	script := renderedCronJobScript(t, "mysql")

	id := fmt.Sprintf("kuso-mysqlrt-%d", rand.Int64())
	run := func(args ...string) (string, error) {
		out, err := exec.Command(docker, args...).CombinedOutput()
		return string(out), err
	}
	if out, err := run("network", "create", id); err != nil {
		t.Fatalf("network: %v\n%s", err, out)
	}
	t.Cleanup(func() {
		_, _ = run("rm", "-fv", id+"-db")
		_, _ = run("volume", "rm", "-f", id+"-store")
		_, _ = run("network", "rm", id)
	})
	if out, err := run("run", "-d", "--name", id+"-db", "--network", id,
		"-e", "MYSQL_ROOT_PASSWORD=root-only-pw", "-e", "MYSQL_USER=kuso",
		"-e", "MYSQL_PASSWORD=app-pw", "-e", "MYSQL_DATABASE=app", mysqlImage); err != nil {
		t.Fatalf("start mysql: %v\n%s", err, out)
	}
	sql := func(stmt string) string {
		t.Helper()
		out, err := run("exec", id+"-db", "mysql", "--default-character-set=utf8mb4", "-ukuso", "-papp-pw", "-N", "-B", "app", "-e", stmt)
		if err != nil {
			t.Fatalf("mysql %q: %v\n%s", stmt, err, out)
		}
		return strings.TrimSpace(strings.ReplaceAll(out, "mysql: [Warning] Using a password on the command line interface can be insecure.", ""))
	}
	deadline := time.Now().Add(3 * time.Minute)
	for {
		// The entrypoint's temporary server answers before the app user
		// exists; wait for the real one.
		if out, err := run("exec", id+"-db", "mysql", "-ukuso", "-papp-pw", "-h127.0.0.1", "app", "-e", "SELECT 1"); err == nil {
			break
		} else if time.Now().After(deadline) {
			t.Fatalf("mysql never came up: %s", out)
		}
		time.Sleep(2 * time.Second)
	}
	sql(`CREATE TABLE t (id INT PRIMARY KEY, v VARCHAR(20));
INSERT INTO t VALUES (1,'one'),(2,'two'),(3,'three');
CREATE PROCEDURE p_count() SELECT COUNT(*) FROM t;
CREATE EVENT e_noop ON SCHEDULE EVERY 1 DAY DISABLE DO SELECT 1;
CREATE TABLE gen (id INT PRIMARY KEY AUTO_INCREMENT, a INT, st INT GENERATED ALWAYS AS (a*2) STORED,
  note VARCHAR(80) DEFAULT 'it''s GENERATED ALWAYS AS (' COMMENT 'x GENERATED ALWAYS AS (', j JSON,
  vi VARCHAR(20) GENERATED ALWAYS AS (JSON_UNQUOTE(j->'$.k')) VIRTUAL, bn BLOB, bt BIT(9), p POINT SRID 4326,
  e ENUM('x','é'), ts TIMESTAMP(6) NULL, u BINARY(16), hid INT INVISIBLE, KEY (st), KEY (vi), KEY k ((a+1)));
INSERT INTO gen (a,j,bn,bt,p,e,ts,u,hid) VALUES
  (1,'{"k":"é"}',x'00ff0d0a1a5c27',b'101010101',ST_GeomFromText('POINT(10 20)',4326),'é','2026-01-01 00:00:00.123456',x'00ff8098b7c0c1fe00ff8098b7c0c1fe',42),
  (2,NULL,NULL,NULL,NULL,NULL,NULL,NULL,NULL);
CREATE TABLE ` + "`odd name``q` (`sel ect` INT, `b``c` TEXT, `g e` INT AS (`sel ect`+1)); INSERT INTO `odd name``q` (`sel ect`,`b``c`) VALUES (1,'INSERT INTO `gen` VALUES\\n);'),(2,'😀');" + `
CREATE TABLE nogenrows (id INT PRIMARY KEY, g INT AS (id+1) STORED);`)
	root := func(stmt string) {
		t.Helper()
		if out, err := run("exec", id+"-db", "mysql", "-uroot", "-proot-only-pw", "-e", stmt); err != nil {
			t.Fatalf("mysql root %q: %v\n%s", stmt, err, out)
		}
	}
	// A second database the app user was granted.
	root("CREATE DATABASE `the other`; GRANT ALL ON `the other`.* TO kuso")
	sql("CREATE TABLE `the other`.o (id INT); INSERT INTO `the other`.o VALUES (7)")
	// D-3: objects only root can make (DEFINER root; a trigger while binary
	// logging is on), which the app user could not replay. D-4: a row whose
	// escaped INSERT (zeros double) is past the 64M max_allowed_packet
	// default, in a table that sorts first so a failed restore of it would
	// skip everything after.
	root(`CREATE TABLE app.aaa_big (id INT PRIMARY KEY, b LONGBLOB); INSERT INTO app.aaa_big VALUES (1, REPEAT(0x00, 36*1024*1024))`)
	const genState = "SELECT a,st,note,vi,HEX(CAST(j AS CHAR)),HEX(bn),HEX(bt),ST_AsText(p),HEX(e),ts,HEX(u),hid FROM gen ORDER BY a; SELECT *,HEX(`b``c`) FROM `odd name``q`; SHOW CREATE TABLE gen; SHOW CREATE TABLE nogenrows"
	wantGen := sql(genState)

	const key = "abcdefghijklmnopqrstuvwxyz0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZab"
	env := []string{
		"BUCKET=backups", "S3_ENDPOINT=http://unused", "PROJECT=alpha", "ADDON=alpha-mysql", "RETENTION_DAYS=0",
		"MYSQL_HOST=" + id + "-db", "MYSQL_USER=kuso", "MYSQL_DB=app", "MYSQL_PASSWORD=app-pw",
		"BACKUP_ENCRYPTION_KEY=" + key, "MYSQL_ADMIN_USER=root",
	}
	const adminPW = "MYSQL_ADMIN_PASSWORD=root-only-pw"
	inImage := func(sh string, extra ...string) (string, error) {
		args := []string{"run", "--rm", "--network", id, "-v", id + "-store:/store", "-u", "0"}
		for _, e := range append(env, extra...) {
			args = append(args, "-e", e)
		}
		return run(append(args, "--entrypoint", "sh", image, "-c", fakeS3Shell+sh)...)
	}
	// Without the admin, the restore could not raise max_allowed_packet past
	// the 36M row: the backup must fail rather than upload it.
	out, err := inImage(script, "MYSQL_ADMIN_PASSWORD=wrong")
	if err == nil || !strings.Contains(out, "could not be restored") {
		t.Fatalf("backup without the admin of a row past max_allowed_packet: err=%v\n%s", err, out)
	}
	root(`CREATE TABLE app.audit (id INT); CREATE TRIGGER app.trg BEFORE INSERT ON app.audit FOR EACH ROW SET NEW.id = NEW.id + 1;
CREATE VIEW app.v_root AS SELECT id FROM app.t; CREATE PROCEDURE app.p_root() SELECT 1;
CREATE EVENT app.e_root ON SCHEDULE EVERY 1 DAY DISABLE DO SELECT 1`)
	const rootObjects = "SELECT (SELECT COUNT(*) FROM information_schema.triggers WHERE trigger_schema='app'), (SELECT COUNT(*) FROM information_schema.views WHERE table_schema='app'), (SELECT COUNT(*) FROM information_schema.routines WHERE routine_schema='app'), (SELECT COUNT(*) FROM information_schema.events WHERE event_schema='app'), (SELECT LENGTH(b) FROM aaa_big)"
	wantRoot := sql(rootObjects)
	if wantRoot != "1\t1\t2\t2\t37748736" {
		t.Fatalf("fixture = %q", wantRoot)
	}
	out, err = inImage(script, adminPW)
	if err != nil {
		t.Fatalf("backup run: %v\n%s", err, out)
	}
	if strings.Contains(out, "Access denied") {
		t.Errorf("dump warned about missing privileges (tablespaces need --no-tablespaces):\n%s", out)
	}
	keyOut, err := inImage(`cd /store/backups && ls alpha/alpha-mysql/*Z.sql.gz`)
	if err != nil {
		t.Fatalf("find dump: %v\n%s", err, keyOut)
	}
	dumpKey := strings.TrimSpace(keyOut)
	content, err := inImage(`openssl enc -d -aes-256-cbc -pbkdf2 -iter 100000 -md sha256 -pass env:BACKUP_ENCRYPTION_KEY -in /store/backups/` + dumpKey + ` | gunzip -c`)
	if err != nil {
		t.Fatalf("read dump: %v\n%s", err, content)
	}
	for _, want := range []string{"CREATE TABLE `t`", "PROCEDURE `p_count`", "EVENT `e_noop`"} {
		if !strings.Contains(content, want) {
			t.Errorf("dump lacks %q", want)
		}
	}
	// The dump's own LOCK TABLES lines are for the restore side; what keeps
	// app writes unblocked while dumping is the snapshot flag.
	if !strings.Contains(script, "--single-transaction") {
		t.Error("mysqldump runs without --single-transaction, so it locks tables for the whole dump")
	}

	sql("DELETE FROM t WHERE id > 1; DROP PROCEDURE p_count; UPDATE gen SET a = 99, bn = NULL; DROP TABLE `odd name``q`")
	// data-2: the second database is gone, as on a rebuilt addon.
	root("DROP DATABASE `the other`; REVOKE ALL ON `the other`.* FROM kuso")
	root("DROP TRIGGER app.trg; DROP VIEW app.v_root; DROP PROCEDURE app.p_root; DROP EVENT app.e_root; DROP TABLE app.aaa_big; SET GLOBAL max_allowed_packet = 67108864")
	p, _ := backup.NewDefaultRegistry().For("mysql")
	if out, err := inImage(p.RestoreScript(), "KEY="+dumpKey, adminPW); err != nil {
		t.Fatalf("restore: %v\n%s", err, out)
	}
	if got := sql(rootObjects); got != wantRoot {
		t.Errorf("root's objects and the large row after restore = %q, want %q", got, wantRoot)
	}
	if got := sql(`SELECT COUNT(*) FROM t`); got != "3" {
		t.Errorf("rows after restore = %q, want 3", got)
	}
	if got := sql(`SELECT COUNT(*) FROM information_schema.routines WHERE routine_schema='app' AND routine_name='p_count'`); got != "1" {
		t.Errorf("procedure after restore = %q, want 1", got)
	}
	if got := sql(genState); got != wantGen {
		t.Errorf("tables with generated columns after restore:\n%s\nwant:\n%s", got, wantGen)
	}
	otherKey, err := inImage(`cd /store/backups && ls alpha/alpha-mysql/*.db-the\ other.sql.gz`)
	if err != nil {
		t.Fatalf("a second database has no dump: %v\n%s", err, otherKey)
	}
	if out, err := inImage(p.RestoreScript(), "KEY="+strings.TrimSpace(otherKey), "MYSQL_DB=the other", "RESTORE_CREATE_DB=1", adminPW); err != nil {
		t.Fatalf("restore the second database: %v\n%s", err, out)
	}
	if got := sql("SELECT id FROM `the other`.o"); got != "7" {
		t.Errorf("second database after restore = %q, want 7", got)
	}
}
