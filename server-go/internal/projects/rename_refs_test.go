package projects

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"

	"kuso/server/internal/kube"
)

func renameVars(t *testing.T, vars []kube.KusoEnvVar) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, v := range vars {
		out[v.Name] = v.Value
	}
	return out
}

func TestRenameService_ReferencesFollowToTheNewAddress(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const suffix = ".kuso.svc.cluster.local"
	api := seedEnv("alpha", "api", "production", "main", "alpha-api-production")
	if err := setEnvHostInSeed(api, "api.shop.example.com"); err != nil {
		t.Fatal(err)
	}
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "alpha-web-secrets", Namespace: "kuso", Labels: map[string]string{labelProject: "alpha", labelService: "web"}},
		Data:       map[string][]byte{"TYPED": []byte("http://alpha-api-production" + suffix), "OTHER": []byte("x")},
	}
	s := fakeServiceWithSecrets(t, []runtime.Object{secret},
		seedProject("alpha", kube.KusoProjectSpec{BaseDomain: "shop.example.com"}),
		seedService("alpha", "api", kube.KusoServiceSpec{Project: "alpha", Port: 3000}),
		api,
		// Shares the renamed service's name as a prefix.
		seedService("alpha", "api-v2", kube.KusoServiceSpec{Project: "alpha"}),
		seedEnv("alpha", "api-v2", "production", "main", "alpha-api-v2-production"),
		seedService("alpha", "web", kube.KusoServiceSpec{Project: "alpha", Port: 8080}),
		seedEnv("alpha", "web", "production", "main", "alpha-web-production"),
		seedEnv("alpha", "web", "staging", "stage", "alpha-web-staging"),
		// An address of api in this scope would read like api-v2's.
		seedEnv("alpha", "web", "v2-production", "v2", "alpha-web-v2-production"),
		typedSeed(kube.GVRCrons, "KusoCron", "alpha-ping", &kube.KusoCron{
			ObjectMeta: metav1.ObjectMeta{Name: "alpha-ping", Namespace: "kuso", Labels: map[string]string{labelProject: "alpha"}},
			Spec:       kube.KusoCronSpec{Project: "alpha", Kind: "http", URL: "http://alpha-api-production" + suffix + "/tick", Schedule: "* * * * *"},
		}),
	)
	if err := s.SetEnv(ctx, "alpha", "web", []EnvVar{
		{Name: "API_URL", Value: "${{ api.URL }}"},
		{Name: "API_PUBLIC", Value: "${{ api.PUBLIC_URL }}"},
		{Name: "V2_URL", Value: "${{ api-v2.URL }}"},
		{Name: "SHORT", Value: "http://alpha-api-production:80/v1"},
		{Name: "MIXED", Value: "a=alpha-api-production.kuso.svc:80,b=x.alpha-api-production" + suffix},
		{Name: "WORD", Value: "alpha-api-production"},
	}); err != nil {
		t.Fatal(err)
	}
	if got := renameVars(t, envByName(t, s, "alpha", "web")["alpha-web-staging"].Spec.EnvVars)["API_URL"]; got != "http://alpha-api-staging"+suffix {
		t.Fatalf("staging refers to %q before the rename", got)
	}

	res, err := s.RenameService(ctx, "alpha", "api", "backend")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"API_URL":    "http://alpha-backend-production" + suffix,
		"API_PUBLIC": "http://backend.shop.example.com",
		"V2_URL":     "http://alpha-api-v2-production" + suffix,
		"SHORT":      "http://alpha-backend-production:80/v1",
		"MIXED":      "a=alpha-backend-production.kuso.svc:80,b=x.alpha-api-production" + suffix,
		"WORD":       "alpha-api-production",
	}
	check := func(when string) {
		t.Helper()
		web, err := s.GetService(ctx, "alpha", "web")
		if err != nil {
			t.Fatal(err)
		}
		envs := envByName(t, s, "alpha", "web")
		for where, vars := range map[string][]kube.KusoEnvVar{"service": web.Spec.EnvVars, "production": envs["alpha-web-production"].Spec.EnvVars} {
			got := renameVars(t, vars)
			for k, v := range want {
				if got[k] != v {
					t.Errorf("%s, %s: %s = %q, want %q", when, where, k, got[k], v)
				}
			}
		}
		if got := renameVars(t, envs["alpha-web-staging"].Spec.EnvVars)["API_URL"]; got != "http://alpha-backend-staging"+suffix {
			t.Errorf("%s: staging refers to %q", when, got)
		}
	}
	check("after the rename")
	port := int32(8081)
	if _, err := s.PatchService(ctx, "alpha", "web", PatchServiceRequest{Port: &port}); err != nil {
		t.Fatal(err)
	}
	check("after the next save")

	cron, err := s.Kube.GetKusoCron(ctx, "kuso", "alpha-ping")
	if err != nil {
		t.Fatal(err)
	}
	if cron.Spec.URL != "http://alpha-backend-production"+suffix+"/tick" {
		t.Errorf("cron calls %q", cron.Spec.URL)
	}

	listed := map[string][]string{}
	for _, u := range res.References.Updated {
		listed[u.Kind+" "+u.Name] = u.Vars
	}
	changed := []string{"API_URL", "API_PUBLIC", "SHORT", "MIXED"}
	if wantListed := map[string][]string{"service web": changed, "environment web-production": changed, "environment web-staging": changed, "environment web-v2-production": changed[1:], "cron ping": {"url"}}; !reflect.DeepEqual(listed, wantListed) {
		t.Errorf("updated = %v, want %v", listed, wantListed)
	}
	if wantLeft := []RenameRef{{Kind: "secret", Name: "alpha-web-secrets", Vars: []string{"TYPED"}}}; !reflect.DeepEqual(res.References.Remaining, wantLeft) {
		t.Errorf("remaining = %v, want %v", res.References.Remaining, wantLeft)
	}
	if raw, _ := json.Marshal(res); !strings.Contains(string(raw), `"name":"alpha-backend"`) || !strings.Contains(string(raw), `"references"`) {
		t.Errorf("the answer lacks the service or the references: %s", raw)
	}
}

func TestRenameService_FinishingACutOffRenameMovesReferences(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const oldURL, newURL = "http://alpha-api-production.kuso.svc.cluster.local", "http://alpha-backend-production.kuso.svc.cluster.local"
	s := fakeService(t,
		seedProject("alpha", kube.KusoProjectSpec{}),
		seedService("alpha", "api", kube.KusoServiceSpec{Project: "alpha", EnvVars: []kube.KusoEnvVar{{Name: "SELF", Value: oldURL}}}),
		seedEnv("alpha", "api", "production", "main", "alpha-api-production"),
		seedService("alpha", "web", kube.KusoServiceSpec{Project: "alpha", EnvVars: []kube.KusoEnvVar{{Name: "API_URL", Value: oldURL}}}),
	)
	old, err := s.Kube.GetKusoService(ctx, "kuso", "alpha-api")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Kube.CreateKusoService(ctx, "kuso", &kube.KusoService{
		ObjectMeta: metav1.ObjectMeta{Name: "alpha-backend", Labels: copyLabelsWithService(old.Labels, "alpha", "backend"), Annotations: map[string]string{annRenamedFrom: "api"}},
		Spec:       old.Spec,
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.Kube.MarkServiceRenamed(ctx, "kuso", old, "backend"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RenameService(ctx, "alpha", "api", "backend"); err != nil {
		t.Fatal(err)
	}
	for name, key := range map[string]string{"web": "API_URL", "backend": "SELF"} {
		svc, err := s.GetService(ctx, "alpha", name)
		if err != nil {
			t.Fatal(err)
		}
		if got := renameVars(t, svc.Spec.EnvVars)[key]; got != newURL {
			t.Errorf("%s: %s = %q, want %q", name, key, got, newURL)
		}
	}
}
