package releaserun

import (
	"context"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/kube"
)

type fakeRehearsals struct {
	verdict RehearsalVerdict
	calls   int
}

func (f *fakeRehearsals) Await(context.Context, *kube.KusoEnvironment, *kube.KusoImage) (RehearsalVerdict, error) {
	f.calls++
	return f.verdict, nil
}

func rehearsedEnv(group string) *kube.KusoEnvironment {
	e := guardEnv(group, []string{"acme-db-conn"})
	e.Spec.Release.Rehearse = true
	return e
}

// A production deploy of a service that asks for a rehearsal never starts
// its real hook unless the rehearsal of that image passed.
func TestRun_WaitsForAPassingRehearsal(t *testing.T) {
	t.Parallel()
	img := &kube.KusoImage{Repository: "reg/acme/web", Tag: "abc"}
	cases := map[string]struct {
		rehearsals *fakeRehearsals
		wantJob    bool
		wantMsg    string
	}{
		"failed":    {&fakeRehearsals{verdict: RehearsalVerdict{Message: "the rehearsal failed: exit 1", ExitCode: 1}}, false, "rehearsal failed"},
		"not wired": {nil, false, "rehearsals are not available"},
		"passed":    {&fakeRehearsals{verdict: RehearsalVerdict{Passed: true}}, true, ""},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			r, cs := guardRunner(t, guardAddon("acme-db", "postgres", ""))
			if c.rehearsals != nil {
				r.Rehearsals = c.rehearsals
			}
			ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
			defer cancel()
			res, err := r.Run(ctx, "kuso", rehearsedEnv("production"), img)
			jobs, _ := cs.BatchV1().Jobs("kuso").List(context.Background(), metav1.ListOptions{})
			if got := len(jobs.Items) > 0; got != c.wantJob {
				t.Fatalf("release job created = %v, want %v", got, c.wantJob)
			}
			if c.wantJob {
				return
			}
			if err != nil || res.Outcome != OutcomeFailed || !strings.Contains(res.Message, c.wantMsg) {
				t.Fatalf("Run = %+v, %v; want a failed outcome saying %q", res, err, c.wantMsg)
			}
		})
	}
}

// Only production waits: a staging env with the same hook runs it directly.
func TestRun_RehearsalOnlyGatesProduction(t *testing.T) {
	t.Parallel()
	r, _ := guardRunner(t, guardAddon("acme-db-staging", "postgres", "staging"))
	f := &fakeRehearsals{}
	r.Rehearsals = f
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	env := rehearsedEnv("staging")
	env.Spec.EnvFromSecrets = []string{"acme-db-staging-conn"}
	_, _ = r.Run(ctx, "kuso", env, &kube.KusoImage{Repository: "reg/acme/web", Tag: "abc"})
	if f.calls != 0 {
		t.Fatalf("a staging deploy waited for a rehearsal (%d calls)", f.calls)
	}
	if !NeedsRehearsal(rehearsedEnv("production")) || NeedsRehearsal(env) {
		t.Fatal("NeedsRehearsal disagrees with the gate")
	}
}

func TestRehearsalJob_SealsTheSandbox(t *testing.T) {
	t.Parallel()
	r := New(nil)
	env := rehearsedEnv("production")
	env.Spec.PlatformAPIEgress = true
	job := r.RehearsalJob(env, &kube.KusoImage{Repository: "reg/acme/web", Tag: "abc"}, "j", []string{"acme-db-rh1-conn"}, map[string]string{kube.LabelRehearsal: "1"})
	l := job.Spec.Template.Labels
	if l[kube.LabelEgressPublic] != "" || l[kube.LabelEgressPlatformAPI] != "" || l["kuso.sislelabs.com/role"] != RehearsalRole || l[kube.LabelReleaseEnv] != "" {
		t.Fatalf("pod labels %v", l)
	}
	if env.Spec.PrivateEgress || !env.Spec.PlatformAPIEgress {
		t.Fatal("RehearsalJob changed the env it was given")
	}
	if job.Labels["kuso.sislelabs.com/role"] != RehearsalRole || job.Labels["kuso.sislelabs.com/release-tag"] != "" {
		t.Fatalf("job labels %v: a cancel must not take it for the real hook", job.Labels)
	}
	if g := job.Spec.Template.Spec.TerminationGracePeriodSeconds; g == nil || *g > 10 {
		t.Fatal("sidecars would hold the finished Job for the default grace period")
	}
}
