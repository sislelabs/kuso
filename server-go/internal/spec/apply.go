package spec

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"

	"kuso/server/internal/addons"
	"kuso/server/internal/crons"
	"kuso/server/internal/kube"
	"kuso/server/internal/projects"
	"kuso/server/internal/secrets"
	"kuso/server/internal/trash"
)

// projectsReconciler is the slice of projects.Service that Apply
// uses. A narrow interface so the reconciler is unit-testable.
// GetService backs the mask-sentinel resolution: an applied spec that
// round-trips the masked export needs the live CR to recover the real
// stored values.
type projectsReconciler interface {
	Get(ctx context.Context, name string) (*kube.KusoProject, error)
	CheckUpdate(ctx context.Context, name string, req projects.UpdateProjectRequest) error
	Update(ctx context.Context, name string, req projects.UpdateProjectRequest) (*kube.KusoProject, error)
	GetService(ctx context.Context, project, service string) (*kube.KusoService, error)
	AddService(ctx context.Context, project string, req projects.CreateServiceRequest) (*kube.KusoService, error)
	PatchService(ctx context.Context, project, service string, req projects.PatchServiceRequest) (*kube.KusoService, error)
	CheckService(ctx context.Context, project string, req projects.CreateServiceRequest) error
	CheckPatch(ctx context.Context, project, service string, req projects.PatchServiceRequest) error
	DeleteService(ctx context.Context, project, service string) error
	CheckNoCopies(ctx context.Context, project, service string, toBin bool) error
	SetEnvPending(ctx context.Context, project, service string, envVars []projects.EnvVar) error
	SetSubscribedAddons(ctx context.Context, project, service string, addons, expected []string) (*kube.KusoService, error)
	SetSharedEnvKeys(ctx context.Context, project, service string, keys, expected []string) (*kube.KusoService, error)
	ListSubscribableSharedKeys(ctx context.Context, project, service string) (*projects.SubscribableSharedKeys, error)
	CreateEnvGroup(ctx context.Context, project string, req projects.CreateEnvGroupRequest) (*projects.EnvGroupSummary, error)
	ResolveDeployEnv(ctx context.Context, project, service, env string) (*kube.KusoEnvironment, error)
	EnvAddonOrigins(ctx context.Context, project, env string) (map[string]string, error)
	SetEnvironmentBranch(ctx context.Context, project, service, env, branch string) error
	SetEnvScopedVar(ctx context.Context, project, service, envName, name string, req projects.SetEnvVarRequest) (*kube.KusoEnvironment, error)
	UnsetEnvScopedVar(ctx context.Context, project, service, envName, name string) (*kube.KusoEnvironment, error)
}

// addonsReconciler is the slice of addons.Service that Apply uses.
type addonsReconciler interface {
	Add(ctx context.Context, project string, req addons.CreateAddonRequest) (*kube.KusoAddon, error)
	Update(ctx context.Context, project, name string, req addons.UpdateAddonRequest) (*kube.KusoAddon, error)
	Delete(ctx context.Context, project, addon string) error
	EnablePublicTCP(ctx context.Context, project, name string, opts addons.PublicTCPOptions) (*kube.KusoAddonPublicTCP, error)
	DisablePublicTCP(ctx context.Context, project, name string) error
	ListRetained(ctx context.Context, project string) ([]addons.RetainedAddon, error)
	Reattach(ctx context.Context, project, name string, req addons.ReattachRequest) (*kube.KusoAddon, error)
	CheckAdd(ctx context.Context, project string, req addons.CreateAddonRequest, then *addons.UpdateAddonRequest) error
	PreviewUpdate(ctx context.Context, project, name string, req addons.UpdateAddonRequest) (*addons.UpdatePreview, error)
}

// cronsReconciler is the slice of crons.Service that Apply uses.
type cronsReconciler interface {
	AddProject(ctx context.Context, project string, req crons.CreateProjectCronRequest) (*kube.KusoCron, error)
	UpdateProject(ctx context.Context, project, name string, req crons.UpdateProjectCronRequest) (*kube.KusoCron, error)
	DeleteProject(ctx context.Context, project, name string) error
	CheckAddProject(ctx context.Context, project string, req crons.CreateProjectCronRequest) error
	CheckUpdateProject(ctx context.Context, project, name string, req crons.UpdateProjectCronRequest) error
	CheckAdd(ctx context.Context, project, service string, req crons.CreateCronRequest) error
	Add(ctx context.Context, project, service string, req crons.CreateCronRequest) (*kube.KusoCron, error)
	Update(ctx context.Context, project, service, name string, req crons.UpdateCronRequest) (*kube.KusoCron, error)
	Delete(ctx context.Context, project, service, name string) error
}

// secretsReconciler is the slice of secrets.Service that Apply uses to
// implement generate-once secrets. ListKeys reports which keys already
// exist in the per-service Secret (so we don't re-mint); SetKeyOpts writes
// a generated value into the shared (env="") Secret (which auto-attaches
// to envFromSecrets) WITH the shadow guard — so a generated key that would
// shadow a project-shared key of the same name surfaces as an error rather
// than silently overriding it. MarkGenerated tags the key so config-as-code
// Export can re-emit the `{generate}` form. Optional — nil disables
// generation (generate directives then surface as a per-service error).
type secretsReconciler interface {
	ListKeys(ctx context.Context, project, service, env string) ([]string, error)
	SetKeyOpts(ctx context.Context, project, service, env, key, value string, opts secrets.SetOptions) error
	MarkGenerated(ctx context.Context, project, service, key, kind string) error
}

// Reconciler bundles the dependencies Apply needs. Callers construct
// it once at boot and reuse — no per-request state. *projects.Service
// / *addons.Service / *crons.Service all satisfy these interfaces.
type Reconciler struct {
	Projects projectsReconciler
	Addons   addonsReconciler
	Crons    cronsReconciler
	// Secrets implements generate-once secrets. Optional: when nil, a
	// service that declares a `{generate: …}` env value gets a per-step
	// error instead of a silently-skipped secret.
	Secrets secretsReconciler
	// Bin is the recycle bin a prune deletes into, like any other delete.
	// nil, or a bin that is off, deletes at once.
	Bin *trash.Service
}

// binned moves what a prune deletes to the recycle bin. false means the
// caller deletes it right away: the bin is off or never keeps this object.
func (r *Reconciler) binned(ctx context.Context, kind, project, name string, opts ApplyOpts) (bool, error) {
	if !r.Bin.Enabled() {
		return false, nil
	}
	_, err := r.Bin.Put(ctx, kind, project, name, cmp.Or(opts.By, "kuso.yml"), trash.PutOptions{})
	if errors.Is(err, trash.ErrNotKept) {
		return false, nil
	}
	return true, err
}

// ApplyOpts tunes a single Apply run. RotateSecrets forces generated
// secrets to be re-minted even when they already exist (the deliberate
// escape hatch — a normal apply is generate-once and never rotates).
//
// AdoptData brings back the kept data of addons the plan would create
// (Plan.AddonsRetained). InstanceAdmin: the caller may also bring back data
// kuso can't tie to this project.
type ApplyOpts struct {
	RotateSecrets bool
	AdoptData     bool
	InstanceAdmin bool
	// WithholdSecrets: the caller may not read the project's secrets, so
	// environments it creates get none of production's values.
	WithholdSecrets bool
	// FromPush: a git push applies the file. A new service that leaves out
	// sharedEnvKeys or addons gets no shared key, and only the addons this
	// apply creates; ApplyResult.Withheld says what it went without.
	FromPush bool
	// By is who the recycle bin records as having deleted what a prune removes.
	By string
}

// MarkRetained fills plan.AddonsRetained. Best-effort: without it an addon
// create over kept data is still refused.
func (r *Reconciler) MarkRetained(ctx context.Context, plan *Plan, project string) error {
	if r.Addons == nil || len(plan.AddonsToCreate) == 0 {
		return nil
	}
	kept, err := r.Addons.ListRetained(ctx, project)
	if err != nil {
		return err
	}
	plan.MarkRetained(project, kept)
	return nil
}

// MarkRotated fills plan.SecretsToRotate, for an apply that will run with
// ApplyOpts.RotateSecrets.
func (r *Reconciler) MarkRotated(ctx context.Context, plan *Plan, f *File) error {
	if r.Secrets == nil {
		return nil
	}
	for _, s := range f.Services {
		gen := generatedKeys(s)
		if len(gen) == 0 || slices.Contains(plan.ServicesToCreate, s.Name) {
			continue
		}
		have, err := r.Secrets.ListKeys(ctx, f.Project, s.Name, "")
		if err != nil {
			return fmt.Errorf("read %s's secret keys: %w", s.Name, err)
		}
		gen = slices.DeleteFunc(gen, func(k string) bool { return !slices.Contains(have, k) })
		if len(gen) > 0 {
			plan.SecretsToRotate = append(plan.SecretsToRotate, ExecChange{Resource: "service:" + s.Name, Fields: gen})
		}
	}
	return nil
}

// generatedKeys are the service's `{generate: …}` keys, sorted.
func generatedKeys(s ServiceSpec) []string {
	var out []string
	for k, v := range s.Env {
		if v.IsGenerated() {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

// ApplyResult is what the API returns: the plan we executed plus a
// per-step error list. We don't fail the whole apply on one bad
// service — we surface every failure so the user can fix them in
// one round-trip rather than push, fail, push, fail.
type ApplyResult struct {
	Plan   *Plan       `json:"plan"`
	Errors []StepError `json:"errors,omitempty"`
	// Withheld is set for a push only (ApplyOpts.FromPush).
	Withheld []Withheld `json:"-"`
}

// Withheld is what a service created by a push was not given.
type Withheld struct {
	Service    string
	SharedKeys []string
	Addons     []string
}

type StepError struct {
	Resource string `json:"resource"` // "service:api" / "addon:db" / "cron:nightly"
	Op       string `json:"op"`       // "create" / "update" / "delete"
	Message  string `json:"message"`
}

// Apply turns the plan into kube writes. Order:
//  1. addons first (services depend on their secrets via env-from)
//  2. services next (created → updated → deleted, in that order so
//     a rename pattern doesn't leave us briefly serviceless)
//  3. crons last (kind=service crons reference a built service)
//
// Returns the executed plan + any per-step failures. Top-level error
// is reserved for things that prevent any progress (DB down, kube
// auth gone).
func (r *Reconciler) Apply(ctx context.Context, plan *Plan, f *File, opts ApplyOpts) (*ApplyResult, error) {
	// Defensive prune gate: PlanFor already strips *ToDelete sets when
	// prune is false, but Apply must not trust the caller to have run
	// PlanFor with the same File. A plan carrying deletions against a
	// prune:false file is a bug — refuse before any kube write.
	if !f.Prune && len(plan.ServicesToDelete)+len(plan.AddonsToDelete)+len(plan.CronsToDelete) > 0 {
		return nil, fmt.Errorf("%w: plan has deletions but kuso.yaml sets prune:false", ErrInvalid)
	}

	out := &ApplyResult{Plan: plan}

	settings := plan.project
	if settings == nil {
		settings = projectSettings(f, kube.KusoProjectSpec{})
	}
	for _, s := range settings {
		if _, err := r.Projects.Update(ctx, f.Project, s.req); err != nil {
			out.Errors = append(out.Errors, StepError{Resource: "project:" + f.Project, Op: "update", Message: err.Error()})
		}
	}

	desiredAddons := map[string]AddonSpec{}
	for _, a := range f.Addons {
		desiredAddons[a.Name] = a
	}
	desiredSvcs := map[string]ServiceSpec{}
	for _, s := range f.Services {
		desiredSvcs[s.Name] = s
	}
	desiredCrons := map[string]CronSpec{}
	for _, c := range f.Crons {
		desiredCrons[c.Name] = c
	}

	setPublicTCP := func(name, op string) {
		p, ok := plan.addonTCP[name]
		if !ok {
			return
		}
		var err error
		if p.Enabled {
			_, err = r.Addons.EnablePublicTCP(ctx, f.Project, name, p.options())
		} else {
			err = r.Addons.DisablePublicTCP(ctx, f.Project, name)
		}
		if err != nil {
			out.Errors = append(out.Errors, StepError{Resource: "addon:" + name, Op: op, Message: "publicTCP: " + err.Error()})
		}
	}
	newAddons, heldAddons := []string{}, slices.Clone(plan.liveAddons)
	for _, name := range plan.AddonsToCreate {
		a := desiredAddons[name]
		if i := slices.IndexFunc(plan.AddonsRetained, func(k RetainedAddon) bool { return k.Name == name }); i >= 0 && opts.AdoptData {
			back, err := r.Addons.Reattach(ctx, f.Project, name, addons.ReattachRequest{
				Kind: a.Kind, Version: a.Version, Database: a.Database, Admin: opts.InstanceAdmin,
			})
			if err != nil {
				out.Errors = append(out.Errors, StepError{Resource: "addon:" + name, Op: "reattach", Message: err.Error()})
				continue
			}
			// It came back with the settings it was deleted with.
			req, _, notApplied := diffAddon(exportAddon(f.Project, *back), a)
			if len(notApplied) > 0 {
				plan.Changes = append(plan.Changes, ResourceChange{Resource: "addon:" + name, Fields: notApplied, NotApplied: true})
			}
			if req != (addons.UpdateAddonRequest{}) {
				if _, err := r.Addons.Update(ctx, f.Project, name, req); err != nil {
					out.Errors = append(out.Errors, StepError{Resource: "addon:" + name, Op: "update", Message: err.Error()})
				}
			}
			setPublicTCP(name, "update")
			continue
		}
		created, err := r.Addons.Add(ctx, f.Project, addonCreateReq(a))
		if err != nil {
			out.Errors = append(out.Errors, StepError{Resource: "addon:" + name, Op: "create", Message: err.Error()})
			continue
		}
		if created != nil && created.Annotations[kube.AnnotationMountOnRequest] != "" {
			heldAddons = append(heldAddons, name)
			plan.Warnings = append(plan.Warnings, fmt.Sprintf("addon %s is mounted only by services that list it under addons: %s", name, created.Annotations[kube.AnnotationMountOnRequest]))
		} else {
			newAddons = append(newAddons, name)
		}
		// CreateAddonRequest carries no backup config — apply it via a
		// post-create Update when the spec asks for it.
		if a.Backup != nil {
			if _, err := r.Addons.Update(ctx, f.Project, name, addonBackupUpdateReq(a)); err != nil {
				out.Errors = append(out.Errors, StepError{Resource: "addon:" + name, Op: "update", Message: err.Error()})
			}
		}
		setPublicTCP(name, "create")
	}
	for _, name := range plan.AddonsToUpdate {
		req, planned := plan.addonPatch[name]
		if planned && req != (addons.UpdateAddonRequest{}) {
			if _, err := r.Addons.Update(ctx, f.Project, name, req); err != nil {
				out.Errors = append(out.Errors, StepError{Resource: "addon:" + name, Op: "update", Message: err.Error()})
			}
		}
		setPublicTCP(name, "update")
	}

	// Mask-sentinel guard for the config-as-code round-trip. GET /spec
	// masks literal env values ("••••••••") for callers without
	// secrets:read, and every hand-written env write path refuses the
	// sentinel — this declarative loop is the one remaining
	// read-modify-write client, so without a guard an editor applying
	// the masked export would write the literal mask over every secret.
	// Semantics (apply is declarative full-replace, so a masked value
	// almost always means "keep what's there"):
	//   - update: each sentinel value is RESOLVED against the service's
	//     stored literal for that key; a sentinel with no stored literal
	//     to keep fails the service's env step (nothing is written for
	//     that service, so the stored env survives intact).
	//   - create: there is nothing stored to keep — the whole create is
	//     refused with an error naming the offending keys.
	skippedCreate := map[string]bool{}
	refused := map[string]string{}
	for _, e := range plan.Errors {
		if e.Op != "env" {
			refused[e.Resource] = e.Message
		}
	}
	for _, name := range plan.ServicesToCreate {
		if msg := refused["service:"+name]; msg != "" {
			skippedCreate[name] = true
			out.Errors = append(out.Errors, StepError{Resource: "service:" + name, Op: "create", Message: msg})
			continue
		}
		if keys := maskedEnvKeys(desiredSvcs[name].Env); len(keys) > 0 {
			skippedCreate[name] = true
			out.Errors = append(out.Errors, StepError{
				Resource: "service:" + name, Op: "create",
				Message: fmt.Sprintf("env %s: value is the masked placeholder %q — a new service has no stored value to keep; supply the real value or remove the key", strings.Join(keys, ", "), projects.EnvMaskSentinel),
			})
			continue
		}
		if bad := plan.badRefs[name]; len(bad) > 0 {
			skippedCreate[name] = true
			out.Errors = append(out.Errors, StepError{Resource: "service:" + name, Op: "create", Message: strings.Join(bad, "; ")})
			continue
		}
		req := serviceCreateReq(desiredSvcs[name])
		if opts.FromPush {
			// Lists, never nil: a nil one is filled with everything later.
			if req.SharedEnvKeys = desiredSvcs[name].SharedEnvKeys; req.SharedEnvKeys == nil {
				req.SharedEnvKeys = &[]string{}
			}
			if req.SubscribedAddons == nil {
				req.SubscribedAddons = &newAddons
			}
		}
		if _, err := r.Projects.AddService(ctx, f.Project, req); err != nil {
			out.Errors = append(out.Errors, StepError{Resource: "service:" + name, Op: "create", Message: err.Error()})
			continue
		}
		if opts.FromPush {
			r.noteWithheld(ctx, f.Project, desiredSvcs[name], heldAddons, out)
			continue
		}
		r.setSharedKeys(ctx, f.Project, desiredSvcs[name], "create", out)
	}
	for _, name := range plan.ServicesToUpdate {
		if msg := refused["service:"+name]; msg != "" {
			out.Errors = append(out.Errors, StepError{Resource: "service:" + name, Op: "update", Message: msg})
			continue
		}
		// A PlanFor plan carries the minimal patch (only differing
		// fields); a hand-built plan falls back to the full declarative
		// request.
		req, planned := plan.svcPatch[name]
		if !planned {
			req = servicePatchReq(desiredSvcs[name])
		}
		if !patchIsEmpty(req) {
			if _, err := r.Projects.PatchService(ctx, f.Project, name, req); err != nil {
				out.Errors = append(out.Errors, StepError{Resource: "service:" + name, Op: "update", Message: err.Error()})
			}
		}
		if list := desiredSvcs[name].Addons; list != nil && (!planned || plan.svcAddons[name]) {
			if _, err := r.Projects.SetSubscribedAddons(ctx, f.Project, name, *list, nil); err != nil {
				out.Errors = append(out.Errors, StepError{Resource: "service:" + name, Op: "update", Message: "addons: " + err.Error()})
			}
		}
		if !planned || plan.svcSharedKeys[name] {
			r.setSharedKeys(ctx, f.Project, desiredSvcs[name], "update", out)
		}
		if envChanged, ok := plan.svcEnvChanged[name]; ok && !envChanged {
			continue
		}
		// SetEnv is a full replace — an empty/omitted env: block in the
		// YAML declaratively resets the service to zero env vars.
		// mapToEnvVars(nil) returns an empty slice and SetEnv applies
		// that as a full replace (svc.Spec.EnvVars = []), so omitting
		// env: clears existing vars rather than leaving them stale.
		if bad := plan.badRefs[name]; len(bad) > 0 {
			out.Errors = append(out.Errors, StepError{Resource: "service:" + name, Op: "env", Message: strings.Join(bad, "; ")})
			continue
		}
		envVars := mapToEnvVars(desiredSvcs[name].Env)
		if err := r.resolveMaskedEnv(ctx, f.Project, name, envVars); err != nil {
			// Refuse the WHOLE env write, not just the masked key: env
			// apply is a full replace, so a partial write would delete
			// the very key whose value we couldn't recover.
			out.Errors = append(out.Errors, StepError{Resource: "service:" + name, Op: "env", Message: err.Error()})
		} else if err := r.Projects.SetEnvPending(ctx, f.Project, name, envVars); err != nil {
			out.Errors = append(out.Errors, StepError{Resource: "service:" + name, Op: "env", Message: err.Error()})
		}
	}
	for _, name := range plan.ServicesToDelete {
		// Its copies go along, as in every prune before; a database only
		// when somebody asks for that by name.
		err := r.Projects.CheckNoCopies(ctx, f.Project, name, r.Bin.Enabled())
		if has, ok := errors.AsType[*projects.HasCopiesError](err); err == nil || ok && !has.TakesAddons() {
			var kept bool
			if kept, err = r.binned(ctx, trash.KindService, f.Project, name, opts); !kept {
				err = r.Projects.DeleteService(ctx, f.Project, name)
			}
		}
		if err != nil {
			out.Errors = append(out.Errors, StepError{Resource: "service:" + name, Op: "delete", Message: err.Error()})
		}
	}

	for _, name := range plan.ServicesToCreate {
		envVars := mapToEnvVars(desiredSvcs[name].Env)
		if skippedCreate[name] || len(envVars) == 0 {
			continue
		}
		if err := r.Projects.SetEnvPending(ctx, f.Project, name, envVars); err != nil {
			out.Errors = append(out.Errors, StepError{Resource: "service:" + name, Op: "env", Message: err.Error()})
		}
	}

	// Generate-once secrets. Run for every created/updated service AFTER
	// the service (and its env) exist, so the generated value's Secret
	// can attach to envFromSecrets. Generate-once: skip a key that already
	// exists in the per-service Secret unless opts.RotateSecrets forces it.
	// Generated values live in the Secret, NOT the CR's cleartext env — so
	// they survive the declarative env full-replace above untouched.
	// Unchanged services are included: a --rotate-secrets apply must
	// reach them, and generate-once makes the pass a no-op otherwise.
	for _, name := range append(append(append([]string{}, plan.ServicesToCreate...), plan.ServicesToUpdate...), plan.ServicesUnchanged...) {
		if skippedCreate[name] {
			continue // create was refused (masked env) — nothing to attach to
		}
		r.generateSecrets(ctx, f.Project, name, desiredSvcs[name], opts, out)
	}

	svcCrons := desiredServiceCrons(f)
	for _, name := range plan.CronsToCreate {
		if svc, short, ok := strings.Cut(name, "/"); ok {
			if skippedCreate[svc] {
				out.Errors = append(out.Errors, StepError{Resource: "cron:" + serviceCronKey(svc, short), Op: "create", Message: "not created: its service " + svc + " could not be created"})
				continue
			}
			if _, err := r.Crons.Add(ctx, f.Project, svc, serviceCronCreateReq(svcCrons[name])); err != nil {
				out.Errors = append(out.Errors, StepError{Resource: "cron:" + serviceCronKey(svc, short), Op: "create", Message: err.Error()})
			}
			continue
		}
		if _, err := r.Crons.AddProject(ctx, f.Project, cronCreateReq(desiredCrons[name])); err != nil {
			out.Errors = append(out.Errors, StepError{Resource: "cron:" + name, Op: "create", Message: err.Error()})
		}
	}
	for _, name := range plan.CronsToUpdate {
		if svc, short, ok := strings.Cut(name, "/"); ok {
			if _, err := r.Crons.Update(ctx, f.Project, svc, short, serviceCronUpdateReq(svcCrons[name])); err != nil {
				out.Errors = append(out.Errors, StepError{Resource: "cron:" + name, Op: "update", Message: err.Error()})
			}
			continue
		}
		if _, err := r.Crons.UpdateProject(ctx, f.Project, name, cronUpdateReq(desiredCrons[name])); err != nil {
			out.Errors = append(out.Errors, StepError{Resource: "cron:" + name, Op: "update", Message: err.Error()})
		}
	}
	for _, name := range plan.CronsToDelete {
		if svc, short, ok := strings.Cut(name, "/"); ok {
			if err := r.Crons.Delete(ctx, f.Project, svc, short); err != nil {
				out.Errors = append(out.Errors, StepError{Resource: "cron:" + name, Op: "delete", Message: err.Error()})
			}
			continue
		}
		if err := r.Crons.DeleteProject(ctx, f.Project, name); err != nil {
			out.Errors = append(out.Errors, StepError{Resource: "cron:" + name, Op: "delete", Message: err.Error()})
		}
	}

	// After services and crons, which may only now stop referencing the addon,
	// and before new environments, which would copy it. One an existing
	// environment's variables still use gets a second try once those are applied.
	deleteAddons := func(names []string, retry bool) (referenced []string) {
		for _, name := range names {
			kept, err := r.binned(ctx, trash.KindAddon, f.Project, name, opts)
			if !kept {
				err = r.Addons.Delete(ctx, f.Project, name)
			}
			if retry && errors.Is(err, addons.ErrReferenced) {
				referenced = append(referenced, name)
			} else if err != nil {
				out.Errors = append(out.Errors, StepError{Resource: "addon:" + name, Op: "delete", Message: err.Error()})
			}
		}
		return referenced
	}
	referenced := deleteAddons(plan.AddonsToDelete, true)
	r.applyEnvironments(ctx, plan, f, opts, out)
	deleteAddons(referenced, false)
	return out, nil
}

// serviceCreateReq maps a kuso.yaml ServiceSpec to the projects domain
// create request, covering every field the schema exposes.
func serviceCreateReq(s ServiceSpec) projects.CreateServiceRequest {
	repoURL, repoPath := splitRepo(s.Repo, s.Path)
	req := projects.CreateServiceRequest{
		Name:    s.Name,
		Runtime: s.Runtime,
		Port:    s.Port,
		Command: s.Command,
	}
	// A branch with no repo: still means "deploy this branch" of the
	// project's default repo, which AddService falls back to on an empty URL.
	if repoURL != "" || s.Branch != "" {
		req.Repo = &projects.CreateServiceRepo{URL: repoURL, Path: repoPath, DefaultBranch: s.Branch}
	}
	req.Internal = s.Internal
	req.PrivateEgress = s.PrivateEgress
	req.PlatformAPIEgress = s.PlatformAPIEgress
	req.WaitForCI = s.WaitForCI
	if s.Uptime != nil {
		disabled, path := s.Uptime.Disabled, s.Uptime.Path
		req.Uptime = &projects.UpdateUptimeSpec{Disabled: &disabled, Path: &path}
	}
	req.Verify = s.Verify.patch()
	req.RequestLimits = s.RequestLimits.patch()
	if s.Placement != nil {
		req.Placement = &kube.KusoPlacement{Labels: s.Placement.Labels, Nodes: s.Placement.Nodes}
	}
	for _, v := range s.Volumes {
		req.Volumes = append(req.Volumes, projects.VolumePatch{Name: v.Name, MountPath: v.MountPath, SizeGi: v.SizeGi, Backup: v.Backup.patch()})
	}
	if s.Scale != nil {
		req.Scale = &projects.ServiceScale{
			Min: s.Scale.Min, Max: s.Scale.Max, TargetCPU: s.Scale.TargetCPU,
			ScaleUpStabilizationSeconds: s.Scale.ScaleUpStabilizationSeconds, ScaleUpPods: s.Scale.ScaleUpPods,
			ScaleUpPercent: s.Scale.ScaleUpPercent, ScaleDownStabilizationSeconds: s.Scale.ScaleDownStabilizationSeconds,
		}
	}
	if s.Sleep != nil {
		req.Sleep = &projects.ServiceSleep{Enabled: s.Sleep.Enabled, AfterMinutes: s.Sleep.AfterMinutes, NonProduction: s.Sleep.NonProduction}
		if s.Sleep.ServeStale != nil {
			req.Sleep.ServeStale = *s.Sleep.ServeStale
		}
		if s.Sleep.WakeOn != nil {
			req.Sleep.ExcludePaths = s.Sleep.WakeOn.ExcludePaths
		}
	}
	if s.Static != nil {
		req.Static = &projects.ServiceStaticSpec{BuildCmd: s.Static.BuildCmd, OutputDir: s.Static.OutputDir}
	}
	if s.Buildpacks != nil {
		req.Buildpacks = &projects.ServiceBuildpacksSpec{BuilderImage: s.Buildpacks.Builder}
	}
	if s.Image != nil {
		req.Image = &projects.ServiceImageSpec{Repository: s.Image.Repository, Tag: s.Image.Tag}
		if s.Image.PullSecret != "" {
			ps := s.Image.PullSecret
			req.Image.PullSecret = &ps
		}
	}
	req.WatchPaths = s.WatchPaths
	for _, d := range s.Domains {
		req.Domains = append(req.Domains, projects.ServiceDomain(d))
	}
	if ev := mapToEnvVars(s.Env); len(ev) > 0 {
		req.EnvVars = ev
	}
	if s.Release != nil {
		req.Release = &projects.PatchReleaseRequest{
			Command:        s.Release.Command,
			TimeoutSeconds: s.Release.TimeoutSeconds,
			Rehearse:       new(s.Release.Rehearse),
		}
	}
	req.BuildArgs = s.BuildArgs
	req.PublicEnv = s.PublicEnv
	req.SecurityContext = toKubeSecurityContext(s.SecurityContext)
	req.Size = s.Size
	req.FromService = s.FromService
	if files := kubeFiles(s.Files); files != nil {
		req.Files = *files
	}
	req.Healthcheck = s.Healthcheck.kube()
	if s.StopGraceSeconds != nil {
		req.StopGraceSeconds = *s.StopGraceSeconds
	}
	req.SnapshotBeforeDeploy = s.SnapshotBeforeDeploy
	req.SubscribedAddons = s.Addons
	req.DisplayName = s.DisplayName
	req.Dockerfile = s.Dockerfile
	req.Resources = s.Resources.patch()
	req.StrictBuildSecrets = s.StrictBuildSecrets
	req.Previews = s.Previews.patch()
	req.DependencyUpdates = s.DependencyUpdates.patch()
	return req
}

// toKubeSecurityContext maps a kuso.yaml SecuritySpec to the kube CR
// shape. nil in, nil out — an omitted securityContext block leaves the
// chart default (drop-ALL, no escalation) in place.
func toKubeSecurityContext(s *SecuritySpec) *kube.KusoSecurityContext {
	if s == nil {
		return nil
	}
	out := &kube.KusoSecurityContext{AllowPrivilegeEscalation: s.AllowPrivilegeEscalation, HostUsers: s.HostUsers}
	if s.Capabilities != nil {
		out.Capabilities = &kube.KusoCapabilities{Add: s.Capabilities.Add}
	}
	return out
}

// securityContextPatch is the declarative-reset form for updates: an
// omitted block sends an explicit empty context (PatchService clears the
// field) instead of nil, which PatchService reads as "leave alone".
func securityContextPatch(s *SecuritySpec) *kube.KusoSecurityContext {
	if s == nil {
		return &kube.KusoSecurityContext{}
	}
	return toKubeSecurityContext(s)
}

// servicePatchReq maps a ServiceSpec to the partial update request.
// This is the declarative reset: every field is set unconditionally
// (a pointer to the value, even when zero) so an omitted YAML field
// resets the live CR back to its default.
func servicePatchReq(s ServiceSpec) projects.PatchServiceRequest {
	port := s.Port
	runtime := s.Runtime
	internal := s.Internal
	privateEgress := s.PrivateEgress
	platformAPIEgress := s.PlatformAPIEgress
	waitForCI := s.WaitForCI
	var uptime *projects.UpdateUptimeSpec
	if s.Uptime != nil {
		disabled, path := s.Uptime.Disabled, s.Uptime.Path
		uptime = &projects.UpdateUptimeSpec{Disabled: &disabled, Path: &path}
	}

	domains := make([]projects.ServiceDomain, 0, len(s.Domains))
	for _, d := range s.Domains {
		d.Host = strings.ToLower(strings.TrimSpace(d.Host))
		domains = append(domains, projects.ServiceDomain(d))
	}

	// Omitted scale keys reset to the create defaults, not to zeros (min 0
	// is scale-to-zero). diffServiceSpec lowers the max for a service with
	// a single-writer volume. Omitted speed keys clear the override: -1 for
	// a window (0 is a real value there), 0 for pods/percent.
	minReplicas, maxReplicas, targetCPU := 1, 5, 70
	if s.Scale != nil {
		if s.Scale.Min != nil {
			minReplicas = *s.Scale.Min
		}
		maxReplicas = max(maxReplicas, minReplicas)
		if s.Scale.Max > 0 {
			maxReplicas = s.Scale.Max
		}
		if s.Scale.TargetCPU > 0 {
			targetCPU = s.Scale.TargetCPU
		}
	}
	scale := &projects.PatchScaleRequest{
		Min:                           &minReplicas,
		Max:                           &maxReplicas,
		TargetCPU:                     &targetCPU,
		ScaleUpStabilizationSeconds:   intPtrAlways(-1),
		ScaleUpPods:                   intPtrAlways(0),
		ScaleUpPercent:                intPtrAlways(0),
		ScaleDownStabilizationSeconds: intPtrAlways(-1),
	}
	if s.Scale != nil {
		if v := s.Scale.ScaleUpStabilizationSeconds; v != nil {
			scale.ScaleUpStabilizationSeconds = intPtrAlways(*v)
		}
		if v := s.Scale.ScaleDownStabilizationSeconds; v != nil {
			scale.ScaleDownStabilizationSeconds = intPtrAlways(*v)
		}
		scale.ScaleUpPods = intPtrAlways(s.Scale.ScaleUpPods)
		scale.ScaleUpPercent = intPtrAlways(s.Scale.ScaleUpPercent)
	}

	sleep := &projects.PatchSleepRequest{}
	{
		enabled := false
		after := 30 // AddService's default
		nonProd := ""
		if s.Sleep != nil {
			enabled = s.Sleep.Enabled
			if s.Sleep.AfterMinutes > 0 {
				after = s.Sleep.AfterMinutes
			}
			nonProd = s.Sleep.NonProduction
			sleep.ServeStale = s.Sleep.ServeStale
			if w := s.Sleep.WakeOn; w != nil {
				sleep.WakeOn = &projects.PatchWakeOnRequest{ExcludePaths: w.ExcludePaths, Clear: len(w.ExcludePaths) == 0}
			}
		}
		sleep.Enabled = &enabled
		sleep.AfterMinutes = &after
		sleep.NonProduction = &nonProd
	}

	// Omitted placement = the project default (Clear), not an explicit
	// empty "schedule anywhere" override.
	placement := &projects.PatchPlacementRequest{Clear: true}
	if s.Placement != nil {
		placement = &projects.PatchPlacementRequest{Labels: s.Placement.Labels, Nodes: s.Placement.Nodes}
	}

	volumes := make([]projects.VolumePatch, 0, len(s.Volumes))
	for _, v := range s.Volumes {
		volumes = append(volumes, projects.VolumePatch{Name: v.Name, MountPath: v.MountPath, SizeGi: v.SizeGi, Backup: v.Backup.patch()})
	}

	// Static / Buildpacks / Command are set unconditionally — a
	// non-nil pointer always, even when the YAML omits the block, so
	// omitting resets the live CR back to chart defaults (declarative
	// reset, same as the other patch fields).
	static := &projects.ServiceStaticSpec{}
	if s.Static != nil {
		static.BuildCmd = s.Static.BuildCmd
		static.OutputDir = s.Static.OutputDir
	}
	buildpacks := &projects.ServiceBuildpacksSpec{}
	if s.Buildpacks != nil {
		buildpacks.BuilderImage = s.Buildpacks.Builder
	}
	// Image is set unconditionally (non-nil pointer always) so an
	// omitted block resets a runtime=image service's registry pointer
	// back to empty — declarative reset, same as Static/Buildpacks.
	image := &projects.ServiceImageSpec{}
	pullSecret := ""
	if s.Image != nil {
		image.Repository = s.Image.Repository
		image.Tag = s.Image.Tag
		pullSecret = s.Image.PullSecret
	}
	image.PullSecret = &pullSecret
	watchPaths := append([]string{}, s.WatchPaths...)
	cmd := s.Command

	// Release is set unconditionally (declarative reset): an omitted
	// release: block clears the live hook via Clear=true, the same way the
	// other patch fields reset to defaults when omitted.
	release := &projects.PatchReleaseRequest{}
	if s.Release != nil && len(s.Release.Command) > 0 {
		release.Command = s.Release.Command
		release.TimeoutSeconds = s.Release.TimeoutSeconds
		release.Rehearse = new(s.Release.Rehearse)
	} else {
		release.Clear = true
	}

	// Build-time env, set unconditionally (declarative reset): an omitted
	// buildArgs/publicEnv resets the live CR to empty, same as Static.
	buildArgs := map[string]string{}
	for k, v := range s.BuildArgs {
		buildArgs[k] = v
	}
	publicEnv := append([]string{}, s.PublicEnv...)

	// An omitted repo: leaves the live repo alone (the service tracks the
	// project default). Path defaults to "." like AddService.
	var repo *projects.PatchRepoRequest
	if repoURL, repoPath := splitRepo(s.Repo, s.Path); repoURL != "" {
		if repoPath == "" {
			repoPath = "."
		}
		repo = &projects.PatchRepoRequest{URL: repoURL, Branch: s.Branch, Path: repoPath}
	}

	var displayName, dockerfile *string
	if s.DisplayName != "" {
		displayName = &s.DisplayName
	}
	if s.Dockerfile != "" {
		dockerfile = &s.Dockerfile
	}

	return projects.PatchServiceRequest{
		Repo:              repo,
		Port:              &port,
		Runtime:           &runtime,
		Internal:          &internal,
		PrivateEgress:     &privateEgress,
		PlatformAPIEgress: &platformAPIEgress,
		WaitForCI:         &waitForCI,
		Uptime:            uptime,
		Verify:            s.Verify.patch(),
		RequestLimits:     s.RequestLimits.patch(),
		Domains:           &domains,
		Scale:             scale,
		Sleep:             sleep,
		Placement:         placement,
		Volumes:           &volumes,
		Static:            static,
		Buildpacks:        buildpacks,
		Image:             image,
		Command:           &cmd,
		Release:           release,
		BuildArgs:         &buildArgs,
		PublicEnv:         &publicEnv,
		SecurityContext:   securityContextPatch(s.SecurityContext),
		WatchPaths:        &watchPaths,

		Healthcheck:          s.Healthcheck.kube(),
		StopGraceSeconds:     s.StopGraceSeconds,
		SnapshotBeforeDeploy: s.SnapshotBeforeDeploy,
		Files:                kubeFiles(s.Files),
		DisplayName:          displayName,
		Dockerfile:           dockerfile,
		Resources:            s.Resources.patch(),
		StrictBuildSecrets:   s.StrictBuildSecrets,
		Previews:             s.Previews.patch(),
		DependencyUpdates:    s.DependencyUpdates.patch(),
	}
}

// noteWithheld records what a push left out of the service it created. A
// list in the file was the author's choice and is not noted.
func (r *Reconciler) noteWithheld(ctx context.Context, project string, s ServiceSpec, addons []string, out *ApplyResult) {
	w := Withheld{Service: s.Name}
	if s.Addons == nil {
		w.Addons = slices.Sorted(slices.Values(addons))
	}
	if s.SharedEnvKeys == nil {
		list, err := r.Projects.ListSubscribableSharedKeys(ctx, project, s.Name)
		if err != nil {
			out.Errors = append(out.Errors, StepError{Resource: "service:" + s.Name, Op: "create", Message: "list the shared keys it was not given: " + err.Error()})
		} else {
			for _, g := range list.Sources {
				w.SharedKeys = append(w.SharedKeys, g.Keys...)
			}
			slices.Sort(w.SharedKeys)
			w.SharedKeys = slices.Compact(w.SharedKeys)
		}
	}
	if len(w.Addons)+len(w.SharedKeys) > 0 {
		out.Withheld = append(out.Withheld, w)
	}
}

func (r *Reconciler) setSharedKeys(ctx context.Context, project string, s ServiceSpec, op string, out *ApplyResult) {
	if s.SharedEnvKeys == nil {
		return
	}
	if _, err := r.Projects.SetSharedEnvKeys(ctx, project, s.Name, *s.SharedEnvKeys, nil); err != nil {
		out.Errors = append(out.Errors, StepError{Resource: "service:" + s.Name, Op: op, Message: "sharedEnvKeys: " + err.Error()})
	}
}

// addonCreateReq maps a kuso.yaml AddonSpec to the addons domain
// create request. Backup is not part of CreateAddonRequest — Apply
// applies it separately via addonBackupUpdateReq.
func addonCreateReq(a AddonSpec) addons.CreateAddonRequest {
	req := addons.CreateAddonRequest{
		Name:             a.Name,
		Kind:             a.Kind,
		Version:          a.Version,
		Size:             a.Size,
		HA:               a.HA,
		StorageSize:      a.StorageSize,
		Database:         a.Database,
		Variant:          a.Variant,
		UseInstanceAddon: a.UseInstanceAddon,
		TLS:              a.TLS,
		SyncReplication:  a.SyncReplication,
	}
	if p := a.Pooler; p != nil {
		req.Pooler = &kube.KusoAddonPooler{
			Enabled: p.Enabled, ExternalBackend: p.ExternalBackend != nil && *p.ExternalBackend, Host: p.Host, Port: p.Port, PoolSize: p.PoolSize,
		}
	}
	if a.External != nil {
		req.External = &kube.KusoAddonExternal{SecretName: a.External.SecretName, SecretKeys: a.External.SecretKeys}
	}
	if a.Placement != nil {
		req.Placement = &kube.KusoPlacement{Labels: a.Placement.Labels, Nodes: a.Placement.Nodes}
	}
	if res := a.Resources.patch(); res != nil {
		req.Resources = *res
	}
	req.SingleNode = a.SingleNode != nil && *a.SingleNode
	req.WebUI = a.WebUI != nil && *a.WebUI
	return req
}

// addonBackupUpdateReq builds the post-create update that applies an
// addon's backup schedule + retention. Only called when a.Backup is
// set.
func addonBackupUpdateReq(a AddonSpec) addons.UpdateAddonRequest {
	sched := a.Backup.Schedule
	patch := &addons.UpdateBackupPatch{Schedule: &sched, Exempt: a.Backup.Exempt}
	if a.Backup.RetentionDays != nil {
		retention := *a.Backup.RetentionDays
		patch.RetentionDays = &retention
	}
	return addons.UpdateAddonRequest{Backup: patch}
}

// maskedEnvKeys returns (sorted) the env keys whose literal value is
// the mask sentinel the export path emits for callers without
// secrets:read. Generated entries never carry a literal, so they can't
// be masked.
func maskedEnvKeys(in map[string]EnvValue) []string {
	var keys []string
	for k, v := range in {
		if !v.IsGenerated() && v.Value == projects.EnvMaskSentinel {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	return keys
}

// resolveMaskedEnv rewrites, in place, every sentinel value in vars to
// the service's currently-stored literal for that key ("masked means
// keep existing"). Only cleartext spec.envVars literals qualify — the
// export only ever masks those, so a sentinel against a key with no
// stored literal (removed, secretRef-backed, or plain wrong) is an
// error naming the keys, instructing the caller to supply the real
// value or drop the key. Returns nil when vars carry no sentinel.
func (r *Reconciler) resolveMaskedEnv(ctx context.Context, project, service string, vars []projects.EnvVar) error {
	masked := false
	for i := range vars {
		if vars[i].Value == projects.EnvMaskSentinel {
			masked = true
			break
		}
	}
	if !masked {
		return nil
	}
	cur, err := r.Projects.GetService(ctx, project, service)
	if err != nil {
		return fmt.Errorf("resolve masked env values against stored service: %w", err)
	}
	stored := map[string]string{}
	if cur != nil {
		for _, ev := range cur.Spec.EnvVars {
			if ev.Value != "" && ev.ValueFrom == nil {
				stored[ev.Name] = ev.Value
			}
		}
	}
	var unresolved []string
	for i := range vars {
		if vars[i].Value != projects.EnvMaskSentinel {
			continue
		}
		if v, ok := stored[vars[i].Name]; ok {
			vars[i].Value = v
			continue
		}
		unresolved = append(unresolved, vars[i].Name)
	}
	if len(unresolved) > 0 {
		sort.Strings(unresolved)
		return fmt.Errorf("env %s: value is the masked placeholder %q with no stored value to keep — supply the real value or remove the key", strings.Join(unresolved, ", "), projects.EnvMaskSentinel)
	}
	return nil
}

// mapToEnvVars converts the desired env map into the projects wire
// shape, sorted by name so a re-apply doesn't reorder the CR env (and
// roll the pods) on map iteration order. GENERATED and {secret: true}
// entries are skipped — their values live in the per-service Secret,
// not the CR's cleartext env, and reach the pod via envFromSecrets.
func mapToEnvVars(in map[string]EnvValue) []projects.EnvVar {
	out := make([]projects.EnvVar, 0, len(in))
	for k, v := range in {
		if v.managedElsewhere() {
			continue
		}
		out = append(out, projects.EnvVar{Name: k, Value: v.Value})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// generateSecrets mints any `{generate: …}` env entries for one service
// into its shared Secret. Generate-once: an existing key is left alone
// unless opts.RotateSecrets is set. Errors are recorded per-step, not
// fatal, matching the rest of Apply.
func (r *Reconciler) generateSecrets(ctx context.Context, project, service string, s ServiceSpec, opts ApplyOpts, out *ApplyResult) {
	gen := generatedKeys(s)
	if len(gen) == 0 {
		return
	}

	if r.Secrets == nil {
		out.Errors = append(out.Errors, StepError{
			Resource: "service:" + service, Op: "secret",
			Message: "service declares generated secrets but secret generation is not configured on this server",
		})
		return
	}

	existing := map[string]bool{}
	if keys, err := r.Secrets.ListKeys(ctx, project, service, ""); err == nil {
		for _, k := range keys {
			existing[k] = true
		}
	} else {
		out.Errors = append(out.Errors, StepError{
			Resource: "service:" + service, Op: "secret",
			Message: "read existing secrets: " + err.Error(),
		})
		return
	}

	for _, key := range gen {
		kind := s.Env[key].Generate
		if existing[key] && !opts.RotateSecrets {
			// Generate-once: already present, don't rotate. Still (re)mark
			// it generated so Export can round-trip a key minted before
			// the marker existed, or after the annotation was lost.
			if err := r.Secrets.MarkGenerated(ctx, project, service, key, kind); err != nil {
				out.Errors = append(out.Errors, StepError{Resource: "service:" + service, Op: "secret", Message: "mark " + key + ": " + err.Error()})
			}
			continue
		}
		val, err := mintSecret(kind)
		if err != nil {
			out.Errors = append(out.Errors, StepError{Resource: "service:" + service, Op: "secret", Message: key + ": " + err.Error()})
			continue
		}
		// SetKeyOpts WITH the shadow guard (Force only when the user
		// explicitly asked to rotate): a generated key that would shadow a
		// project-shared key of the same name surfaces as a step error
		// instead of silently overriding it.
		if err := r.Secrets.SetKeyOpts(ctx, project, service, "", key, val, secrets.SetOptions{Force: opts.RotateSecrets}); err != nil {
			if secrets.IsShadowed(err) {
				out.Errors = append(out.Errors, StepError{Resource: "service:" + service, Op: "secret", Message: "generated key " + key + " would shadow a project-shared secret; rename it or apply --rotate-secrets to override"})
			} else {
				out.Errors = append(out.Errors, StepError{Resource: "service:" + service, Op: "secret", Message: "set " + key + ": " + err.Error()})
			}
			continue
		}
		if err := r.Secrets.MarkGenerated(ctx, project, service, key, kind); err != nil {
			out.Errors = append(out.Errors, StepError{Resource: "service:" + service, Op: "secret", Message: "mark " + key + ": " + err.Error()})
		}
	}
}

// mintSecret produces a fresh random value for a generate kind. hexN
// emits N random bytes as lowercase hex (matching `openssl rand -hex N`).
func mintSecret(kind string) (string, error) {
	n, ok := generateKinds[kind]
	if !ok {
		return "", fmt.Errorf("unknown generate kind %q", kind)
	}
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("read random: %w", err)
	}
	return hex.EncodeToString(buf), nil
}

func splitRepo(repo, explicitPath string) (string, string) {
	if repo == "" {
		return "", explicitPath
	}
	if i := strings.IndexByte(repo, '#'); i >= 0 {
		return repo[:i], repo[i+1:]
	}
	return repo, explicitPath
}

// intPtrAlways returns the address of i unconditionally — used by the
// declarative-reset patch where a zero value must still be written.
func intPtrAlways(i int) *int {
	v := i
	return &v
}

func (p *Plan) Summary() string {
	out := fmt.Sprintf("svc +%d ~%d -%d =%d  addons +%d ~%d -%d =%d  crons +%d ~%d -%d =%d  envs +%d ~%d =%d",
		len(p.ServicesToCreate), len(p.ServicesToUpdate), len(p.ServicesToDelete), len(p.ServicesUnchanged),
		len(p.AddonsToCreate), len(p.AddonsToUpdate), len(p.AddonsToDelete), len(p.AddonsUnchanged),
		len(p.CronsToCreate), len(p.CronsToUpdate), len(p.CronsToDelete), len(p.CronsUnchanged),
		len(p.EnvironmentsToCreate), len(p.EnvironmentsToUpdate), len(p.EnvironmentsUnchanged))
	if len(p.SecretsToRotate) > 0 {
		rotated := make([]string, len(p.SecretsToRotate))
		for i, c := range p.SecretsToRotate {
			rotated[i] = strings.TrimPrefix(c.Resource, "service:") + " (" + strings.Join(c.Fields, ", ") + ")"
		}
		out += "  secrets rotated: " + strings.Join(rotated, "; ")
	}
	return out
}
