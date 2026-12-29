package kube

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"kuso/server/internal/backup"
	"kuso/server/internal/testsh"
)

type engineCase struct {
	kind, uid string
	// images: the version an addon from before default versions runs, and
	// the one a new addon gets.
	images []string
	env    map[string]string // the server's
	conn   map[string]string // the conn Secret; HOST stands for the server
	args   func(host string) []string
	mount  string // where the volume goes in the server
}

var engineCases = []engineCase{
	{
		kind: "clickhouse", uid: "101", mount: "/var/lib/clickhouse",
		images: []string{"clickhouse/clickhouse-server:24.8-alpine", "clickhouse/clickhouse-server:25.8-alpine"},
		env:    map[string]string{"CLICKHOUSE_DB": "kuso", "CLICKHOUSE_USER": "default", "CLICKHOUSE_PASSWORD": "pw", "CLICKHOUSE_DEFAULT_ACCESS_MANAGEMENT": "1"},
		conn:   map[string]string{"CLICKHOUSE_HOST": "HOST", "CLICKHOUSE_USER": "default", "CLICKHOUSE_PASSWORD": "pw", "CLICKHOUSE_DATABASE": "kuso"},
	},
	{
		kind: "nats", uid: "1000", mount: "/data",
		images: []string{"nats:2.10-alpine", "nats:2.12-alpine"},
		conn:   map[string]string{"NATS_HOST": "HOST", "NATS_TOKEN": "tok"},
		args:   func(string) []string { return []string{"-js", "-sd", "/data", "--auth", "tok"} },
	},
	{
		kind: "meilisearch", uid: "1000", mount: "/data",
		images: []string{"getmeili/meilisearch:v1.10", "getmeili/meilisearch:v1.56"},
		env: map[string]string{"MEILI_MASTER_KEY": "masterkeymasterkey", "MEILI_ENV": "production", "MEILI_DB_PATH": "/data/meili",
			"MEILI_DUMP_DIR": "/data/dumps", "MEILI_SNAPSHOT_DIR": "/data/snapshots", "MEILI_NO_ANALYTICS": "true"},
		conn: map[string]string{"MEILI_HOST": "HOST", "MEILI_MASTER_KEY": "masterkeymasterkey"},
	},
	{
		kind: "rabbitmq", uid: "999", mount: "/var/lib/rabbitmq",
		images: []string{"rabbitmq:3-management-alpine", "rabbitmq:4-management-alpine"},
		env:    map[string]string{"RABBITMQ_DEFAULT_USER": "kuso", "RABBITMQ_DEFAULT_PASS": "pw"},
		conn:   map[string]string{"RABBITMQ_HOST": "HOST", "RABBITMQ_USER": "kuso", "RABBITMQ_PASSWORD": "pw"},
	},
	{
		kind: "redpanda", uid: "101", mount: "/var/lib/redpanda/data",
		images: []string{"docker.redpanda.com/redpandadata/redpanda:v24.1.1", "docker.redpanda.com/redpandadata/redpanda:v26.2.6"},
		conn:   map[string]string{"KAFKA_HOST": "HOST", "REDPANDA_SCHEMA_REGISTRY_URL": "http://HOST:8081"},
		args: func(host string) []string {
			return []string{"redpanda", "start", "--kafka-addr internal://0.0.0.0:9092", "--advertise-kafka-addr internal://" + host + ":9092",
				"--pandaproxy-addr internal://0.0.0.0:8082", "--advertise-pandaproxy-addr internal://" + host + ":8082",
				"--schema-registry-addr internal://0.0.0.0:8081", "--rpc-addr 0.0.0.0:33145", "--advertise-rpc-addr " + host + ":33145",
				"--mode dev-container", "--smp 1", "--memory 819M", "--default-log-level=warn", "--set auto_create_topics_enabled=true"}
		},
	},
}

// Each kind's backup CronJob and restore script, as the chart and the server
// render them, against the real server: seed, back up, damage, restore,
// compare. The seeds and what they compare are in testdata/engines.
func TestEngineBackupRestore_Docker(t *testing.T) {
	t.Parallel()
	for _, tc := range engineCases {
		for _, image := range tc.images {
			t.Run(tc.kind+"/"+image[strings.LastIndex(image, ":")+1:], func(t *testing.T) {
				t.Parallel()
				testEngineRoundTrip(t, tc, image)
			})
		}
	}
}

func testEngineRoundTrip(t *testing.T, tc engineCase, image string) {
	docker := requireDocker(t)
	backupImage := testsh.BackupImage(t, docker)
	ensureImage(t, docker, image)
	id := fmt.Sprintf("kuso-%srt-%d", tc.kind, rand.Int64())
	run := func(args ...string) (string, error) {
		out, err := exec.Command(docker, args...).CombinedOutput()
		return string(out), err
	}
	must := func(args ...string) string {
		t.Helper()
		out, err := run(args...)
		if err != nil {
			t.Fatalf("docker %s: %v\n%s", args[0], err, out)
		}
		return strings.TrimSpace(out)
	}
	must("network", "create", id)
	t.Cleanup(func() {
		if t.Failed() {
			logs, _ := run("logs", "--tail", "30", id)
			t.Logf("server log:\n%s", logs)
		}
		_, _ = run("rm", "-fv", id, id+"-box")
		_, _ = run("volume", "rm", "-f", id+"-data", id+"-store")
		_, _ = run("network", "rm", id)
	})
	must("run", "--rm", "-u", "0", "-v", id+"-data:/data", "-v", id+"-store:/store", "--entrypoint", "sh", backupImage, "-c",
		"chown "+tc.uid+":"+tc.uid+" /data; chmod 777 /store")
	server := []string{"run", "-d", "--name", id, "--network", id, "-u", tc.uid, "-v", id + "-data:" + tc.mount}
	for k, v := range tc.env {
		server = append(server, "-e", k+"="+v)
	}
	server = append(server, image)
	if tc.args != nil {
		server = append(server, tc.args(id)...)
	}
	must(server...)

	files, err := filepath.Abs("testdata/engines")
	if err != nil {
		t.Fatal(err)
	}
	engines, err := filepath.Abs("../../../operator/helm-charts/kusoaddon/files")
	if err != nil {
		t.Fatal(err)
	}
	// One container stands in for every backup and restore pod.
	box := []string{"run", "-d", "--name", id + "-box", "--network", id, "-m", "512m", "-v", id + "-store:/store",
		"-v", files + ":/fixture:ro", "-v", engines + ":/engine:ro", "-e", "PYTHONDONTWRITEBYTECODE=1"}
	for k, v := range tc.conn {
		box = append(box, "-e", k+"="+strings.ReplaceAll(v, "HOST", id))
	}
	if tc.kind == "meilisearch" {
		box = append(box, "-v", id+"-data:/data")
	}
	must(append(box, "-u", "0", "--entrypoint", "sleep", backupImage, "3600")...)
	fixture := func(args ...string) string {
		t.Helper()
		return must(append([]string{"exec", id + "-box", "python3", "/fixture/" + tc.kind + "_fixture.py"}, args...)...)
	}
	ready := func() {
		t.Helper()
		wait := `import os, socket, sys, time
port, path = {"clickhouse": (8123, "/ping"), "nats": (4222, None), "meilisearch": (7700, "/health"), "rabbitmq": (15672, "/"), "redpanda": (9092, None)}[sys.argv[1]]
import http.client
for _ in range(120):
    try:
        if path:
            c = http.client.HTTPConnection(sys.argv[2], port, timeout=5); c.request("GET", path)
            if c.getresponse().status == 200: break
        else:
            socket.create_connection((sys.argv[2], port), timeout=5); break
    except OSError: pass
    time.sleep(1)
else: sys.exit("never came up")`
		must("exec", id+"-box", "python3", "-c", wait, tc.kind, id)
	}
	ready()
	fixture("seed")
	before := fixture("show")

	const key = "abcdefghijklmnopqrstuvwxyz0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZab"
	script := func(user, sh string, extra ...string) (string, error) {
		must("exec", id+"-box", "sh", "-c", "find /tmp -mindepth 1 -delete")
		args := []string{"exec", "-u", user, "-e", "BUCKET=backups", "-e", "S3_ENDPOINT=http://unused", "-e", "PROJECT=alpha", "-e", "ADDON=alpha-x",
			"-e", "RETENTION_DAYS=0", "-e", "BACKUP_ENCRYPTION_KEY=" + key}
		return run(append(append(args, extra...), id+"-box", "sh", "-c", fakeS3Shell+sh)...)
	}
	engineEnv := []string{"-e", "ENGINE_HOST=" + id, "-e", "ENGINE_PORT=" + map[string]string{
		"clickhouse": "8123", "nats": "4222", "meilisearch": "7700", "rabbitmq": "15672", "redpanda": "9092"}[tc.kind]}
	out, err := script(tc.uid, renderedCronJobScript(t, tc.kind), engineEnv...)
	if err != nil {
		t.Fatalf("backup: %v\n%s", err, out)
	}
	t.Logf("backup:\n%s", grepLines(out, "==>", "WARNING: "))
	p, ok := backup.NewDefaultRegistry().For(tc.kind)
	if !ok {
		t.Fatal("no producer")
	}
	dumpKey, err := script("0", `cd /store/backups && ls alpha/alpha-x/*.`+p.ArtifactExt())
	if err != nil {
		t.Fatalf("no artifact: %s", dumpKey)
	}
	dumpKey = strings.TrimSpace(dumpKey)
	if head, _ := script("0", "head -c 8 /store/backups/"+dumpKey); !strings.Contains(head, "Salted__") {
		t.Errorf("the artifact is not encrypted: %q", head)
	}
	manifest, _ := script("0", "cat /store/backups/"+dumpKey+".manifest.json")
	var m struct {
		AddonKind string `json:"addonKind"`
		Artifacts []struct {
			Key         string `json:"key"`
			PayloadKind string `json:"payloadKind"`
			MAC         string `json:"mac"`
		} `json:"artifacts"`
	}
	if err := json.Unmarshal([]byte(manifest), &m); err != nil || m.AddonKind != tc.kind || len(m.Artifacts) != 1 ||
		m.Artifacts[0].Key != dumpKey || m.Artifacts[0].PayloadKind != p.PayloadKind() || m.Artifacts[0].MAC == "" {
		t.Fatalf("manifest %q: %v", manifest, err)
	}

	fixture("damage")
	restore := func(extra ...string) (string, error) {
		return script("1001", p.RestoreScript(), append([]string{"-e", "KEY=" + dumpKey}, extra...)...)
	}
	// Someone who can write the bucket but lacks the key can't get a backup
	// restored, nor does the attempt cost any data.
	if out, err := script("0", `cd /store/backups/`+filepath.Dir(dumpKey)+` && cp `+filepath.Base(dumpKey)+`.manifest.json /store/kept && sed -i 's/"mac":"[^"]*"/"mac":""/' `+filepath.Base(dumpKey)+`.manifest.json`); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if out, err := restore(); err == nil || !strings.Contains(out, "not signed with this addon's key") {
		t.Fatalf("an unsigned backup: err=%v\n%s", err, out)
	}
	if out, err := script("0", "cat /store/kept > /store/backups/"+dumpKey+".manifest.json"); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if fixture("newer") != "newer" {
		t.Fatal("the refused restore touched the data")
	}

	for i, when := range []string{"a restore", "a second restore"} {
		out, err := restore()
		if err != nil {
			t.Fatalf("%s: %v\n%s", when, err, out)
		}
		if i == 0 {
			t.Logf("restore:\n%s", grepLines(out, "==>"))
		}
		if after := fixture("show"); after != before {
			t.Fatalf("after %s:\n%s\nwant:\n%s", when, after, before)
		}
	}
	if fixture("newer") != "newer" {
		t.Error("the restore dropped what the backup doesn't hold")
	}
	// A NATS stream in memory doesn't outlive the server.
	before = fixture("show", "durable")
	must("kill", "-s", "KILL", id)
	must("start", id)
	ready()
	if tc.kind == "nats" || tc.kind == "redpanda" {
		time.Sleep(3 * time.Second)
	}
	if after := fixture("show", "durable"); after != before {
		t.Fatalf("after a crash:\n%s\nwant:\n%s", after, before)
	}

	if tc.kind == "clickhouse" {
		// Into an addon whose database has another name.
		out, err := restore("-e", "CLICKHOUSE_DATABASE=other", "-e", "RESTORE_STRIP_OWNERSHIP=1")
		if err != nil || !strings.Contains(out, "users, roles and policies stay behind") {
			t.Fatalf("into another database: %v\n%s", err, out)
		}
		if got := fixture("show", "durable", "other"); !strings.HasPrefix(before, strings.TrimSuffix(got, "]")) {
			t.Fatalf("into another database:\n%s\nwant the start of:\n%s", got, before)
		}
	}
	if tc.kind == "rabbitmq" {
		fixture("clash")
		if out, err := restore(); err == nil || !strings.Contains(out, "already there with other properties: queue 'b'") {
			t.Fatalf("a queue with other properties: %v\n%s", err, out)
		}
	}
}

func grepLines(s string, prefixes ...string) string {
	var out []string
	for _, l := range strings.Split(s, "\n") {
		for _, p := range prefixes {
			if strings.HasPrefix(l, p) {
				out = append(out, l)
				break
			}
		}
	}
	return strings.Join(out, "\n")
}
