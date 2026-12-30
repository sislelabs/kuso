package kusoCli

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sislelabs/kuso/coolify"
	"kuso/pkg/kusoApi"
)

// fakeMigrationTarget stands up a kuso API that records which service
// each env var lands on, plus a Coolify API that returns one DATABASE_URL
// per app (keyed by app UUID). existing maps a pre-existing kuso service
// name to its repo path; AddService for it returns 409.
type fakeMigrationTarget struct {
	mu       sync.Mutex
	envOn    map[string][]string // kuso service → env values written
	created  []string
	existing map[string]string
	addons   []kusoApi.CreateAddonRequest
	noAddons bool     // every addon create fails
	placed   []string // <kuso project>/<service or addon> of every create
}

func newFakeMigrationTarget(t *testing.T, existing map[string]string) (*fakeMigrationTarget, *coolify.Client) {
	t.Helper()
	f := &fakeMigrationTarget{envOn: map[string][]string{}, existing: existing}
	kuso := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		p := r.URL.Path
		switch {
		case r.Method == http.MethodPost && p == "/api/projects":
			w.WriteHeader(201)
			_, _ = io.WriteString(w, "{}")
		case r.Method == http.MethodPost && strings.HasSuffix(p, "/addons"):
			var req kusoApi.CreateAddonRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			f.addons = append(f.addons, req)
			f.placed = append(f.placed, strings.Split(p, "/")[3]+"/"+req.Name)
			if f.noAddons {
				w.WriteHeader(400)
				return
			}
			w.WriteHeader(201)
			_, _ = io.WriteString(w, "{}")
		case r.Method == http.MethodPost && strings.HasSuffix(p, "/services"):
			var req struct{ Name string }
			_ = json.NewDecoder(r.Body).Decode(&req)
			// existing is keyed by service name for project shop.
			key := req.Name
			if project := strings.Split(p, "/")[3]; project != "shop" {
				key = project + "/" + req.Name
			}
			if _, ok := f.existing[key]; ok {
				w.WriteHeader(409)
				_, _ = io.WriteString(w, `{"error":"exists"}`)
				return
			}
			f.existing[key] = "(created)"
			f.placed = append(f.placed, strings.Split(p, "/")[3]+"/"+req.Name)
			f.created = append(f.created, req.Name)
			w.WriteHeader(201)
			_, _ = io.WriteString(w, "{}")
		case r.Method == http.MethodGet && strings.Contains(p, "/services/"):
			name := p[strings.LastIndex(p, "/")+1:]
			_ = json.NewEncoder(w).Encode(map[string]any{"spec": map[string]any{
				"repo": map[string]string{"url": "https://github.com/acme/web", "path": f.existing[name]}}})
		case r.Method == http.MethodPut && strings.Contains(p, "/env-vars/"):
			var req struct{ Value string }
			_ = json.NewDecoder(r.Body).Decode(&req)
			svc := strings.Split(p, "/")[5]
			if project := strings.Split(p, "/")[3]; project != "shop" {
				svc = project + "/" + svc
			}
			f.envOn[svc] = append(f.envOn[svc], req.Value)
			_, _ = io.WriteString(w, "{}")
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(kuso.Close)
	api = &kusoApi.KusoClient{}
	api.Init(kuso.URL, "test-token")
	t.Cleanup(func() { api = nil })

	cool := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// /api/v1/applications/<uuid>/envs
		parts := strings.Split(r.URL.Path, "/")
		uuid := parts[len(parts)-2]
		_ = json.NewEncoder(w).Encode([]coolify.EnvVar{{Key: "DATABASE_URL", Value: "db-of-" + uuid}})
	}))
	t.Cleanup(cool.Close)
	return f, coolify.New(cool.URL, "tok")
}

func applyItems(t *testing.T, c *coolify.Client, items []coolify.Item) migrationStats {
	t.Helper()
	return applyMigration(items, planAppEnvs(t.Context(), c, items, items))
}

func monorepoApp(uuid, base string) coolify.Item {
	return coolify.Item{ProjectName: "shop", Verdict: coolify.Verdict{Action: "migrate"},
		App: &coolify.Application{UUID: uuid, Name: uuid, GitRepository: "acme/web", GitBranch: "main",
			BuildPack: "nixpacks", BaseDirectory: base}}
}

func TestApplyMigration_NoReferenceToAnAddonThatFailed(t *testing.T) {
	f, _ := newFakeMigrationTarget(t, map[string]string{})
	db := coolify.Item{ProjectName: "shop", Verdict: coolify.Verdict{Action: "migrate"},
		Database: &coolify.Database{UUID: "db-of-prod", Name: "db", DatabaseType: "standalone-postgresql"}}
	app := monorepoApp("prod", "/")
	envs := map[*coolify.Application]appEnv{app.App: {vars: []coolify.EnvPlan{{Key: "DATABASE_URL", Value: "${{ db.DATABASE_URL }}", Addon: "db"}}}}
	f.noAddons = true
	if applyMigration([]coolify.Item{db, app}, envs); len(f.envOn["web"]) != 0 {
		t.Errorf("wrote %v though addon db was not created", f.envOn["web"])
	}
	f.noAddons, f.existing = false, map[string]string{}
	if applyMigration([]coolify.Item{db, app}, envs); len(f.envOn["web"]) != 1 {
		t.Errorf("env = %v, want the reference", f.envOn["web"])
	}
}

// A pre-existing kuso service with the same name but a different repo
// path is somebody else's service: fail, and don't write env into it.
func TestApplyMigration_ConflictWithForeignServiceFails(t *testing.T) {
	f, c := newFakeMigrationTarget(t, map[string]string{"web": "apps/other"})
	stats := applyItems(t, c, []coolify.Item{monorepoApp("prod", "/apps/web")})
	if stats.failed == 0 {
		t.Errorf("409 on a foreign service counted as ok: %+v", stats)
	}
	if len(f.envOn["web"]) != 0 {
		t.Errorf("env written into the foreign service: %v", f.envOn["web"])
	}
}

// A re-run against the service a previous run created is still "exists (ok)".
func TestApplyMigration_ConflictWithSameAppIsOK(t *testing.T) {
	_, c := newFakeMigrationTarget(t, map[string]string{"web": "apps/web"})
	stats := applyItems(t, c, []coolify.Item{monorepoApp("prod", "/apps/web")})
	if stats.failed != 0 || stats.skipped != 1 {
		t.Errorf("re-run stats %+v, want skipped=1 failed=0", stats)
	}
}

// Migrate items with no resolvable Coolify project can't be applied —
// they must count as failures, not vanish with exit 0.
func TestApplyMigration_UnmappedItemsFail(t *testing.T) {
	_, c := newFakeMigrationTarget(t, map[string]string{})
	it := monorepoApp("lost", "/")
	it.ProjectName = ""
	if stats := applyItems(t, c, []coolify.Item{it}); stats.failed != 1 {
		t.Errorf("unmapped item: failed=%d, want 1", stats.failed)
	}
}

// The report must name the same kuso project slugs apply will create.
func TestMigrationReport_SlugsMatchApply(t *testing.T) {
	skip := coolify.Item{ProjectName: "Acme", Name: "stack", Verdict: coolify.Verdict{Action: "skip"}}
	mig := coolify.Item{ProjectName: "acme", Name: "app", Verdict: coolify.Verdict{Action: "migrate"},
		App: &coolify.Application{GitRepository: "acme/web"}}
	report := renderMigrationReport(&coolify.Inventory{}, []coolify.Item{skip, mig})
	if !strings.Contains(report, "acme · kuso project `acme`") {
		t.Errorf("report should promise kuso project `acme` for Coolify project acme (apply creates that):\n%s", report)
	}
	if strings.Contains(report, "acme-2") {
		t.Errorf("report promises acme-2, which apply never creates:\n%s", report)
	}
	unm := mig
	unm.ProjectName = ""
	report = renderMigrationReport(&coolify.Inventory{}, []coolify.Item{unm})
	if strings.Contains(report, "✓ migrate") {
		t.Errorf("unmapped item reported as ✓ migrate:\n%s", report)
	}
}

// The generated script must hand bash the source URL byte-for-byte: a
// password with $(…), backticks, $HOME or a newline must neither execute
// nor be expanded, and must not escape a comment line.
func TestBuildDataMigrationScript_SourceURLIsInert(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not available")
	}
	url := "postgres://u:p$(echo INJECTED)`id`$HOME'q\"\nx@db.example.com:5432/app"
	it := coolify.Item{ProjectName: "shop", Database: &coolify.Database{
		Name: "db", DatabaseType: "standalone-postgresql",
		InternalDBURL: "postgres://u:p@internal-docker-host:5432/app",
		ExternalDBURL: url,
	}}
	script := buildDataMigrationScript(it, "shop", "db")

	i := strings.Index(script, "\nDST=")
	if i < 0 {
		t.Fatalf("no DST= line in script:\n%s", script)
	}
	probe := script[:i] + "\nprintf '%s' \"$SRC\"\n"
	out, err := exec.Command("bash", "-c", probe).Output()
	if err != nil {
		t.Fatalf("bash: %v\n%s", err, probe)
	}
	if string(out) != url {
		t.Fatalf("SRC mangled by bash:\n got %q\nwant %q", out, url)
	}
	if strings.Contains(script, "internal-docker-host") {
		t.Errorf("script uses the docker-internal URL although external_db_url is set")
	}
}

func TestBuildDataMigrationScript_FallsBackToInternalURL(t *testing.T) {
	it := coolify.Item{Database: &coolify.Database{
		Name: "db", DatabaseType: "standalone-postgresql",
		InternalDBURL: "postgres://u:p@internal-docker-host:5432/app",
	}}
	if s := buildDataMigrationScript(it, "shop", "db"); !strings.Contains(s, "SRC='postgres://u:p@internal-docker-host:5432/app'") {
		t.Errorf("expected single-quoted internal URL fallback:\n%s", s)
	}
}

func TestMigrationServiceRequest_DockerImageApp(t *testing.T) {
	req, _ := migrationServiceRequest("api", &coolify.Application{
		BuildPack: "dockerimage", GitBranch: "main", PortsExposes: "8080",
		DockerRegistryImageName: "ghcr.io/acme/api", DockerRegistryImageTag: "1.4",
	})
	if req.Runtime != "image" || req.Repo != nil {
		t.Fatalf("runtime=%q repo=%+v, want image with no repo", req.Runtime, req.Repo)
	}
	if req.Image == nil || req.Image.Repository != "ghcr.io/acme/api" || req.Image.Tag != "1.4" {
		t.Errorf("image=%+v, want ghcr.io/acme/api:1.4", req.Image)
	}
	if req.Port != 8080 {
		t.Errorf("port=%d, want 8080", req.Port)
	}
}

func TestMigrationServiceRequest_CarriesBranchAndReportsDropped(t *testing.T) {
	req, dropped := migrationServiceRequest("web", &coolify.Application{
		BuildPack: "dockerfile", GitRepository: "acme/web", GitBranch: "staging",
		PortsExposes: "3000", DockerfileLocation: "/Dockerfile.prod", StartCommand: "node server.js",
	})
	if req.Repo == nil || req.Repo.DefaultBranch != "staging" {
		t.Fatalf("repo=%+v, want defaultBranch=staging", req.Repo)
	}
	if req.Dockerfile != "Dockerfile.prod" {
		t.Errorf("dockerfile=%q, want Dockerfile.prod", req.Dockerfile)
	}
	if len(dropped) != 1 || !strings.Contains(dropped[0], "start_command") {
		t.Errorf("dropped=%v, want the start_command line", dropped)
	}
}

// Two Coolify environments each with a "db" land in one kuso project:
// apply must create two addons, with the version from the image, and the
// data scripts must name the same addons.
func TestApplyMigration_DuplicateDatabaseNamesGetDistinctAddons(t *testing.T) {
	f, c := newFakeMigrationTarget(t, map[string]string{})
	db := func(uuid, image string) coolify.Item {
		return coolify.Item{ProjectName: "shop", Verdict: coolify.Verdict{Action: "migrate"},
			Database: &coolify.Database{UUID: uuid, Name: "db", DatabaseType: "standalone-postgresql", Image: image}}
	}
	items := []coolify.Item{monorepoApp("prod", "/"), db("b", "postgres:16-alpine"), db("a", "postgres:15")}
	if stats := applyItems(t, c, items); stats.failed != 0 {
		t.Fatalf("failed=%d, want 0", stats.failed)
	}
	got := map[string]string{}
	for _, a := range f.addons {
		got[a.Name] = a.Version
	}
	if len(got) != 2 || got["db"] != "15" || got["db-2"] != "16" {
		t.Errorf("addons %v, want db=15 db-2=16", got)
	}
	slugs, _ := migrationAddonSlugs(items)
	if slugs[items[1].Database] != "db-2" || slugs[items[2].Database] != "db" {
		t.Errorf("script slugs %v disagree with apply", slugs)
	}
}

// The cluster stores the repo root as ".", and a project needs no git app.
func TestApplyMigration_RerunAtRepoRootAndImageOnlyProject(t *testing.T) {
	f, c := newFakeMigrationTarget(t, map[string]string{"web": "."})
	if stats := applyItems(t, c, []coolify.Item{monorepoApp("prod", "/")}); stats.failed != 0 || len(f.envOn["web"]) != 1 {
		t.Errorf("rerun: %+v, env on %v", stats, f.envOn)
	}
	img := coolify.Item{ProjectName: "shop", Verdict: coolify.Verdict{Action: "migrate"},
		App: &coolify.Application{UUID: "img", GitRepository: "coollabsio/coolify", BuildPack: "dockerimage", DockerRegistryImageName: "nginx", PortsExposes: "80"}}
	if stats := applyItems(t, c, []coolify.Item{img}); stats.failed != 0 || len(f.envOn["nginx"]) != 1 {
		t.Errorf("image-only project: %+v, env on %v", stats, f.envOn)
	}
}

// Coolify's production and staging copies of an app landed in one kuso
// project: staging became a second production service there and mounted
// production's database Secret.
func TestMigrateCoolify_AStagingEnvironmentGetsItsOwnProject(t *testing.T) {
	f, _ := newFakeMigrationTarget(t, map[string]string{})
	routes := map[string]string{
		"/api/v1/version":     `"4.0.0"`,
		"/api/v1/projects":    `[{"id":2,"uuid":"p2","name":"shop","environments":[]}]`,
		"/api/v1/projects/p2": `{"id":2,"uuid":"p2","name":"shop","environments":[{"id":20,"name":"production"},{"id":21,"name":"staging"}]}`,
		"/api/v1/applications": `[
			{"uuid":"a1","name":"web","build_pack":"nixpacks","git_repository":"acme/web","git_branch":"main","ports_exposes":"3000","environment_id":20},
			{"uuid":"a2","name":"web","build_pack":"nixpacks","git_repository":"acme/web","git_branch":"staging","ports_exposes":"3000","environment_id":21}]`,
		"/api/v1/services": `[]`,
		"/api/v1/databases": `[
			{"uuid":"pgprod","name":"pgprod","database_type":"standalone-postgresql","image":"postgres:16","environment_id":20},
			{"uuid":"pgstg","name":"pgstg","database_type":"standalone-postgresql","image":"postgres:16","environment_id":21}]`,
		"/api/v1/applications/a1/envs": `[{"key":"WHO","value":"prod","is_runtime":true}]`,
		"/api/v1/applications/a2/envs": `[{"key":"WHO","value":"staging","is_runtime":true}]`,
	}
	cool := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, ok := routes[r.URL.Path]
		if !ok {
			body = `[]`
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(cool.Close)

	out := t.TempDir()
	migrateCoolifyURL, migrateCoolifyToken, migrateApply, migrateOutDir = cool.URL, "tok", true, out
	t.Cleanup(func() { migrateCoolifyURL, migrateCoolifyToken, migrateApply, migrateOutDir = "", "", false, "" })
	migrateCoolifyCmd.SetContext(t.Context())
	if err := migrateCoolifyCmd.RunE(migrateCoolifyCmd, nil); err != nil {
		t.Fatal(err)
	}

	slices.Sort(f.placed)
	if want := []string{"shop-staging/pgstg", "shop-staging/web", "shop/pgprod", "shop/web"}; !slices.Equal(f.placed, want) {
		t.Errorf("created %v, want %v", f.placed, want)
	}
	if prod, stg := f.envOn["web"], f.envOn["shop-staging/web"]; !slices.Equal(prod, []string{"prod"}) || !slices.Equal(stg, []string{"staging"}) {
		t.Errorf("variables: production's web %v, staging's web %v", prod, stg)
	}
	report, err := os.ReadFile(filepath.Join(out, "REPORT.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(report), "| shop | staging | `shop-staging` | 2 |") {
		t.Errorf("the report does not say staging was kept apart:\n%s", report)
	}
}
