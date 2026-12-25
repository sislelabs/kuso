package builds

import (
	"context"
	"errors"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/kube"
)

func promoEnv(group, branch, tag, build string) *kube.KusoEnvironment {
	return &kube.KusoEnvironment{
		ObjectMeta: metav1.ObjectMeta{
			Name: "alpha-web-" + group, Namespace: "kuso",
			Labels:      map[string]string{kube.LabelProject: "alpha", kube.LabelService: "web", kube.LabelEnv: group},
			Annotations: map[string]string{annPromotedBuild: build},
		},
		Spec: kube.KusoEnvironmentSpec{Project: "alpha", Service: "alpha-web", Branch: branch,
			Image: &kube.KusoImage{Repository: RegistryHost + "/alpha/web", Tag: tag}},
	}
}

func promoBuild(mut func(*kube.KusoBuild)) seed {
	b := &kube.KusoBuild{
		ObjectMeta: metav1.ObjectMeta{Name: "b1", Namespace: "kuso", Annotations: map[string]string{annPhase: "succeeded"}},
		Spec: kube.KusoBuildSpec{Project: "alpha", Service: "alpha-web", Branch: "develop",
			Image:    &kube.KusoImage{Repository: RegistryHost + "/alpha/web", Tag: "t1"},
			BuildEnv: map[string]string{"APP_NAME": "shop", "DATABASE_URL": BuildEnvSecretRef("alpha-db-staging-conn", "DATABASE_URL")}},
	}
	mut(b)
	return seedBuild(b)
}

type archive map[string]ArchivedBuildImage

func (a archive) GetBuildImage(_ context.Context, _, name string) (ArchivedBuildImage, bool, error) {
	r, ok := a[name]
	return r, ok, nil
}

func TestCheckPromotable(t *testing.T) {
	t.Parallel()
	svc := func(vars ...kube.KusoEnvVar) seed {
		return typedSeed(kube.GVRServices, "KusoService", &kube.KusoService{
			ObjectMeta: metav1.ObjectMeta{Name: "alpha-web", Namespace: "kuso", Labels: map[string]string{kube.LabelProject: "alpha"}},
			Spec:       kube.KusoServiceSpec{Project: "alpha", EnvVars: vars},
		})
	}
	prod := promoEnv("production", "main", "t0", "b0")
	same := kube.KusoEnvVar{Name: "APP_NAME", Value: "shop"}
	prodBuilt, ownArgs := promoEnv("production", "develop", "t1", "b1"), promoEnv("staging", "develop", "t0", "b0")
	ownArgs.Spec.EnvVars = []kube.KusoEnvVar{same}
	ownArgs.Spec.Overrides = &kube.KusoEnvOverrides{BuildArgs: map[string]string{"MODE": "staging"}}
	cases := []struct {
		name  string
		svc   seed
		mut   func(*kube.KusoBuild)
		from  *kube.KusoEnvironment
		to    *kube.KusoEnvironment
		force bool
		want  error
		msg   string
		cross bool
	}{
		{name: "cross-branch", svc: svc(same), from: promoEnv("staging", "develop", "t1", "b1"), to: prod, cross: true},
		{name: "same branch", svc: svc(same), from: promoEnv("staging", "develop", "t1", "b1"), to: promoEnv("production", "develop", "t0", "b0")},
		{name: "baked value differs", svc: svc(kube.KusoEnvVar{Name: "APP_NAME", Value: "other"}), from: promoEnv("staging", "develop", "t1", "b1"), to: prod, want: ErrInvalid, msg: "APP_NAME"},
		{name: "baked value forced", svc: svc(kube.KusoEnvVar{Name: "APP_NAME", Value: "other"}), from: promoEnv("staging", "develop", "t1", "b1"), to: prod, force: true, cross: true},
		{name: "new literal in production", svc: svc(same, kube.KusoEnvVar{Name: "REGION", Value: "eu"}), from: promoEnv("staging", "develop", "t1", "b1"), to: prod, want: ErrInvalid, msg: "REGION"},
		{name: "public env not substituted in production", svc: svc(same), mut: func(b *kube.KusoBuild) { b.Spec.PublicEnv = []string{"NEXT_PUBLIC_X"} }, from: promoEnv("staging", "develop", "t1", "b1"), to: prod, want: ErrInvalid, msg: "NEXT_PUBLIC_X"},
		{name: "build args of the target's own", svc: svc(same), from: prodBuilt, to: ownArgs, want: ErrInvalid, msg: "MODE"},
		{name: "built with the target's own build args", svc: svc(same), mut: func(b *kube.KusoBuild) { b.Spec.BuildArgs = map[string]string{"MODE": "staging"} }, from: prodBuilt, to: ownArgs},
		{name: "pull request build, even forced", svc: svc(same), mut: func(b *kube.KusoBuild) { b.Annotations[AnnPreviewEnv] = "alpha-web-pr-7" }, from: promoEnv("staging", "develop", "t1", "b1"), to: prod, force: true, want: ErrForbidden},
		{name: "another image than the build's", svc: svc(same), from: promoEnv("staging", "develop", "t9", "b1"), to: prod, force: true, want: ErrInvalid},
		{name: "no build recorded", svc: svc(same), from: promoEnv("staging", "develop", "t1", ""), to: prod, force: true, want: ErrInvalid},
		{name: "another project's build", svc: svc(same), mut: func(b *kube.KusoBuild) { b.Spec.Project = "beta" }, from: promoEnv("staging", "develop", "t1", "b1"), to: prod, force: true, want: ErrNotFound},
		{name: "swept build", svc: svc(same), from: promoEnv("staging", "develop", "old", "gone"), to: prod, want: ErrInvalid, msg: "too old"},
		{name: "swept build forced", svc: svc(same), from: promoEnv("staging", "develop", "old", "gone"), to: prod, force: true, cross: true},
		{name: "swept build of unknown origin", svc: svc(same), from: promoEnv("staging", "develop", "older", "unknown"), to: prod, force: true, want: ErrInvalid},
	}
	none := ""
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if c.mut == nil {
				c.mut = func(*kube.KusoBuild) {}
			}
			s := fakeService(t, seedProject("alpha", "main", "https://github.com/example/alpha", 0), c.svc, promoBuild(c.mut))
			s.RecordLookup = archive{
				"gone":    {Repo: RegistryHost + "/alpha/web", Tag: "old", Phase: "succeeded", Branch: "develop", PreviewEnv: &none},
				"unknown": {Repo: RegistryHost + "/alpha/web", Tag: "older", Phase: "succeeded", Branch: "develop"},
			}
			got, err := s.CheckPromotable(context.Background(), "alpha", c.from, c.to, c.force)
			if !errors.Is(err, c.want) || (c.want == nil && err != nil) {
				t.Fatalf("err %v, want %v", err, c.want)
			}
			if err != nil {
				if !strings.Contains(err.Error(), c.msg) {
					t.Errorf("message %q lacks %q", err, c.msg)
				}
				return
			}
			if got.CrossBranch != c.cross {
				t.Errorf("crossBranch %v", got.CrossBranch)
			}
		})
	}
}

// A promotion waiting for its release hook must not land on top of a newer
// build, or of a rollback.
func TestPromoteAndRollbackDropAPendingPromotion(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	env := promoEnv("production", "main", "t0", "b0")
	env.Annotations[kube.AnnPendingBuild] = "bp"
	env.Spec.PendingImage = &kube.KusoImage{Repository: RegistryHost + "/alpha/web", Tag: "pending"}
	mk := func() *Service {
		return fakeService(t, seedProject("alpha", "main", "https://github.com/example/alpha", 0), seedService("alpha", "web"),
			typedSeed(kube.GVREnvironments, "KusoEnvironment", env),
			promoBuild(func(b *kube.KusoBuild) { b.Spec.Branch = "main" }))
	}
	check := func(s *Service) {
		t.Helper()
		got, err := s.Kube.GetKusoEnvironment(ctx, "kuso", env.Name)
		if err != nil {
			t.Fatal(err)
		}
		if got.Spec.PendingImage != nil || got.Annotations[kube.AnnPendingBuild] != "" {
			t.Errorf("pending promotion kept: %+v %v", got.Spec.PendingImage, got.Annotations)
		}
	}
	s := mk()
	if ok, err := (&Poller{Svc: s}).promoteEnvImageCAS(ctx, "kuso", env.Name, "b1", "2026-12-01T00:00:00Z", &kube.KusoImage{Repository: RegistryHost + "/alpha/web", Tag: "t1"}); err != nil || !ok {
		t.Fatalf("promote: %v %v", ok, err)
	}
	check(s)
	s = mk()
	if _, err := s.Rollback(ctx, "alpha", "web", "production", "b1", RollbackOptions{}); err != nil {
		t.Fatal(err)
	}
	check(s)
}

func TestFollowImage_MovesWorkersOfTheSameEnv(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	worker := &kube.KusoService{
		ObjectMeta: metav1.ObjectMeta{Name: "alpha-jobs", Namespace: "kuso"},
		Spec:       kube.KusoServiceSpec{Project: "alpha", Runtime: "worker", FromService: "web"},
	}
	source := promoEnv("staging", "develop", "v2", "b1")
	source.Spec.Image.Repository = "r"
	s := fakeService(t, seedProject("alpha", "main", "https://github.com/example/alpha", 0), seedService("alpha", "web"),
		typedSeed(kube.GVRServices, "KusoService", worker),
		typedSeed(kube.GVREnvironments, "KusoEnvironment", source),
		seedLabelledEnv("alpha", "jobs", "alpha-jobs-production", "production", "main"),
		seedLabelledEnv("alpha", "jobs", "alpha-jobs-staging", "staging", "develop"))
	if err := s.FollowImage(ctx, source, kube.KusoImage{Repository: "r", Tag: "v2"}, "b1"); err != nil {
		t.Fatal(err)
	}
	st, _ := s.Kube.GetKusoEnvironment(ctx, "kuso", "alpha-jobs-staging")
	prod, _ := s.Kube.GetKusoEnvironment(ctx, "kuso", "alpha-jobs-production")
	if st.Spec.Image == nil || st.Spec.Image.Tag != "v2" || st.Annotations[annPromotedBuild] != "b1" {
		t.Errorf("staging worker %+v %v", st.Spec.Image, st.Annotations)
	}
	if prod.Spec.Image != nil {
		t.Errorf("production worker moved: %+v", prod.Spec.Image)
	}
}

// An env-group copy runs its source's image until it builds its own; that
// image is promotable, and without one the error names the build command.
func TestCheckPromotableEnvGroupCopy(t *testing.T) {
	t.Parallel()
	copyEnv := func(tag string) *kube.KusoEnvironment {
		e := promoEnv("staging", "main", tag, "")
		e.Name = "alpha-web-staging-production"
		e.Labels[kube.LabelService] = "web-staging"
		e.Annotations = map[string]string{annGroupSource: "alpha-web"}
		e.Spec.Service = "alpha-web-staging"
		return e
	}
	svc := typedSeed(kube.GVRServices, "KusoService", &kube.KusoService{
		ObjectMeta: metav1.ObjectMeta{Name: "alpha-web", Namespace: "kuso", Labels: map[string]string{kube.LabelProject: "alpha"}},
		Spec:       kube.KusoServiceSpec{Project: "alpha", EnvVars: []kube.KusoEnvVar{{Name: "APP_NAME", Value: "shop"}}},
	})
	build := promoBuild(func(b *kube.KusoBuild) {
		b.Labels = map[string]string{kube.LabelProject: "alpha", kube.LabelService: "alpha-web"}
		b.Spec.Branch = "main"
	})
	s := fakeService(t, seedProject("alpha", "main", "https://github.com/example/alpha", 0), svc, build)
	prod := promoEnv("production", "main", "t1", "b1")

	got, err := s.CheckPromotable(context.Background(), "alpha", copyEnv("t1"), prod, false)
	if err != nil {
		t.Fatalf("copy running production's build: %v", err)
	}
	if got.Build != "b1" || got.CrossBranch {
		t.Errorf("got %+v, want build b1 on the same branch", got)
	}

	_, err = s.CheckPromotable(context.Background(), "alpha", copyEnv("t-unknown"), prod, false)
	if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "kuso build trigger alpha web --env staging") {
		t.Fatalf("err %v, want the build command", err)
	}
}
