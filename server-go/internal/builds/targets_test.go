package builds

import (
	"slices"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/kube"
)

// The targets of a build decide what an env-limited token may deploy, so
// they have to cover everything promotion reaches: the service's own envs,
// fromService workers, production's crons and production's commit wave.
func TestBuildTargets(t *testing.T) {
	t.Parallel()
	svc := func(name, label, from string) seed {
		l := map[string]string{kube.LabelProject: "alpha"}
		if label != "" {
			l[kube.LabelEnv] = label
		}
		return typedSeed(kube.GVRServices, "KusoService", &kube.KusoService{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "kuso", Labels: l},
			Spec:       kube.KusoServiceSpec{Project: "alpha", FromService: from},
		})
	}
	env := func(name, service, label, branch, kind string) seed {
		e := &kube.KusoEnvironment{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "kuso", Labels: map[string]string{kube.LabelProject: "alpha", kube.LabelEnv: label}},
			Spec:       kube.KusoEnvironmentSpec{Project: "alpha", Service: service, Branch: branch, Kind: kind},
		}
		if kind == "preview" {
			e.Spec.PullRequest = &kube.KusoPullRequest{Number: 7}
		}
		return typedSeed(kube.GVREnvironments, "KusoEnvironment", e)
	}
	s := fakeService(t,
		seedProject("alpha", "main", "https://github.com/example/alpha", 0),
		svc("alpha-web", "", ""), svc("alpha-worker", "", "web"), svc("alpha-web-staging", "staging", ""), svc("alpha-pinned", "", ""),
		env("alpha-web-production", "alpha-web", "production", "", "production"),
		env("alpha-web-qa", "alpha-web", "qa", "qa", "custom"),
		env("alpha-web-demo", "alpha-web", "demo", "release", "custom"),
		env("alpha-worker-production", "alpha-worker", "production", "release", "production"),
		env("alpha-web-pr-7", "alpha-web", "preview-pr-7", "main", "preview"),
		env("alpha-worker-pr-7", "alpha-worker", "preview-pr-7", "main", "preview"),
		env("alpha-web-staging-production", "alpha-web-staging", "staging", "main", "production"),
		// Production moved off the default branch; only qa still deploys it.
		env("alpha-pinned-production", "alpha-pinned", "production", "v1", "production"),
		env("alpha-pinned-qa", "alpha-pinned", "qa", "main", "custom"),
	)
	sha := strings.Repeat("a", 40)
	for _, c := range []struct {
		name, service string
		req           CreateBuildRequest
		want          []string
	}{
		{"named env", "web", CreateBuildRequest{Env: "qa"}, []string{"qa"}},
		{"its branch", "web", CreateBuildRequest{Branch: "qa"}, []string{"qa"}},
		{"default branch", "web", CreateBuildRequest{}, []string{"production"}},
		{"branch a production worker deploys", "web", CreateBuildRequest{Env: "demo"}, []string{"demo", "production"}},
		{"untracked branch", "web", CreateBuildRequest{Branch: "other"}, nil},
		{"preview of the default branch", "web", CreateBuildRequest{Env: "preview-pr-7"}, []string{"preview-pr-7"}},
		{"env-group clone", "web-staging", CreateBuildRequest{}, []string{"staging"}},
		{"a commit of production's branch", "web-staging", CreateBuildRequest{Ref: sha}, []string{"production", "staging"}},
		{"a commit of another branch", "web", CreateBuildRequest{Env: "qa", Ref: sha}, []string{"qa"}},
		// Crons follow the default branch, whatever production deploys.
		{"default branch production left", "pinned", CreateBuildRequest{Env: "qa"}, []string{"production", "qa"}},
	} {
		got, err := s.CreateTargets(t.Context(), "alpha", c.service, c.req)
		if err != nil || !slices.Equal(got, c.want) {
			t.Errorf("%s: %v (%v), want %v", c.name, got, err, c.want)
		}
	}
	if _, err := s.CreateTargets(t.Context(), "alpha", "web", CreateBuildRequest{Env: "nope"}); err == nil {
		t.Error("unknown env has targets")
	}
	if _, err := s.CreateTargets(t.Context(), "alpha", "nope", CreateBuildRequest{}); err == nil {
		t.Error("unknown service has targets")
	}
}
