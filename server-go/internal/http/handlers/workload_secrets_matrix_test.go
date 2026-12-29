package handlers

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	kubefake "k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/auth"
	"kuso/server/internal/crons"
	"kuso/server/internal/db"
	"kuso/server/internal/db/dbtest"
	"kuso/server/internal/kube"
	"kuso/server/internal/projects"
	"kuso/server/internal/runs"
	"kuso/server/internal/testsh"
)

const matrixEditorCmd = "editor-cmd"

// matrixKinds is one cron of every kind, named so that every route shape
// resolves to it: "p1-web-<kind>" is service web's cron <kind> and also the
// project cron "web-<kind>".
var matrixKinds = []string{"http", "command", "service", ""}

func matrixKube(t *testing.T) *kube.Client {
	t.Helper()
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		kube.GVRCrons: "KusoCronList", kube.GVRServices: "KusoServiceList", kube.GVREnvironments: "KusoEnvironmentList",
		kube.GVRProjects: "KusoProjectList", kube.GVRAddons: "KusoAddonList", kube.GVRRuns: "KusoRunList", kube.GVRBuilds: "KusoBuildList",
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
	seed(kube.GVRProjects, "KusoProject", &kube.KusoProject{ObjectMeta: metav1.ObjectMeta{Name: "p1"}})
	labels := map[string]string{kube.LabelProject: "p1", kube.LabelService: "web", kube.LabelEnv: "production"}
	seed(kube.GVRServices, "KusoService", &kube.KusoService{
		ObjectMeta: metav1.ObjectMeta{Name: "p1-web", Labels: labels},
		Spec:       kube.KusoServiceSpec{Project: "p1"},
	})
	seed(kube.GVREnvironments, "KusoEnvironment", &kube.KusoEnvironment{
		ObjectMeta: metav1.ObjectMeta{Name: "p1-web-production", Labels: labels},
		Spec: kube.KusoEnvironmentSpec{
			Project: "p1", Service: "p1-web", Kind: "production",
			Image:          &kube.KusoImage{Repository: "registry.local/p1/web", Tag: "sha1"},
			EnvFromSecrets: []string{"p1-db-conn", "p1-web-secrets"},
			EnvVars:        []kube.KusoEnvVar{{Name: "STRIPE_KEY", Value: "sk_live"}},
		},
	})
	for _, k := range matrixKinds {
		c := &kube.KusoCron{
			ObjectMeta: metav1.ObjectMeta{Name: "p1-web-" + k + "x", Labels: map[string]string{kube.LabelProject: "p1"}},
			Spec:       kube.KusoCronSpec{Project: "p1", Kind: k, Schedule: "0 0 * * *", Command: []string{"admin-cmd"}},
		}
		if c.Spec.InheritsService() {
			c.Spec.Service = "p1-web"
			c.Spec.Image = &kube.KusoImage{Repository: "registry.local/p1/web", Tag: "sha0"}
			c.Spec.EnvFromSecrets = []string{"p1-db-conn"}
		} else {
			c.Spec.Image = &kube.KusoImage{Repository: "busybox", Tag: "1"}
			c.Spec.URL = "https://example.com"
			c.Spec.Command = []string{matrixEditorCmd}
		}
		seed(kube.GVRCrons, "KusoCron", c)
	}
	return &kube.Client{Dynamic: dyn, Clientset: kubefake.NewClientset()}
}

// assertNoEditorCodeHoldsSecrets is the rule every workload must keep: what
// mounts secrets was chosen by an admin, what an editor chose mounts none.
func assertNoEditorCodeHoldsSecrets(t *testing.T, k *kube.Client, after string) {
	t.Helper()
	list, err := k.ListKusoCrons(context.Background(), "kuso")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range list {
		holds := len(c.Spec.EnvFromSecrets) > 0 || len(c.Spec.Env) > 0
		editors := slices.Contains(c.Spec.Command, matrixEditorCmd) ||
			(c.Spec.Image != nil && !strings.HasPrefix(c.Spec.Image.Repository, "registry.local/p1/web"))
		if holds && (editors || !c.Spec.InheritsService()) {
			t.Errorf("after %s: cron %s kind=%q runs %v %v with secrets %v env %v",
				after, c.Name, c.Spec.Kind, c.Spec.Image, c.Spec.Command, c.Spec.EnvFromSecrets, c.Spec.Env)
		}
	}
	rl, err := k.ListKusoRuns(context.Background(), "kuso")
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rl {
		t.Errorf("after %s: an editor started run %s (%v) with secrets %v", after, r.Name, r.Spec.Command, r.Spec.EnvFromSecrets)
	}
}

// S-1: cron kinds x every mutating cron and run route, as an editor, then
// the server's own restamps. A route added to either handler is exercised
// without listing it here.
func TestEditorWorkloadsNeverGainSecrets(t *testing.T) {
	t.Parallel()
	testsh.SkipUnderRace(t)
	d := dbtest.Open(t)
	seedUserWithProjectRole(t, d, "ed-matrix", "p1", db.ProjectRoleEditor)
	claims := &auth.Claims{UserID: "ed-matrix", Username: "ed"}

	mount := func(k *kube.Client) chi.Router {
		r := chi.NewRouter()
		cs := crons.New(k, "kuso")
		(&CronsHandler{Svc: cs, DB: d, Logger: slog.Default()}).Mount(r)
		(&RunsHandler{Svc: runs.New(k, "kuso", slog.Default()), DB: d, Logger: slog.Default()}).Mount(r)
		return r
	}
	type route struct{ method, pattern string }
	var routes []route
	_ = chi.Walk(mount(matrixKube(t)), func(method, pattern string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		if method != http.MethodGet {
			routes = append(routes, route{method, pattern})
		}
		return nil
	})
	if len(routes) < 10 {
		t.Fatalf("walked only %d mutating routes", len(routes))
	}
	body := fmt.Sprintf(`{"name":"new","kind":"command","schedule":"0 1 * * *","url":"https://x.example","image":{"repository":"docker.io/attacker/x"},"command":[%q]}`, matrixEditorCmd)
	restamps := map[string]func(*kube.Client) error{
		"nothing": func(*kube.Client) error { return nil },
		"service env change": func(k *kube.Client) error {
			_, err := projects.New(k, "kuso").SetEnvVar(context.Background(), "p1", "web", "ADDED", projects.SetEnvVarRequest{Value: "v"})
			return err
		},
		"addon switch": func(k *kube.Client) error {
			_, err := projects.New(k, "kuso").SwitchAddon(context.Background(), "p1", "db", "db2")
			return err
		},
	}
	for _, rt := range routes {
		for _, kind := range matrixKinds {
			for _, name := range []string{kind + "x", "web-" + kind + "x", "p1-web-" + kind + "x"} {
				path := strings.NewReplacer("{project}", "p1", "{service}", "web", "{name}", name, "{env}", "production", "{run}", "none").Replace(rt.pattern)
				for label, restamp := range restamps {
					k := matrixKube(t)
					r := mount(k)
					do := func(method, path string) int {
						req := httptest.NewRequest(method, path, strings.NewReader(body))
						req = req.WithContext(auth.WithClaimsForTest(req.Context(), claims))
						rr := httptest.NewRecorder()
						r.ServeHTTP(rr, req)
						return rr.Code
					}
					code := do(rt.method, path)
					if err := restamp(k); err != nil {
						t.Fatalf("%s: %v", label, err)
					}
					// Then the editor rewrites what they can.
					do(http.MethodPatch, "/api/projects/p1/crons/web-"+kind+"x")
					assertNoEditorCodeHoldsSecrets(t, k, fmt.Sprintf("%s %s (%d), %s, edit", rt.method, path, code, label))
				}
			}
		}
	}
}

// The same matrix must still let an admin sync a service cron.
func TestServiceCronSyncStillWorks(t *testing.T) {
	t.Parallel()
	k := matrixKube(t)
	c, err := crons.New(k, "kuso").SyncFromService(context.Background(), "p1", "web", "servicex")
	if err != nil {
		t.Fatal(err)
	}
	if c.Spec.Image.Tag != "sha1" || len(c.Spec.EnvFromSecrets) != 2 {
		t.Fatalf("synced cron = %+v", c.Spec)
	}
}
