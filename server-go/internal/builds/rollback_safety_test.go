package builds

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/kube"
)

func seedBranchBuild(project, service, name, branch, tag string) seed {
	b := &kube.KusoBuild{
		ObjectMeta: metav1.ObjectMeta{
			Name:        name,
			Namespace:   "kuso",
			Annotations: map[string]string{annPhase: "succeeded"},
		},
		Spec: kube.KusoBuildSpec{
			Project: project,
			Service: project + "-" + service,
			Branch:  branch,
			Image:   &kube.KusoImage{Repository: "reg/" + project + "/" + service, Tag: tag},
		},
	}
	return seedBuild(b)
}

func seedLabelledEnv(project, service, crName, group, branch string) seed {
	e := &kube.KusoEnvironment{
		ObjectMeta: metav1.ObjectMeta{
			Name:      crName,
			Namespace: "kuso",
			Labels: map[string]string{
				kube.LabelProject: project,
				kube.LabelService: service,
				kube.LabelEnv:     group,
			},
		},
		Spec: kube.KusoEnvironmentSpec{Project: project, Service: project + "-" + service, Branch: branch},
	}
	return typedSeed(kube.GVREnvironments, "KusoEnvironment", e)
}

func TestRollback_RefusesBranchMismatchUnlessForced(t *testing.T) {
	t.Parallel()
	s := fakeService(t,
		seedProject("alpha", "main", "https://github.com/example/alpha", 0),
		seedService("alpha", "web"),
		seedProductionEnv("alpha", "web"), // branch unset = default branch (main)
		seedBranchBuild("alpha", "web", "alpha-web-feat", "feature-x", "feat123456789"),
	)
	ctx := context.Background()
	_, err := s.Rollback(ctx, "alpha", "web", "production", "alpha-web-feat", RollbackOptions{})
	if !errors.Is(err, ErrInvalid) {
		t.Fatalf("feature-branch build onto production: want ErrInvalid, got %v", err)
	}
	env, _ := s.Kube.GetKusoEnvironment(ctx, "kuso", "alpha-web-production")
	if env.Spec.Image != nil && env.Spec.Image.Tag == "feat123456789" {
		t.Fatal("refused rollback still patched the env")
	}
	env, err = s.Rollback(ctx, "alpha", "web", "production", "alpha-web-feat", RollbackOptions{Force: true})
	if err != nil {
		t.Fatalf("forced rollback: %v", err)
	}
	if env.Spec.Image == nil || env.Spec.Image.Tag != "feat123456789" {
		t.Errorf("forced rollback did not patch the image: %+v", env.Spec.Image)
	}
}

func TestRollback_SameBranchAllowed(t *testing.T) {
	t.Parallel()
	s := fakeService(t,
		seedProject("alpha", "main", "https://github.com/example/alpha", 0),
		seedService("alpha", "web"),
		seedLabelledEnv("alpha", "web", "alpha-web-staging", "staging", "develop"),
		seedBranchBuild("alpha", "web", "alpha-web-dev1", "develop", "dev1234567890"),
	)
	env, err := s.Rollback(context.Background(), "alpha", "web", "staging", "alpha-web-dev1", RollbackOptions{})
	if err != nil {
		t.Fatalf("same-branch rollback: %v", err)
	}
	if env.Name != "alpha-web-staging" {
		t.Errorf("rolled back %q, want alpha-web-staging", env.Name)
	}
}

func TestRollback_ResolvesPreviewEnvByLabel(t *testing.T) {
	t.Parallel()
	s := fakeService(t,
		seedProject("alpha", "main", "https://github.com/example/alpha", 0),
		seedService("alpha", "web"),
		// The dispatcher names previews <fqn>-pr-N and labels them
		// preview-pr-N; the UI sends the label.
		seedLabelledEnv("alpha", "web", "alpha-web-pr-7", "preview-pr-7", "feature-x"),
		seedBranchBuild("alpha", "web", "alpha-web-feat", "feature-x", "feat123456789"),
	)
	env, err := s.Rollback(context.Background(), "alpha", "web", "preview-pr-7", "alpha-web-feat", RollbackOptions{})
	if err != nil {
		t.Fatalf("preview rollback: %v", err)
	}
	if env.Name != "alpha-web-pr-7" || env.Spec.Image == nil || env.Spec.Image.Tag != "feat123456789" {
		t.Errorf("preview env not patched: name=%s image=%+v", env.Name, env.Spec.Image)
	}
}

func TestRollback_RefusalsAreInvalidNotInternal(t *testing.T) {
	t.Parallel()
	failed := &kube.KusoBuild{
		ObjectMeta: metav1.ObjectMeta{Name: "alpha-web-failed", Namespace: "kuso", Annotations: map[string]string{annPhase: "failed"}},
		Spec:       kube.KusoBuildSpec{Project: "alpha", Service: "alpha-web", Image: &kube.KusoImage{Repository: "r", Tag: "t"}},
	}
	noImg := &kube.KusoBuild{
		ObjectMeta: metav1.ObjectMeta{Name: "alpha-web-noimg", Namespace: "kuso", Annotations: map[string]string{annPhase: "succeeded"}},
		Spec:       kube.KusoBuildSpec{Project: "alpha", Service: "alpha-web"},
	}
	s := fakeService(t,
		seedService("alpha", "web"),
		seedProductionEnv("alpha", "web"),
		seedBuild(failed),
		seedBuild(noImg),
	)
	s.RecordLookup = stubRecordLookup{
		"alpha-web-pruned":    {repo: RegistryHost + "/alpha/web", phase: "succeeded"},
		"alpha-web-oldfailed": {repo: RegistryHost + "/alpha/web", tag: "x", phase: "failed"},
		"alpha-api-other":     {repo: RegistryHost + "/alpha/api", tag: "apitag", phase: "succeeded"},
	}
	ctx := context.Background()
	for _, name := range []string{"alpha-web-failed", "alpha-web-noimg", "alpha-web-pruned", "alpha-web-oldfailed"} {
		if _, err := s.Rollback(ctx, "alpha", "web", "production", name, RollbackOptions{}); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: want ErrInvalid, got %v", name, err)
		}
	}
	// An archived build of a sibling service must not be rolled onto web.
	if _, err := s.Rollback(ctx, "alpha", "web", "production", "alpha-api-other", RollbackOptions{}); !errors.Is(err, ErrNotFound) {
		t.Errorf("archived sibling build: want ErrNotFound, got %v", err)
	}
}

func TestRollback_EmitsRolledBackEvent(t *testing.T) {
	t.Parallel()
	s := fakeService(t,
		seedService("alpha", "web"),
		seedProductionEnv("alpha", "web"),
		seedSucceededBuild("alpha", "web", "alpha-web-oldsha", "reg/alpha/web", "oldsha123456"),
	)
	em := &recordingEmitter{}
	s.Notifier = em
	if _, err := s.Rollback(context.Background(), "alpha", "web", "production", "alpha-web-oldsha", RollbackOptions{Actor: "sam"}); err != nil {
		t.Fatalf("Rollback: %v", err)
	}
	if !em.has(eventDeployRolledBack) {
		t.Fatalf("want a %s event, got %v", eventDeployRolledBack, em.types())
	}
	ev := em.events[0]
	if ev.Project != "alpha" || ev.Service != "web" || ev.Env != "production" {
		t.Errorf("event scope = %s/%s/%s", ev.Project, ev.Service, ev.Env)
	}
}

type stubRecord struct{ repo, tag, phase, branch, previewEnv, previewPR, targetEnv string }

type stubRecordLookup map[string]stubRecord

func (m stubRecordLookup) GetBuildImage(_ context.Context, _ string, name string) (ArchivedBuildImage, bool, error) {
	r, ok := m[name]
	out := ArchivedBuildImage{Service: r.repo[strings.LastIndex(r.repo, "/")+1:], Repo: r.repo, Tag: r.tag, Phase: r.phase, Branch: r.branch,
		PreviewPR: r.previewPR, TargetEnv: r.targetEnv}
	if r.previewEnv != unrecorded {
		out.PreviewEnv = &r.previewEnv
	}
	return out, ok, nil
}

// unrecorded marks a stubRecord archived before provenance was stored.
const unrecorded = "?"

// SEC-R2-1: a branch name is not provenance. A fork PR from `mallory:main`
// builds with branch "main", and a staging build carries staging's
// build-time vars; neither may reach another env by rollback, live or
// archived, without force.
func TestRollback_ChecksProvenance(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name        string
		ann         map[string]string
		unrecorded  bool
		env, envCR  string
		wantRefused bool
	}{
		{name: "push build to production", env: "production", envCR: "alpha-web-production"},
		{name: "production-targeted build to production", ann: map[string]string{AnnTargetEnv: "production"}, env: "production", envCR: "alpha-web-production"},
		{name: "preview build to its preview", ann: map[string]string{AnnPreviewEnv: "alpha-web-pr-7", AnnPreviewPR: "7"}, env: "preview-pr-7", envCR: "alpha-web-pr-7"},
		{name: "fork preview build to production", ann: map[string]string{AnnPreviewEnv: "alpha-web-pr-7", AnnPreviewPR: "7"}, env: "production", envCR: "alpha-web-production", wantRefused: true},
		{name: "other PR's build to a preview", ann: map[string]string{AnnPreviewEnv: "alpha-web-pr-8", AnnPreviewPR: "8"}, env: "preview-pr-7", envCR: "alpha-web-pr-7", wantRefused: true},
		{name: "push build to a preview", env: "preview-pr-7", envCR: "alpha-web-pr-7", wantRefused: true},
		{name: "staging-targeted build to production", ann: map[string]string{AnnTargetEnv: "staging"}, env: "production", envCR: "alpha-web-production", wantRefused: true},
		{name: "archived before provenance was stored", unrecorded: true, env: "production", envCR: "alpha-web-production", wantRefused: true},
	}
	for _, tc := range cases {
		for _, archived := range []bool{false, true} {
			if tc.unrecorded && !archived {
				continue
			}
			seeds := []seed{
				seedProject("alpha", "main", "https://github.com/example/alpha", 0),
				seedService("alpha", "web"),
				seedProductionEnv("alpha", "web"),
				seedPreviewPREnv("alpha", "web", 7, "main"),
			}
			records := stubRecordLookup{}
			if archived {
				rec := stubRecord{repo: RegistryHost + "/alpha/web", tag: "evil12345678", phase: "succeeded", branch: "main",
					previewEnv: tc.ann[AnnPreviewEnv], previewPR: tc.ann[AnnPreviewPR], targetEnv: tc.ann[AnnTargetEnv]}
				if tc.unrecorded {
					rec.previewEnv = unrecorded
				}
				records["alpha-web-b"] = rec
			} else {
				ann := map[string]string{annPhase: "succeeded"}
				for k, v := range tc.ann {
					ann[k] = v
				}
				seeds = append(seeds, seedBuild(&kube.KusoBuild{
					ObjectMeta: metav1.ObjectMeta{Name: "alpha-web-b", Namespace: "kuso", Annotations: ann},
					Spec: kube.KusoBuildSpec{Project: "alpha", Service: "alpha-web", Branch: "main",
						Image: &kube.KusoImage{Repository: "reg/alpha/web", Tag: "evil12345678"}},
				}))
			}
			s := fakeService(t, seeds...)
			s.RecordLookup = records
			_, err := s.Rollback(context.Background(), "alpha", "web", tc.env, "alpha-web-b", RollbackOptions{})
			if got := errors.Is(err, ErrInvalid); got != tc.wantRefused || (err != nil && !got) {
				t.Errorf("%s (archived=%v): err = %v, want refused %v", tc.name, archived, err, tc.wantRefused)
			}
			if tag := envTag(t, s, tc.envCR); (tag == "evil12345678") == tc.wantRefused {
				t.Errorf("%s (archived=%v): env runs %q", tc.name, archived, tag)
			}
			if tc.wantRefused {
				if _, err := s.Rollback(context.Background(), "alpha", "web", tc.env, "alpha-web-b", RollbackOptions{Force: true}); err != nil {
					t.Errorf("%s (archived=%v): forced: %v", tc.name, archived, err)
				}
			}
		}
	}
}

// A rollback's fan-out to fromService workers keeps the same rule: a
// worker env that deploys another branch doesn't take the image.
func TestRollback_WorkerFanOutChecksBranch(t *testing.T) {
	t.Parallel()
	worker := &kube.KusoService{
		ObjectMeta: metav1.ObjectMeta{Name: "alpha-job", Namespace: "kuso", Labels: map[string]string{kube.LabelProject: "alpha", kube.LabelService: "job"}},
		Spec:       kube.KusoServiceSpec{Project: "alpha", Runtime: "worker", FromService: "web"},
	}
	s := fakeService(t,
		seedProject("alpha", "main", "https://github.com/example/alpha", 0),
		seedService("alpha", "web"),
		seedProductionEnv("alpha", "web"),
		typedSeed(kube.GVRServices, "KusoService", worker),
		seedLabelledEnv("alpha", "job", "alpha-job-production", "production", "release"),
		seedBranchBuild("alpha", "web", "alpha-web-main", "main", "main12345678"),
	)
	if _, err := s.Rollback(context.Background(), "alpha", "web", "production", "alpha-web-main", RollbackOptions{}); err != nil {
		t.Fatal(err)
	}
	if got := envTag(t, s, "alpha-job-production"); got != "" {
		t.Errorf("worker on branch release took %q", got)
	}
}

// A build promotes to its own project's workers only. Project beta's
// worker CR "beta-job" shares its name with alpha's service "beta-job".
func TestPromoteImage_IgnoresOtherProjectsFromService(t *testing.T) {
	t.Parallel()
	foreign := &kube.KusoService{
		ObjectMeta: metav1.ObjectMeta{Name: "beta-job", Namespace: "kuso", Labels: map[string]string{kube.LabelProject: "beta", kube.LabelService: "job"}},
		Spec:       kube.KusoServiceSpec{Project: "beta", Runtime: "worker", FromService: "web"},
	}
	s := fakeService(t,
		seedProject("alpha", "main", "https://github.com/example/alpha", 0),
		seedService("alpha", "web"),
		seedProductionEnv("alpha", "web"),
		typedSeed(kube.GVRServices, "KusoService", foreign),
		seedLabelledEnv("alpha", "beta-job", "alpha-beta-job-production", "production", "main"),
	)
	b := &kube.KusoBuild{
		ObjectMeta: metav1.ObjectMeta{Name: "alpha-web-1", Namespace: "kuso"},
		Spec: kube.KusoBuildSpec{Project: "alpha", Service: "alpha-web", Branch: "main",
			Image: &kube.KusoImage{Repository: "r", Tag: "webtag"}},
	}
	p := &Poller{Svc: s, Logger: slog.Default()}
	if err := p.promoteImage(context.Background(), "kuso", b); err != nil {
		t.Fatal(err)
	}
	if got := envTag(t, s, "alpha-beta-job-production"); got != "" {
		t.Errorf("alpha's beta-job took web's image %q", got)
	}
}

// An archived build (CR already GC'd) from another branch must hit the
// same guard as a live one: a 4-day-old feature-branch image landed on
// production without --force because the archive path skipped the check.
func TestRollback_ArchivedBuildFromOtherBranchNeedsForce(t *testing.T) {
	t.Parallel()
	s := fakeService(t,
		seedService("alpha", "web"),
		seedProductionEnv("alpha", "web"),
	)
	s.RecordLookup = stubRecordLookup{
		"alpha-web-feat": {repo: RegistryHost + "/alpha/web", tag: "feat123", phase: "succeeded", branch: "feat/preview-test"},
		"alpha-web-main": {repo: RegistryHost + "/alpha/web", tag: "main123", phase: "succeeded", branch: "main"},
	}
	ctx := context.Background()
	if _, err := s.Rollback(ctx, "alpha", "web", "production", "alpha-web-feat", RollbackOptions{}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("archived cross-branch rollback without force: want ErrInvalid, got %v", err)
	}
	env, err := s.Rollback(ctx, "alpha", "web", "production", "alpha-web-feat", RollbackOptions{Force: true})
	if err != nil || env.Spec.Image == nil || env.Spec.Image.Tag != "feat123" {
		t.Fatalf("forced archived rollback: err=%v image=%+v", err, env)
	}
	if _, err := s.Rollback(ctx, "alpha", "web", "production", "alpha-web-main", RollbackOptions{}); err != nil {
		t.Fatalf("archived same-branch rollback: %v", err)
	}
}
