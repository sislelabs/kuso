package kube

import (
	"fmt"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"kuso/server/internal/testsh"
)

// renderedConfigMap returns the data of a ConfigMap the kusoaddon chart
// renders, i.e. the scripts exactly as the cluster would run them.
func renderedConfigMap(t *testing.T, rendered, name string) map[string]string {
	t.Helper()
	for _, doc := range strings.Split(rendered, "\n---\n") {
		var cm struct {
			Kind     string `yaml:"kind"`
			Metadata struct {
				Name string `yaml:"name"`
			} `yaml:"metadata"`
			Data map[string]string `yaml:"data"`
		}
		if yaml.Unmarshal([]byte(doc), &cm) == nil && cm.Kind == "ConfigMap" && cm.Metadata.Name == name {
			return cm.Data
		}
	}
	t.Fatalf("no ConfigMap %s rendered", name)
	return nil
}

func pitrScripts(t *testing.T) map[string]string {
	t.Helper()
	out := map[string]string{}
	arch := helmTemplateAddon(t, "postgres", "backup.pitr.enabled=true", "version=16")
	rest := helmTemplateAddon(t, "postgres", "version=16", "restoreFrom.id=x", "restoreFrom.image=i", "restoreFrom.keySecret=k", "restoreFrom.s3Secret=s")
	for _, cm := range []map[string]string{
		renderedConfigMap(t, arch, "test-addon-wal-scripts"),
		renderedConfigMap(t, rest, "test-addon-restore"),
	} {
		for k, v := range cm {
			out[k] = v
		}
	}
	for _, f := range []string{"pitr-lib.sh", "pitr-archive.sh", "pitr-fetch.sh", "pitr-recover.sh"} {
		if out[f] == "" {
			t.Fatalf("script %s not rendered", f)
		}
	}
	return out
}

const (
	pitrKey     = "abcdefghijklmnopqrstuvwxyz0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZab"
	pitrPrefix  = "alpha/alpha-db/pitr"
	pitrTimeFmt = "2006-01-02T15:04:05.000000Z"
)

// pitrLab is one real Postgres, one real S3 and the archiver and restore
// containers run from the rendered scripts.
type pitrLab struct {
	t       *testing.T
	docker  string
	id      string
	major   string
	appRole bool
	tls     bool
	assets  string
	dbName  string
	n       int
}

func (l *pitrLab) run(args ...string) (string, error) {
	out, err := exec.Command(l.docker, args...).CombinedOutput()
	return string(out), err
}

func (l *pitrLab) must(args ...string) string {
	l.t.Helper()
	out, err := l.run(args...)
	if err != nil {
		l.t.Fatalf("docker %v: %v\n%s", args, err, out)
	}
	return out
}

func (l *pitrLab) admin() string {
	if l.appRole {
		return "postgres"
	}
	return "kuso"
}

func newPITRLab(t *testing.T, major string, appRole, tls bool) *pitrLab {
	docker := requireDocker(t)
	testsh.BackupImage(t, docker)
	ensureImage(t, docker, "postgres:"+major)
	ensureImage(t, docker, minioImage)
	ensureImage(t, docker, mcImage)
	l := &pitrLab{t: t, docker: docker, id: fmt.Sprintf("kuso-pitr%s-%d", major, rand.Int64()), major: major, appRole: appRole, tls: tls, dbName: "alpha"}
	l.must("network", "create", l.id)
	t.Cleanup(func() {
		out, _ := l.run("ps", "-aq", "--filter", "name="+l.id)
		for _, c := range strings.Fields(out) {
			_, _ = l.run("rm", "-fv", c)
		}
		vols, _ := l.run("volume", "ls", "-q", "--filter", "name="+l.id)
		for _, v := range strings.Fields(vols) {
			_, _ = l.run("volume", "rm", "-f", v)
		}
		_, _ = l.run("network", "rm", l.id)
	})

	// Scripts and "mounted Secrets", copied into each container.
	l.assets = t.TempDir()
	write := func(p, body string) {
		f := filepath.Join(l.assets, p)
		if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for name, body := range pitrScripts(t) {
		write("scripts/"+name, body)
	}
	write("etc/role/password", "pitr-role-pw")
	write("etc/admin/password", "src-admin-pw")
	write("etc/key/key", pitrKey)
	write("etc/s3/endpoint", "http://"+l.id+"-s3:9000")
	write("etc/s3/accessKeyId", "rootuser")
	write("etc/s3/secretAccessKey", "rootpassword")
	write("etc/s3/bucket", "backups")

	l.must("run", "-d", "--name", l.id+"-s3", "--network", l.id, "-e", "MINIO_ROOT_USER=rootuser", "-e", "MINIO_ROOT_PASSWORD=rootpassword", minioImage, "server", "/data")
	l.must("run", "-d", "--name", l.id+"-mc", "--network", l.id, "-e", "HOME=/tmp", "--entrypoint", "sleep", mcImage, "3600")
	l.mc("for i in $(seq 1 120); do mc alias set s3 http://" + l.id + "-s3:9000 rootuser rootpassword >/dev/null 2>&1 && break; sleep 0.5; done; mc mb s3/backups >/dev/null")

	env := []string{"-e", "POSTGRES_DB=" + l.dbName, "-e", "PGDATA=/var/lib/postgresql/data/pgdata", "-e", "POSTGRES_USER=" + l.admin(), "-e", "POSTGRES_PASSWORD=src-admin-pw"}
	args := append([]string{"create", "--name", l.id + "-db", "--network", l.id, "-v", l.id + "-data:/var/lib/postgresql/data"}, env...)
	if tls {
		l.must("run", "--rm", "-u", "0", "-v", l.id+"-tls:/tls", "--entrypoint", "sh", testsh.BackupImageRef, "-c",
			"openssl req -x509 -newkey rsa:2048 -nodes -subj /CN=x -keyout /tls/k -out /tls/c 2>/dev/null && chmod 600 /tls/k && chown 999:999 /tls/k /tls/c")
		args = append(args, "-v", l.id+"-tls:/tls", "postgres:"+major, "-c", "ssl=on", "-c", "ssl_cert_file=/tls/c", "-c", "ssl_key_file=/tls/k")
	} else {
		args = append(args, "postgres:"+major)
	}
	l.must(args...)
	l.must("start", l.id+"-db")
	l.waitReady(l.id + "-db")
	if appRole {
		l.sqlAs(l.id+"-db", "postgres", `CREATE ROLE kuso LOGIN NOSUPERUSER PASSWORD 'src-app-pw'; ALTER DATABASE alpha OWNER TO kuso; ALTER SCHEMA public OWNER TO kuso;`)
	}
	// A background commit after the target would end the idle replay early.
	l.sql(`ALTER SYSTEM SET autovacuum = off`)
	l.sql(`SELECT pg_reload_conf()`)
	l.sql(`CREATE TABLE t (id serial PRIMARY KEY, v text)`)
	return l
}

func (l *pitrLab) waitReady(c string) {
	l.t.Helper()
	deadline := time.Now().Add(2 * time.Minute)
	for {
		// Over TCP: the entrypoint's temporary server only has a socket.
		if _, err := l.run("exec", c, "pg_isready", "-h", "127.0.0.1", "-U", l.admin(), "-d", l.dbName); err == nil {
			return
		}
		if time.Now().After(deadline) {
			out, _ := l.run("logs", "--tail", "30", c)
			l.t.Fatalf("%s never came up:\n%s", c, out)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

func (l *pitrLab) sqlAs(c, user, stmt string) string {
	l.t.Helper()
	return strings.TrimSpace(l.must("exec", c, "psql", "-X", "-v", "ON_ERROR_STOP=1", "-U", user, "-d", l.dbName, "-tAqc", stmt))
}

func (l *pitrLab) sql(stmt string) string { return l.sqlAs(l.id+"-db", l.admin(), stmt) }

func (l *pitrLab) dbNow() time.Time {
	l.t.Helper()
	s := l.sql(`SELECT to_char(clock_timestamp() AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"')`)
	tm, err := time.Parse(pitrTimeFmt, s)
	if err != nil {
		l.t.Fatal(err)
	}
	return tm
}

func (l *pitrLab) mc(sh string) string {
	l.t.Helper()
	return l.must("exec", l.id+"-mc", "sh", "-c", "set -e\n"+sh)
}

// start creates a container from the backup or postgres image, copies the
// scripts and secrets in, and starts it.
func (l *pitrLab) start(name, image string, env []string, mounts []string, cmd ...string) {
	l.t.Helper()
	args := []string{"create", "--name", name, "--network", l.id, "-u", "999:999", "--entrypoint", "bash"}
	for _, m := range mounts {
		args = append(args, "-v", m)
	}
	for _, e := range env {
		args = append(args, "-e", e)
	}
	l.must(append(append(args, image), cmd...)...)
	l.must("cp", filepath.Join(l.assets, "scripts"), name+":/scripts")
	l.must("cp", filepath.Join(l.assets, "etc"), name+":/pitr")
	l.must("start", name)
}

func (l *pitrLab) ownVolume(vol string) {
	l.must("run", "--rm", "-u", "0", "-v", vol+":/v", "--entrypoint", "sh", testsh.BackupImageRef, "-c", "chown 999:999 /v && chmod 0770 /v")
}

func (l *pitrLab) archiver(extra ...string) string {
	l.t.Helper()
	l.n++
	name := fmt.Sprintf("%s-wal%d", l.id, l.n)
	l.ownVolume(l.id + "-spool")
	ssl := "disable"
	if l.tls {
		ssl = "require"
	}
	l.start(name, testsh.BackupImageRef, append([]string{
		"PROJECT=alpha", "ADDON=alpha-db", "POSTGRES_HOST=" + l.id + "-db", "PG_MAJOR=" + l.major, "PGSSLMODE_WANT=" + ssl,
		"ADMIN_USER=" + l.admin(), "ADMIN_PASSWORD_FILE=/pitr/admin/password", "PITR_SECRET_DIR=/pitr/role", "KEY_FILE=/pitr/key/key",
		"S3_DIR=/pitr/s3", "RETENTION_DAYS=14", "SLOT_KEEP_MB=1024", "TICK=1", "MARK_EVERY=1", "OWNER_UID=uid-1",
	}, extra...), []string{l.id + "-spool:/spool"}, "/scripts/pitr-archive.sh")
	return name
}

var pitrGenRe = regexp.MustCompile(`\d{8}T\d{6}Z-\d+`)

func (l *pitrLab) gens() []string {
	seen := map[string]bool{}
	for _, g := range pitrGenRe.FindAllString(l.mc("mc ls s3/backups/"+pitrPrefix+"/"), -1) {
		seen[g] = true
	}
	out := make([]string, 0, len(seen))
	for g := range seen {
		out = append(out, g)
	}
	sort.Strings(out)
	return out
}

func jsonField(doc, key string) string {
	m := regexp.MustCompile(`"` + key + `":"?([^",}]*)`).FindStringSubmatch(doc)
	if m == nil {
		return ""
	}
	return m[1]
}

func (l *pitrLab) obj(key string) string {
	return l.mc("mc cat s3/backups/" + pitrPrefix + "/" + key + " 2>/dev/null || true")
}

func (l *pitrLab) waitFor(what string, ok func() bool) {
	l.t.Helper()
	deadline := time.Now().Add(150 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			logs := ""
			for i := 1; i <= l.n; i++ {
				out, _ := l.run("logs", "--tail", "60", fmt.Sprintf("%s-wal%d", l.id, i))
				logs += out
			}
			l.t.Fatalf("timed out waiting for %s\n%s\nstatus: %s", what, logs, l.obj("status.json"))
		}
		time.Sleep(250 * time.Millisecond)
	}
}

// waitArchived waits until the watermark passes at; returns the generation.
func (l *pitrLab) waitArchived(at time.Time) string {
	l.t.Helper()
	gen := ""
	l.waitFor("watermark "+at.Format(pitrTimeFmt), func() bool {
		gen = jsonField(l.obj("current.json"), "gen")
		return gen != "" && jsonField(l.obj(gen+"/watermark.json"), "time") >= at.UTC().Format(pitrTimeFmt)
	})
	return gen
}

func (l *pitrLab) bases(gen string) []string {
	var out []string
	for _, line := range strings.Split(l.mc("mc ls s3/backups/"+pitrPrefix+"/"+gen+"/base/ 2>/dev/null || true"), "\n") {
		f := strings.Fields(line)
		if len(f) > 0 && strings.HasSuffix(f[len(f)-1], ".json") {
			out = append(out, strings.TrimSuffix(f[len(f)-1], ".json"))
		}
	}
	return out
}

func (l *pitrLab) segs(gen string) []string {
	var segs []string
	for _, line := range strings.Split(l.mc("mc ls s3/backups/"+pitrPrefix+"/"+gen+"/wal/"), "\n") {
		if f := strings.Fields(line); len(f) > 0 {
			segs = append(segs, f[len(f)-1])
		}
	}
	return segs
}

func (l *pitrLab) waitBase(gen string) string {
	l.t.Helper()
	var b []string
	l.waitFor("a base backup", func() bool { b = l.bases(gen); return len(b) > 0 })
	return b[len(b)-1]
}

type pitrRestore struct {
	l       *pitrLab
	vol     string
	fetchEn []string
	recEn   []string
	step    int
}

func (l *pitrLab) newRestore(gen, base string, target time.Time) *pitrRestore {
	l.n++
	r := &pitrRestore{l: l, vol: fmt.Sprintf("%s-r%d", l.id, l.n)}
	l.ownVolume(r.vol)
	ts := target.UTC().Format(pitrTimeFmt)
	r.fetchEn = []string{"RESTORE_ID=r1", "PITR_PREFIX=" + pitrPrefix, "GEN=" + gen, "BASE=" + base, "TARGET=" + ts, "PG_MAJOR=" + l.major,
		"S3_DIR=/pitr/s3", "KEY_FILE=/pitr/key/key", "PGDATA=/var/lib/postgresql/data/pgdata", "TERMLOG=/tmp/term"}
	r.recEn = []string{"RESTORE_ID=r1", "TARGET=" + ts, "PG_MAJOR=" + l.major, "PGDATA=/var/lib/postgresql/data/pgdata", "TERMLOG=/tmp/term",
		"POSTGRES_DB=" + l.dbName, "SUPERUSER=" + l.admin(), "CONN_PASSWORD=new-conn-pw"}
	if l.appRole {
		r.recEn = append(r.recEn, "ADMIN_PASSWORD=new-admin-pw")
	}
	return r
}

func (r *pitrRestore) run(image, script string, env []string) (string, error) {
	r.step++
	name := fmt.Sprintf("%s-s%d", r.vol, r.step)
	r.l.start(name, image, env, []string{r.vol + ":/var/lib/postgresql/data"}, "/scripts/"+script)
	code := strings.TrimSpace(r.l.must("wait", name))
	out, _ := r.l.run("logs", name)
	if code != "0" {
		return out, fmt.Errorf("exit %s", code)
	}
	return out, nil
}

func (r *pitrRestore) fetch(extra ...string) (string, error) {
	return r.run(testsh.BackupImageRef, "pitr-fetch.sh", append(append([]string{}, r.fetchEn...), extra...))
}

func (r *pitrRestore) recover() (string, error) {
	return r.run("postgres:"+r.l.major, "pitr-recover.sh", r.recEn)
}

// all runs the four init containers the StatefulSet renders.
func (r *pitrRestore) all() string {
	r.l.t.Helper()
	logs := ""
	for i := 0; i < 2; i++ {
		var extra []string
		if i == 1 {
			extra = []string{"ONLY_IF_REPLAY_TO_END=1"}
		}
		out, err := r.fetch(extra...)
		logs += out
		if err != nil {
			r.l.t.Fatalf("fetch: %v\n%s", err, out)
		}
		out, err = r.recover()
		logs += out
		if err != nil {
			r.l.t.Fatalf("recover: %v\n%s", err, out)
		}
	}
	return logs
}

// boot starts the addon's real container on the restored volume.
func (r *pitrRestore) boot() string {
	r.l.t.Helper()
	name := r.vol + "-db"
	r.l.must("run", "-d", "--name", name, "--network", r.l.id, "-v", r.vol+":/var/lib/postgresql/data",
		"-e", "PGDATA=/var/lib/postgresql/data/pgdata", "-e", "POSTGRES_USER="+r.l.admin(), "-e", "POSTGRES_PASSWORD=ignored", "-e", "POSTGRES_DB="+r.l.dbName, "postgres:"+r.l.major)
	r.l.waitReady(name)
	return name
}

func (l *pitrLab) login(host, user, pw string) error {
	_, err := l.run("run", "--rm", "--network", l.id, "-e", "PGPASSWORD="+pw, "--entrypoint", "psql", "postgres:"+l.major,
		"-h", host, "-U", user, "-d", l.dbName, "-c", "SELECT 1")
	return err
}

// The archiver and the restore init containers, as rendered, against a real
// Postgres and a real S3: a target between a good write and a bad DELETE
// must bring back exactly the good state, with the copy's own credentials.
func TestPITR_RoundTrip_Docker(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		major        string
		appRole, tls bool
	}{{"16", false, false}, {"17", true, true}, {"18", true, false}} {
		t.Run("pg"+tc.major, func(t *testing.T) {
			t.Parallel()
			testPITRRoundTrip(t, newPITRLab(t, tc.major, tc.appRole, tc.tls))
		})
	}
}

func testPITRRoundTrip(t *testing.T, l *pitrLab) {
	started := l.must("inspect", "-f", "{{.State.StartedAt}} {{.RestartCount}}", l.id+"-db")
	l.sql(`CREATE ROLE kuso_browser LOGIN PASSWORD 'src-browser-pw'`)
	l.sql(`CREATE ROLE kuso_reader LOGIN PASSWORD 'src-reader-pw'`)
	a := l.archiver()
	gen := l.waitArchived(l.dbNow())
	base := l.waitBase(gen)
	if got := l.sql(`SELECT count(*) FROM pg_hba_file_rules WHERE user_name = '{kuso_pitr}' AND type = '` + map[bool]string{true: "hostssl", false: "host"}[l.tls] + `'`); got != "1" {
		t.Errorf("pg_hba rule count = %s", got)
	}
	if got := l.sql(`SHOW max_slot_wal_keep_size`); got != "1GB" {
		t.Errorf("max_slot_wal_keep_size = %s", got)
	}
	if got := l.sql(`SELECT shobj_description(oid, 'pg_authid') FROM pg_roles WHERE rolname = 'kuso_pitr'`); got != "kuso max_slot_wal_keep_size=1024MB" {
		t.Errorf("kuso's own setting is not recorded: %q", got)
	}
	if got := strings.TrimSpace(l.must("exec", l.id+"-db", "stat", "-c", "%a %U", "/var/lib/postgresql/data/pgdata/pg_hba.conf")); got != "600 postgres" {
		t.Errorf("pg_hba.conf mode = %s", got)
	}

	l.sql(`INSERT INTO t (v) VALUES ('t1')`)
	l.sql(`INSERT INTO t (v) SELECT 'load' || g || repeat(md5(g::text), 20) FROM generate_series(1, 60000) g`)
	// Killed mid-stream, with WAL in flight: nothing may be lost.
	l.must("kill", "-s", "KILL", a)
	// The worst moment to die: while pg_receivewal was padding a new file.
	l.must("run", "--rm", "-u", "0", "-v", l.id+"-spool:/s", "--entrypoint", "sh", testsh.BackupImageRef, "-c",
		"rm -f /s/wal/*.partial; n=000000010000000000000005; dd if=/dev/zero of=/s/wal/$n.partial bs=1M count=13 2>/dev/null; chown 999:999 /s/wal/*.partial")
	l.sql(`INSERT INTO t (v) SELECT 'load2' || g || repeat(md5(g::text), 20) FROM generate_series(1, 60000) g`)
	l.sql(`INSERT INTO t (v) VALUES ('t2')`)
	time.Sleep(2 * time.Second)
	target := l.dbNow()
	time.Sleep(2 * time.Second)
	l.sql(`DELETE FROM t`)
	l.archiver()
	l.waitArchived(l.dbNow())
	if g := l.gens(); len(g) != 1 || g[0] != gen {
		t.Fatalf("generations after a killed archiver = %v, want only %s (a gap was declared)", g, gen)
	}

	r := l.newRestore(gen, base, target)
	if out, err := r.recover(); err == nil {
		t.Fatalf("recover ran without a fetch:\n%s", out)
	}
	out := r.all()
	if !strings.Contains(out, `"replayedToEnd":false`) {
		t.Errorf("restore did not stop at the target:\n%s", out)
	}
	db := r.boot()
	if got := l.sqlAs(db, l.admin(), `SELECT string_agg(v, ',' ORDER BY id) FROM t WHERE v IN ('t1','t2')`); got != "t1,t2" {
		t.Errorf("restored rows = %q, want t1,t2", got)
	}
	if got := l.sqlAs(db, l.admin(), `SELECT count(*) FROM t`); got != "120002" {
		t.Errorf("restored row count = %s, want 120002", got)
	}
	if err := l.login(db, "kuso", "new-conn-pw"); err != nil {
		t.Errorf("the new password does not work")
	}
	for user, pw := range map[string]string{l.admin(): "src-admin-pw", "kuso": "src-app-pw", "kuso_browser": "src-browser-pw", "kuso_reader": "src-reader-pw", "kuso_pitr": "pitr-role-pw"} {
		if err := l.login(db, user, pw); err == nil {
			t.Errorf("the source's %s password still works on the copy", user)
		}
	}
	for q, want := range map[string]string{
		`SELECT count(*) FROM pg_roles WHERE rolname = 'kuso_pitr'`:                 "0",
		`SELECT count(*) FROM pg_replication_slots`:                                 "0",
		`SELECT count(*) FROM pg_hba_file_rules WHERE 'kuso_pitr' = ANY(user_name)`: "0",
		`SELECT pg_is_in_recovery()`:                                                "f",
		`SHOW max_slot_wal_keep_size`:                                               "-1",
		`SHOW restore_command`:                                                      "",
		`SELECT rolsuper FROM pg_roles WHERE rolname = 'kuso'`:                      map[bool]string{true: "f", false: "t"}[l.appRole],
		`SELECT count(*) FROM pg_database WHERE datname = '` + l.dbName + `'`:       "1",
		`INSERT INTO t (v) VALUES ('writable') RETURNING 1`:                         "1",
	} {
		if got := l.sqlAs(db, l.admin(), q); got != want {
			t.Errorf("%s = %q, want %q", q, got, want)
		}
	}
	// A later pod start, with restoreFrom still in the spec and the bucket
	// and key gone, must not touch the data.
	l.must("stop", db)
	r.fetchEn = append(r.fetchEn, "S3_DIR=/nonexistent", "KEY_FILE=/nonexistent")
	r.all()
	l.must("start", db)
	l.waitReady(db)
	if got := l.sqlAs(db, l.admin(), `SELECT count(*) FROM t WHERE v = 'writable'`); got != "1" {
		t.Errorf("a second pod start lost data")
	}

	// An idle database: the target is after the last commit, which here is an
	// upgrade freezing the source (addons.readOnlyShell). The copy is writable.
	l.sql(`ALTER DATABASE ` + l.dbName + ` SET default_transaction_read_only = on`)
	l.waitArchived(l.dbNow())
	idle := l.dbNow()
	time.Sleep(2 * time.Second)
	l.waitArchived(idle.Add(time.Second))
	r2 := l.newRestore(gen, base, idle)
	if out := r2.all(); !strings.Contains(out, `"replayedToEnd":true`) {
		t.Errorf("idle target did not replay to the end:\n%s", out)
	}
	db2 := r2.boot()
	if got := l.sqlAs(db2, l.admin(), `SELECT count(*) FROM t`); got != "0" {
		t.Errorf("idle target rows = %s, want 0 (the DELETE was before it)", got)
	}
	if got := l.sqlAs(db2, l.admin(), `SHOW default_transaction_read_only`); got != "off" {
		t.Errorf("the copy of a frozen source is read-only")
	}
	if now := l.must("inspect", "-f", "{{.State.StartedAt}} {{.RestartCount}}", l.id+"-db"); now != started {
		t.Errorf("the source database restarted: %s -> %s", started, now)
	}
}

// A setting Postgres wants at least as high while replaying, raised since the
// base backup, must not pause the replay.
func TestPITR_RaisedMaxConnections_Docker(t *testing.T) {
	t.Parallel()
	l := newPITRLab(t, "17", false, false)
	l.archiver()
	gen := l.waitArchived(l.dbNow())
	base := l.waitBase(gen)
	l.sql(`ALTER SYSTEM SET max_connections = 300`)
	l.sql(`ALTER SYSTEM SET max_locks_per_transaction = 200`)
	l.must("restart", l.id+"-db")
	l.waitReady(l.id + "-db")
	l.sql(`INSERT INTO t (v) VALUES ('kept')`)
	time.Sleep(time.Second)
	target := l.dbNow()
	time.Sleep(time.Second)
	l.sql(`INSERT INTO t (v) VALUES ('too new')`)
	l.waitArchived(l.dbNow())

	r := l.newRestore(gen, base, target)
	go func() { // a paused replay never ends
		time.Sleep(90 * time.Second)
		_, _ = l.run("kill", r.vol+"-s2")
	}()
	r.all()
	if got := l.sqlAs(r.boot(), l.admin(), `SELECT string_agg(v, ',') FROM t`); got != "kept" {
		t.Errorf("restored rows = %q, want kept", got)
	}
}

// The files of an HA addon's database belong to CloudNativePG: an include with
// paths that exist only in its pods, and a read-only postgresql.auto.conf.
func TestPITR_FromHA_Docker(t *testing.T) {
	t.Parallel()
	l := newPITRLab(t, "16", false, false)
	l.sql(`ALTER SYSTEM SET max_slot_wal_keep_size = '512MB'`)
	l.sql(`SELECT pg_reload_conf()`)
	l.must("exec", "-u", "postgres", l.id+"-db", "sh", "-ec", `cd "$PGDATA"
printf "ssl = on\nssl_cert_file = '/controller/certificates/server.crt'\nunix_socket_directories = '/controller/run'\narchive_mode = on\narchive_command = '/controller/manager wal-archive'\n" > custom.conf
echo "include 'custom.conf'" >> postgresql.conf
chmod 0400 postgresql.auto.conf`)
	l.sql(`CREATE ROLE streaming_replica LOGIN REPLICATION`)
	l.archiver()
	gen := l.waitArchived(l.dbNow())
	base := l.waitBase(gen)
	l.sql(`INSERT INTO t (v) VALUES ('kept')`)
	time.Sleep(time.Second)
	target := l.dbNow()
	time.Sleep(time.Second)
	l.sql(`INSERT INTO t (v) VALUES ('too new')`)
	l.waitArchived(l.dbNow())

	r := l.newRestore(gen, base, target)
	r.all()
	if got := l.sqlAs(r.boot(), l.admin(), `SELECT string_agg(v, ',') || (SELECT rolcanlogin FROM pg_roles WHERE rolname = 'streaming_replica') || current_setting('archive_mode') FROM t`); got != "keptfalseoff" {
		t.Errorf("restored = %q, want keptfalseoff", got)
	}
}

// An idle target takes two passes. A commit the source makes in between must
// not reach the second one, nor a restore whose pod restarted.
func TestPITR_IdleTargetSourceMovesOn_Docker(t *testing.T) {
	t.Parallel()
	l := newPITRLab(t, "16", false, false)
	l.archiver()
	gen := l.waitArchived(l.dbNow())
	base := l.waitBase(gen)
	l.sql(`ALTER SYSTEM SET checkpoint_timeout = '1h'`)
	l.sql(`SELECT pg_reload_conf()`)
	l.sql(`INSERT INTO t (v) VALUES ('kept')`)
	time.Sleep(10 * time.Second)
	target := l.dbNow()
	time.Sleep(3 * time.Second)
	l.waitArchived(target.Add(time.Second))

	r := l.newRestore(gen, base, target)
	step := func(f func() (string, error)) string {
		t.Helper()
		out, err := f()
		if err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		return out
	}
	again := func() (string, error) { return r.fetch("ONLY_IF_REPLAY_TO_END=1") }
	step(func() (string, error) { return r.fetch() })
	if out := step(r.recover); !strings.Contains(out, "no transaction after the target") {
		t.Fatalf("the first pass did not find an idle target:\n%s", out)
	}
	l.sql(`INSERT INTO t (v) VALUES ('too new')`)
	l.sql(`SELECT pg_switch_wal()`)
	l.waitArchived(l.dbNow().Add(time.Second))
	step(again)
	if out := step(r.recover); !strings.Contains(out, `"restored"`) {
		t.Errorf("not restored:\n%s", out)
	}
	if got := l.sqlAs(r.boot(), l.admin(), `SELECT string_agg(v, ',') FROM t`); got != "kept" {
		t.Errorf("restored rows = %q, want kept", got)
	}

	// The pod restarts between the passes: everything runs again from the
	// first one, with the newer WAL in the bucket.
	r2 := l.newRestore(gen, base, target)
	l.must("run", "--rm", "-u", "999", "-v", r2.vol+":/v", "--entrypoint", "sh", testsh.BackupImageRef, "-c",
		"mkdir /v/.kuso-restore && printf r1 > /v/.kuso-restore/in-progress && : > /v/.kuso-restore/replay-to-end")
	r2.all()
	if got := l.sqlAs(r2.boot(), l.admin(), `SELECT string_agg(v, ',') FROM t`); got != "kept" {
		t.Errorf("rows after a pod restart = %q, want kept", got)
	}
}

// Pointing backups at another bucket mid-run must start a complete archive
// there: generation, base and WAL, with the break recorded.
func TestPITR_BucketChange_Docker(t *testing.T) {
	t.Parallel()
	l := newPITRLab(t, "16", false, false)
	l.sql(`ALTER SYSTEM SET max_slot_wal_keep_size = '3GB'`)
	l.sql(`SELECT pg_reload_conf()`)
	a := l.archiver()
	g1 := l.waitArchived(l.dbNow())
	l.waitBase(g1)
	if got := l.sql(`SHOW max_slot_wal_keep_size`); got != "3GB" {
		t.Errorf("the user's max_slot_wal_keep_size became %s", got)
	}
	if got := l.sql(`SELECT coalesce(shobj_description(oid, 'pg_authid'), '') FROM pg_roles WHERE rolname = 'kuso_pitr'`); got != "" {
		t.Errorf("a setting kuso didn't write is recorded as its own: %s", got)
	}
	before := l.gens()
	l.mc("mc mb s3/other >/dev/null")
	f := filepath.Join(t.TempDir(), "bucket")
	if err := os.WriteFile(f, []byte("other"), 0o644); err != nil {
		t.Fatal(err)
	}
	l.must("cp", f, a+":/pitr/s3/bucket")
	other := func(key string) string {
		return l.mc("mc cat s3/other/" + pitrPrefix + "/" + key + " 2>/dev/null || true")
	}
	var g2 string
	l.waitFor("a base and a watermark in the new bucket", func() bool {
		g2 = jsonField(other("current.json"), "gen")
		return g2 != "" && strings.Contains(l.mc("mc ls s3/other/"+pitrPrefix+"/"+g2+"/base/ 2>/dev/null || true"), "Z.json") &&
			other(g2+"/watermark.json") != ""
	})
	if g2 == g1 || !strings.Contains(other(g2+"/gen.json"), "bucket changed") {
		t.Errorf("generation in the new bucket = %s (%s)", g2, other(g2+"/gen.json"))
	}
	if strings.Contains(l.mc("mc ls s3/other/"+pitrPrefix+"/"), g1) {
		t.Errorf("the old generation continued in the new bucket")
	}
	if got := l.gens(); strings.Join(got, " ") != strings.Join(before, " ") {
		t.Errorf("generations in the old bucket = %v, were %v", got, before)
	}
}

// What must never happen quietly: a hole, a corrupted object, a wrong key,
// a data directory that is not ours, an archive that stops short.
func TestPITR_FailsLoudly_Docker(t *testing.T) {
	t.Parallel()
	l := newPITRLab(t, "16", false, false)
	l.archiver()
	gen := l.waitArchived(l.dbNow())
	base := l.waitBase(gen)
	l.sql(`INSERT INTO t (v) SELECT repeat(md5(g::text), 20) FROM generate_series(1, 120000) g`)
	time.Sleep(time.Second)
	target := l.dbNow()
	l.sql(`DELETE FROM t`)
	l.waitArchived(l.dbNow())

	mustFail := func(name, want string, r *pitrRestore, extra ...string) {
		t.Helper()
		out, err := r.fetch(extra...)
		if err == nil {
			t.Errorf("%s: the fetch succeeded:\n%s", name, out)
		} else if !strings.Contains(out, want) {
			t.Errorf("%s: want %q in:\n%s", name, want, out)
		}
		if _, err := r.recover(); err == nil {
			t.Errorf("%s: recovery ran after a failed fetch", name)
		}
	}

	// Not ours: nothing may be touched.
	foreign := l.newRestore(gen, base, target)
	l.must("run", "--rm", "-u", "999", "-v", foreign.vol+":/v", "--entrypoint", "sh", testsh.BackupImageRef, "-c", "mkdir /v/pgdata && echo keep > /v/pgdata/PG_VERSION")
	mustFail("non-empty data directory", "not empty", foreign)
	if got := strings.TrimSpace(l.must("run", "--rm", "-u", "0", "-v", foreign.vol+":/v", "--entrypoint", "cat", testsh.BackupImageRef, "/v/pgdata/PG_VERSION")); got != "keep" {
		t.Errorf("foreign data directory was modified")
	}

	mustFail("wrong key", "MISMATCH", l.newRestore(gen, base, target), "KEY_FILE=/pitr/role/password")
	mustFail("target past the archive", "only reaches", l.newRestore(gen, base, time.Now().Add(time.Hour)))
	mustFail("target before the base", "before this base backup", l.newRestore(gen, base, time.Now().Add(-time.Hour)))

	segs := l.segs(gen)
	start := jsonField(l.obj(gen+"/base/"+base+".json"), "startWAL")
	i := sort.SearchStrings(segs, start) + 2
	if i >= len(segs)-1 {
		t.Fatalf("too few segments archived: %v (start %s)", segs, start)
	}
	dir := "s3/backups/" + pitrPrefix + "/" + gen
	l.mc("mc cp -q " + dir + "/wal/" + segs[i] + " s3/backups/saved >/dev/null")
	l.mc("mc rm -q " + dir + "/wal/" + segs[i] + " >/dev/null")
	mustFail("missing segment", "segment "+segs[i]+" is missing", l.newRestore(gen, base, target))
	// Another segment's bytes under this name: valid object, wrong place.
	l.mc("mc cp -q " + dir + "/wal/" + segs[i+1] + " " + dir + "/wal/" + segs[i] + " >/dev/null")
	mustFail("swapped segment", "signature MISMATCH", l.newRestore(gen, base, target))
	// This segment's signed header on another segment's (well-encrypted) body.
	l.mc("mc cat s3/backups/saved > /tmp/a; mc cat " + dir + "/wal/" + segs[i+1] + " > /tmp/b; { head -n 1 /tmp/a; tail -n +2 /tmp/b; } > /tmp/c; mc cp -q /tmp/c " + dir + "/wal/" + segs[i] + " >/dev/null")
	mustFail("swapped body", "checksum MISMATCH", l.newRestore(gen, base, target))
	l.mc("mc cat s3/backups/saved > /tmp/x; printf 'XXXXXXXX' | dd of=/tmp/x bs=1 seek=5000 conv=notrunc 2>/dev/null; mc cp -q /tmp/x " + dir + "/wal/" + segs[i] + " >/dev/null")
	mustFail("corrupted segment", "segment "+segs[i]+" is corrupted", l.newRestore(gen, base, target))
	l.mc("mc cp -q s3/backups/saved " + dir + "/wal/" + segs[i] + " >/dev/null")
	l.mc("mc cat " + dir + "/base/" + base + ".tar.gz.enc > /tmp/x; printf 'XXXXXXXX' | dd of=/tmp/x bs=1 seek=500000 conv=notrunc 2>/dev/null; mc cp -q /tmp/x " + dir + "/base/" + base + ".tar.gz.enc >/dev/null")
	mustFail("corrupted base", "failed", l.newRestore(gen, base, target))
}

// Gaps: each must be noticed, recorded, and answered with a new generation
// and a new base; the old generation stays restorable to where it ended.
func TestPITR_Gaps_Docker(t *testing.T) {
	t.Parallel()
	t.Run("lost spool", pitrGapLostSpool)
	t.Run("lost slot", pitrGapLostSlot)
	t.Run("lost segment", pitrGapLostSegment)
	t.Run("lost newest segment", pitrGapLostNewestSegment)
}

func pitrGapLostSpool(t *testing.T) {
	t.Parallel()
	l := newPITRLab(t, "18", false, false)
	a := l.archiver()
	g1 := l.waitArchived(l.dbNow())
	b1 := l.waitBase(g1)
	l.sql(`INSERT INTO t (v) VALUES ('before')`)
	time.Sleep(time.Second)
	before := l.dbNow()
	time.Sleep(3 * time.Second)
	l.waitArchived(before.Add(time.Second))

	// The spool is lost with WAL in it that the slot already released.
	l.must("kill", "-s", "KILL", a)
	l.must("pause", l.id+"-s3")
	a2 := l.archiver()
	l.sql(`INSERT INTO t (v) SELECT repeat(md5(g::text), 20) FROM generate_series(1, 120000) g`)
	l.sql(`SELECT pg_switch_wal()`)
	l.sql(`CHECKPOINT`)
	// Streaming only starts once the bucket answered, so fake the loss by
	// moving the slot: the same state a lost spool leaves behind.
	l.must("kill", "-s", "KILL", a2)
	l.must("unpause", l.id+"-s3")
	l.must("rm", "-fv", a, a2)
	l.must("volume", "rm", "-f", l.id+"-spool")
	time.Sleep(time.Second)
	l.sql(`SELECT pg_terminate_backend(active_pid) FROM pg_replication_slots WHERE active`)
	time.Sleep(time.Second)
	l.sql(`SELECT pg_replication_slot_advance('kuso_pitr', pg_current_wal_lsn())`)
	l.archiver()
	var g2 string
	l.waitFor("a new generation after a lost spool", func() bool { g := l.gens(); g2 = g[len(g)-1]; return len(g) == 2 })
	if st := l.obj("status.json"); !strings.Contains(st, "lost before it was archived") {
		l.waitFor("the gap in status.json", func() bool {
			return strings.Contains(l.obj("status.json"), "lost before it was archived")
		})
	}
	l.waitBase(g2)

	// The old generation still restores to where it ended.
	r := l.newRestore(g1, b1, before)
	r.all()
	if got := l.sqlAs(r.boot(), l.admin(), `SELECT string_agg(v, ',') FROM t`); got != "before" {
		t.Errorf("old generation restored %q", got)
	}
}

func pitrGapLostSlot(t *testing.T) {
	t.Parallel()
	l := newPITRLab(t, "18", false, false)
	a := l.archiver()
	l.waitBase(l.waitArchived(l.dbNow()))
	l.must("kill", "-s", "KILL", a)
	time.Sleep(time.Second)
	l.sql(`SELECT pg_terminate_backend(active_pid) FROM pg_replication_slots WHERE active`)
	l.sql(`ALTER SYSTEM SET max_slot_wal_keep_size = '16MB'`)
	l.sql(`ALTER SYSTEM SET max_wal_size = '64MB'`)
	l.sql(`SELECT pg_reload_conf()`)
	for i := 0; i < 8; i++ {
		l.sql(`INSERT INTO t (v) SELECT repeat(md5(g::text), 20) FROM generate_series(1, 60000) g`)
		l.sql(`CHECKPOINT`)
	}
	if got := l.sql(`SELECT wal_status FROM pg_replication_slots`); got != "lost" {
		t.Fatalf("slot wal_status = %s, want lost", got)
	}
	// The 16MB cap is only there to lose the slot; kept, it loses the next
	// one too whenever the archiver is slow.
	l.sql(`ALTER SYSTEM SET max_slot_wal_keep_size = '1GB'`)
	l.sql(`SELECT pg_reload_conf()`)
	l.archiver()
	var gens []string
	l.waitFor("a new generation after a lost slot", func() bool { gens = l.gens(); return len(gens) == 2 })
	l.waitBase(gens[1])
	l.waitArchived(l.dbNow())
}

// An archived segment vanishes from the bucket: the next start marks the
// chain broken and begins again.
func pitrGapLostSegment(t *testing.T) {
	t.Parallel()
	l := newPITRLab(t, "18", false, false)
	l.archiver()
	g := l.waitArchived(l.dbNow())
	l.waitBase(g)
	start := jsonField(l.obj(g+"/base/"+l.bases(g)[0]+".json"), "startWAL")
	l.sql(`INSERT INTO t (v) VALUES ('after the base')`)
	l.sql(`SELECT pg_switch_wal()`)
	var victim string
	l.waitFor("a segment after the base's first", func() bool {
		segs := l.segs(g)
		i := sort.SearchStrings(segs, start) + 1
		if i < len(segs) {
			victim = segs[i]
		}
		// Until the mark covers it, the archiver may still hold its own copy
		// and just upload it again.
		return victim != "" && jsonField(l.obj(g+"/watermark.json"), "wal") >= victim
	})
	l.mc("mc rm -q s3/backups/" + pitrPrefix + "/" + g + "/wal/" + victim + " >/dev/null")
	l.must("kill", "-s", "KILL", fmt.Sprintf("%s-wal%d", l.id, l.n))
	l.archiver()
	l.waitFor("broken.json", func() bool { return jsonField(l.obj(g+"/broken.json"), "missing") == victim })
	l.waitFor("a new generation after the hole", func() bool { return len(l.gens()) == 2 })
}

// The newest one leaves no hole in the listing.
func pitrGapLostNewestSegment(t *testing.T) {
	t.Parallel()
	l := newPITRLab(t, "18", false, false)
	l.archiver()
	g := l.waitArchived(l.dbNow())
	l.waitBase(g)
	l.waitArchived(l.dbNow())
	l.must("kill", "-s", "KILL", fmt.Sprintf("%s-wal%d", l.id, l.n))
	victim := jsonField(l.obj(g+"/watermark.json"), "wal")
	l.mc("mc rm -q s3/backups/" + pitrPrefix + "/" + g + "/wal/" + victim + " >/dev/null")
	l.sql(`SELECT pg_switch_wal()`)
	l.archiver()
	l.waitFor("broken.json after the newest segment went", func() bool { return jsonField(l.obj(g+"/broken.json"), "missing") == victim })
	l.waitFor("a new generation after the lost end", func() bool { return len(l.gens()) == 2 })
}

// Retention keeps the newest base older than the cutoff and everything it
// needs, drops what only older bases needed, and leaves a same-name
// predecessor's generations alone.
func TestPITR_Prune_Docker(t *testing.T) {
	t.Parallel()
	l := newPITRLab(t, "16", false, false)
	l.sql(`ALTER SYSTEM SET checkpoint_timeout = '30s'`) // scheduled bases use a spread checkpoint
	l.sql(`SELECT pg_reload_conf()`)
	l.archiver("RETENTION_DAYS=30", "BASE_EVERY=20", "BASE_RETRY=1", "OWNER_SINCE=20210101000000")
	gen := l.waitArchived(l.dbNow())
	l.waitBase(gen)
	l.sql(`INSERT INTO t (v) SELECT repeat(md5(g::text), 20) FROM generate_series(1, 60000) g`)
	l.waitArchived(l.dbNow())
	segs := l.segs(gen)
	if len(segs) < 4 {
		t.Fatalf("too few segments: %v", segs)
	}
	dir := "s3/backups/" + pitrPrefix + "/"
	put := func(key, body string) { l.mc("printf '%s' '" + body + "' | mc pipe -q " + dir + key + " >/dev/null") }
	put(gen+"/base/20200101T000000Z.json", `{"stopTime":"2020-01-01T00:00:01.000000Z","startWAL":"`+segs[0]+`"}`)
	put(gen+"/base/20200101T000000Z.tar.gz.enc", "x")
	put(gen+"/base/20200201T000000Z.json", `{"stopTime":"2020-02-01T00:00:01.000000Z","startWAL":"`+segs[2]+`"}`)
	put(gen+"/base/20200201T000000Z.tar.gz.enc", "x")
	// Left by a crash between a base's data and its metadata. One young
	// enough to be an upload in flight stays.
	put(gen+"/base/20200301T000000Z.tar.gz.enc", "x")
	young := time.Now().UTC().Add(-12 * time.Hour).Format("20060102T150405Z")
	put(gen+"/base/"+young+".tar.gz.enc", "x")
	for _, g := range []string{"20220101T000000Z-1", "20200101T000000Z-1"} {
		put(g+"/gen.json", "{}")
		put(g+"/watermark.json", `{"time":"2022-01-02T00:00:00.000000Z","wal":"000000010000000000000001"}`)
	}
	l.waitFor("the old base to be pruned", func() bool {
		return l.obj(gen+"/base/20200101T000000Z.json") == "" && l.obj("20220101T000000Z-1/gen.json") == ""
	})
	if l.obj(gen+"/base/20200101T000000Z.tar.gz.enc") != "" {
		t.Errorf("the pruned base's data was left behind")
	}
	if l.obj(gen+"/base/20200201T000000Z.json") == "" || l.obj(gen+"/base/20200201T000000Z.tar.gz.enc") == "" {
		t.Errorf("the newest base older than the cutoff was pruned")
	}
	l.waitFor("the orphaned base data to go", func() bool { return l.obj(gen+"/base/20200301T000000Z.tar.gz.enc") == "" })
	if l.obj(gen+"/base/"+young+".tar.gz.enc") == "" {
		t.Errorf("a base upload that may be in flight was pruned")
	}
	if l.obj("20200101T000000Z-1/watermark.json") == "" {
		t.Errorf("a predecessor's generation was pruned")
	}
	var after []string
	l.waitFor("the WAL prune", func() bool { after = l.segs(gen); return len(after) > 0 && after[0] == segs[2] })
	if strings.Join(after, " ")[:len(strings.Join(segs[2:], " "))] != strings.Join(segs[2:], " ") {
		t.Errorf("segments after prune = %v, want %v...", after, segs[2:])
	}
}

// A database whose data directory was re-created, or rolled back, is a
// different history: never appended to the old one.
func TestPITR_RecreatedDatabase_Docker(t *testing.T) {
	t.Parallel()
	l := newPITRLab(t, "17", false, false)
	l.archiver()
	gen := l.waitArchived(l.dbNow())
	l.waitBase(gen)
	// Stopped: no crash, no new generation.
	l.must("stop", l.id+"-db")
	l.waitFor("the waiting state", func() bool { return jsonField(l.obj("status.json"), "state") == "waiting" })
	l.must("start", l.id+"-db")
	l.waitReady(l.id + "-db")
	l.waitArchived(l.dbNow())
	if g := l.gens(); len(g) != 1 {
		t.Fatalf("a stop and start made generations %v", g)
	}
	l.must("stop", l.id+"-db")
	l.must("run", "--rm", "-u", "0", "-v", l.id+"-data:/v", "--entrypoint", "sh", testsh.BackupImageRef, "-c", "rm -rf /v/pgdata")
	l.must("start", l.id+"-db")
	l.waitReady(l.id + "-db")
	l.waitFor("a new generation after a re-created data directory", func() bool { return len(l.gens()) == 2 })
	l.waitFor("the reason in status.json", func() bool { return strings.Contains(l.obj("status.json"), "system identifier changed") })
	if got := strings.TrimSpace(l.must("inspect", "-f", "{{.State.Running}} {{.RestartCount}}", l.id+"-wal1")); got != "true 0" {
		t.Errorf("archiver state = %s, want running without restarts", got)
	}
}
