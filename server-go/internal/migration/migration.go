// Package migration owns the "provision a kuso project tree from an
// external source" surface. Today the only source is Coolify; new
// importers (Heroku, Render) plug in here so the HTTP handler stays
// a thin adapter rather than re-growing the 270-line `applyCommit`
// shape that motivated the extract.
//
// The pattern: the importer takes an already-classified inventory
// (the source-specific client is responsible for that — kuso never
// imports something the source's classifier didn't bless) plus a
// set of selected resource UUIDs, and writes through the in-process
// projects + addons services. Returns a structured Result the UI
// can render directly.
package migration

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"

	"github.com/sislelabs/kuso/coolify"

	"kuso/server/internal/addons"
	"kuso/server/internal/kube"
	"kuso/server/internal/projects"
)

// Detail describes one skip or error row in the commit response.
// The wizard renders each row inline so the operator can see which
// imports were silently dropped and why.
type Detail struct {
	Kind   string `json:"kind"`
	Name   string `json:"name"`
	Reason string `json:"reason"`
}

// Result is the structured return from a coolify (or future) import.
// Counters drive the success toast; Skipped + Errors drive the
// per-row table the wizard renders after commit.
type Result struct {
	ProjectsCreated int      `json:"projectsCreated"`
	ServicesCreated int      `json:"servicesCreated"`
	AddonsCreated   int      `json:"addonsCreated"`
	EnvVarsCreated  int      `json:"envVarsCreated"`
	Skipped         []Detail `json:"skipped"`
	Errors          []Detail `json:"errors"`
	// Dropped lists Coolify settings an imported service was created
	// without (coolify.ServicePlan.Dropped), one row per setting, and the
	// env vars that pointed at the Coolify host.
	Dropped []Detail `json:"dropped,omitempty"`
}

// ProjectsAPI is the minimal projects.Service surface the importer
// uses. Defined as an interface so tests can fake it without spinning
// up a kube client — the freshly-extracted migration package was
// untested at v0.10.0 specifically because the concrete-type field
// blocked stub injection.
type ProjectsAPI interface {
	Create(ctx context.Context, req projects.CreateProjectRequest) (*kube.KusoProject, error)
	AddService(ctx context.Context, project string, req projects.CreateServiceRequest) (*kube.KusoService, error)
	SetEnvValue(ctx context.Context, project, service, name, value string) (*kube.KusoService, error)
	GetService(ctx context.Context, project, service string) (*kube.KusoService, error)
}

// AddonsAPI is the minimal addons.Service surface the importer uses.
type AddonsAPI interface {
	Add(ctx context.Context, project string, req addons.CreateAddonRequest) (*kube.KusoAddon, error)
}

// CoolifyClient is the minimal coolify.Client surface — just the per-
// app env listing. Interface so tests can return canned env slices
// without a real Coolify HTTP server.
type CoolifyClient interface {
	ListApplicationEnvs(ctx context.Context, appUUID string) ([]coolify.EnvVar, error)
}

// Service is the importer entry point. Constructed in main with the
// in-process projects + addons services + an optional logger;
// handlers call ImportCoolify(...) and write the JSON response.
type Service struct {
	Projects ProjectsAPI
	Addons   AddonsAPI
	Logger   *slog.Logger
}

// ImportCoolify provisions kuso resources from an already-fetched
// Coolify inventory. picked is the set of Coolify UUIDs the operator
// ticked in the wizard; anything else in the inventory is ignored.
// The Coolify-side client `c` is held only for ListApplicationEnvs
// per-app — the inventory itself has already been snapshotted.
//
// Single-tenant: this is an admin-level operation and the audit log
// records it as one event (the handler stamps the audit entry; the
// importer just returns the result).
func (s *Service) ImportCoolify(ctx context.Context, c CoolifyClient, inv *coolify.Inventory, picked map[string]struct{}) Result {
	out := Result{}
	if s.Projects == nil || s.Addons == nil {
		out.Errors = append(out.Errors, Detail{Kind: "import", Name: "coolify", Reason: "migration service misconfigured (projects or addons nil)"})
		return out
	}

	// Over the whole inventory, so an environment picked on its own still
	// stays out of the project production was imported into.
	placed := *inv
	placed.Items, _ = coolify.PlaceEnvironments(inv.Items)
	inv = &placed

	byCoolifyName, coolifyOrder := groupPicked(inv, picked, &out)
	slugFor := coolify.AssignKusoSlugs(coolifyOrder)

	for _, coolifyName := range coolifyOrder {
		projectSlug := slugFor[coolifyName]
		items := byCoolifyName[coolifyName]
		s.importOneProject(ctx, c, projectSlug, items, inv.Items, &out)
	}
	if s.Logger != nil {
		s.Logger.Info("coolify import committed",
			"projects", out.ProjectsCreated,
			"services", out.ServicesCreated,
			"addons", out.AddonsCreated,
			"envVars", out.EnvVarsCreated,
			"skipped", len(out.Skipped),
			"errors", len(out.Errors),
		)
	}
	return out
}

// groupPicked partitions the inventory's picked-and-migrate-classified
// items by Coolify project name. Items that fail the gate (not
// picked, not migrate-classified, missing project) are stamped as
// skip rows on the result so the operator can see why each was
// excluded.
//
// coolifyOrder is preserved in source order so AssignKusoSlugs is
// deterministic — the first occurrence of each name wins the bare
// slug and later collisions get -2/-3 suffixes.
func groupPicked(inv *coolify.Inventory, picked map[string]struct{}, out *Result) (map[string][]coolify.Item, []string) {
	by := map[string][]coolify.Item{}
	order := []string{}
	known := map[string]bool{}
	for _, it := range inv.Items {
		uuid := coolify.ItemUUID(it)
		if uuid == "" {
			continue
		}
		known[uuid] = true
		if _, ok := picked[uuid]; !ok {
			continue
		}
		kind := coolify.ItemKind(it)
		if it.Verdict.Action != "migrate" {
			out.Skipped = append(out.Skipped, Detail{
				Kind:   kind,
				Name:   it.Name,
				Reason: "verdict=" + it.Verdict.Action + " (preview classifier blocked import)",
			})
			continue
		}
		if it.ProjectName == "" {
			out.Skipped = append(out.Skipped, Detail{Kind: kind, Name: it.Name, Reason: "no Coolify project"})
			continue
		}
		if _, ok := by[it.ProjectName]; !ok {
			order = append(order, it.ProjectName)
		}
		by[it.ProjectName] = append(by[it.ProjectName], it)
	}
	for _, uuid := range slices.Sorted(maps.Keys(picked)) {
		if !known[uuid] {
			out.Skipped = append(out.Skipped, Detail{Kind: "resource", Name: uuid, Reason: "Coolify has no resource with this UUID"})
		}
	}
	return by, order
}

// importOneProject provisions a single kuso project from its grouped
// Coolify items. all is the whole inventory: an app can point at a database
// of another project. Databases come first, so an app's variables can
// reference their addons.
func (s *Service) importOneProject(ctx context.Context, c CoolifyClient, projectSlug string, items, all []coolify.Item, out *Result) {
	defaultRepoURL, defaultBranch := coolify.DefaultRepo(items)
	if !s.createProject(ctx, projectSlug, defaultRepoURL, defaultBranch, out) {
		return
	}

	// Named over the whole Coolify project, not the picked part: a second
	// import of the other "db" must not land on the first one's addon.
	group := slices.DeleteFunc(slices.Clone(all), func(it coolify.Item) bool {
		return it.ProjectName != items[0].ProjectName || it.Verdict.Action != "migrate"
	})
	addonSlugs := coolify.AssignAddonSlugs(group)
	imported := map[*coolify.Database]string{}
	for _, it := range items {
		if it.Database == nil {
			continue
		}
		if s.importDatabase(ctx, projectSlug, addonSlugs[it.Database], it, out) {
			imported[it.Database] = addonSlugs[it.Database]
		}
	}
	slugs := coolify.AssignServiceSlugs(group)
	hosts := coolify.NewHosts(all, imported)
	for _, it := range items {
		if it.App == nil {
			continue
		}
		s.importApp(ctx, c, projectSlug, slugs[it.App], it, hosts, out)
	}
}

// createProject calls projects.Create and stamps the right row on
// the result. Returns true to continue with children, false to skip.
// Conflict is treated as success (idempotent re-run); other errors
// stop this project's import.
func (s *Service) createProject(ctx context.Context, slug, repoURL, branch string, out *Result) bool {
	req := projects.CreateProjectRequest{Name: slug}
	if repoURL != "" {
		req.DefaultRepo = &projects.CreateProjectRepoSpec{URL: repoURL, DefaultBranch: branch}
	}
	_, err := s.Projects.Create(ctx, req)
	switch {
	case err == nil:
		out.ProjectsCreated++
		return true
	case errors.Is(err, projects.ErrConflict):
		// Already exists — fine, fall through to children. Lets the
		// operator re-run the wizard to add newly-imported services
		// to an existing kuso project without rolling the project.
		return true
	default:
		out.Errors = append(out.Errors, Detail{Kind: "project", Name: slug, Reason: err.Error()})
		return false
	}
}

// importApp creates the KusoService + writes its env vars. Per-row
// errors are appended to out and don't fail the larger import.
func (s *Service) importApp(ctx context.Context, c CoolifyClient, projectSlug, svcSlug string, it coolify.Item, hosts coolify.Hosts, out *Result) {
	svcReq, dropped := serviceRequest(svcSlug, it.App)
	for _, d := range dropped {
		out.Dropped = append(out.Dropped, Detail{Kind: "service", Name: projectSlug + "/" + svcSlug, Reason: d})
	}
	if _, err := s.Projects.AddService(ctx, projectSlug, svcReq); err != nil {
		if !errors.Is(err, projects.ErrConflict) {
			out.Errors = append(out.Errors, Detail{Kind: "service", Name: projectSlug + "/" + svcSlug, Reason: err.Error()})
			return
		}
		// Service already exists. Only a re-run of this same app may
		// sync env into it; writing into an unrelated service would
		// overwrite its variables.
		if err := s.checkExistingServiceRepo(ctx, projectSlug, svcSlug, svcReq); err != nil {
			out.Errors = append(out.Errors, Detail{Kind: "service", Name: projectSlug + "/" + svcSlug, Reason: err.Error()})
			return
		}
	} else {
		out.ServicesCreated++
	}

	envs, err := c.ListApplicationEnvs(ctx, it.App.UUID)
	if err != nil {
		out.Errors = append(out.Errors, Detail{Kind: "env", Name: projectSlug + "/" + svcSlug, Reason: "list envs: " + err.Error()})
		return
	}
	// SetEnvValue is the write `kuso env set` uses: credentials go to the
	// managed Secret instead of the service CR.
	name := projectSlug + "/" + svcSlug
	for _, v := range coolify.PlanEnv(envs, hosts) {
		if _, err := s.Projects.SetEnvValue(ctx, projectSlug, svcSlug, v.Key, v.Value); err != nil {
			out.Errors = append(out.Errors, Detail{Kind: "env", Name: name, Reason: v.Key + ": " + err.Error()})
			continue
		}
		out.EnvVarsCreated++
		if v.Note != "" {
			out.Dropped = append(out.Dropped, Detail{Kind: "env", Name: name, Reason: v.Key + " " + v.Note})
		}
	}
}

// serviceRequest maps a Coolify app through coolify.PlanService, the
// mapping the CLI's `kuso migrate coolify` uses too. The second return
// lists the Coolify settings the request can't carry.
func serviceRequest(slug string, app *coolify.Application) (projects.CreateServiceRequest, []string) {
	plan := coolify.PlanService(app)
	req := projects.CreateServiceRequest{
		Name:       slug,
		Runtime:    plan.Runtime,
		Port:       int32(plan.Port),
		Dockerfile: plan.Dockerfile,
	}
	if plan.Runtime == "image" {
		req.Image = &projects.ServiceImageSpec{Repository: plan.ImageRepository, Tag: plan.ImageTag}
	} else {
		req.Repo = &projects.CreateServiceRepo{URL: plan.RepoURL, Path: plan.RepoPath, DefaultBranch: plan.Branch}
	}
	if plan.StaticOutputDir != "" {
		req.Static = &projects.ServiceStaticSpec{OutputDir: plan.StaticOutputDir}
	}
	return req, plan.Dropped
}

// checkExistingServiceRepo confirms a service that already exists was built
// from the same repo URL + path (or, for runtime=image, the same image
// repository) this app wants. Mirrors the CLI's check.
func (s *Service) checkExistingServiceRepo(ctx context.Context, project, service string, wantReq projects.CreateServiceRequest) error {
	svc, err := s.Projects.GetService(ctx, project, service)
	if err != nil {
		return fmt.Errorf("exists, and its repo can't be read to confirm it's this app: %w", err)
	}
	if wantReq.Image != nil {
		var gotRepo string
		if svc.Spec.Image != nil {
			gotRepo = svc.Spec.Image.Repository
		}
		if gotRepo != wantReq.Image.Repository {
			return fmt.Errorf("already exists for a different image (%q, this app is %q)", gotRepo, wantReq.Image.Repository)
		}
		return nil
	}
	want := wantReq.Repo
	var gotURL, gotPath string
	if svc.Spec.Repo != nil {
		gotURL, gotPath = svc.Spec.Repo.URL, svc.Spec.Repo.Path
	}
	if !coolify.SameSource(gotURL, gotPath, want.URL, want.Path) {
		return fmt.Errorf("already exists for a different repo (%s path=%q, this app is %s path=%q)",
			kube.StripRepoURLCredentials(gotURL), gotPath, want.URL, want.Path)
	}
	return nil
}

// importDatabase creates the KusoAddon for a Coolify standalone DB.
// Unsupported types (anything coolify.AddonKindFromCoolify doesn't
// recognise) are stamped as skip rows so the operator knows the row
// was seen but not provisioned. Reports whether the addon is there.
func (s *Service) importDatabase(ctx context.Context, projectSlug, addonName string, it coolify.Item, out *Result) bool {
	kind := coolify.AddonKindFromCoolify(it.Database.DatabaseType)
	if kind == "" {
		out.Skipped = append(out.Skipped, Detail{
			Kind:   "addon",
			Name:   it.Name,
			Reason: "unsupported database type " + it.Database.DatabaseType,
		})
		return false
	}
	req := addons.CreateAddonRequest{
		Name:    addonName,
		Kind:    kind,
		Version: coolify.AddonVersionFromImage(kind, it.Database.Image),
	}
	if _, err := s.Addons.Add(ctx, projectSlug, req); err != nil {
		if !errors.Is(err, addons.ErrConflict) {
			out.Errors = append(out.Errors, Detail{
				Kind:   "addon",
				Name:   projectSlug + "/" + addonName,
				Reason: err.Error(),
			})
			return false
		}
		out.Dropped = append(out.Dropped, Detail{
			Kind:   "addon",
			Name:   projectSlug + "/" + addonName,
			Reason: "already existed; the variables that reference it use that one, so check it is from an earlier import",
		})
		return true
	}
	out.AddonsCreated++
	return true
}
