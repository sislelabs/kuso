package backup

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"kuso/server/internal/testsh"
)

const volumeTestMinio = "pgsty/minio:RELEASE.2026-08-04T00-00-00Z"

// volumeRig is a MinIO, a source and a target volume, and the real image run
// with the capabilities the Jobs get.
type volumeRig struct {
	t              *testing.T
	docker, id     string
	image          string
	key            string
	prefix, volume string
}

func (r *volumeRig) run(args ...string) (string, error) {
	out, err := exec.Command(r.docker, args...).CombinedOutput()
	return string(out), err
}

func (r *volumeRig) must(args ...string) string {
	r.t.Helper()
	out, err := r.run(args...)
	if err != nil {
		r.t.Fatalf("docker %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return out
}

func newVolumeRig(t *testing.T) *volumeRig {
	t.Helper()
	if os.Getenv("KUSO_TEST_DOCKER") == "" {
		t.Skip("docker-backed test: set KUSO_TEST_DOCKER=1 (make test-docker) to run it")
	}
	docker, err := exec.LookPath("docker")
	if err != nil {
		t.Fatal("KUSO_TEST_DOCKER is set but docker is not on PATH")
	}
	r := &volumeRig{t: t, docker: docker, image: testsh.BackupImage(t, docker),
		id:     fmt.Sprintf("kuso-vol-%d", time.Now().UnixNano()),
		key:    "abcdefghijklmnopqrstuvwxyz0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZab",
		volume: "data", prefix: VolumePrefix("alpha", "alpha-web-production", "data")}
	t.Cleanup(func() {
		_, _ = r.run("rm", "-fv", r.id+"-s3")
		_, _ = r.run("volume", "rm", "-f", r.id+"-src", r.id+"-dst")
		_, _ = r.run("network", "rm", r.id)
	})
	r.must("network", "create", r.id)
	r.must("run", "-d", "--name", r.id+"-s3", "--network", r.id, "-e", "MINIO_ROOT_USER=rootuser", "-e", "MINIO_ROOT_PASSWORD=rootpassword", volumeTestMinio, "server", "/data")
	r.s3(`for i in $(seq 1 30); do aws s3 mb --endpoint-url "${S3_ENDPOINT}" s3://backups >/dev/null 2>&1 && exit 0; sleep 1; done; exit 1`)
	return r
}

func (r *volumeRig) env() []string {
	out := []string{}
	for _, e := range []string{
		"BUCKET=backups", "S3_ENDPOINT=http://" + r.id + "-s3:9000",
		"AWS_ACCESS_KEY_ID=rootuser", "AWS_SECRET_ACCESS_KEY=rootpassword", "AWS_DEFAULT_REGION=us-east-1",
		"PROJECT=alpha", "ENVIRONMENT=alpha-web-production", "VOLUME=" + r.volume, "PREFIX=" + r.prefix,
	} {
		out = append(out, "-e", e)
	}
	return out
}

// s3 runs a shell in the backup image against the bucket.
func (r *volumeRig) s3(sh string) string {
	r.t.Helper()
	args := append([]string{"run", "--rm", "--network", r.id}, r.env()...)
	return r.must(append(args, "--entrypoint", "sh", r.image, "-c", sh)...)
}

// root runs a shell with vol at /volume and full rights, to set up and
// inspect files.
func (r *volumeRig) root(vol, sh string) string {
	r.t.Helper()
	return r.must("run", "--rm", "-u", "0", "--cap-add", "ALL", "-v", r.id+"-"+vol+":/volume", "--entrypoint", "sh", r.image, "-c", sh)
}

func (r *volumeRig) job(script, mount string, caps []string, env ...string) (string, error) {
	args := append([]string{"run", "--rm", "-u", "0", "--security-opt", "no-new-privileges", "--cap-drop", "ALL", "--network", r.id, "-v", mount}, r.env()...)
	for _, c := range caps {
		args = append(args, "--cap-add", c)
	}
	for _, e := range append([]string{"BACKUP_ENCRYPTION_KEY=" + r.key}, env...) {
		args = append(args, "-e", e)
	}
	return r.run(append(args, "--entrypoint", "sh", r.image, "-c", script)...)
}

func capNames[T ~string](in []T) []string {
	out := make([]string, len(in))
	for i, c := range in {
		out[i] = string(c)
	}
	return out
}

func (r *volumeRig) backup(env ...string) (string, error) {
	return r.job(VolumeBackupScript, r.id+"-src:/volume:ro", capNames(VolumeBackupCapabilities), env...)
}

func (r *volumeRig) restore(vol, key string, env ...string) (string, error) {
	return r.job(VolumeRestoreScript, r.id+"-"+vol+":/volume", capNames(VolumeRestoreCapabilities), append([]string{"KEY=" + key}, env...)...)
}

// keys lists the archives under the volume's prefix, newest last.
func (r *volumeRig) keys() []string {
	r.t.Helper()
	var out []string
	for _, l := range strings.Split(r.s3(`aws s3 ls --endpoint-url "${S3_ENDPOINT}" "s3://backups/${PREFIX}" || true`), "\n") {
		if f := strings.Fields(l); len(f) == 4 && strings.HasSuffix(f[3], ".tar.gz") {
			out = append(out, r.prefix+f[3])
		}
	}
	return out
}

// volumeTreeShell describes every entry: path, type, owner, mode, mtime, link
// target and content hash.
const volumeTreeShell = `cd /volume && find . -mindepth 1 ! -name 'new*' | sort | while IFS= read -r f; do
  printf '%s|%s' "$f" "$(stat -c '%F|%u:%g|%a|%Y' "$f")"
  if [ -L "$f" ]; then printf '|-> %s' "$(readlink "$f")"; elif [ -f "$f" ]; then printf '|%s|%s' "$(stat -c %s "$f")" "$(sha256sum < "$f")"; fi
  echo; done`

const volumeFillShell = `set -e
cd /volume
chown 999:998 . && chmod 2775 .
mkdir -p repo/objects private
printf 'ledger\n' > repo/ledger.db && chown 1000:1001 repo/ledger.db && chmod 0640 repo/ledger.db
printf 'secret\n' > private/key && chown 70:70 private private/key && chmod 0700 private && chmod 0400 private/key
printf '#!/bin/sh\n' > run.sh && chown 1000:1000 run.sh && chmod 4755 run.sh
mkdir shared && chown 1000:4242 shared && chmod 2770 shared
ln -s /etc/passwd absolute-link
ln -s ../../outside relative-link
ln repo/ledger.db hardlink.db
printf 'x' > 'name with spaces и кирилица'
printf 'z' > '-rf'
printf 'y' > "$(printf 'new\nline')"
mkfifo pipe && chown 5:6 pipe
truncate -s 2G sparse.img && printf 'tail' | dd of=sparse.img bs=1 seek=2147483640 conv=notrunc 2>/dev/null
dd if=/dev/urandom of=big.bin bs=1M count=64 2>/dev/null
mkdir lost+found && printf 'fsck' > lost+found/x
touch -d '2020-01-02 03:04:05' repo/ledger.db
touch -d '2019-01-02 03:04:05' repo
`

// A service volume survives the round trip exactly: owners, modes, setuid and
// setgid bits, links, times, sparse holes and contents, through an encrypted
// archive, into an empty volume and over a populated one.
func TestVolumeBackup_RoundTrip_Docker(t *testing.T) {
	t.Parallel()
	r := newVolumeRig(t)
	r.root("src", volumeFillShell)
	want := r.root("src", volumeTreeShell)

	out, err := r.backup()
	if err != nil {
		t.Fatalf("backup: %v\n%s", err, out)
	}
	if !strings.Contains(out, "consistency=stable") {
		t.Errorf("an idle volume must copy as stable:\n%s", out)
	}
	keys := r.keys()
	if len(keys) != 1 {
		t.Fatalf("keys = %v", keys)
	}
	if head := r.s3(`aws s3 cp --endpoint-url "${S3_ENDPOINT}" "s3://backups/` + keys[0] + `" - 2>/dev/null | head -c 8`); head != "Salted__" {
		t.Errorf("archive is not encrypted: %q", head)
	}
	manifest := r.s3(`aws s3 cp --endpoint-url "${S3_ENDPOINT}" "s3://backups/` + keys[0] + `.manifest.json" -`)
	for _, f := range []string{`"addonKind":"volume"`, `"volume":"data"`, `"consistency":"stable"`, `"stopped":false`, `"mac":"`} {
		if !strings.Contains(manifest, f) {
			t.Errorf("manifest lacks %s: %s", f, manifest)
		}
	}

	// lost+found belongs to the filesystem, not to the data.
	dropLost := func(s string) string {
		var keep []string
		for _, l := range strings.Split(s, "\n") {
			if !strings.HasPrefix(l, "./lost+found") {
				keep = append(keep, l)
			}
		}
		return strings.Join(keep, "\n")
	}
	check := func(label string) {
		t.Helper()
		if got := r.root("dst", volumeTreeShell); dropLost(got) != dropLost(want) {
			t.Errorf("%s: tree differs\n--- want\n%s\n--- got\n%s", label, dropLost(want), dropLost(got))
		}
		f := strings.Fields(r.root("dst", `stat -c '%u:%g %a' /volume; stat -c %h /volume/hardlink.db; du -k /volume/sparse.img | cut -f1; ls -A /volume | grep -c kuso-restore || true; cat "/volume/$(printf 'new\nline')"`))
		if len(f) != 6 || f[5] != "y" || f[0] != "999:998" || f[1] != "2775" || f[2] != "2" || f[4] != "0" {
			t.Errorf("%s: root, hard link count, staging, newline name = %v", label, f)
		} else if len(f[3]) > 4 {
			t.Errorf("%s: the sparse file uses %s KB on disk", label, f[3])
		}
	}
	if out, err := r.restore("dst", keys[0]); err != nil {
		t.Fatalf("restore into an empty volume: %v\n%s", err, out)
	}
	check("new volume")

	r.root("dst", `cd /volume; echo changed > repo/ledger.db; rm -f big.bin; mkdir -p extra/deep; echo x > extra/deep/file; ln -s /etc escape`)
	if out, err := r.restore("dst", keys[0]); err != nil {
		t.Fatalf("restore in place: %v\n%s", err, out)
	}
	check("in place")
}

// A restore that can't be trusted leaves the volume as it was.
func TestVolumeRestore_RefusesAndLeavesVolume_Docker(t *testing.T) {
	t.Parallel()
	r := newVolumeRig(t)
	r.root("src", `printf good > /volume/file`)
	if out, err := r.backup(); err != nil {
		t.Fatalf("backup: %v\n%s", err, out)
	}
	key := r.keys()[0]
	r.root("dst", `printf current > /volume/file`)
	cp := func(sh string) { r.s3(`set -e; e="--endpoint-url ${S3_ENDPOINT}"; ` + sh) }
	obj := "s3://backups/" + key
	cp(`aws s3 cp $e ` + obj + ` s3://backups/safe >/dev/null; aws s3 cp $e ` + obj + `.manifest.json s3://backups/safe.m >/dev/null`)
	reset := `aws s3 cp $e s3://backups/safe ` + obj + ` >/dev/null; aws s3 cp $e s3://backups/safe.m ` + obj + `.manifest.json >/dev/null`
	other := VolumePrefix("alpha", "alpha-web-production", "other") + "20260101T000000Z.tar.gz"

	for name, c := range map[string]struct{ tamper, key, want string }{
		"damaged archive":       {`aws s3 cp $e ` + obj + ` /tmp/a >/dev/null; printf 'XXXX' | dd of=/tmp/a bs=1 seek=40 conv=notrunc 2>/dev/null; aws s3 cp $e /tmp/a ` + obj + ` >/dev/null`, key, "checksum mismatch"},
		"truncated archive":     {`aws s3 cp $e ` + obj + ` /tmp/a >/dev/null; head -c 32 /tmp/a > /tmp/b; aws s3 cp $e /tmp/b ` + obj + ` >/dev/null`, key, "NOT touched"},
		"no manifest":           {`aws s3 rm $e ` + obj + `.manifest.json >/dev/null`, key, "no manifest"},
		"rewritten manifest":    {`aws s3 cp $e ` + obj + `.manifest.json /tmp/m >/dev/null; sed -i 's/"sha256":"[0-9a-f]*"/"sha256":"00"/' /tmp/m; aws s3 cp $e /tmp/m ` + obj + `.manifest.json >/dev/null`, key, "signature mismatch"},
		"another volume's dump": {`aws s3 cp $e ` + obj + ` s3://backups/` + other + ` >/dev/null; aws s3 cp $e ` + obj + `.manifest.json s3://backups/` + other + `.manifest.json >/dev/null`, other, "signature mismatch"},
	} {
		t.Run(name, func(t *testing.T) {
			cp(reset)
			cp(c.tamper)
			out, err := r.restore("dst", c.key)
			if err == nil || !strings.Contains(out, c.want) {
				t.Errorf("restore should refuse with %q: err=%v\n%s", c.want, err, out)
			}
			if got := r.root("dst", `cat /volume/file; echo; ls -A /volume`); got != "current\nfile\n" {
				t.Errorf("volume was touched: %q", got)
			}
		})
	}
}

// Even an archive signed with the right key can't write outside the volume,
// and can't redirect a write through a symlink.
func TestVolumeRestore_ArchiveEscapes_Docker(t *testing.T) {
	t.Parallel()
	r := newVolumeRig(t)
	key := r.prefix + "20260101T000000Z.tar.gz"
	seal := func(build string) {
		r.t.Helper()
		args := append([]string{"run", "--rm", "--network", r.id}, r.env()...)
		r.must(append(args, "-e", "BACKUP_ENCRYPTION_KEY="+r.key, "-e", "KEY="+key, "--entrypoint", "sh", r.image, "-c", `set -e
mkdir /tmp/w && cd /tmp/w
`+build+`
gzip -c /tmp/evil.tar > /tmp/evil.gz
SHA=$(sha256sum /tmp/evil.gz | awk '{print $1}')
openssl enc -aes-256-cbc -pbkdf2 -iter 100000 -md sha256 -salt -pass env:BACKUP_ENCRYPTION_KEY -in /tmp/evil.gz -out /tmp/evil.enc
MAC=$(printf 'kuso-volume-mac:%s:%s' "${KEY}" "${SHA}" | openssl dgst -sha256 -hmac "${BACKUP_ENCRYPTION_KEY}" | awk '{print $NF}')
printf '{"artifacts":[{"sha256":"%s","mac":"%s"}]}' "${SHA}" "${MAC}" > /tmp/m
aws s3 cp --endpoint-url "${S3_ENDPOINT}" /tmp/evil.enc "s3://backups/${KEY}" >/dev/null
aws s3 cp --endpoint-url "${S3_ENDPOINT}" /tmp/m "s3://backups/${KEY}.manifest.json" >/dev/null`)...)
	}
	for name, build := range map[string]string{
		"dot-dot member":    `printf evil > f; tar -cf /tmp/evil.tar -P --transform='s,^f$,../victim/file,' f`,
		"symlink then file": `ln -s /volume/victim link; tar -cf /tmp/evil.tar link; rm link; mkdir link; printf evil > link/file; tar -rf /tmp/evil.tar link/file`,
		"symlink to parent": `ln -s .. up; tar -cf /tmp/evil.tar up; rm up; mkdir -p up/victim; printf evil > up/victim/file; tar -rf /tmp/evil.tar up/victim/file`,
		"hard link outside": `printf evil > f; ln f g; tar -cf /tmp/evil.tar -P --transform='s,^f$,../victim/file,h' f g; tar -tf /tmp/evil.tar >/dev/null`,
	} {
		t.Run(name, func(t *testing.T) {
			r.root("dst", `rm -rf /volume/* /volume/.kuso-restore; mkdir -p /volume/victim; printf current > /volume/victim/file`)
			seal(build)
			out, err := r.restore("dst", key)
			if strings.Contains(out, "mismatch") {
				t.Fatalf("fixture is wrong, the archive must pass verification:\n%s", out)
			}
			got, _ := r.run("run", "--rm", "-u", "0", "-v", r.id+"-dst:/volume", "--entrypoint", "sh", r.image, "-c", `cat /volume/victim/file`)
			if err == nil || got != "current" {
				t.Errorf("escaping archive: err=%v, file outside staging = %q\n%s", err, got, out)
			}
		})
	}
}

// A file that changes while it is read is reported, not hidden, and a failed
// run leaves no object behind.
func TestVolumeBackup_ChangingAndFailing_Docker(t *testing.T) {
	t.Parallel()
	r := newVolumeRig(t)
	r.root("src", `dd if=/dev/urandom of=/volume/busy bs=1M count=8 2>/dev/null`)
	writer := r.id + "-writer"
	r.must("run", "-d", "--rm", "--name", writer, "-u", "0", "-v", r.id+"-src:/volume", "--entrypoint", "sh", r.image, "-c", `while :; do date >> /volume/busy; sleep 0.1; done`)
	t.Cleanup(func() { _, _ = r.run("rm", "-f", writer) })
	out, err := r.backup()
	if err != nil {
		t.Fatalf("backup of a busy volume: %v\n%s", err, out)
	}
	if !strings.Contains(out, "consistency=changed") || !strings.Contains(out, "attempt 3") {
		t.Errorf("a volume that keeps changing must be retried and marked changed:\n%s", out)
	}
	_, _ = r.run("rm", "-f", writer)

	// L-2: a restore interrupted mid-swap leaves part of its copy staged;
	// the volume beside it is no stable copy.
	r.root("src", `mkdir -p /volume/.kuso-restore && printf rest > /volume/.kuso-restore/not-moved-yet`)
	if out, err := r.backup(); err != nil || !strings.Contains(out, "consistency=changed") || !strings.Contains(out, "did not finish") {
		t.Errorf("a half-swapped volume must be marked changed: %v\n%s", err, out)
	}
	r.root("src", `rm -rf /volume/.kuso-restore`)

	before := len(r.keys())
	// Without DAC_OVERRIDE the unreadable file makes tar fail.
	r.root("src", `chmod 000 /volume/busy; chown 4242 /volume/busy`)
	if out, err := r.job(VolumeBackupScript, r.id+"-src:/volume:ro", nil); err == nil {
		t.Errorf("a file that can't be read must fail the backup:\n%s", out)
	}
	if got := len(r.keys()); got != before {
		t.Errorf("a failed run left an object behind: %d keys, had %d", got, before)
	}
	if out, err := r.backup("BACKUP_ENCRYPTION_KEY="); err == nil || !strings.Contains(out, "unencrypted") {
		t.Errorf("a backup without a key must refuse: %v\n%s", err, out)
	}
}

// Retention keeps the newest of each series and another env's objects.
func TestVolumeBackup_Prune_Docker(t *testing.T) {
	t.Parallel()
	r := newVolumeRig(t)
	r.root("src", `printf x > /volume/f`)
	r.s3(`set -e
for s in 20200101T000000Z 20200102T000000Z 20200103T000000Z 20200104T000000Z 20200105T000000Z; do
  for sfx in .tar.gz .tar.gz.manifest.json .manual.tar.gz; do printf x | aws s3 cp --endpoint-url "${S3_ENDPOINT}" - "s3://backups/${PREFIX}$s$sfx"; done
done`)
	if out, err := r.backup("RETENTION_DAYS=30", "OWNER_SINCE=20200103000000", "OWNER_UID=u1", "OWNER_PREFIX="+VolumeEnvPrefix("alpha", "alpha-web-production")); err != nil {
		t.Fatalf("backup: %v\n%s", err, out)
	}
	ls := r.s3(`aws s3 ls --endpoint-url "${S3_ENDPOINT}" "s3://backups/${PREFIX}"`)
	for name, want := range map[string]bool{
		" 20200101T000000Z.tar.gz":        true, // a predecessor's
		" 20200102T000000Z.tar.gz":        true,
		" 20200103T000000Z.tar.gz":        false,
		" 20200104T000000Z.tar.gz":        true, // with the new one, the newest three
		" 20200103T000000Z.manual.tar.gz": true,
		" 20200105T000000Z.manual.tar.gz": true,
	} {
		if got := strings.Contains(ls, name+"\n"); got != want {
			t.Errorf("%s kept=%v, want %v\n%s", name, got, want, ls)
		}
	}
}
