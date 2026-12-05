package kusoCli

import (
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	apiv1 "github.com/sislelabs/kuso/api/apiv1"

	"kuso/pkg/kusoApi"
)

func writeFiles(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for rel, content := range files {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestReadLaunchSource(t *testing.T) {
	root := t.TempDir()
	writeFiles(t, root, map[string]string{
		".git/config":                      "[core]\n[remote \"origin\"]\n\turl = git@github.com:acme/shop.git\n",
		".git/HEAD":                        "ref: refs/heads/fix-login\n",
		".git/refs/remotes/origin/HEAD":    "ref: refs/remotes/origin/trunk\n",
		"apps/web/package.json":            `{"dependencies":{"next":"15"}}`,
		"apps/web/.env.example":            "SESSION_SECRET=\n",
		"apps/web/prisma/schema.prisma":    `datasource db { provider = "postgresql" }`,
		"apps/web/prisma/migrations/x.sql": "--",
		"apps/web/src/app/api/route.ts":    `app.get("/healthz", ok)`,
		"apps/web/node_modules/a/index.js": `"/ping"`,
		"apps/web/README.md":               "hi",
	})
	var req apiv1.LaunchPlanRequest
	if err := readLaunchSource(filepath.Join(root, "apps/web"), &req); err != nil {
		t.Fatal(err)
	}
	if req.RepoURL != "https://github.com/acme/shop" || req.Path != "apps/web" || req.Branch != "trunk" {
		t.Fatalf("repo %q path %q branch %q", req.RepoURL, req.Path, req.Branch)
	}
	if strings.Join(req.HealthPaths, ",") != "/healthz" {
		t.Fatalf("health paths = %v (node_modules must be skipped)", req.HealthPaths)
	}
	for _, want := range []string{"package.json", ".env.example", "prisma/schema.prisma"} {
		if req.Files[want] == "" {
			t.Errorf("%s not sent", want)
		}
	}
	if _, sent := req.Files["README.md"]; sent {
		t.Error("README.md sent")
	}
	names := strings.Join(req.Names, " ")
	if !strings.Contains(names, "prisma/migrations/") || !strings.Contains(names, "src/") {
		t.Errorf("names = %s", names)
	}
	if err := readLaunchSource(t.TempDir(), &apiv1.LaunchPlanRequest{}); err == nil || !strings.Contains(err.Error(), "no git remote") {
		t.Errorf("no remote: %v", err)
	}
}

type launchServer struct {
	mu   sync.Mutex
	reqs []string
	body map[string]string
}

func newLaunchServer(t *testing.T, routes map[string]func(w http.ResponseWriter)) *launchServer {
	t.Helper()
	s := &launchServer{body: map[string]string{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		key := r.Method + " " + r.URL.Path
		s.mu.Lock()
		s.reqs = append(s.reqs, key)
		s.body[key] = string(b)
		s.mu.Unlock()
		if f, ok := routes[key]; ok {
			f(w)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(srv.Close)
	api = &kusoApi.KusoClient{}
	api.Init(srv.URL, "test-token")
	t.Cleanup(func() { api = nil })
	return s
}

func TestLaunch(t *testing.T) {
	plan := apiv1.LaunchPlan{Project: "shop", RepoURL: "https://github.com/acme/shop", Branch: "main",
		Service: apiv1.LaunchService{Name: "web", Runtime: "nixpacks", Port: 3000}, NeedValue: []string{"STRIPE_KEY"},
		YAML: "apiVersion: kuso/v1\nproject: shop\nservices:\n  - name: web\n"}
	planJSON, _ := json.Marshal(plan)
	text := func(code int, body string) func(http.ResponseWriter) {
		return func(w http.ResponseWriter) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(code)
			_, _ = io.WriteString(w, body)
		}
	}
	routes := map[string]func(http.ResponseWriter){
		"POST /api/launch/plan":                       text(200, string(planJSON)),
		"GET /api/projects/shop":                      text(404, `{"error":"not found"}`),
		"POST /api/projects":                          text(201, `{}`),
		"POST /api/projects/shop/apply":               text(200, `{"plan":{}}`),
		"POST /api/projects/shop/services/web/builds": text(201, `{"id":"b1","branch":"main","status":"pending"}`),
		"GET /api/projects/shop/services/web/builds":  text(200, `[{"id":"b1","status":"failed","errorMessage":"npm ci failed"}]`),
	}
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{".git/config": "[remote \"origin\"]\n\turl = https://github.com/acme/shop\n", "package.json": "{}"})

	// Without --yes and no terminal, nothing changes.
	nonTTY(t)
	s := newLaunchServer(t, routes)
	if _, err := runParity(t, "launch", dir); err == nil || !strings.Contains(err.Error(), "--yes") {
		t.Fatalf("unconfirmed launch: %v", err)
	}
	if strings.Join(s.reqs, ",") != "POST /api/launch/plan" {
		t.Fatalf("an unconfirmed launch called %v", s.reqs)
	}
	if out, err := runParity(t, "launch", dir, "-o", "json"); err == nil || !strings.Contains(out, `"applied":false`) {
		t.Fatalf("unconfirmed JSON launch: %v\n%s", err, out)
	}
	if _, err := os.Stat(filepath.Join(dir, "kuso.yml")); err == nil {
		t.Fatal("kuso.yml written before confirming")
	}

	s = newLaunchServer(t, routes)
	out, err := runParity(t, "launch", dir, "--yes")
	if err == nil || !strings.Contains(err.Error(), "npm ci failed") || !strings.Contains(err.Error(), "kuso build why shop web") {
		t.Fatalf("launch: %v\n%s", err, out)
	}
	want := "POST /api/launch/plan,GET /api/projects/shop,POST /api/projects,POST /api/projects/shop/apply,POST /api/projects/shop/services/web/builds"
	if got := strings.Join(s.reqs, ","); !strings.HasPrefix(got, want) {
		t.Fatalf("calls = %s", got)
	}
	if !strings.Contains(s.body["POST /api/projects"], `"defaultRepo":{"url":"https://github.com/acme/shop","defaultBranch":"main"}`) {
		t.Errorf("create body = %s", s.body["POST /api/projects"])
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "kuso.yml")); string(b) != plan.YAML {
		t.Errorf("kuso.yml = %q", b)
	}
	if !strings.Contains(out, "STRIPE_KEY") || !strings.Contains(out, "port 3000") {
		t.Errorf("plan output:\n%s", out)
	}
	// An existing project that already has the service is left alone.
	dir2 := t.TempDir()
	writeFiles(t, dir2, map[string]string{".git/config": "[remote \"origin\"]\n\turl = https://github.com/acme/shop\n"})
	taken := maps.Clone(routes)
	taken["GET /api/projects/shop"] = text(200, `{}`)
	taken["POST /api/projects/shop/apply"] = text(200, `{"servicesUnchanged":["web"],"addonsToUpdate":["db"]}`)
	s = newLaunchServer(t, taken)
	if _, err := runParity(t, "launch", dir2, "--yes"); err == nil || !strings.Contains(err.Error(), "already has web, db") {
		t.Fatalf("launch into a taken name: %v", err)
	}
	if got := strings.Join(s.reqs, ","); strings.Contains(got, "/builds") || strings.Count(got, "/apply") != 1 {
		t.Fatalf("calls = %s", got)
	}
	if _, err := os.Stat(filepath.Join(dir2, "kuso.yml")); err == nil {
		t.Fatal("kuso.yml written for a refused launch")
	}
	// A repo that already has kuso.yml is applied, not launched.
	if _, err := runParity(t, "launch", dir, "--yes"); err == nil || !strings.Contains(err.Error(), "kuso apply") {
		t.Fatalf("second launch: %v", err)
	}
}

// By URL the server reads no source, so the plan can't claim "no health route".
func TestLaunchPlanByURLHealthNotChecked(t *testing.T) {
	plan, _ := json.Marshal(apiv1.LaunchPlan{Project: "shop", RepoURL: "https://github.com/acme/shop",
		Service: apiv1.LaunchService{Name: "web", Runtime: "nixpacks", Port: 3000}})
	newLaunchServer(t, map[string]func(http.ResponseWriter){
		"POST /api/launch/plan": func(w http.ResponseWriter) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(plan)
		},
	})
	nonTTY(t)
	out, _ := runParity(t, "launch", "https://github.com/acme/shop")
	if !strings.Contains(out, "not checked (launch by URL)") || strings.Contains(out, "no health route found") {
		t.Fatalf("plan output:\n%s", out)
	}
}

// r9h A9H-L4: a plan the server refuses is not offered for --yes, which
// would only fail on apply; --yes itself changes nothing either.
func TestLaunchRefusedPlanIsNotOffered(t *testing.T) {
	plan, _ := json.Marshal(apiv1.LaunchPlan{Project: "shop", RepoURL: "https://github.com/acme/shop",
		Service: apiv1.LaunchService{Name: "web", Runtime: "nixpacks", Port: 3000}, Refused: "project shop already has service web"})
	newLaunchServer(t, map[string]func(http.ResponseWriter){
		"POST /api/launch/plan": func(w http.ResponseWriter) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(plan)
		},
	})
	nonTTY(t)
	for _, args := range [][]string{{"launch", "https://github.com/acme/shop"}, {"launch", "https://github.com/acme/shop", "--yes"}} {
		_, err := runParity(t, args...)
		if err == nil || strings.Contains(err.Error(), "re-run with --yes") || !strings.Contains(err.Error(), "already has service web") {
			t.Fatalf("%v: %v", args, err)
		}
	}
}

// r9i L1: launch said "live" while the database its app reads was still
// being pulled; the app answered 500 for minutes.
func TestLaunchAddonsStillStarting(t *testing.T) {
	fakeClock(t)
	newLaunchServer(t, map[string]func(http.ResponseWriter){
		"GET /api/projects/shop/addons": func(w http.ResponseWriter) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `[{"metadata":{"name":"shop-db"},"status":{"state":"provisioning","stateDetail":"0/1"}},
				{"metadata":{"name":"shop-cache"},"status":{"state":"live"}}]`)
		},
	})
	got := addonsStillStarting("shop", []apiv1.LaunchAddon{{Name: "db"}, {Name: "cache"}}, time.Minute)
	if strings.Join(got, ",") != "db" {
		t.Fatalf("still starting = %v, want [db]", got)
	}
}
