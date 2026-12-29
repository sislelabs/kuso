package kube

import (
	"encoding/json"
	"fmt"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"kuso/server/internal/backup"
)

const (
	minioImage = "pgsty/minio:RELEASE.2026-08-04T00-00-00Z"
	mcImage    = "pgsty/mc:RELEASE.2026-10-26T00-00-00Z"
)

// The s3 snapshot backup and restore, run in the real image against two real
// MinIOs (addon + backup store): a second run stores only what changed, both
// snapshots restore to what the bucket was, also after retention has taken
// the first one away, and a snapshot from before the index still restores.
func TestS3Snapshot_Docker(t *testing.T) {
	t.Parallel()
	docker := requireBackupImage(t)
	ensureImage(t, docker, minioImage)
	id := fmt.Sprintf("kuso-s3rt-%d", time.Now().UnixNano())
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
		return out
	}
	must("network", "create", id)
	t.Cleanup(func() {
		_, _ = run("rm", "-fv", id+"-addon", id+"-store", id+"-box")
		_, _ = run("network", "rm", id)
	})
	for _, c := range []string{"addon", "store"} {
		must("run", "-d", "--name", id+"-"+c, "--network", id, "-e", "MINIO_ROOT_USER=rootuser"+c, "-e", "MINIO_ROOT_PASSWORD=rootpassword"+c, minioImage, "server", "/data")
	}
	files, err := filepath.Abs("testdata/engines")
	if err != nil {
		t.Fatal(err)
	}
	engines, err := filepath.Abs("../../../operator/helm-charts/kusoaddon/files")
	if err != nil {
		t.Fatal(err)
	}
	must("run", "-d", "--name", id+"-box", "--network", id, "-m", "512m", "-v", files+":/fixture:ro", "-v", engines+":/engine:ro",
		"-e", "PYTHONDONTWRITEBYTECODE=1", "-e", "BUCKET=backups", "-e", "S3_ENDPOINT=http://"+id+"-store:9000",
		"-e", "AWS_ACCESS_KEY_ID=rootuserstore", "-e", "AWS_SECRET_ACCESS_KEY=rootpasswordstore", "-e", "AWS_DEFAULT_REGION=us-east-1",
		"-e", "PROJECT=alpha", "-e", "ADDON=alpha-files", "--entrypoint", "sleep", backupImage, "3600")

	const key = "abcdefghijklmnopqrstuvwxyz0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZab"
	src := []string{"SRC_BUCKET=files", "SRC_ENDPOINT=http://" + id + "-addon:9000", "SRC_ACCESS_KEY=rootuseraddon", "SRC_SECRET_KEY=rootpasswordaddon"}
	in := func(env []string, cmd ...string) (string, error) {
		args := []string{"exec"}
		for _, e := range env {
			args = append(args, "-e", e)
		}
		return run(append(append(args, id+"-box"), cmd...)...)
	}
	fixture := func(args ...string) string {
		t.Helper()
		out, err := in(src, append([]string{"python3", "/fixture/s3_fixture.py"}, args...)...)
		if err != nil {
			t.Fatalf("%v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(out)
	}
	const root = "alpha/alpha-files/"
	stored := func(prefix string) []string {
		t.Helper()
		var names []string
		if err := json.Unmarshal([]byte(fixture("stored", root+prefix)), &names); err != nil {
			t.Fatal(err)
		}
		return names
	}
	backupRun := func(stamp string, extra ...string) string {
		t.Helper()
		out, err := in(append(append(slices.Clone(src), "BACKUP_ENCRYPTION_KEY="+key), extra...), "python3", "/engine/s3-snapshot.py", "backup", stamp)
		if err != nil {
			t.Fatalf("backup: %v\n%s", err, out)
		}
		return out
	}
	restore := func(snap, tgt string, env ...string) (string, error) {
		return in(append([]string{"KEY=" + root + snap + "/", "TGT_BUCKET=" + tgt, "TGT_ENDPOINT=http://" + id + "-addon:9000",
			"TGT_ACCESS_KEY=rootuseraddon", "TGT_SECRET_KEY=rootpasswordaddon"}, env...), "sh", "-c", backup.S3SnapshotRestoreScript)
	}
	mustRestore := func(snap, tgt string, env ...string) {
		t.Helper()
		if out, err := restore(snap, tgt, append(env, "BACKUP_ENCRYPTION_KEY="+key)...); err != nil {
			t.Fatalf("restore %s: %v\n%s", snap, err, out)
		}
	}

	fixture("seed")
	first := fixture("show", "files")
	if !strings.Contains(first, "image/png") || !strings.Contains(first, "bob") || !strings.Contains(first, "gzip") {
		t.Fatalf("seeded headers: %.400s", first)
	}

	// The CronJob's own script once, then the snapshot script with stamps of
	// the test's choosing.
	out, err := in(append(slices.Clone(src), "RETENTION_DAYS=0", "BACKUP_ENCRYPTION_KEY="+key, "JOB_NAME=x-backup-29000000"), "sh", "-c", renderedCronJobScript(t, "s3"))
	if err != nil {
		t.Fatalf("CronJob script: %v\n%s", err, out)
	}
	const s1 = ".snap-20250219T212000Z" // the Job's name in minutes
	if got := stored(s1 + "/"); len(got) != 1113+2 || !slices.Contains(got, "docs/invoice.pdf.bin") {
		t.Fatalf("first snapshot stored %d names\n%s", len(got), out)
	}
	if body := fixture("cat", root+s1+"/docs/invoice.pdf.bin"); strings.Contains(body, "TOP-SECRET-INVOICE") {
		t.Fatal("encrypted snapshot holds plaintext")
	}
	if man := fixture("cat", root+s1+"/.kuso-snapshot.manifest.json"); !strings.Contains(man, `"cipher"`) || strings.Contains(man, `"encryption"`) {
		t.Fatalf("manifest: %s", man)
	}

	fixture("put", "files", "docs/invoice.pdf", "changed")
	fixture("put", "files", "made later", "new")
	fixture("delete", "files", "same/name")
	second := fixture("show", "files")
	const s2 = ".snap-20250221T030000Z"
	out = backupRun(strings.TrimPrefix(s2, ".snap-"))
	got := stored(s2 + "/")
	var man struct {
		Bytes int64 `json:"bytes"`
	}
	if err := json.Unmarshal([]byte(fixture("cat", root+s2+"/.kuso-snapshot.manifest.json")), &man); err != nil || man.Bytes < 12<<20 {
		t.Errorf("the manifest says %d bytes, want the whole bucket's: %v", man.Bytes, err)
	}
	slices.Sort(got)
	if want := []string{".kuso-snapshot.index", ".kuso-snapshot.manifest.json", "docs/invoice.pdf.bin", "made later.bin"}; !slices.Equal(got, want) {
		t.Fatalf("second snapshot stored %q, want %q\n%s", got, want, out)
	}
	if got := stored(s2 + ".bucket-extra/"); len(got) != 2 {
		t.Errorf("an unchanged bucket stored %q", got)
	}

	if out, err := restore(s2, "nokey"); err == nil || !strings.Contains(out, "nothing was touched") {
		t.Fatalf("restore without the key: %v\n%s", err, out)
	}
	mustRestore(s1, "restored1")
	mustRestore(s2, "restored2")
	check := func(bucket, want string) {
		t.Helper()
		if got := fixture("show", bucket); got != want {
			t.Fatalf("%s differs from what was backed up:\n%.3000s\nwant:\n%.3000s", bucket, got, want)
		}
	}
	check("restored1", first)
	check("restored2", second)
	fixture("delete", "extra", "e.txt")
	mustRestore(s2+".bucket-extra", "files")
	if got := fixture("show", "extra"); !strings.Contains(got, "e.txt") {
		t.Errorf("extra bucket after the restore: %s", got)
	}

	// Retention: three newer snapshots, so the first two expire. What the
	// later ones still use stays, the rest goes.
	fixture("delete", "files", "many/7")
	third := fixture("show", "files")
	backupRun("20250222T030000Z")
	backupRun("20250223T030000Z")
	out = backupRun("20250224T030000Z", "RETENTION_DAYS=5")
	left := stored(s1 + "/")
	if len(left) != 1111 || !slices.Contains(left, ".kuso-snapshot.expired") || slices.Contains(left, "many/7.bin") ||
		slices.Contains(left, "docs/invoice.pdf.bin") || slices.Contains(left, "same/name.bin") || !slices.Contains(left, "same/name.bin.bin") || !slices.Contains(left, "line\nbreak.bin") {
		t.Fatalf("%d names of the first snapshot left\n%s", len(left), out)
	}
	if got := stored(s1 + ".bucket-extra/"); !slices.Equal(got, []string{".kuso-snapshot.expired", "e.txt.bin"}) && !slices.Equal(got, []string{}) {
		t.Errorf("extra bucket of the first snapshot: %q", got)
	}
	if out, err := restore(s1, "gone", "BACKUP_ENCRYPTION_KEY="+key); err == nil || !strings.Contains(out, "past its retention") {
		t.Fatalf("restoring an expired snapshot: %v\n%s", err, out)
	}
	mustRestore(".snap-20250222T030000Z", "restored3")
	check("restored3", third)

	// A stored object that something else removed is noticed before anything
	// is touched, and the next run copies the object again.
	fixture("lose", root+s1+"/large.bin")
	if out, err := restore(".snap-20250224T030000Z", "partial", "BACKUP_ENCRYPTION_KEY="+key); err == nil || !strings.Contains(out, "1 of the snapshot's") {
		t.Fatalf("restoring with an object missing: %v\n%s", err, out)
	}
	backupRun("20250225T030000Z")
	mustRestore(".snap-20250225T030000Z", "restored4")
	check("restored4", third)

	// A snapshot as kuso took them before the index: a full copy.
	if out, err := in(append(slices.Clone(src), "K="+key), "sh", "-ec", `
export RCLONE_CONFIG_SRC_TYPE=s3 RCLONE_CONFIG_SRC_PROVIDER=Other RCLONE_CONFIG_SRC_ENDPOINT="$SRC_ENDPOINT" RCLONE_CONFIG_SRC_ACCESS_KEY_ID="$SRC_ACCESS_KEY" RCLONE_CONFIG_SRC_SECRET_ACCESS_KEY="$SRC_SECRET_KEY"
export RCLONE_CONFIG_DST_TYPE=s3 RCLONE_CONFIG_DST_PROVIDER=Other RCLONE_CONFIG_DST_ENDPOINT="$S3_ENDPOINT" RCLONE_CONFIG_DST_ACCESS_KEY_ID="$AWS_ACCESS_KEY_ID" RCLONE_CONFIG_DST_SECRET_ACCESS_KEY="$AWS_SECRET_ACCESS_KEY"
export RCLONE_CONFIG_SRC_ENCODING=Raw RCLONE_CONFIG_DST_ENCODING=Raw
export RCLONE_CONFIG_ENC_TYPE=crypt RCLONE_CONFIG_ENC_REMOTE=dst:backups/alpha/alpha-files RCLONE_CONFIG_ENC_FILENAME_ENCRYPTION=off RCLONE_CONFIG_ENC_DIRECTORY_NAME_ENCRYPTION=false
RCLONE_CONFIG_ENC_PASSWORD=$(rclone obscure "$K"); export RCLONE_CONFIG_ENC_PASSWORD
rclone copy src:files enc:20250101T030000Z/ --metadata --transfers 16 --s3-no-check-bucket
echo '{"payloadKind":"s3-snapshot","encryption":{"alg":"rclone-crypt","keyId":"x"}}' | rclone rcat dst:backups/alpha/alpha-files/20250101T030000Z/.kuso-snapshot.manifest.json --s3-no-check-bucket`); err != nil {
		t.Fatalf("old snapshot: %v\n%s", err, out)
	}
	mustRestore("20250101T030000Z", "restored-old")
	check("restored-old", third)
	backupRun("20250226T030000Z", "RETENTION_DAYS=5")
	if got := stored("20250101T030000Z/"); len(got) != 0 {
		t.Errorf("the expired old snapshot left %d objects", len(got))
	}
	mustRestore(".snap-20250226T030000Z", "restored5")
	check("restored5", third)
}
