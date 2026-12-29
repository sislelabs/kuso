package handlers

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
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
	"kuso/server/internal/db"
	"kuso/server/internal/db/dbtest"
	"kuso/server/internal/kube"
	"kuso/server/internal/projects"
)

// execPatchKeys says of every PATCH service field whether it can pick code.
// A new field fails TestPatchFieldsClassified until it is listed here.
var execPatchKeys = map[string]bool{
	"runtime": true, "repo": true, "privateSubmodules": true, "dockerfile": true, "image": true, "command": true,
	"release": true, "static": true, "buildpacks": true, "buildArgs": true,
	"files": true,

	"displayName": false, "port": false, "domains": false, "internal": false,
	"privateEgress": false, "platformApiEgress": false, "stopped": false, "scale": false,
	"sleep": false, "placement": false, "volumes": false, // volumes: VolumeExecFields
	"resources": false,
	"previews":  false, "dependencyUpdates": false, "watchPaths": false, "snapshotBeforeDeploy": false,
	"waitForCI": false, "strictBuildSecrets": false, "autoDeployPaused": false,
	"requestLimits": false, "uptime": false, "publicEnv": false, "securityContext": false,
	"healthcheck": false, "tcpLiveness": false, "stopGraceSeconds": false, "verify": false,
}

func TestPatchFieldsClassified(t *testing.T) {
	t.Parallel()
	ty := reflect.TypeFor[projects.PatchServiceRequest]()
	for i := range ty.NumField() {
		key, _, _ := strings.Cut(ty.Field(i).Tag.Get("json"), ",")
		if _, ok := execPatchKeys[key]; !ok {
			t.Errorf("PatchServiceRequest.%s: add %q to execPatchKeys, and to projects.ExecPatchFields if it can pick the code that runs", ty.Field(i).Name, key)
		}
	}
}

// execSeed is a service whose every execution-bearing field an admin set
// to something other than its default.
func execSeed() *kube.KusoService {
	return &kube.KusoService{
		ObjectMeta: metav1.ObjectMeta{Name: "p1-web", Labels: map[string]string{kube.LabelProject: "p1", kube.LabelService: "web"}},
		Spec: kube.KusoServiceSpec{
			Project: "p1", Port: 8080, Runtime: "nixpacks",
			Repo:       &kube.KusoRepoRef{URL: "https://github.com/acme/web", DefaultBranch: "production", Path: "apps/web"},
			Dockerfile: "Dockerfile.prod", Command: []string{"./run"},
			Image:      &kube.KusoImage{Repository: "ghcr.io/acme/web", Tag: "v1"},
			Release:    &kube.KusoReleaseSpec{Command: []string{"./migrate"}, TimeoutSeconds: 900},
			Static:     &kube.KusoStaticSpec{BuildCmd: "make", BuilderImage: "node:22", RuntimeImage: "nginx:1"},
			Buildpacks: &kube.KusoBuildpacksSpec{BuilderImage: "b:1", LifecycleImage: "l:1"},
			BuildArgs:  map[string]string{"A": "1", "B": "2"},
		},
	}
}

// execState is everything about the service that decides which code runs.
// The release hook is left out: an editor may remove it, which runs
// nothing, and TestServiceExecFieldsNeedProjectAdmin covers setting it.
func execState(t *testing.T, k *kube.Client) string {
	t.Helper()
	svc, err := k.GetKusoService(context.Background(), "kuso", "p1-web")
	if err != nil {
		t.Fatal(err)
	}
	env, err := k.GetKusoEnvironment(context.Background(), "kuso", "p1-web-production")
	if err != nil {
		t.Fatal(err)
	}
	s := svc.Spec
	branch, path, url := "main", "", "https://github.com/acme/web"
	if s.Repo != nil {
		url = s.Repo.URL
		if s.Repo.DefaultBranch != "" {
			branch = s.Repo.DefaultBranch
		}
		path = strings.Trim(strings.TrimPrefix(s.Repo.Path, "./"), "/")
	}
	out, err := json.Marshal([]any{
		kube.RepoIdentity(url), branch, path, s.Runtime, s.Dockerfile, s.Image, s.Command,
		s.Static, s.Buildpacks, s.BuildArgs, env.Spec.Branch, env.Spec.Command, env.Spec.Image,
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

func execDefaultsRouter(t *testing.T, d *db.DB) (http.Handler, *kube.Client) {
	t.Helper()
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
		map[schema.GroupVersionResource]string{
			kube.GVRProjects: "KusoProjectList", kube.GVRServices: "KusoServiceList",
			kube.GVREnvironments: "KusoEnvironmentList", kube.GVRAddons: "KusoAddonList",
			kube.GVRCrons: "KusoCronList", kube.GVRRuns: "KusoRunList", kube.GVRBuilds: "KusoBuildList",
		})
	seed := func(gvr schema.GroupVersionResource, kind, name string, labels map[string]string, obj any) {
		m, err := runtime.DefaultUnstructuredConverter.ToUnstructured(obj)
		if err != nil {
			t.Fatal(err)
		}
		u := &unstructured.Unstructured{Object: m}
		u.SetAPIVersion("application.kuso.sislelabs.com/v1alpha1")
		u.SetKind(kind)
		u.SetName(name)
		u.SetNamespace("kuso")
		u.SetLabels(labels)
		if _, err := dyn.Resource(gvr).Namespace("kuso").Create(context.Background(), u, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	svc := execSeed()
	seed(kube.GVRProjects, "KusoProject", "p1", nil,
		&kube.KusoProject{Spec: kube.KusoProjectSpec{DefaultRepo: &kube.KusoRepoRef{URL: "https://github.com/acme/web", DefaultBranch: "main"}}})
	seed(kube.GVRServices, "KusoService", svc.Name, svc.Labels, svc)
	seed(kube.GVREnvironments, "KusoEnvironment", "p1-web-production",
		map[string]string{kube.LabelProject: "p1", kube.LabelService: "web", kube.LabelEnv: "production"},
		&kube.KusoEnvironment{Spec: kube.KusoEnvironmentSpec{Project: "p1", Service: "p1-web", Kind: "production",
			Branch: "production", Command: svc.Spec.Command, Image: &kube.KusoImage{Repository: "reg/p1/web", Tag: "live"}}})
	k := &kube.Client{Dynamic: dyn, Clientset: kubefake.NewSimpleClientset()}
	h := &ProjectsHandler{Svc: projects.New(k, "kuso"), Kube: k, DB: d, Logger: quietLogger(), Namespace: "kuso"}
	r := chi.NewRouter()
	r.Patch("/api/projects/{project}/services/{service}", h.PatchService)
	r.Post("/api/projects/{project}/services/{service}/changes", h.ApplyServiceChanges)
	r.Post("/api/projects/{project}/revisions/{id}/revert", h.RevertRevision)
	return r, k
}

// execBodies is every way to send one exec field without naming a new
// value: whole-field null and empty, and for an object each key omitted,
// empty, null, or set to its documented default.
func execBodies() map[string]string {
	full := map[string]map[string]any{
		"repo":       {"url": "https://github.com/acme/web", "branch": "production", "path": "apps/web"},
		"image":      {"repository": "ghcr.io/acme/web", "tag": "v1"},
		"static":     {"buildCmd": "make", "builderImage": "node:22", "runtimeImage": "nginx:1"},
		"buildpacks": {"builderImage": "b:1", "lifecycleImage": "l:1"},
		"release":    {"command": []string{"./migrate"}, "timeoutSeconds": 900},
		"buildArgs":  {"A": "1", "B": "2"},
	}
	defaults := map[string]any{"branch": "main", "path": ".", "tag": "latest"}
	out := map[string]string{"nothing": `{}`}
	add := func(name, key string, v any) {
		b, _ := json.Marshal(map[string]any{key: v})
		out[name] = string(b)
	}
	for key, exec := range execPatchKeys {
		if exec {
			add(key+"=null", key, nil)
		}
	}
	for _, key := range []string{"runtime", "dockerfile"} {
		add(key+"=empty", key, "")
	}
	add("runtime=default", "runtime", "dockerfile")
	add("dockerfile=default", "dockerfile", "Dockerfile")
	add("command=empty", "command", []string{})
	for key, obj := range full {
		add(key+"=unchanged", key, obj)
		add(key+"={}", key, map[string]any{})
		for sub := range obj {
			for _, how := range []string{"omitted", "empty", "null", "default"} {
				m := maps.Clone(obj)
				switch how {
				case "omitted":
					delete(m, sub)
				case "empty":
					if m[sub] = ""; sub == "command" {
						m[sub] = []string{}
					} else if sub == "timeoutSeconds" {
						m[sub] = 0
					}
				case "null":
					m[sub] = nil
				case "default":
					v, ok := defaults[sub]
					if !ok {
						continue
					}
					m[sub] = v
				}
				add(fmt.Sprintf("%s.%s %s", key, sub, how), key, m)
			}
		}
	}
	return out
}

// SEC-R2-4: an editor PATCHing {"repo":{"url":"<same>"}} moved production
// off its pinned branch, because the gate skipped empty values and the
// write did not. On every route that takes a service patch, a request from
// an editor either is refused or leaves what runs alone.
func TestExecDefaultsNeedProjectAdmin(t *testing.T) {
	t.Parallel()
	d := dbtest.Open(t)
	seedUserWithProjectRole(t, d, "ed-def", "p1", db.ProjectRoleEditor)
	claims := &auth.Claims{UserID: "ed-def", Username: "ed"}
	bodies := execBodies()
	const svc = "/api/projects/p1/services/web"
	refused := map[string]bool{}
	for i, name := range slices.Sorted(maps.Keys(bodies)) {
		body := bodies[name]
		rev := fmt.Sprintf("r2-4-%d", i)
		if err := d.InsertRevision(context.Background(), db.Revision{ID: rev, Project: "p1", Kind: "service", Name: "web",
			Snapshot: []byte(`{"patch":` + body + `}`)}); err != nil {
			t.Fatal(err)
		}
		for _, route := range []struct{ name, method, path, body string }{
			{"patch", http.MethodPatch, svc, body},
			{"changes", http.MethodPost, svc + "/changes", `{"patch":` + body + `}`},
			{"revert", http.MethodPost, "/api/projects/p1/revisions/" + rev + "/revert", ""},
		} {
			r, k := execDefaultsRouter(t, d)
			before := execState(t, k)
			req := httptest.NewRequest(route.method, route.path, strings.NewReader(route.body))
			rr := httptest.NewRecorder()
			r.ServeHTTP(rr, req.WithContext(auth.WithClaimsForTest(req.Context(), claims)))
			if after := execState(t, k); after != before {
				t.Errorf("%s %s %s (status %d) changed what runs:\n was %s\n now %s", route.name, name, body, rr.Code, before, after)
			}
			if rr.Code == http.StatusForbidden {
				refused[name] = true
			} else if rr.Code >= 500 {
				t.Errorf("%s %s: status %d (%s)", route.name, name, rr.Code, rr.Body)
			}
		}
	}
	for _, name := range []string{"nothing", "repo=unchanged", "image=unchanged", "static=unchanged", "buildpacks=unchanged",
		"buildArgs=unchanged", "release=unchanged", "release={}", "repo=null", "command=null"} {
		if refused[name] {
			t.Errorf("%s changes nothing that runs, but was refused", name)
		}
	}
	for _, name := range []string{"repo.branch omitted", "repo.branch empty", "repo.branch null", "repo.branch default", "repo={}",
		"repo.path omitted", "image.tag omitted", "command=empty", "dockerfile=empty", "static.builderImage omitted", "buildArgs.A omitted"} {
		if !refused[name] {
			t.Errorf("%s moves what runs, but was not refused", name)
		}
	}
}
