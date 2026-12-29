package projects

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	kubefake "k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/builds"
	"kuso/server/internal/imagecheck"
	"kuso/server/internal/imagerelease"
	"kuso/server/internal/kube"
)

var digestA = "sha256:" + strings.Repeat("a", 64)
var digestB = "sha256:" + strings.Repeat("b", 64)

type fakeRegistry struct {
	digests map[string]string
	missing map[string]bool
}

func (f *fakeRegistry) Resolve(_ context.Context, repository, tag string, _ []byte) imagecheck.Result {
	ref := repository + ":" + tag
	if f.missing[ref] {
		return imagecheck.Result{Status: imagecheck.NotFound, Detail: "no tag " + tag}
	}
	if d := f.digests[ref]; d != "" {
		return imagecheck.Result{Status: imagecheck.Found, Digest: d}
	}
	return imagecheck.Result{Status: imagecheck.Unknown}
}

type fakeGate struct {
	decision builds.VulnDecision
	asked    []string
}

func (g *fakeGate) Check(_ context.Context, req builds.VulnGateRequest) (builds.VulnGateVerdict, error) {
	g.asked = append(g.asked, req.Image)
	return builds.VulnGateVerdict{Decision: g.decision, Message: "CVE-1"}, nil
}

type fakePromotions struct {
	source    *builds.PromotionSource
	err       error
	followed  []string
	followErr error
}

func (f *fakePromotions) CheckPromotable(context.Context, string, *kube.KusoEnvironment, *kube.KusoEnvironment, bool) (*builds.PromotionSource, error) {
	return f.source, f.err
}

func (f *fakePromotions) FollowImage(_ context.Context, env *kube.KusoEnvironment, img kube.KusoImage, _ string) error {
	f.followed = append(f.followed, env.Name+"="+img.TagRef())
	return f.followErr
}

func imageEnv(name, env, tag string, mut func(*kube.KusoEnvironment)) seed {
	e := &kube.KusoEnvironment{Spec: kube.KusoEnvironmentSpec{
		Project: "alpha", Service: "alpha-web", Kind: "production", Runtime: "image",
		Image: &kube.KusoImage{Repository: "ghcr.io/acme/web", Tag: tag, PullSecret: "alpha-regcred-ghcr-io"},
	}}
	e.Name, e.Namespace = name, "kuso"
	e.Labels = map[string]string{labelProject: "alpha", labelService: "web", labelEnv: env}
	e.Annotations = map[string]string{}
	if mut != nil {
		mut(e)
	}
	return typedSeed(kube.GVREnvironments, "KusoEnvironment", name, e)
}

func imageDeployService(t *testing.T, mutProd, mutStaging func(*kube.KusoEnvironment)) *Service {
	t.Helper()
	return fakeService(t,
		seedProject("alpha", kube.KusoProjectSpec{}),
		seedService("alpha", "web", kube.KusoServiceSpec{
			Project: "alpha", Runtime: "image",
			Image: &kube.KusoImage{Repository: "ghcr.io/acme/web", Tag: "v1", PullSecret: "alpha-regcred-ghcr-io"},
		}),
		imageEnv("alpha-web-production", "production", "v1", mutProd),
		imageEnv("alpha-web-staging", "staging", "v1", mutStaging),
	)
}

func liveOn(refs ...string) func(*kube.KusoEnvironment) {
	return func(e *kube.KusoEnvironment) {
		e.Annotations[imagerelease.AnnLiveImages] = `{"since":"2026-01-01T00:00:00Z","refs":["` + strings.Join(refs, `","`) + `"]}`
	}
}

// Staging takes the tag alone, keeps it through a service-wide change, and
// hands exactly that manifest to production.
func TestDeployEnvImage_StagingFirstThenPromote(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := imageDeployService(t, nil, liveOn("ghcr.io/acme/web:v2"))
	s.Images = &fakeRegistry{digests: map[string]string{"ghcr.io/acme/web:v2": digestA}}
	follow := &fakePromotions{}
	s.Promotions = follow

	out, err := s.DeployEnvImage(ctx, "alpha", "web", "staging", DeployImageRequest{Tag: "v2"})
	if err != nil {
		t.Fatal(err)
	}
	if out.Digest != digestA || out.Environment != "staging" {
		t.Errorf("result %+v", out)
	}
	envs := envByName(t, s, "alpha", "web")
	st := envs["alpha-web-staging"]
	if st.Spec.Image.Ref() != "ghcr.io/acme/web:v2@"+digestA || st.Spec.Image.PullSecret != "alpha-regcred-ghcr-io" {
		t.Errorf("staging image %+v", st.Spec.Image)
	}
	if st.Annotations[kube.AnnOwnImage] != "true" || st.Annotations[kube.AnnPromotedAt] == "" {
		t.Errorf("staging annotations %v", st.Annotations)
	}
	if got := envs["alpha-web-production"].Spec.Image.Tag; got != "v1" {
		t.Errorf("production moved to %s", got)
	}

	// A service-wide change passes staging by.
	if _, err := s.PatchService(ctx, "alpha", "web", PatchServiceRequest{Image: &ServiceImageSpec{Repository: "ghcr.io/acme/web", Tag: "v1.1"}}); err != nil {
		t.Fatal(err)
	}
	envs = envByName(t, s, "alpha", "web")
	if a, b := envs["alpha-web-production"].Spec.Image.Tag, envs["alpha-web-staging"].Spec.Image.Tag; a != "v1.1" || b != "v2" {
		t.Errorf("after service-wide change: production %s staging %s", a, b)
	}

	out, err = s.PromoteImage(ctx, "alpha", "web", PromoteRequest{From: "staging", AllowExec: true})
	if err != nil {
		t.Fatal(err)
	}
	if out.Digest != digestA || out.Environment != "production" {
		t.Errorf("promotion %+v", out)
	}
	prod := envByName(t, s, "alpha", "web")["alpha-web-production"]
	if prod.Spec.Image.Ref() != "ghcr.io/acme/web:v2@"+digestA || prod.Annotations[kube.AnnOwnImage] != "" {
		t.Errorf("production %+v %v", prod.Spec.Image, prod.Annotations)
	}
	svc, err := s.GetService(ctx, "alpha", "web")
	if err != nil {
		t.Fatal(err)
	}
	if svc.Spec.Image.Tag != "v2" {
		t.Errorf("service spec image %s, want production's", svc.Spec.Image.Tag)
	}
	if !reflect.DeepEqual(follow.followed, []string{"alpha-web-staging=ghcr.io/acme/web:v2", "alpha-web-production=ghcr.io/acme/web:v1.1", "alpha-web-production=ghcr.io/acme/web:v2"}) {
		t.Errorf("followed %v", follow.followed)
	}

	if out, err = s.PromoteImage(ctx, "alpha", "web", PromoteRequest{From: "staging"}); err != nil || !out.Unchanged {
		t.Errorf("second promotion: %+v %v", out, err)
	}

	if _, err := s.FollowServiceImage(ctx, "alpha", "web", "staging"); err != nil {
		t.Fatal(err)
	}
	if a := envByName(t, s, "alpha", "web")["alpha-web-staging"].Annotations[kube.AnnOwnImage]; a != "" {
		t.Error("staging still marked after following the service again")
	}
}

// The same tag pushed again is another image: CI deploying "latest" rolls.
func TestDeployEnvImage_RepushedTagIsANewImage(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := imageDeployService(t, nil, nil)
	reg := &fakeRegistry{digests: map[string]string{"ghcr.io/acme/web:latest": digestA}}
	s.Images = reg
	if _, err := s.DeployEnvImage(ctx, "alpha", "web", "staging", DeployImageRequest{Tag: "latest"}); err != nil {
		t.Fatal(err)
	}
	if out, err := s.DeployEnvImage(ctx, "alpha", "web", "staging", DeployImageRequest{Tag: "latest"}); err != nil || !out.Unchanged {
		t.Fatalf("same manifest: %+v %v", out, err)
	}
	reg.digests["ghcr.io/acme/web:latest"] = digestB
	out, err := s.DeployEnvImage(ctx, "alpha", "web", "staging", DeployImageRequest{Tag: "latest"})
	if err != nil || out.Unchanged {
		t.Fatalf("repushed tag: %+v %v", out, err)
	}
	if got := envByName(t, s, "alpha", "web")["alpha-web-staging"].Spec.Image.Digest; got != digestB {
		t.Errorf("digest %s", got)
	}
}

func TestDeployEnvImage_Refusals(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	hook := func(e *kube.KusoEnvironment) { e.Spec.Release = &kube.KusoReleaseSpec{Command: []string{"migrate"}} }
	cases := []struct {
		name string
		env  string
		req  DeployImageRequest
		want error
	}{
		{"missing tag", "staging", DeployImageRequest{Tag: "nope"}, ErrImageMissing},
		{"no tag", "staging", DeployImageRequest{}, ErrInvalid},
		{"bad digest", "staging", DeployImageRequest{Tag: "v1@sha256:zz"}, ErrInvalid},
		{"tag with a shell character", "staging", DeployImageRequest{Tag: "v1;id"}, ErrInvalid},
		{"another repository", "staging", DeployImageRequest{Tag: "v1", Repository: "ghcr.io/evil/web"}, ErrForbidden},
		{"unknown env", "qa", DeployImageRequest{Tag: "v1"}, ErrNotFound},
		{"another project's image", "staging", DeployImageRequest{Tag: "v1", Repository: "kuso-registry.kuso.svc.cluster.local:5000/beta/web", AllowExec: true}, ErrInvalid},
	}
	for _, c := range cases {
		s := imageDeployService(t, hook, hook)
		s.Images = &fakeRegistry{missing: map[string]bool{"ghcr.io/acme/web:nope": true}}
		before := envByName(t, s, "alpha", "web")
		if _, err := s.DeployEnvImage(ctx, "alpha", "web", c.env, c.req); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", c.name, err, c.want)
		}
		if !reflect.DeepEqual(before, envByName(t, s, "alpha", "web")) {
			t.Errorf("%s: the refused deploy changed something", c.name)
		}
	}
}

func TestDeployEnvImage_HookHoldsTheImage(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	hook := func(e *kube.KusoEnvironment) {
		e.Spec.Release = &kube.KusoReleaseSpec{Command: []string{"migrate"}}
		e.Annotations[imagerelease.AnnFailedImage] = "ghcr.io/acme/web:v2"
		liveOn("ghcr.io/acme/web:v1")(e)
	}
	s := imageDeployService(t, hook, hook)
	s.Images = &fakeRegistry{digests: map[string]string{"ghcr.io/acme/web:v2": digestA}}
	out, err := s.DeployEnvImage(ctx, "alpha", "web", "staging", DeployImageRequest{Tag: "v2"})
	if err != nil || !out.Pending {
		t.Fatalf("%+v %v", out, err)
	}
	st := envByName(t, s, "alpha", "web")["alpha-web-staging"]
	if st.Spec.Image.Tag != "v1" || st.Spec.PendingImage == nil || st.Spec.PendingImage.Digest != digestA {
		t.Errorf("image %+v pending %+v", st.Spec.Image, st.Spec.PendingImage)
	}
	if st.Annotations[imagerelease.AnnFailedImage] != "" {
		t.Error("an earlier give-up marker would keep the hook from running")
	}
	// Staging's hook hasn't passed, so there is nothing to promote yet.
	if _, err := s.PromoteImage(ctx, "alpha", "web", PromoteRequest{From: "staging"}); !errors.Is(err, ErrConflict) {
		t.Errorf("promote while pending: %v", err)
	}
}

func TestPromoteImage_Gates(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := imageDeployService(t, nil, nil)
	if _, err := s.PromoteImage(ctx, "alpha", "web", PromoteRequest{From: "staging"}); !errors.Is(err, ErrConflict) {
		t.Errorf("never seen healthy: %v", err)
	}
	if _, err := s.PromoteImage(ctx, "alpha", "web", PromoteRequest{From: "staging", Force: true}); !errors.Is(err, ErrForbidden) {
		t.Errorf("force without admin: %v", err)
	}
	if _, err := s.PromoteImage(ctx, "alpha", "web", PromoteRequest{From: "staging", To: "staging"}); !errors.Is(err, ErrInvalid) {
		t.Errorf("same env: %v", err)
	}
	s = imageDeployService(t, nil, func(e *kube.KusoEnvironment) { e.Spec.Kind = "preview" })
	if _, err := s.PromoteImage(ctx, "alpha", "web", PromoteRequest{From: "staging", Force: true, AllowExec: true}); !errors.Is(err, ErrForbidden) {
		t.Errorf("preview: %v", err)
	}
	other := func(e *kube.KusoEnvironment) {
		e.Spec.Image.Repository = "ghcr.io/acme/fork"
		liveOn("ghcr.io/acme/fork:v1")(e)
	}
	s = imageDeployService(t, nil, other)
	if _, err := s.PromoteImage(ctx, "alpha", "web", PromoteRequest{From: "staging"}); !errors.Is(err, ErrForbidden) {
		t.Errorf("another repository: %v", err)
	}
	gate := &fakeGate{decision: builds.VulnBlock}
	s = imageDeployService(t, nil, func(e *kube.KusoEnvironment) {
		e.Spec.Image.Tag = "v2"
		liveOn("ghcr.io/acme/web:v2")(e)
	})
	s.ImageGate = gate
	if _, err := s.PromoteImage(ctx, "alpha", "web", PromoteRequest{From: "staging", AllowExec: true}); !errors.Is(err, ErrImageBlocked) {
		t.Errorf("vulnerable image: %v", err)
	}
	// A rollback must never be held back by it.
	if err := s.SetEnvironmentImage(ctx, "alpha", "web", "staging", "ghcr.io/acme/web", "v0"); err != nil {
		t.Errorf("rollback: %v", err)
	}
	if len(gate.asked) != 1 {
		t.Errorf("gate asked about %v", gate.asked)
	}
}

// Built services go through the build's provenance, and across branches
// only for a project admin.
func TestPromoteImage_BuiltService(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	mk := func(f *fakePromotions) *Service {
		s := fakeService(t,
			seedProject("alpha", kube.KusoProjectSpec{}),
			seedService("alpha", "web", kube.KusoServiceSpec{Project: "alpha", Runtime: "dockerfile"}),
			imageEnv("alpha-web-production", "production", "main-1", func(e *kube.KusoEnvironment) { e.Spec.Runtime = "dockerfile" }),
			imageEnv("alpha-web-staging", "staging", "stage-2", func(e *kube.KusoEnvironment) {
				e.Spec.Runtime = "dockerfile"
				liveOn("ghcr.io/acme/web:stage-2")(e)
			}),
		)
		s.Promotions = f
		return s
	}
	if _, err := mk(&fakePromotions{err: builds.ErrForbidden}).PromoteImage(ctx, "alpha", "web", PromoteRequest{From: "staging", AllowExec: true}); !errors.Is(err, ErrForbidden) {
		t.Errorf("pull request build: %v", err)
	}
	cross := &fakePromotions{source: &builds.PromotionSource{Build: "b2", CrossBranch: true, Branch: "stage"}}
	if _, err := mk(cross).PromoteImage(ctx, "alpha", "web", PromoteRequest{From: "staging"}); !errors.Is(err, ErrForbidden) {
		t.Errorf("cross-branch without admin: %v", err)
	}
	s := mk(cross)
	if _, err := s.PromoteImage(ctx, "alpha", "web", PromoteRequest{From: "staging", AllowExec: true}); err != nil {
		t.Fatal(err)
	}
	prod := envByName(t, s, "alpha", "web")["alpha-web-production"]
	if prod.Spec.Image.Tag != "stage-2" || prod.Annotations[kube.AnnPromotedBuild] != "b2" || prod.Annotations[kube.AnnOwnImage] != "" {
		t.Errorf("production %+v %v", prod.Spec.Image, prod.Annotations)
	}
	if _, err := s.DeployEnvImage(ctx, "alpha", "web", "staging", DeployImageRequest{Tag: "x"}); !errors.Is(err, ErrInvalid) {
		t.Errorf("tag deploy on a built service: %v", err)
	}
}

// `web --env staging` of an env group is the group's clone.
func TestDeployEnvImage_EnvGroup(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	clone := func(e *kube.KusoEnvironment) {
		e.Spec.Service = "alpha-web-staging"
		e.Labels[labelService] = "web-staging"
	}
	s := fakeService(t,
		seedProject("alpha", kube.KusoProjectSpec{}),
		seedService("alpha", "web", kube.KusoServiceSpec{Project: "alpha", Runtime: "image", Image: &kube.KusoImage{Repository: "ghcr.io/acme/web", Tag: "v1"}}),
		seedService("alpha", "web-staging", kube.KusoServiceSpec{Project: "alpha", Runtime: "image", Image: &kube.KusoImage{Repository: "ghcr.io/acme/web", Tag: "v1"}}),
		imageEnv("alpha-web-production", "production", "v1", nil),
		imageEnv("alpha-web-staging-production", "staging", "v1", func(e *kube.KusoEnvironment) {
			clone(e)
			liveOn("ghcr.io/acme/web:v2")(e)
		}),
	)
	out, err := s.DeployEnvImage(ctx, "alpha", "web", "staging", DeployImageRequest{Tag: "v2"})
	if err != nil || out.Service != "web-staging" {
		t.Fatalf("%+v %v", out, err)
	}
	for svc, tag := range map[string]string{"web": "v1", "web-staging": "v2"} {
		got, err := s.GetService(ctx, "alpha", svc)
		if err != nil || got.Spec.Image.Tag != tag {
			t.Errorf("%s spec image %+v %v, want %s", svc, got.Spec.Image, err, tag)
		}
	}
	if out, err = s.PromoteImage(ctx, "alpha", "web", PromoteRequest{From: "staging", AllowExec: true}); err != nil || out.Service != "web" {
		t.Fatalf("%+v %v", out, err)
	}
	if got := envByName(t, s, "alpha", "web")["alpha-web-production"].Spec.Image.Tag; got != "v2" {
		t.Errorf("production %s", got)
	}
}

// Bumping the service's own image left its crons and workers on the old one.
// An env that holds the image behind its release hook must not lead them.
func TestPatchServiceImageMovesWhatFollowsIt(t *testing.T) {
	for _, hook := range []bool{false, true} {
		s := imageDeployService(t, nil, nil)
		if hook {
			if _, err := s.PatchService(context.Background(), "alpha", "web", PatchServiceRequest{Release: &PatchReleaseRequest{Command: []string{"migrate"}}}); err != nil {
				t.Fatal(err)
			}
		}
		follow := &fakePromotions{}
		s.Promotions = follow
		if _, err := s.PatchService(context.Background(), "alpha", "web", PatchServiceRequest{Image: &ServiceImageSpec{Repository: "ghcr.io/acme/web", Tag: "9.9"}}); err != nil {
			t.Fatal(err)
		}
		led := slices.Contains(follow.followed, "alpha-web-production=ghcr.io/acme/web:9.9")
		if led == hook {
			t.Errorf("release hook %v: followed %v", hook, follow.followed)
		}
	}
}

type archRegistry struct {
	fakeRegistry
	archs []string
}

func (r *archRegistry) Archs(context.Context, string, string, []byte) []string { return r.archs }

func TestDeployEnvImage_RecordsAndChecksTheArch(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := imageDeployService(t, nil, nil)
	s.Kube.Clientset = kubefake.NewSimpleClientset(&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "a", Labels: map[string]string{corev1.LabelArchStable: "arm64"}}})
	s.Images = &archRegistry{archs: []string{"amd64"}}
	if _, err := s.DeployEnvImage(ctx, "alpha", "web", "staging", DeployImageRequest{Tag: "v2"}); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "built for amd64, and this cluster only has arm64") {
		t.Fatalf("an image no node can run: %v", err)
	}
	s.Images = &archRegistry{archs: []string{"amd64", "arm64"}}
	if _, err := s.DeployEnvImage(ctx, "alpha", "web", "staging", DeployImageRequest{Tag: "v2"}); err != nil {
		t.Fatal(err)
	}
	env, err := s.Kube.GetKusoEnvironment(ctx, "kuso", "alpha-web-staging")
	if err != nil {
		t.Fatal(err)
	}
	if got := env.Spec.Image.RunsOn(); !slices.Equal(got, []string{"amd64", "arm64"}) {
		t.Errorf("recorded archs = %v", got)
	}
}
