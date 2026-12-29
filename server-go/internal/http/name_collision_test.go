package http

import (
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"kuso/server/internal/builds"
	"kuso/server/internal/db"
	"kuso/server/internal/kube"
	"kuso/server/internal/testsh"
)

// Kuso names a service's objects by concatenation, so in the home namespace
// project "alpha-web" with service "staging" names what belongs to alpha's
// service "web-staging" (and "qa" what belongs to alpha's env web/qa). A
// project admin of alpha-web who holds nothing on alpha calls every project
// route of the real router with those names: none may hand out a value of
// alpha's or change an object of alpha's.
func TestCollidingNamesNeverReachAnotherProject(t *testing.T) {
	t.Parallel()
	testsh.SkipUnderRace(t)
	g, d := personRig(t)
	ctx := t.Context()
	if _, err := d.ExecContext(ctx, `INSERT INTO "User" (id, username, email, password, "isActive", provider, "createdAt", "updatedAt")
		VALUES ('mallory', 'mallory', 'mallory@example.com', 'h', true, 'local', NOW(), NOW())`); err != nil {
		t.Fatal(err)
	}
	all := []string{}
	if _, err := d.SetProjectGrant(ctx, "alpha-web", "mallory", "", db.ProjectRoleAdmin, &all); err != nil {
		t.Fatal(err)
	}
	seed := func(gvr schema.GroupVersionResource, kind, name string, labels map[string]string, obj any) {
		t.Helper()
		m, err := runtime.DefaultUnstructuredConverter.ToUnstructured(obj)
		if err != nil {
			t.Fatal(err)
		}
		u := &unstructured.Unstructured{Object: m}
		u.SetGroupVersionKind(gvr.GroupVersion().WithKind(kind))
		u.SetName(name)
		u.SetNamespace("kuso")
		u.SetLabels(labels)
		if err := g.dyn.Tracker().Create(gvr, u, "kuso"); err != nil {
			t.Fatal(err)
		}
	}
	seed(kube.GVRProjects, "KusoProject", "alpha-web", nil, &kube.KusoProject{Spec: kube.KusoProjectSpec{
		DefaultRepo: &kube.KusoRepoRef{URL: "https://github.com/mallory/m", DefaultBranch: "main"}}})
	seed(kube.GVRServices, "KusoService", "alpha-web-qa", map[string]string{kube.LabelProject: "alpha-web"},
		&kube.KusoService{Spec: kube.KusoServiceSpec{Project: "alpha-web",
			EnvVars: []kube.KusoEnvVar{{Name: "QA_KEY", Source: "managed-secret"}}}})
	seed(kube.GVREnvironments, "KusoEnvironment", "alpha-web-qa-production",
		map[string]string{kube.LabelProject: "alpha-web", kube.LabelService: "qa", kube.LabelEnv: "production"},
		&kube.KusoEnvironment{Spec: kube.KusoEnvironmentSpec{Project: "alpha-web", Service: "alpha-web-qa", Kind: "production", Branch: "main",
			// What AddService mounts for alpha-web/qa: alpha's env secret.
			EnvFromSecrets: []string{kube.ServiceSecretName("alpha-web", "qa")}}})

	// alpha's per-service Secrets under the names alpha-web's would have.
	// Quoted where the bare value is part of a Secret name.
	values := []string{`"service-secret"`, `"qa-secret"`, "prod-password", "qa-password", "dev-password", `"shared-secret"`}
	for _, svc := range []string{"web-staging", "web-qa"} {
		for _, name := range []string{
			builds.DeployHookSecretName("alpha", svc), "alpha-" + svc + "-repo-token",
			kube.VarHistorySecretName("alpha", svc), kube.ConfigHistorySecretName("alpha", svc), kube.ServiceSecretName("alpha", svc),
		} {
			if name == "alpha-web-qa-secrets" { // already there: env qa of web
				continue
			}
			v := "alpha-value-" + name
			values = append(values, v)
			if _, err := g.cs.CoreV1().Secrets("kuso").Create(ctx, &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "kuso",
					Labels: map[string]string{kube.LabelProject: "alpha", kube.LabelService: svc}},
				Data: map[string][]byte{"TOKEN": []byte(v), "token": []byte(v), "KEY": []byte(v)},
			}, metav1.CreateOptions{}); err != nil {
				t.Fatal(err)
			}
		}
	}

	alphas := func() string {
		var out []string
		secs, err := g.cs.CoreV1().Secrets("kuso").List(ctx, metav1.ListOptions{})
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range secs.Items {
			if s.Labels[kube.LabelProject] == "alpha" {
				b, _ := json.Marshal(struct {
					L map[string]string
					D map[string][]byte
				}{s.Labels, s.Data})
				out = append(out, "Secret "+s.Name+" "+string(b))
			}
		}
		for _, gvr := range []schema.GroupVersionResource{kube.GVRProjects, kube.GVRServices, kube.GVREnvironments, kube.GVRAddons, kube.GVRCrons, kube.GVRRuns, kube.GVRBuilds} {
			list, err := g.dyn.Resource(gvr).Namespace("kuso").List(ctx, metav1.ListOptions{})
			if err != nil {
				t.Fatal(err)
			}
			for _, u := range list.Items {
				p, _, _ := unstructured.NestedString(u.Object, "spec", "project")
				if u.GetLabels()[kube.LabelProject] == "alpha" || p == "alpha" || u.GetName() == "alpha" {
					b, _ := json.Marshal(u.Object["spec"])
					out = append(out, fmt.Sprintf("%s %s %v %s %s", gvr.Resource, u.GetName(), u.GetLabels(), u.GetAnnotations(), b))
				}
			}
		}
		slices.Sort(out)
		return strings.Join(out, "\n")
	}
	before := alphas()
	tok := g.session(t, "mallory", nil)
	copied := map[string]bool{}
	try := func(method, path, body string) {
		t.Helper()
		w := call(g.r, tok, method, path, body)
		for _, v := range values {
			if strings.Contains(w.Body.String(), v) {
				t.Errorf("%s %s %s: answered alpha's %q: %d %.300s", method, path, body, v, w.Code, w.Body)
			}
		}
		secs, err := g.cs.CoreV1().Secrets("kuso").List(ctx, metav1.ListOptions{})
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range secs.Items {
			if s.Labels[kube.LabelProject] == "alpha" || copied[s.Name] {
				continue
			}
			for k, d := range s.Data {
				for _, v := range values {
					if strings.Contains(string(d), strings.Trim(v, `"`)) {
						t.Errorf("%s %s %s: copied alpha's %q into %s[%s]", method, path, body, v, s.Name, k)
						copied[s.Name] = true
					}
				}
			}
		}
		if now := alphas(); now != before {
			b, a := strings.Split(before, "\n"), strings.Split(now, "\n")
			gone := slices.DeleteFunc(slices.Clone(b), func(l string) bool { return slices.Contains(a, l) })
			added := slices.DeleteFunc(slices.Clone(a), func(l string) bool { return slices.Contains(b, l) })
			t.Errorf("%s %s %s changed alpha's objects (%d %.200s):\n-%s\n+%s", method, path, body, w.Code, w.Body,
				strings.Join(gone, "\n-"), strings.Join(added, "\n+"))
			before = now
		}
	}
	checked := 0
	routes := walkRoutes(t, g.r)
	// Reads first, deletes last and the project's own delete after them:
	// each takes away what the ones after it act on.
	rank := func(r route) int {
		switch {
		case r.String() == "DELETE /api/projects/{project}":
			return 3
		case r.method == "DELETE":
			return 2
		case r.method == "GET":
			return 0
		}
		return 1
	}
	slices.SortStableFunc(routes, func(a, b route) int { return rank(a) - rank(b) })
	for _, rt := range routes {
		if !strings.Contains(rt.pattern, "{project}") || slices.Contains(publicRoutes, rt.String()) {
			continue
		}
		for _, svc := range []string{"staging", "qa"} {
			for _, env := range []string{"", "production", "qa", "staging"} {
				if env == "" && strings.Contains(rt.pattern, "{env}") {
					continue
				}
				vars := map[string]string{"project": "alpha-web", "service": svc, "env": env, "name": svc, "addon": svc,
					"volume": "data", "build": "b-prod", "run": "r-prod", "key": "KEY"}
				path := fill(rt.pattern, vars) + "?reveal=true"
				if env != "" && !strings.Contains(rt.pattern, "{env}") {
					path += "&env=" + url.QueryEscape(env)
				}
				for _, body := range []string{
					`{"env":"` + env + `","key":"KEY","value":"x","rotate":true}`,
					`{"branch":"main","name":"` + svc + `"}`,
					`{}`,
				} {
					try(rt.method, path, body)
					checked++
				}
			}
		}
	}
	if checked < 1000 {
		t.Fatalf("only %d requests made", checked)
	}
}
