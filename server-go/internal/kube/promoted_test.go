package kube

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

func TestPendingImage_DeployDatesFromTheRequest(t *testing.T) {
	t.Parallel()
	asked := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	env := &KusoEnvironment{}
	if LastDeployAt(env) != "" {
		t.Error("nothing deployed yet")
	}
	StampPromotedAt(env, asked.Add(-time.Hour))
	SetPendingImage(env, &KusoImage{Repository: "r", Tag: "v2"}, "b2", asked)
	if got := LastDeployAt(env); got != asked.Format(time.RFC3339Nano) {
		t.Errorf("while the hook runs: %s", got)
	}
	PromotePending(env, asked.Add(20*time.Minute))
	if got := LastDeployAt(env); got != asked.Format(time.RFC3339Nano) {
		t.Errorf("after the hook: %s, want the request's time", got)
	}
	if env.Spec.Image.Tag != "v2" || env.Spec.PendingImage != nil || env.Annotations[AnnPromotedBuild] != "b2" ||
		env.Annotations[AnnPendingBuild] != "" || env.Annotations[AnnPendingAt] != "" {
		t.Errorf("env = %+v %v", env.Spec, env.Annotations)
	}

	// Pending since before this was recorded.
	old := &KusoEnvironment{Spec: KusoEnvironmentSpec{PendingImage: &KusoImage{Tag: "v1"}}}
	PromotePending(old, asked)
	if LastDeployAt(old) != asked.Format(time.RFC3339Nano) {
		t.Errorf("no request time: %s", LastDeployAt(old))
	}
	// What was dropped no longer counts.
	SetPendingImage(env, &KusoImage{Tag: "v3"}, "", asked.Add(time.Hour))
	ClearPendingImage(env)
	if got := LastDeployAt(env); got != asked.Format(time.RFC3339Nano) {
		t.Errorf("after a dropped one: %s", got)
	}
}

// Every write of a pending image goes through the functions above, so that
// its request time is never left out.
func TestPendingImage_OnlySetHere(t *testing.T) {
	t.Parallel()
	assign := regexp.MustCompile(`\.PendingImage\s*=[^=]`)
	err := filepath.WalkDir("..", func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") || strings.HasSuffix(path, "kube/promoted.go") || path == filepath.Join("..", "kube", "promoted.go") {
			return err
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if loc := assign.FindIndex(raw); loc != nil {
			t.Errorf("%s:%d sets PendingImage itself; use SetPendingImage or ClearPendingImage", path, 1+strings.Count(string(raw[:loc[0]]), "\n"))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
