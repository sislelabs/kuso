package releaserun

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The wait-for-addons script exists as this package's Go const (the release
// Job's initContainer) and as a Helm define in the charts whose Jobs start
// against project addons: kusorun (`kuso run`) and kusocron. Helm can't read Go and the operator image
// can't read this repo at render time, so the copies are deliberate — and
// this test is what stops them drifting apart.
func TestWaitForAddonsScript_ChartMatchesGo(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	goScript := strings.TrimSpace(waitForAddonsScript)
	for _, chart := range []string{"kusorun", "kusocron"} {
		t.Run(chart, func(t *testing.T) {
			raw, err := os.ReadFile(filepath.Join(root, "operator", "helm-charts", chart, "templates", "_helpers.tpl"))
			if err != nil {
				t.Fatalf("read chart helpers: %v", err)
			}
			got := chartWaitScript(t, chart, raw)
			if got != goScript {
				t.Errorf("%s chart copy of wait-for-addons has drifted from the Go const.\n"+
					"Edit releaserun.waitForAddonsScript, then paste it into the chart define.\n--- go ---\n%s\n--- chart ---\n%s", chart, goScript, got)
			}
		})
	}
}

func chartWaitScript(t *testing.T, chart string, helpers []byte) string {
	t.Helper()
	re := regexp.MustCompile(`(?s)\{\{-\s*define "` + chart + `\.waitForAddonsScript"\s*-\}\}\n(.*?)\n\{\{-\s*end\s*-\}\}`)
	m := re.FindSubmatch(helpers)
	if m == nil {
		t.Fatalf("%s.waitForAddonsScript define not found in _helpers.tpl", chart)
	}
	return strings.TrimSpace(string(m[1]))
}

// App pods run an older copy: it is part of their pod template, so any change
// restarts every app on upgrade. It waits on port 5432 for a DATABASE_URL
// without a port, which only delays a start by 30s there. Bring it back in
// line with the Go const in a release that restarts the apps anyway.
func TestWaitForAddonsScript_AppPodsKeepTheirs(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "operator", "helm-charts", "kusoenvironment", "templates", "_helpers.tpl"))
	if err != nil {
		t.Fatal(err)
	}
	const want = "32d357f572490c61cbcb89a184c2c388131f6e1c251855bde64bfafab3970358"
	if got := fmt.Sprintf("%x", sha256.Sum256([]byte(chartWaitScript(t, "kusoenvironment", raw)))); got != want {
		t.Errorf("the app pods' wait script changed (%s); every app restarts on upgrade", got)
	}
}

// The chart inits must run the same image as the release Job's init. Only
// kusocron carries the digest: in kusoenvironment a refreshed digest would
// restart every app, and kusorun's Job template can't change once it exists.
func TestWaitForAddonsImage_ChartsMatchGo(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	pinned := "image: " + WaitForAddonsInitContainer(nil, nil).Image
	tag, _, _ := strings.Cut(pinned, "@")
	files := map[string]string{
		"kusoenvironment": "deployment.yaml",
		"kusorun":         "job.yaml",
		"kusocron":        "cronjob.yaml",
	}
	for chart, file := range files {
		raw, err := os.ReadFile(filepath.Join(root, "operator", "helm-charts", chart, "templates", file))
		if err != nil {
			t.Fatalf("read %s/%s: %v", chart, file, err)
		}
		want := tag + "\n"
		if chart == "kusocron" {
			want = pinned + "\n"
		}
		if !strings.Contains(string(raw), want) {
			t.Errorf("%s/%s: wait-for-addons init should use %q (the release Job's image)", chart, file, want)
		}
	}
}
