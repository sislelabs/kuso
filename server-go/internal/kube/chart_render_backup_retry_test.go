package kube

import (
	"maps"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"kuso/server/internal/testsh"
)

// backupRetry is one way the Job gives the script another attempt.
type backupRetry struct {
	name, jobName string
	keepTmp       bool
}

var backupRetries = []backupRetry{
	// CronJob: a restarted container keeps the pod's emptyDir; an evicted
	// pod's replacement does not.
	{"scheduled run, new pod", "alpha-db-backup-29949780", false},
	// kuso-server's Jobs are restartPolicy Never: every retry is a new pod.
	{"run started by kuso-server", "alpha-db-backup-manual-1796986800", false},
	{"job named by hand, same pod", "my-backup", true},
}

// runBackupAttempts runs script four times (backoffLimit 3) against one
// fake bucket and returns the objects left in it and each attempt's output.
// Every attempt must fail.
func runBackupAttempts(t *testing.T, script string, r backupRetry, stubs map[string]string) ([]string, []string) {
	t.Helper()
	dir := t.TempDir()
	bin, store := filepath.Join(dir, "bin"), filepath.Join(dir, "store")
	all := map[string]string{
		"nc": "exit 0",
		// Exits non-zero for a listing S3 gives no answer to.
		"ls-hook": "exit 0",
		"sleep":   "exit 0",
		// A clock that moves on between attempts; -d is the Job's own time.
		"date": `case "$*" in
  *"-d @"*%dT%H%M%SZ*) echo 20261211T030000Z ;;
  *%dT%H%M%SZ*) echo x >> "$STORE.clock"; echo "20261211T0300$((10 + $(wc -l < "$STORE.clock")))Z" ;;
  *) echo 1796986800 ;;
esac`,
		"aws": `[ "$1" = s3 ] || exit 0
op=$2; shift 2
src=""; dst=""
while [ $# -gt 0 ]; do
  case "$1" in --endpoint-url) shift ;; --*) ;; *) if [ -z "$src" ]; then src=$1; else dst=$1; fi ;; esac
  shift
done
case "$op" in
  cp) case "$dst" in s3://*) p="$STORE/${dst#s3://}"; mkdir -p "$(dirname "$p")"; cat "$src" > "$p" ;; *) exit 1 ;; esac ;;
  ls) f="$STORE/${src#s3://}"; ls-hook "$f" || exit 255; [ -f "$f" ] || exit 1; echo "2026-12-11 03:00:00 1 $(basename "$f")" ;;
esac`,
	}
	for k, v := range stubs {
		all[k] = v
	}
	for _, d := range []string{bin, store} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for name, body := range all {
		testsh.Stub(t, filepath.Join(bin, name), "#!/bin/sh\n"+body+"\n")
	}
	var outs []string
	for range 4 {
		tmp := filepath.Join(dir, "tmp")
		if !r.keepTmp {
			_ = os.RemoveAll(tmp)
		}
		if err := os.MkdirAll(tmp, 0o755); err != nil {
			t.Fatal(err)
		}
		cmd := pipefailShell(t, strings.ReplaceAll(script, "/tmp/", tmp+"/"))
		cmd.Dir = dir
		cmd.Env = []string{
			"PATH=" + bin + ":" + os.Getenv("PATH"), "STORE=" + store, "JOB_NAME=" + r.jobName,
			"BUCKET=b", "S3_ENDPOINT=e", "PROJECT=alpha", "ADDON=db", "RETENTION_DAYS=14",
			"POSTGRES_HOST=h", "POSTGRES_USER=kuso", "POSTGRES_DB=main", "POSTGRES_PASSWORD=pw",
			"MYSQL_HOST=h", "MYSQL_USER=kuso", "MYSQL_DB=main", "MYSQL_PASSWORD=pw",
			"SRC_BUCKET=main", "SRC_ENDPOINT=s", "SRC_ACCESS_KEY=a", "SRC_SECRET_KEY=k",
			"AWS_ACCESS_KEY_ID=a", "AWS_SECRET_ACCESS_KEY=k",
		}
		out, err := cmd.CombinedOutput()
		if err == nil {
			t.Errorf("an attempt with a failing part exited 0, so nothing alerts:\n%s", out)
		}
		outs = append(outs, string(out))
	}
	var objects []string
	_ = filepath.Walk(store, func(p string, fi os.FileInfo, err error) error {
		if err == nil && !fi.IsDir() {
			rel, _ := filepath.Rel(filepath.Join(store, "b", "alpha", "db"), p)
			objects = append(objects, rel)
		}
		return nil
	})
	sort.Strings(objects)
	return objects, outs
}

func assertOneCopy(t *testing.T, objects, outs, suffixes []string) {
	t.Helper()
	for _, s := range suffixes {
		n := 0
		for _, o := range objects {
			if i := strings.Index(o, "Z"); i > 0 && o[i+1:] == s {
				n++
			}
		}
		if n != 1 {
			t.Errorf("%d copies of %q after four attempts, want 1", n, s)
		}
	}
	if len(objects) != len(suffixes) {
		t.Errorf("bucket holds %v", objects)
	}
	if t.Failed() {
		t.Logf("last attempt:\n%s", outs[3])
	}
}

// One bucket that always fails made every retry store the others again.
func TestS3Backup_RetryStoresNoSecondCopy(t *testing.T) {
	t.Parallel()
	script := s3BackupScript(t)
	for _, r := range backupRetries {
		t.Run(r.name, func(t *testing.T) {
			t.Parallel()
			objects, outs := runBackupAttempts(t, script, r, map[string]string{
				"rclone": `path() { echo "$STORE/${1#dst:}"; }
case "$1" in
  copy) [ "$2" != "src:extra" ] || exit 1; p=$(path "$3"); mkdir -p "$p"; echo x > "$p/file"; echo "COPY $2" >&2
    case "$*" in *"--exclude /.kuso-snapshot.manifest.json"*) ;; *) echo app > "$p/.kuso-snapshot.manifest.json"; exit 1 ;; esac ;;
  lsf) echo "extra/"; echo "zeta/" ;;
  rcat) p=$(path "$2"); mkdir -p "$(dirname "$p")"; cat > "$p" ;;
  purge) rm -rf "$(path "$2")" ;;
esac`,
			})
			assertOneCopy(t, objects, outs, []string{
				"/file", "/.kuso-snapshot.manifest.json",
				".bucket-zeta/file", ".bucket-zeta/.kuso-snapshot.manifest.json",
			})
			all := strings.Join(outs, "")
			for _, src := range []string{"src:main", "src:zeta"} {
				if n := strings.Count(all, "COPY "+src+"\n"); n != 1 {
					t.Errorf("%s copied %d times, want 1", src, n)
				}
			}
			if !strings.Contains(outs[3], "bucket backup failed for: extra") {
				t.Errorf("last attempt does not name the failing bucket:\n%s", outs[3])
			}
		})
	}
}

// The same for a tenant database that always fails. A name with a space in it
// is one database, not two that don't exist.
func TestDBBackup_RetryStoresNoSecondCopy(t *testing.T) {
	t.Parallel()
	want := []string{
		".sql.gz", ".sql.gz.manifest.json",
		".db-good one.sql.gz", ".db-good one.sql.gz.manifest.json",
	}
	dump := `for a in "$@"; do db=$a; done; db=${PGDATABASE:-$db}
[ "$db" != bad ] || exit 1
echo "DUMP $db" >&2; echo "select 1;"`
	engines := map[string]struct {
		script string
		stubs  map[string]string
	}{
		"postgres": {inClusterBackupScript(t), map[string]string{
			"pg_dump": dump,
			"psql":    `case "$*" in *server_version_num*) echo 160014 ;; *"NOT IN ('postgres')"*) printf 'main\ngood one\nbad\n' ;; esac`,
		}},
		"mysql": {renderedCronJobScript(t, "mysql"), map[string]string{
			"mysqldump": dump,
			"mysql":     `case "$*" in *"SHOW DATABASES"*) printf 'main\ngood one\nbad\n' ;; *max_allowed_packet*) echo 1073741824 ;; esac`,
		}},
	}
	for engine, e := range engines {
		for _, r := range backupRetries {
			t.Run(engine+"/"+r.name, func(t *testing.T) {
				t.Parallel()
				objects, outs := runBackupAttempts(t, e.script, r, e.stubs)
				assertOneCopy(t, objects, outs, want)
				all := strings.Join(outs, "")
				for _, db := range []string{"main", "good one"} {
					if n := strings.Count(all, "DUMP "+db+"\n"); n != 1 {
						t.Errorf("%s dumped %d times, want 1", db, n)
					}
				}
				if !strings.Contains(outs[3], "dump failed for: bad") {
					t.Errorf("last attempt does not name the failing database:\n%s", outs[3])
				}
			})
		}
	}
}

// Not knowing what an earlier attempt stored, a retry must not write over it.
func TestDBBackup_RetryWithoutListingKeepsTheFirstCopy(t *testing.T) {
	t.Parallel()
	const job = "alpha/db/20261211T030000Z.sql.gz"
	stubs := map[string]string{
		"pg_dump": `for a in "$@"; do db=$a; done; db=${PGDATABASE:-$db}
[ "$db" != bad ] || exit 1
echo "select 1;"`,
		"psql": `case "$*" in *server_version_num*) echo 160014 ;; *"NOT IN ('postgres')"*) printf 'main\nbad\n' ;; esac`,
	}
	for name, c := range map[string]struct {
		hook   string
		copies int
	}{
		"never lists after the first attempt": {`[ ! -f "$STORE/b/` + job + `.manifest.json" ]`, 4},
		"stops listing mid-run":               {`case "$1" in *.manifest.json) [ ! -f "$1" ] ;; esac`, 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			stubs := maps.Clone(stubs)
			stubs["ls-hook"] = c.hook
			objects, outs := runBackupAttempts(t, inClusterBackupScript(t), backupRetries[0], stubs)
			n := 0
			for _, o := range objects {
				if strings.HasSuffix(o, "Z.sql.gz") {
					n++
				}
			}
			if n != c.copies {
				t.Errorf("%d copies, want %d: %v\n%s", n, c.copies, objects, outs[1])
			}
			if c.copies == 1 && !strings.Contains(outs[1], "S3 stopped answering") {
				t.Errorf("attempt 2:\n%s", outs[1])
			}
		})
	}
}
