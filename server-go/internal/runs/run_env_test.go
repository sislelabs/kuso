package runs

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	dynamicfake "k8s.io/client-go/dynamic/fake"

	"kuso/server/internal/kube"
)

type runEnvOpt func(*kube.KusoEnvironment)

func runEnvService(t *testing.T, envs []*kube.KusoEnvironment, addons map[string]string) *Service {
	t.Helper()
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		kube.GVRRuns: "KusoRunList", kube.GVRServices: "KusoServiceList",
		kube.GVREnvironments: "KusoEnvironmentList", kube.GVRAddons: "KusoAddonList",
	})
	seed := func(gvr schema.GroupVersionResource, kind string, obj any) {
		m, err := runtime.DefaultUnstructuredConverter.ToUnstructured(obj)
		if err != nil {
			t.Fatal(err)
		}
		u := &unstructured.Unstructured{Object: m}
		u.SetGroupVersionKind(gvr.GroupVersion().WithKind(kind))
		u.SetNamespace("kuso")
		if err := dyn.Tracker().Create(gvr, u, "kuso"); err != nil {
			t.Fatal(err)
		}
	}
	for _, n := range []string{"alpha-web", "alpha-web-staging"} {
		seed(kube.GVRServices, "KusoService", &kube.KusoService{
			ObjectMeta: metav1.ObjectMeta{Name: n}, Spec: kube.KusoServiceSpec{Project: "alpha", PlatformAPIEgress: true},
		})
	}
	for _, e := range envs {
		seed(kube.GVREnvironments, "KusoEnvironment", e)
	}
	for name, label := range addons {
		a := &kube.KusoAddon{ObjectMeta: metav1.ObjectMeta{Name: name, Labels: map[string]string{kube.LabelProject: "alpha"}},
			Spec: kube.KusoAddonSpec{Project: "alpha", Kind: "postgres"}}
		if strings.Contains(name, "cache") {
			a.Spec.Kind = "redis"
		}
		if strings.Contains(name, "media") {
			a.Spec.Kind = "s3"
		}
		if label != "" {
			a.Labels[kube.LabelEnv] = label
		}
		seed(kube.GVRAddons, "KusoAddon", a)
	}
	return New(&kube.Client{Dynamic: dyn}, "kuso", slog.New(slog.DiscardHandler))
}

func runEnv(name, service, label, kind string, opts ...runEnvOpt) *kube.KusoEnvironment {
	e := &kube.KusoEnvironment{
		ObjectMeta: metav1.ObjectMeta{Name: name, UID: types.UID("uid-" + name), Labels: map[string]string{
			kube.LabelProject: "alpha", kube.LabelService: service, kube.LabelEnv: label,
		}},
		Spec: kube.KusoEnvironmentSpec{
			Project: "alpha", Service: "alpha-" + service, Kind: kind, EnvScope: label,
			Image:          &kube.KusoImage{Repository: "r/alpha/web", Tag: "tag-" + name},
			EnvFromSecrets: []string{name + "-secrets"},
			EnvVars:        []kube.KusoEnvVar{{Name: "WHO", Value: name}},
			Placement:      &kube.KusoPlacement{Nodes: []string{"node-" + name}},
			PrivateEgress:  true,
		},
	}
	for _, o := range opts {
		o(e)
	}
	return e
}

func mounts(conn ...string) runEnvOpt {
	return func(e *kube.KusoEnvironment) { e.Spec.EnvFromSecrets = append(e.Spec.EnvFromSecrets, conn...) }
}

// A run takes everything from the env it names: image, vars, secrets,
// placement, isolation scope, and no more egress than that env has.
func TestCreate_RunsInNamedEnv(t *testing.T) {
	t.Parallel()
	s := runEnvService(t, []*kube.KusoEnvironment{
		runEnv("alpha-web-production", "web", "production", "production", func(e *kube.KusoEnvironment) { e.Spec.PrivateEgress = false }),
		runEnv("alpha-web-qa", "web", "qa", "custom"),
		runEnv("alpha-web-staging-production", "web-staging", "staging", "production"),
		runEnv("alpha-web-pr-7", "web", "preview-pr-7", "preview"),
	}, map[string]string{"alpha-db": "", "alpha-db-qa": "qa"})
	for _, c := range []struct{ service, env, wantEnv, wantLabel, wantSvc string }{
		{"web", "", "alpha-web-production", "production", "alpha-web"},
		{"web", "production", "alpha-web-production", "production", "alpha-web"},
		{"web", "qa", "alpha-web-qa", "qa", "alpha-web"},
		{"web", "staging", "alpha-web-staging-production", "staging", "alpha-web-staging"},
		{"web-staging", "", "alpha-web-staging-production", "staging", "alpha-web-staging"},
		{"web", "preview-pr-7", "alpha-web-pr-7", "preview-pr-7", "alpha-web"},
		{"web", "alpha-web-qa", "alpha-web-qa", "qa", "alpha-web"},
	} {
		time.Sleep(2 * time.Millisecond) // run names carry a millisecond
		run, err := s.Create(t.Context(), "alpha", c.service, CreateRunRequest{Command: []string{"true"}, Environment: c.env})
		if err != nil {
			t.Errorf("%s --env %q: %v", c.service, c.env, err)
			continue
		}
		if run.Annotations[AnnRunEnv] != c.wantEnv || run.Annotations[AnnRunEnvLabel] != c.wantLabel || run.Spec.Service != c.wantSvc || run.Labels[kube.LabelService] != c.wantSvc {
			t.Errorf("%s --env %q ran as %s/%s of %s", c.service, c.env, run.Annotations[AnnRunEnv], run.Annotations[AnnRunEnvLabel], run.Spec.Service)
		}
		if run.Spec.Image.Tag != "tag-"+c.wantEnv || run.Spec.EnvFromSecrets[0] != c.wantEnv+"-secrets" || run.Spec.Env[0].Value != c.wantEnv ||
			run.Spec.Placement.Nodes[0] != "node-"+c.wantEnv || run.Spec.EnvScope != c.wantLabel {
			t.Errorf("%s --env %q took another env's settings: %+v", c.service, c.env, run.Spec)
		}
		prod := c.wantLabel == "production"
		if run.Spec.PrivateEgress == prod || run.Spec.PlatformAPIEgress != prod {
			t.Errorf("%s --env %q egress private=%v platform=%v", c.service, c.env, run.Spec.PrivateEgress, run.Spec.PlatformAPIEgress)
		}
		if owned := len(run.OwnerReferences) == 1 && string(run.OwnerReferences[0].UID) == "uid-"+c.wantEnv; owned == prod {
			t.Errorf("%s --env %q owners: %+v", c.service, c.env, run.OwnerReferences)
		}
		if got, err := s.RunEnv(t.Context(), "alpha", run.Name); err != nil || got.Name != c.wantEnv {
			t.Errorf("RunEnv(%s) = %v, %v", run.Name, got, err)
		}
	}
	for env, want := range map[string]int{"qa": 2, "staging": 2, "production": 2, "preview-pr-7": 1} {
		e, err := s.ResolveEnv(t.Context(), "alpha", "web", env)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := s.ListInEnv(t.Context(), "alpha", e); err != nil || len(got) != want {
			t.Errorf("ListInEnv(%s) = %d runs, want %d (%v)", env, len(got), want, err)
		}
	}
	for _, bad := range []string{"nope", "Bad Name", "build:x"} {
		if _, err := s.Create(t.Context(), "alpha", "web", CreateRunRequest{Command: []string{"true"}, Environment: bad}); !errors.Is(err, ErrNotFound) {
			t.Errorf("env %q: %v, want ErrNotFound", bad, err)
		}
	}
}

func TestCreate_RefusesUnsafeEnvs(t *testing.T) {
	t.Parallel()
	ref := func(secret string) runEnvOpt {
		return func(e *kube.KusoEnvironment) {
			e.Spec.EnvVars = append(e.Spec.EnvVars, kube.KusoEnvVar{Name: "DB", ValueFrom: map[string]any{
				"secretKeyRef": map[string]any{"name": secret, "key": "URL"}}})
		}
	}
	addons := map[string]string{"alpha-db": "", "alpha-cache": "", "alpha-db-qa": "qa", "alpha-media": "", "alpha-media-qa": "qa"}
	for _, c := range []struct {
		name                          string
		env                           *kube.KusoEnvironment
		plain, allowed, isolatedAllow error
	}{
		{"own copy", runEnv("alpha-web-qa", "web", "qa", "custom", mounts("alpha-db-qa-conn")), nil, nil, nil},
		{"production database", runEnv("alpha-web-qa", "web", "qa", "custom", mounts("alpha-db-conn")), ErrConflict, nil, ErrConflict},
		{"production database by reference", runEnv("alpha-web-qa", "web", "qa", "custom", ref("alpha-db-conn")), ErrConflict, nil, ErrConflict},
		{"production cache", runEnv("alpha-web-qa", "web", "qa", "custom", mounts("alpha-cache-conn")), nil, nil, ErrConflict},
		{"production bucket, read-only", runEnv("alpha-web-qa", "web", "qa", "custom", mounts("alpha-media-readonly")), nil, nil, ErrConflict},
		{"production bucket, read-only by reference", runEnv("alpha-web-qa", "web", "qa", "custom", ref("alpha-media-readonly")), nil, nil, ErrConflict},
		{"own bucket, read-only", runEnv("alpha-web-qa", "web", "qa", "custom", mounts("alpha-media-qa-readonly")), nil, nil, nil},
		{"unlabelled named env", runEnv("alpha-web-qa", "web", "", "custom", mounts("alpha-db-conn")), ErrConflict, nil, ErrConflict},
		{"no image", runEnv("alpha-web-qa", "web", "qa", "custom", func(e *kube.KusoEnvironment) { e.Spec.Image = nil }), ErrInvalid, ErrInvalid, ErrInvalid},
		{"deleting", runEnv("alpha-web-qa", "web", "qa", "custom", func(e *kube.KusoEnvironment) {
			now := metav1.Now()
			e.DeletionTimestamp, e.Finalizers = &now, []string{"x"}
		}), ErrConflict, ErrConflict, ErrConflict},
		{"production itself", runEnv("alpha-web-qa", "web", "production", "production", mounts("alpha-db-conn")), nil, nil, nil},
	} {
		s := runEnvService(t, []*kube.KusoEnvironment{c.env}, addons)
		for _, req := range []struct {
			what string
			want error
			r    CreateRunRequest
		}{
			{"plain", c.plain, CreateRunRequest{}},
			{"allowed", c.allowed, CreateRunRequest{AllowProductionData: true}},
			{"isolated", c.isolatedAllow, CreateRunRequest{AllowProductionData: true, Isolated: true}},
		} {
			time.Sleep(2 * time.Millisecond)
			req.r.Command, req.r.Environment = []string{"true"}, "alpha-web-qa"
			_, err := s.Create(context.Background(), "alpha", "web", req.r)
			if !errors.Is(err, req.want) || (req.want == nil) != (err == nil) {
				t.Errorf("%s, %s: %v, want %v", c.name, req.what, err, req.want)
			}
		}
	}
}

// Both come from the request's path and token, never its body.
func TestServerSetFieldsNotInBody(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"Isolated", "Environment"} {
		if f, _ := reflect.TypeOf(CreateRunRequest{}).FieldByName(name); f.Tag.Get("json") != "-" {
			t.Errorf("CreateRunRequest.%s is readable from the body", name)
		}
	}
}

// A run copies the env's secrets, so the run CRD has to accept every name
// the env CRD does.
func TestRunCRDAcceptsEnvSecrets(t *testing.T) {
	t.Parallel()
	const dir = "../../../operator/config/crd/bases/application.kuso.sislelabs.com_"
	pattern := regexp.MustCompile(`envFromSecrets:[\s\S]*?pattern: "([^"]+)"`)
	ref := regexp.MustCompile(`secretKeyRef:[\s\S]*?pattern: "([^"]+)"`)
	read := func(kind string, re *regexp.Regexp) *regexp.Regexp {
		raw, err := os.ReadFile(dir + kind + ".yaml")
		if err != nil {
			t.Fatal(err)
		}
		m := re.FindSubmatch(raw)
		if m == nil {
			t.Fatalf("%s: no pattern", kind)
		}
		return regexp.MustCompile(string(m[1]))
	}
	for _, name := range []string{"p-db-conn", "p-shared", "kuso-instance-shared", "p-web-secrets", "p-s3-readonly"} {
		if read("kusoenvironments", pattern).MatchString(name) && !read("kusoruns", pattern).MatchString(name) {
			t.Errorf("an env may mount %s, a run may not", name)
		}
		if read("kusoenvironments", ref).MatchString(name) && !read("kusoruns", ref).MatchString(name) {
			t.Errorf("an env may reference %s, a run may not", name)
		}
	}
}

func TestEnvOfOldRuns(t *testing.T) {
	t.Parallel()
	if got := EnvOf(&kube.KusoRun{Spec: kube.KusoRunSpec{Service: "alpha-web"}}); got != "alpha-web-production" {
		t.Errorf("EnvOf = %q", got)
	}
}
