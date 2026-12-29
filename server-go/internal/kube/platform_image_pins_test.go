package kube

import (
	"kuso/server/internal/testsh"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// Platform Jobs run with the control-plane DSN, a MinIO root key or an
// app's env, so their images are pinned. This runs release.sh's own pin
// step on copies of the files with a stub registry: a pin whose line the
// step can no longer find, or that it does not commit, goes stale.
func TestPlatformJobImagePinsRefresh(t *testing.T) {
	t.Parallel()
	testsh.SkipUnderRace(t)
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash not available")
	}
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not available")
	}
	root := filepath.Join("..", "..", "..")
	src, err := os.ReadFile(filepath.Join(root, "hack", "release.sh"))
	if err != nil {
		t.Fatal(err)
	}
	release := string(src)
	from, to := strings.Index(release, "JOB_IMAGE_PINS=("), strings.Index(release, "# ---- 2a'. pin the incident-agent")
	if from < 0 || to < from {
		t.Fatal("release.sh has no platform Job image pin step")
	}
	step := release[from:to]

	pins := map[string][]string{
		"server-go/internal/pkgupdates/apply.go":               {"busybox:1.38"},
		"server-go/internal/deps/job.go":                       {"ghcr.io/renovatebot/renovate:"},
		"server-go/internal/http/handlers/backup.go":           {"postgres:16-alpine"},
		"server-go/internal/registryauth/probe.go":             {"busybox:1.38"},
		"server-go/internal/releaserun/releaserun.go":          {"busybox:1.38"},
		"server-go/internal/addons/s3_rotate.go":               {"pgsty/mc:RELEASE"},
		"deploy/postgres-backup.yaml":                          {"ghcr.io/sislelabs/kuso-backup:", "amazon/aws-cli:"},
		"operator/helm-charts/kusocron/templates/cronjob.yaml": {"busybox:1.38", "curlimages/curl:"},
		"operator/helm-charts/kusoaddon/templates/s3.yaml":     {"pgsty/mc:RELEASE"},
	}
	dir := t.TempDir()
	for path, images := range pins {
		body, err := os.ReadFile(filepath.Join(root, path))
		if err != nil {
			t.Fatal(err)
		}
		for _, image := range images {
			if !regexp.MustCompile(regexp.QuoteMeta(image) + `[^@"\s]*@sha256:[0-9a-f]{64}`).Match(body) {
				t.Errorf("%s runs %s by tag", path, image)
			}
		}
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, path)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, path), body, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	fresh := "sha256:" + strings.Repeat("d", 64)
	cmd := exec.Command(bash, "-c", `set -euo pipefail
DRY_RUN=0; log() { :; }; dry() { :; }; fail() { echo "FAIL $*" >&2; exit 1; }
docker() { echo '{"digest":"`+fresh+`"}'; }
`+step+`
printf '%s\n' "${JOB_IMAGE_PINS[@]% *}" "${JOB_IMAGE_YAML[@]}"`)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("pin step: %v\n%s", err, out)
	}
	for path, images := range pins {
		body, _ := os.ReadFile(filepath.Join(dir, path))
		if got := strings.Count(string(body), fresh); got != len(images) {
			t.Errorf("%s: %d refreshed pins, want %d", path, got, len(images))
		}
		if !strings.Contains(string(out), path+"\n") {
			t.Errorf("release.sh does not handle %s", path)
		}
	}
	for _, list := range []string{`"${JOB_IMAGE_PINS[@]% *}"`, `"${JOB_IMAGE_YAML[@]}"`} {
		if !strings.Contains(release[strings.Index(release, "COMMIT_FILES=("):], list) {
			t.Errorf("release.sh does not commit %s", list)
		}
	}
}
