package addons

import (
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
	"time"
)

const s3ChartTemplate = "../../../operator/helm-charts/kusoaddon/templates/s3.yaml"

// The chart's init Job rewrites the policy on every addon upgrade, so a
// different one there would undo what a rotation granted.
func TestS3RWPolicy_MatchesChart(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile(s3ChartTemplate)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "'"+s3RWPolicy+"' > /tmp/rw.json") {
		t.Error("the chart's read-write policy differs from s3RWPolicy")
	}
}

// A rotated key must reach the buckets an app made besides S3_BUCKET, and
// must not reach MinIO's admin API or bucket policies.
func TestS3RotateScript_ExtraBuckets_Docker(t *testing.T) {
	t.Parallel()
	if os.Getenv("KUSO_TEST_DOCKER") != "1" {
		t.Skip("set KUSO_TEST_DOCKER=1")
	}
	b, err := os.ReadFile(s3ChartTemplate)
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`version \| default "(RELEASE[^"]+)"`).FindSubmatch(b)
	if m == nil {
		t.Fatal("no default MinIO version in the chart")
	}
	id := fmt.Sprintf("kuso-s3pol-%d", time.Now().UnixNano())
	docker := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("docker", args...).CombinedOutput()
		if err != nil {
			t.Fatalf("docker %s: %v\n%s", args[0], err, out)
		}
		return string(out)
	}
	docker("network", "create", id)
	t.Cleanup(func() {
		_ = exec.Command("docker", "rm", "-fv", id).Run()
		_ = exec.Command("docker", "network", "rm", id).Run()
	})
	docker("run", "-d", "--name", id, "--network", id, "-e", "MINIO_ROOT_USER=rootuser", "-e", "MINIO_ROOT_PASSWORD=rootpassword",
		"pgsty/minio:"+string(m[1]), "server", "/data")
	mc := func(sh string) string {
		t.Helper()
		return docker("run", "--rm", "--network", id, "-e", "HOME=/tmp", "-e", "MINIO_HOST="+id, "-e", "ROOT_USER=rootuser", "-e", "ROOT_PASSWORD=rootpassword",
			"-e", "BUCKET=files", "-e", "NEW_KEY=appkey", "-e", "NEW_SECRET=appsecret123", "-e", "RW_POLICY_JSON="+s3RWPolicy,
			"--entrypoint", "sh", s3AdminImage, "-c", sh)
	}
	mc(s3RotateScript + `
mc mb local/files local/photos >/dev/null
printf old | mc pipe local/photos/old.txt >/dev/null`)
	out := mc(`mc alias set app "http://${MINIO_HOST}:9000" "${NEW_KEY}" "${NEW_SECRET}" >/dev/null
try() { n=$1; shift; if "$@" >/dev/null 2>&1; then echo "$n=yes"; else echo "$n=no"; fi; }
printf new > /tmp/f
try list mc ls app/photos
try read mc cat app/photos/old.txt
try write mc cp /tmp/f app/photos/new.txt
try delete mc rm app/photos/new.txt
try create mc mb app/made-later
try writeCreated mc cp /tmp/f app/made-later/f
try main mc cp /tmp/f app/files/f
try publish mc anonymous set download app/files
try dropBucket mc rb --force app/photos
try admin mc admin user list app`)
	for _, want := range []string{"list=yes", "read=yes", "write=yes", "delete=yes", "create=yes", "writeCreated=yes", "main=yes",
		"publish=no", "dropBucket=no", "admin=no"} {
		if !strings.Contains(out, want+"\n") {
			t.Errorf("want %s in:\n%s", want, out)
		}
	}
}
