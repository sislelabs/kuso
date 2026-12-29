package migration

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/sislelabs/kuso/coolify"

	"kuso/server/internal/addons"
	"kuso/server/internal/kube"
	"kuso/server/internal/projects"
)

// --- fakes -------------------------------------------------------

// fakeProjects records every call. Errors can be programmed per
// project slug to test error-path branches without spinning kube.
type fakeProjects struct {
	mu             sync.Mutex
	createdProject []projects.CreateProjectRequest
	createdSvc     []struct {
		project string
		req     projects.CreateServiceRequest
	}
	envSet []struct{ project, service, name, value string }
	// Per-project Create error map. Returning projects.ErrConflict
	// simulates "project already exists" — importer treats this as
	// success and falls through to children, mirroring the live
	// idempotent-re-run semantics.
	createErr map[string]error
	// Per-(project,service) AddService error map. Same conflict
	// semantics.
	addSvcErr map[string]error
	// Per-(project,service) SetEnvValue error map.
	setEnvErr map[string]error
	// Existing services by "project/service", returned by GetService.
	existing map[string]*kube.KusoService
}

func (f *fakeProjects) GetService(ctx context.Context, project, service string) (*kube.KusoService, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if svc, ok := f.existing[project+"/"+service]; ok {
		return svc, nil
	}
	return nil, projects.ErrNotFound
}

func (f *fakeProjects) Create(ctx context.Context, req projects.CreateProjectRequest) (*kube.KusoProject, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.createdProject = append(f.createdProject, req)
	if err, ok := f.createErr[req.Name]; ok {
		return nil, err
	}
	return &kube.KusoProject{}, nil
}

func (f *fakeProjects) AddService(ctx context.Context, project string, req projects.CreateServiceRequest) (*kube.KusoService, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.createdSvc = append(f.createdSvc, struct {
		project string
		req     projects.CreateServiceRequest
	}{project, req})
	if err, ok := f.addSvcErr[project+"/"+req.Name]; ok {
		return nil, err
	}
	return &kube.KusoService{}, nil
}

func (f *fakeProjects) SetEnvValue(ctx context.Context, project, service, name, value string) (*kube.KusoService, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.envSet = append(f.envSet, struct{ project, service, name, value string }{project, service, name, value})
	return &kube.KusoService{}, f.setEnvErr[project+"/"+service]
}

type fakeAddons struct {
	mu      sync.Mutex
	created []struct {
		project string
		req     addons.CreateAddonRequest
	}
	addErr map[string]error
}

func (f *fakeAddons) Add(ctx context.Context, project string, req addons.CreateAddonRequest) (*kube.KusoAddon, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.created = append(f.created, struct {
		project string
		req     addons.CreateAddonRequest
	}{project, req})
	if err, ok := f.addErr[project+"/"+req.Name]; ok {
		return nil, err
	}
	return &kube.KusoAddon{}, nil
}

type fakeCoolify struct {
	envs map[string][]coolify.EnvVar
	err  map[string]error
}

func (f *fakeCoolify) ListApplicationEnvs(ctx context.Context, appUUID string) ([]coolify.EnvVar, error) {
	if e, ok := f.err[appUUID]; ok {
		return nil, e
	}
	return f.envs[appUUID], nil
}

// --- helpers -----------------------------------------------------

func itemApp(uuid, name, project, repo, branch, runtime, port string) coolify.Item {
	return coolify.Item{
		Name:        name,
		ProjectName: project,
		Verdict:     coolify.Verdict{Kind: coolify.KindCoolifyApp, Action: "migrate"},
		App: &coolify.Application{
			UUID:          uuid,
			Name:          name,
			BuildPack:     runtime,
			GitRepository: repo,
			GitBranch:     branch,
			PortsExposes:  port,
		},
	}
}

func itemDB(uuid, name, project, dbType string) coolify.Item {
	return coolify.Item{
		Name:        name,
		ProjectName: project,
		Verdict:     coolify.Verdict{Kind: coolify.KindDatabase, Action: "migrate"},
		Database: &coolify.Database{
			UUID:         uuid,
			Name:         name,
			DatabaseType: dbType,
		},
	}
}

func pickedSet(uuids ...string) map[string]struct{} {
	out := map[string]struct{}{}
	for _, u := range uuids {
		out[u] = struct{}{}
	}
	return out
}

// --- groupPicked ------------------------------------------------

func TestGroupPicked_FiltersUnpicked(t *testing.T) {
	t.Parallel()
	inv := &coolify.Inventory{
		Items: []coolify.Item{
			itemApp("u-a", "a", "P", "owner/a", "main", "dockerfile", "3000"),
			itemApp("u-b", "b", "P", "owner/b", "main", "dockerfile", "8080"),
		},
	}
	out := &Result{}
	by, order := groupPicked(inv, pickedSet("u-a"), out)
	if len(by["P"]) != 1 {
		t.Errorf("expected 1 picked item, got %d", len(by["P"]))
	}
	if len(order) != 1 || order[0] != "P" {
		t.Errorf("order = %v", order)
	}
}

func TestGroupPicked_SkipsNonMigrateVerdict(t *testing.T) {
	t.Parallel()
	skip := itemApp("u-skip", "x", "P", "owner/x", "main", "dockerfile", "3000")
	skip.Verdict.Action = "skip"
	skip.Verdict.Reason = "test reason"
	inv := &coolify.Inventory{Items: []coolify.Item{skip}}
	out := &Result{}
	by, _ := groupPicked(inv, pickedSet("u-skip"), out)
	if len(by) != 0 {
		t.Errorf("skip-verdict item should not be grouped, got %d", len(by))
	}
	if len(out.Skipped) != 1 {
		t.Errorf("expected 1 skip row, got %d", len(out.Skipped))
	}
	if !strings.Contains(out.Skipped[0].Reason, "verdict=skip") {
		t.Errorf("skip reason = %q", out.Skipped[0].Reason)
	}
}

func TestGroupPicked_SkipsMissingProject(t *testing.T) {
	t.Parallel()
	bad := itemApp("u-x", "x", "", "owner/x", "main", "dockerfile", "3000")
	inv := &coolify.Inventory{Items: []coolify.Item{bad}}
	out := &Result{}
	by, _ := groupPicked(inv, pickedSet("u-x"), out)
	if len(by) != 0 {
		t.Errorf("missing-project item should not be grouped")
	}
	if len(out.Skipped) != 1 || out.Skipped[0].Reason != "no Coolify project" {
		t.Errorf("skip row = %+v", out.Skipped)
	}
}

func TestGroupPicked_PreservesSourceOrder(t *testing.T) {
	t.Parallel()
	// Two distinct Coolify projects in source order P, Q. The
	// importer relies on this order for AssignKusoSlugs's "first
	// occurrence wins the bare slug" rule.
	inv := &coolify.Inventory{
		Items: []coolify.Item{
			itemApp("u-1", "a", "P", "owner/a", "main", "dockerfile", "3000"),
			itemApp("u-2", "b", "Q", "owner/b", "main", "dockerfile", "8080"),
			itemApp("u-3", "c", "P", "owner/c", "main", "dockerfile", "3000"),
		},
	}
	_, order := groupPicked(inv, pickedSet("u-1", "u-2", "u-3"), &Result{})
	if len(order) != 2 || order[0] != "P" || order[1] != "Q" {
		t.Errorf("order = %v, want [P Q]", order)
	}
}

// --- ImportCoolify orchestration --------------------------------

func TestImportCoolify_HappyPath(t *testing.T) {
	t.Parallel()
	fp := &fakeProjects{}
	fa := &fakeAddons{}
	fc := &fakeCoolify{
		envs: map[string][]coolify.EnvVar{
			"u-app": {
				{Key: "DATABASE_URL", Value: "postgres://x"},
				{Key: "API_KEY", Value: "secret"},
			},
		},
	}
	s := &Service{Projects: fp, Addons: fa}

	inv := &coolify.Inventory{
		Items: []coolify.Item{
			itemApp("u-app", "todo-api", "Todo", "owner/todo-api", "main", "dockerfile", "3000"),
			itemDB("u-db", "todo-pg", "Todo", "postgresql"),
		},
	}
	result := s.ImportCoolify(context.Background(), fc, inv, pickedSet("u-app", "u-db"))

	if result.ProjectsCreated != 1 {
		t.Errorf("projectsCreated = %d, want 1", result.ProjectsCreated)
	}
	if result.ServicesCreated != 1 {
		t.Errorf("servicesCreated = %d, want 1", result.ServicesCreated)
	}
	if result.AddonsCreated != 1 {
		t.Errorf("addonsCreated = %d, want 1", result.AddonsCreated)
	}
	if result.EnvVarsCreated != 2 {
		t.Errorf("envVarsCreated = %d, want 2", result.EnvVarsCreated)
	}
	if len(result.Errors) != 0 {
		t.Errorf("unexpected errors: %+v", result.Errors)
	}
}

// A project with only databases or image apps is created without a default
// repo.
func TestImportCoolify_ProjectWithoutGitApp(t *testing.T) {
	t.Parallel()
	fp := &fakeProjects{}
	fa := &fakeAddons{}
	s := &Service{Projects: fp, Addons: fa}
	inv := &coolify.Inventory{Items: []coolify.Item{itemDB("u-db", "lonely-pg", "DBOnly", "postgresql")}}
	result := s.ImportCoolify(context.Background(), &fakeCoolify{}, inv, pickedSet("u-db", "u-typo"))

	if len(fp.createdProject) != 1 || fp.createdProject[0].DefaultRepo != nil || len(fa.created) != 1 {
		t.Errorf("projects = %+v, addons = %+v; want one project without a repo and one addon", fp.createdProject, fa.created)
	}
	if len(result.Skipped) != 1 || result.Skipped[0].Name != "u-typo" {
		t.Errorf("skipped = %+v, want the unknown UUID", result.Skipped)
	}
}

// The second import finds the service with the "." path the CRD fills in, and
// writes each variable on its own so credentials reach the managed Secret.
func TestImportCoolify_RerunWritesEnvAndRewritesDatabaseURL(t *testing.T) {
	t.Parallel()
	existing := &kube.KusoService{}
	existing.Spec.Repo = &kube.KusoRepoRef{URL: "https://github.com/acme/api", Path: "."}
	fp := &fakeProjects{
		addSvcErr: map[string]error{"shop/api": projects.ErrConflict},
		existing:  map[string]*kube.KusoService{"shop/api": existing},
	}
	db := itemDB("pguuid", "db", "Shop", "standalone-postgresql")
	db.Database.InternalDBURL = "postgres://postgres:pw@pguuid:5432/postgres"
	inv := &coolify.Inventory{Items: []coolify.Item{
		itemApp("u-api", "api", "Shop", "acme/api", "main", "nixpacks", "3000"), db,
	}}
	fc := &fakeCoolify{envs: map[string][]coolify.EnvVar{"u-api": {
		{Key: "DATABASE_URL", Value: db.Database.InternalDBURL}, {Key: "API_KEY", Value: "k"},
	}}}
	res := (&Service{Projects: fp, Addons: &fakeAddons{}}).ImportCoolify(context.Background(), fc, inv, pickedSet("u-api", "pguuid"))
	got := map[string]string{}
	for _, e := range fp.envSet {
		got[e.name] = e.value
	}
	if len(res.Errors) != 0 || got["DATABASE_URL"] != "${{ db.DATABASE_URL }}" || got["API_KEY"] != "k" {
		t.Errorf("env = %v, errors = %+v", got, res.Errors)
	}
	if len(res.Dropped) != 1 || !strings.Contains(res.Dropped[0].Reason, "DATABASE_URL") {
		t.Errorf("dropped = %+v, want a DATABASE_URL row", res.Dropped)
	}
}

func TestImportCoolify_OnlyReferencesItsOwnAddon(t *testing.T) {
	t.Parallel()
	prod, staging := itemDB("aaa", "db", "Shop", "standalone-postgresql"), itemDB("bbb", "db", "Shop", "standalone-postgresql")
	staging.Database.InternalDBURL = "postgres://postgres:pw@bbb:5432/postgres"
	inv := &coolify.Inventory{Items: []coolify.Item{prod, staging, itemApp("u-api", "api", "Shop", "acme/api", "main", "nixpacks", "3000")}}
	fc := &fakeCoolify{envs: map[string][]coolify.EnvVar{"u-api": {{Key: "DATABASE_URL", Value: staging.Database.InternalDBURL}}}}
	for name, tc := range map[string]struct {
		addErr map[string]error
		want   string
	}{
		"partial import after the other db": {map[string]error{"shop/db": addons.ErrConflict}, "${{ db-2.DATABASE_URL }}"},
		"addon could not be created":        {map[string]error{"shop/db-2": errors.New("quota")}, staging.Database.InternalDBURL},
	} {
		fp := &fakeProjects{}
		(&Service{Projects: fp, Addons: &fakeAddons{addErr: tc.addErr}}).ImportCoolify(context.Background(), fc, inv, pickedSet("u-api", "bbb"))
		if len(fp.envSet) != 1 || fp.envSet[0].value != tc.want {
			t.Errorf("%s: env = %+v, want %q", name, fp.envSet, tc.want)
		}
	}
}

func TestImportCoolify_SlugCollisionGetsSuffix(t *testing.T) {
	t.Parallel()
	// Two Coolify projects whose names slugify to the same string.
	// AssignKusoSlugs disambiguates with -2; both should be created.
	// Use names that explicitly differ but slugify identically — the
	// internal dash matters (My-App slugifies to my-app; MyApp
	// slugifies to myapp).
	fp := &fakeProjects{}
	fa := &fakeAddons{}
	s := &Service{Projects: fp, Addons: fa}

	inv := &coolify.Inventory{
		Items: []coolify.Item{
			itemApp("u-a", "a", "my-app", "owner/a", "main", "dockerfile", "3000"),
			itemApp("u-b", "b", "My-App!", "owner/b", "main", "dockerfile", "3000"),
		},
	}
	result := s.ImportCoolify(context.Background(), &fakeCoolify{}, inv, pickedSet("u-a", "u-b"))

	if result.ProjectsCreated != 2 {
		t.Errorf("projectsCreated = %d, want 2", result.ProjectsCreated)
	}
	if len(fp.createdProject) != 2 {
		t.Errorf("Projects.Create called %d times, want 2", len(fp.createdProject))
	}
	// First wins the bare slug, second gets the -2 suffix.
	if fp.createdProject[0].Name != "my-app" {
		t.Errorf("first project slug = %q, want my-app", fp.createdProject[0].Name)
	}
	if fp.createdProject[1].Name != "my-app-2" {
		t.Errorf("second project slug = %q, want my-app-2", fp.createdProject[1].Name)
	}
}

func TestImportCoolify_ProjectConflictFallsThrough(t *testing.T) {
	t.Parallel()
	// Re-importing into an existing kuso project: Projects.Create
	// returns ErrConflict, importer treats as success and proceeds to
	// children. This is the canonical "re-run wizard to pick up new
	// services" path.
	// Key the fake's error map by the slugified name, since that's
	// what the importer passes to Create.
	fp := &fakeProjects{
		createErr: map[string]error{"existingproj": projects.ErrConflict},
	}
	fa := &fakeAddons{}
	s := &Service{Projects: fp, Addons: fa}

	inv := &coolify.Inventory{
		Items: []coolify.Item{
			itemApp("u-app", "api", "ExistingProj", "owner/api", "main", "dockerfile", "3000"),
		},
	}
	result := s.ImportCoolify(context.Background(), &fakeCoolify{}, inv, pickedSet("u-app"))

	if result.ProjectsCreated != 0 {
		t.Errorf("projectsCreated should be 0 on conflict, got %d", result.ProjectsCreated)
	}
	// But the service WAS created (the project already existed,
	// fall-through to children).
	if result.ServicesCreated != 1 {
		t.Errorf("servicesCreated should be 1, got %d", result.ServicesCreated)
	}
	if len(result.Errors) != 0 {
		t.Errorf("conflict should not surface as error: %+v", result.Errors)
	}
}

func TestImportCoolify_FiltersCoolifyManagedEnvs(t *testing.T) {
	t.Parallel()
	// Coolify-managed env vars (IsCoolify=true) are kuso's own runtime
	// vars (PORT etc.) on the Coolify side. Importing them would shadow
	// kuso-correct values; the importer drops them.
	fp := &fakeProjects{}
	fa := &fakeAddons{}
	fc := &fakeCoolify{
		envs: map[string][]coolify.EnvVar{
			"u-app": {
				{Key: "USER_VAR", Value: "keep me"},
				{Key: "PORT", Value: "ignore me", IsCoolify: true},
				{Key: "API_KEY", Value: "keep me too"},
			},
		},
	}
	s := &Service{Projects: fp, Addons: fa}

	inv := &coolify.Inventory{
		Items: []coolify.Item{
			itemApp("u-app", "api", "P", "owner/api", "main", "dockerfile", "3000"),
		},
	}
	result := s.ImportCoolify(context.Background(), fc, inv, pickedSet("u-app"))
	if result.EnvVarsCreated != 2 {
		t.Errorf("envVarsCreated = %d, want 2 (1 dropped as IsCoolify)", result.EnvVarsCreated)
	}
}

func TestImportCoolify_AddServiceErrorStampsErrorRow(t *testing.T) {
	t.Parallel()
	fp := &fakeProjects{
		addSvcErr: map[string]error{"p/api": errors.New("kube write failed")},
	}
	fa := &fakeAddons{}
	s := &Service{Projects: fp, Addons: fa}

	inv := &coolify.Inventory{
		Items: []coolify.Item{
			itemApp("u-app", "api", "P", "owner/api", "main", "dockerfile", "3000"),
		},
	}
	result := s.ImportCoolify(context.Background(), &fakeCoolify{}, inv, pickedSet("u-app"))
	if result.ServicesCreated != 0 {
		t.Errorf("servicesCreated should be 0 on AddService error, got %d", result.ServicesCreated)
	}
	if len(result.Errors) != 1 || result.Errors[0].Kind != "service" {
		t.Errorf("expected one service-error row, got %+v", result.Errors)
	}
}

func TestImportCoolify_UnconfiguredService(t *testing.T) {
	t.Parallel()
	// nil Projects / Addons → defensive error row, not a panic.
	s := &Service{}
	result := s.ImportCoolify(context.Background(), &fakeCoolify{}, &coolify.Inventory{}, pickedSet())
	if len(result.Errors) != 1 {
		t.Errorf("expected 1 misconfig error, got %+v", result.Errors)
	}
}

// CLI-01 (server path): two apps in one project whose repos share a basename
// must get distinct service slugs, and a 409 against a service built from a
// different repo must not have its env overwritten.
func TestImportCoolify_DistinctSlugsAndForeignServiceNotOverwritten(t *testing.T) {
	t.Parallel()
	existingSvc := &kube.KusoService{}
	existingSvc.Spec.Repo = &kube.KusoRepoRef{URL: "https://github.com/someone-else/web", Path: ""}
	fp := &fakeProjects{
		addSvcErr: map[string]error{"shop/web": projects.ErrConflict},
		existing:  map[string]*kube.KusoService{"shop/web": existingSvc},
	}
	fc := &fakeCoolify{envs: map[string][]coolify.EnvVar{
		"u-1": {{Key: "A", Value: "1"}},
		"u-2": {{Key: "B", Value: "2"}},
	}}
	s := &Service{Projects: fp, Addons: &fakeAddons{}}
	inv := &coolify.Inventory{Items: []coolify.Item{
		itemApp("u-2", "web two", "Shop", "https://github.com/acme/web", "main", "dockerfile", "3000"),
		itemApp("u-1", "web one", "Shop", "https://github.com/other/web", "main", "dockerfile", "3000"),
	}}
	result := s.ImportCoolify(context.Background(), fc, inv, pickedSet("u-1", "u-2"))

	var names []string
	for _, c := range fp.createdSvc {
		names = append(names, c.req.Name)
	}
	if strings.Join(names, ",") != "web-2,web" {
		t.Fatalf("service slugs = %v, want [web-2 web] (assigned by UUID order)", names)
	}
	for _, e := range fp.envSet {
		if e.service == "web" {
			t.Fatalf("env written into an existing service from another repo: %+v", e)
		}
	}
	if len(result.Errors) != 1 || !strings.Contains(result.Errors[0].Reason, "different repo") {
		t.Fatalf("want one different-repo error row, got %+v", result.Errors)
	}
	if result.EnvVarsCreated != 1 {
		t.Fatalf("envVarsCreated = %d, want 1 (only web-2)", result.EnvVarsCreated)
	}
}

// The importer builds its request from coolify.PlanService: a
// dockerimage app becomes runtime=image with no repo, a git app keeps
// its branch, and same-named databases get distinct versioned addons.
func TestImportCoolify_PlanMappingAndAddonSlugs(t *testing.T) {
	t.Parallel()
	fp := &fakeProjects{}
	fa := &fakeAddons{}
	s := &Service{Projects: fp, Addons: fa}

	img := itemApp("u-img", "api", "Shop", "", "", "dockerimage", "8080")
	img.App.DockerRegistryImageName = "ghcr.io/acme/api"
	img.App.DockerRegistryImageTag = "1.4"
	git := itemApp("u-git", "web", "Shop", "acme/web", "staging", "nixpacks", "3000")
	git.App.StartCommand = "npm start"
	dbA := itemDB("u-db-a", "db", "Shop", "standalone-postgresql")
	dbA.Database.Image = "postgres:15-alpine"
	dbB := itemDB("u-db-b", "db", "Shop", "standalone-postgresql")
	dbB.Database.Image = "postgres:16"

	inv := &coolify.Inventory{Items: []coolify.Item{git, img, dbB, dbA}}
	res := s.ImportCoolify(context.Background(), &fakeCoolify{}, inv, pickedSet("u-img", "u-git", "u-db-a", "u-db-b"))
	if len(res.Errors) != 0 {
		t.Fatalf("errors: %+v", res.Errors)
	}

	byName := map[string]projects.CreateServiceRequest{}
	for _, c := range fp.createdSvc {
		byName[c.req.Name] = c.req
	}
	api := byName["api"]
	if api.Runtime != "image" || api.Repo != nil || api.Image == nil || api.Image.Repository != "ghcr.io/acme/api" || api.Image.Tag != "1.4" {
		t.Errorf("image app request = %+v (image %+v), want runtime=image ghcr.io/acme/api:1.4 with no repo", api, api.Image)
	}
	web := byName["web"]
	if web.Repo == nil || web.Repo.DefaultBranch != "staging" {
		t.Errorf("git app repo = %+v, want defaultBranch=staging", web.Repo)
	}
	if len(res.Dropped) != 1 || !strings.Contains(res.Dropped[0].Reason, "start_command") {
		t.Errorf("dropped = %+v, want the start_command row", res.Dropped)
	}

	addonVer := map[string]string{}
	for _, c := range fa.created {
		addonVer[c.req.Name] = c.req.Version
	}
	if len(addonVer) != 2 || addonVer["db"] != "15" || addonVer["db-2"] != "16" {
		t.Errorf("addons = %v, want db=15 db-2=16", addonVer)
	}
}
