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
// Job's initContainer) and as a Helm define in the kusocron chart. Helm can't
// read Go and the operator image can't read this repo at render time, so the
// copy is deliberate — and this test is what stops them drifting apart.
func TestWaitForAddonsScript_ChartMatchesGo(t *testing.T) {
	t.Parallel()
	root, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	goScript := strings.TrimSpace(waitForAddonsScript)
	for _, define := range []string{"kusocron.waitForAddonsScript", "kusoenvironment.waitForAddonsScript2", "kusorun.waitForAddonsScript2"} {
		t.Run(define, func(t *testing.T) {
			chart, _, _ := strings.Cut(define, ".")
			raw, err := os.ReadFile(filepath.Join(root, "operator", "helm-charts", chart, "templates", "_helpers.tpl"))
			if err != nil {
				t.Fatalf("read chart helpers: %v", err)
			}
			got := chartWaitScript(t, define, raw)
			if got != goScript {
				t.Errorf("%s chart copy of wait-for-addons has drifted from the Go const.\n"+
					"Edit releaserun.waitForAddonsScript, then paste it into the chart define.\n--- go ---\n%s\n--- chart ---\n%s", chart, goScript, got)
			}
		})
	}
}

func chartWaitScript(t *testing.T, define string, helpers []byte) string {
	t.Helper()
	re := regexp.MustCompile(`(?s)\{\{-\s*define "` + regexp.QuoteMeta(define) + `"\s*-\}\}\n(.*?)\n\{\{-\s*end\s*-\}\}`)
	m := re.FindSubmatch(helpers)
	if m == nil {
		t.Fatalf("%s define not found in _helpers.tpl", define)
	}
	return strings.TrimSpace(string(m[1]))
}

// Envs and runs from before spec.waitScript keep the older script. Any change
// to it restarts those apps on upgrade, and fails the release of every run
// under way: a Job's pod template can't change.
func TestWaitForAddonsScript_AppsAndRunsKeepTheirs(t *testing.T) {
	t.Parallel()
	const want = "32d357f572490c61cbcb89a184c2c388131f6e1c251855bde64bfafab3970358"
	for _, chart := range []string{"kusoenvironment", "kusorun"} {
		raw, err := os.ReadFile(filepath.Join("..", "..", "..", "operator", "helm-charts", chart, "templates", "_helpers.tpl"))
		if err != nil {
			t.Fatal(err)
		}
		if got := fmt.Sprintf("%x", sha256.Sum256([]byte(chartWaitScript(t, chart+".waitForAddonsScript", raw)))); got != want {
			t.Errorf("%s: the wait script changed (%s)", chart, got)
		}
	}
}

// The chart inits must run the same image as the release Job's init. Only
// kusocron carries the digest: in kusoenvironment a refreshed digest would
// restart every app, and kusorun's Job template can't change once it exists.
func TestWaitForAddonsImage_ChartsMatchGo(t *testing.T) {
	t.Parallel()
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
		// A run's Job keeps the image a live Job already has, so the pin is
		// the template's fallback.
		if chart == "kusorun" {
			want = `default "` + strings.TrimPrefix(tag, "image: ") + `" }}` + "\n"
		}
		if !strings.Contains(string(raw), want) {
			t.Errorf("%s/%s: wait-for-addons init should use %q (the release Job's image)", chart, file, want)
		}
	}
}
