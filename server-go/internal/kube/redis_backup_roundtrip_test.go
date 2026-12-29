package kube

import (
	"fmt"
	"math/rand/v2"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"kuso/server/internal/backup"
	"kuso/server/internal/testsh"
)

// The redis backup CronJob and the two restore containers (fetch in the
// backup image, load in the addon's own image) against a real server run the
// way the chart runs it, append-only file on. The data must come back whole,
// and still be there after a restart, when the server reads only its AOF.
func TestRedisBackupRestore_Docker(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ kind, image, server, cli string }{
		{"redis", "redis:7-alpine", "redis-server", "redis-cli"},
		{"redis", "redis:8-alpine", "redis-server", "redis-cli"},
		{"valkey", "valkey/valkey:8-alpine", "valkey-server", "valkey-cli"},
		{"valkey", "valkey/valkey:9-alpine", "valkey-server", "valkey-cli"},
	} {
		t.Run(strings.NewReplacer("/", "-", ":", "-").Replace(tc.image), func(t *testing.T) {
			t.Parallel()
			testRedisRoundTrip(t, tc.kind, tc.image, tc.server, tc.cli)
		})
	}
}

func testRedisRoundTrip(t *testing.T, kind, image, server, cliBin string) {
	docker := requireDocker(t)
	backupImage := testsh.BackupImage(t, docker)
	ensureImage(t, docker, image)
	id := fmt.Sprintf("kuso-redisrt-%d", rand.Int64())
	run := func(args ...string) (string, error) {
		out, err := exec.Command(docker, args...).CombinedOutput()
		return string(out), err
	}
	must := func(args ...string) string {
		t.Helper()
		out, err := run(args...)
		if err != nil {
			t.Fatalf("docker %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(out)
	}
	must("network", "create", id)
	t.Cleanup(func() {
		_, _ = run("rm", "-fv", id+"-db")
		for _, v := range []string{"store", "work", "data"} {
			_, _ = run("volume", "rm", "-f", id+"-"+v)
		}
		_, _ = run("network", "rm", id)
	})
	must("run", "-d", "--name", id+"-db", "--network", id, "-v", id+"-data:/data", image, server, "--requirepass", "pw", "--appendonly", "yes")
	cli := func(args ...string) string {
		t.Helper()
		return must(append([]string{"exec", id + "-db", cliBin, "-a", "pw", "--no-auth-warning"}, args...)...)
	}
	ready := func() {
		t.Helper()
		for i := 0; ; i++ {
			if out, err := run("exec", id+"-db", cliBin, "-a", "pw", "--no-auth-warning", "ping"); err == nil && strings.Contains(out, "PONG") {
				return
			}
			if i > 60 {
				t.Fatal("server never came up")
			}
			time.Sleep(500 * time.Millisecond)
		}
	}
	ready()
	seed := `
c() { ` + cliBin + ` -a pw --no-auth-warning "$@" >/dev/null; }
c SET plain 'v 1'
printf 'a\r\nb\000c' | ` + cliBin + ` -a pw --no-auth-warning -x SET "$(printf 'bin\nkey')" >/dev/null
c HSET h f1 1 f2 2
c RPUSH l a b c
c SADD s x y
c ZADD z 1.5 m
c XADD st 1-1 k v
c XGROUP CREATE st grp 0
c XREADGROUP GROUP grp me STREAMS st '>'
c SET ttl soon EX 100000
c -n 3 SET other-db 1
c FUNCTION LOAD "$(printf '#!lua name=lib\nredis.register_function("fn", function() return 7 end)')"
i=0; while [ $i -lt 3000 ]; do echo "SET bulk:$i $i"; i=$((i+1)); done | ` + cliBin + ` -a pw --no-auth-warning --pipe >/dev/null
`
	must("exec", id+"-db", "sh", "-c", seed)
	vectors := strings.HasPrefix(image, "redis:8")
	if vectors {
		cli("VADD", "vec", "VALUES", "3", "1", "2", "3", "el 1")
		cli("VSETATTR", "vec", "el 1", `{"a":1}`)
		cli("EXPIRE", "vec", "100000")
		cli("-n", "3", "VADD", "my vec", "VALUES", "2", "1", "2", "x")
	}
	fieldTTL := !strings.HasPrefix(image, "valkey/valkey:8")
	if fieldTTL {
		cli("HSET", "sessions", "short", "1", "forever", "2")
		cli("HEXPIRE", "sessions", "100000", "FIELDS", "1", "short")
	}

	const key = "abcdefghijklmnopqrstuvwxyz0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZab"
	env := []string{"-e", "BUCKET=backups", "-e", "S3_ENDPOINT=http://unused", "-e", "PROJECT=alpha", "-e", "ADDON=alpha-cache", "-e", "RETENTION_DAYS=0",
		"-e", "REDIS_HOST=" + id + "-db", "-e", "REDIS_PASSWORD=pw", "-e", "BACKUP_ENCRYPTION_KEY=" + key}
	inBackup := func(sh string, extra ...string) (string, error) {
		args := append([]string{"run", "--rm", "--network", id, "-v", id + "-store:/store", "-v", id + "-work:/work", "-u", "0"}, env...)
		return run(append(append(args, extra...), "--entrypoint", "sh", backupImage, "-c", fakeS3Shell+"chmod 777 /work\n"+sh)...)
	}
	if out, err := inBackup(renderedCronJobScript(t, kind)); err != nil {
		t.Fatalf("backup run: %v\n%s", err, out)
	}
	ls, err := inBackup(`cd /store/backups && ls alpha/alpha-cache/*.rdb.gz`)
	if err != nil {
		t.Fatalf("find dump: %v\n%s", err, ls)
	}
	dumpKey := strings.TrimSpace(ls)

	p, _ := backup.NewDefaultRegistry().For(kind)
	load := func() (string, error) {
		args := append([]string{"run", "--rm", "--network", id, "-v", id + "-work:/work", "-u", "999"}, env...)
		return run(append(args, "--entrypoint", "sh", image, "-c", backup.RedisLoadScript)...)
	}
	fetch := func() (string, error) { return inBackup(p.RestoreScript(), "-e", "KEY="+dumpKey) }

	cli("DEL", "plain", "h", "vec", "sessions")
	cli("SET", "newer", "1")
	cli("-n", "5", "SET", "newer-db", "1")
	must("exec", id+"-db", "sh", "-c", cliBin+` -a pw --no-auth-warning FUNCTION LOAD REPLACE "$(printf '#!lua name=lib\nredis.register_function("fn", function() return 8 end)')"`)

	// A file that isn't an RDB must fail before the target is touched.
	if out, err := inBackup(`echo garbage > /work/dump.rdb; chmod 666 /work/dump.rdb`); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if out, err := load(); err == nil || cli("GET", "newer") != "1" {
		t.Fatalf("a broken dump: err=%v newer=%q\n%s", err, cli("GET", "newer"), out)
	}

	if out, err := fetch(); err != nil {
		t.Fatalf("fetch: %v\n%s", err, out)
	}
	out, err := load()
	if err != nil {
		t.Fatalf("load: %v\n%s", err, out)
	}
	keys := 3008
	for _, extra := range []bool{vectors, fieldTTL} {
		if extra {
			keys++
		}
	}
	check := func(when string) {
		t.Helper()
		for _, c := range []struct {
			args []string
			want string
		}{
			{[]string{"GET", "plain"}, "v 1"},
			{[]string{"HGET", "h", "f2"}, "2"},
			{[]string{"LRANGE", "l", "0", "-1"}, "a\nb\nc"},
			{[]string{"SCARD", "s"}, "2"},
			{[]string{"ZSCORE", "z", "m"}, "1.5"},
			{[]string{"EXISTS", "newer"}, "0"},
			{[]string{"-n", "5", "DBSIZE"}, "0"},
			{[]string{"-n", "3", "GET", "other-db"}, "1"},
			{[]string{"GET", "bulk:2999"}, "2999"},
			{[]string{"FCALL", "fn", "0"}, "7"},
			{[]string{"CONFIG", "GET", "appendonly"}, "appendonly\nyes"},
			{[]string{"DBSIZE"}, strconv.Itoa(keys)},
		} {
			if got := cli(c.args...); got != c.want {
				t.Errorf("%s: %v = %q, want %q", when, c.args, got, c.want)
			}
		}
		if got := must("exec", id+"-db", "sh", "-c", cliBin+` -a pw --no-auth-warning --raw GET "$(printf 'bin\nkey')" | od -An -c | tr -d ' \n'`); got != `a\r\nb\0c\n` {
			t.Errorf("%s: binary value = %q", when, got)
		}
		if vectors {
			if got := cli("VGETATTR", "vec", "el 1") + cli("VDIM", "vec") + cli("-n", "3", "VCARD", "my vec"); got != `{"a":1}31` {
				t.Errorf("%s: vector sets = %q", when, got)
			}
			if got := cli("TTL", "vec"); len(got) != 5 {
				t.Errorf("%s: vector set ttl = %q", when, got)
			}
		}
		if fieldTTL {
			if got := strings.Fields(cli("HTTL", "sessions", "FIELDS", "2", "short", "forever")); len(got) != 2 || len(got[0]) != 5 || got[1] != "-1" {
				t.Errorf("%s: hash field ttls = %q", when, got)
			}
		}
		if got := cli("XPENDING", "st", "grp"); !strings.HasPrefix(got, "1") {
			t.Errorf("%s: stream group pending = %q", when, got)
		}
		if got := cli("TTL", "ttl"); len(got) != 5 {
			t.Errorf("%s: ttl = %q", when, got)
		}
	}
	check("after the restore")
	must("kill", "-s", "KILL", id+"-db")
	must("start", id+"-db")
	ready()
	check("after a restart")
}
