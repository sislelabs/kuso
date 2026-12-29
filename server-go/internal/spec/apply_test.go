package spec

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"

	"kuso/server/internal/addons"
	"kuso/server/internal/crons"
	"kuso/server/internal/kube"
	"kuso/server/internal/projects"
	"kuso/server/internal/secrets"
)

// A service in the update set with every optional block omitted: the
// patch must still carry every field (declarative reset) so the live CR
// is reset to the omitted defaults rather than left stale.
func TestApply_PatchOmittedFieldsResetDeclaratively(t *testing.T) {
	t.Parallel()
	fp := &fakeProjects{}
	r := &Reconciler{Projects: fp, Addons: &fakeAddons{}, Crons: &fakeCrons{}}
	f := &File{
		Project:  "shop",
		Services: []ServiceSpec{{Name: "api", Runtime: "dockerfile"}},
	}
	plan := &Plan{ServicesToUpdate: []string{"api"}}
	if _, err := r.Apply(context.Background(), plan, f, ApplyOpts{}); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if len(fp.patched) != 1 {
		t.Fatalf("service not patched: %+v", fp.patched)
	}
	req := fp.patched[0].req

	t.Run("PatchServiceIsDeclarativeReset", func(t *testing.T) {
		if req.Port == nil || req.Internal == nil || req.PrivateEgress == nil ||
			req.Runtime == nil || req.Domains == nil || req.Scale == nil ||
			req.Sleep == nil || req.Placement == nil || req.Volumes == nil ||
			req.Static == nil || req.Buildpacks == nil || req.Command == nil {
			t.Fatalf("declarative reset: every patch field must be non-nil: %+v", req)
		}
	})
	// Clears a stale runtime=image pointer.
	t.Run("PatchServiceResetsImageWhenOmitted", func(t *testing.T) {
		if req.Image == nil {
			t.Fatalf("omitted image must still patch a non-nil reset: %+v", req)
		}
		if req.Image.Repository != "" || req.Image.Tag != "" {
			t.Fatalf("reset Image must be zero-valued: %+v", req.Image)
		}
	})
	// Clears the live CR's stale static config.
	t.Run("PatchServiceResetsStaticWhenOmitted", func(t *testing.T) {
		if req.Static == nil || req.Buildpacks == nil {
			t.Fatalf("omitted static/buildpacks must still patch a non-nil reset: %+v", req)
		}
		if req.Static.BuildCmd != "" || req.Static.OutputDir != "" {
			t.Fatalf("reset Static must be zero-valued: %+v", req.Static)
		}
	})
	// Clear=true so a stale live release hook is removed.
	t.Run("PatchServiceClearsReleaseWhenOmitted", func(t *testing.T) {
		if req.Release == nil || !req.Release.Clear {
			t.Fatalf("omitted release must patch Clear=true: %+v", req.Release)
		}
	})
	t.Run("PatchResetsBuildArgsWhenOmitted", func(t *testing.T) {
		if req.BuildArgs == nil || req.PublicEnv == nil {
			t.Fatalf("omitted buildArgs/publicEnv must still patch a non-nil reset: %+v", req)
		}
		if len(*req.BuildArgs) != 0 || len(*req.PublicEnv) != 0 {
			t.Fatalf("reset buildArgs/publicEnv must be empty: %+v %+v", *req.BuildArgs, *req.PublicEnv)
		}
	})
	// An empty env: block must still call SetEnv (with an empty slice) so
	// the live CR's env vars are reset to zero rather than left stale.
	t.Run("SetEnvUnconditionalOnUpdate", func(t *testing.T) {
		if len(fp.envSet) != 1 {
			t.Fatalf("SetEnv must be called unconditionally on update: %+v", fp.envSet)
		}
		if len(fp.envSet[0].envVars) != 0 {
			t.Fatalf("empty env: block must produce an empty SetEnv slice: %+v", fp.envSet[0].envVars)
		}
	})
}

func TestApply_RefusesDeletionsWhenPruneFalse(t *testing.T) {
	t.Parallel()
	fp := &fakeProjects{}
	r := &Reconciler{Projects: fp, Addons: &fakeAddons{}, Crons: &fakeCrons{}}
	// A plan carrying ServicesToDelete against a prune:false file is a
	// caller bug — Apply must refuse before any kube write.
	f := &File{Project: "shop", Prune: false}
	plan := &Plan{ServicesToDelete: []string{"old"}}
	_, err := r.Apply(context.Background(), plan, f, ApplyOpts{})
	if err == nil {
		t.Fatalf("Apply must refuse a prune:false plan with deletions")
	}
	if len(fp.deleted) != 0 {
		t.Fatalf("no deletes must execute when Apply refuses: %+v", fp.deleted)
	}
}

func TestApply_AddonBackupAppliedAsPostCreateUpdate(t *testing.T) {
	t.Parallel()
	fa := &fakeAddons{}
	r := &Reconciler{Projects: &fakeProjects{}, Addons: fa, Crons: &fakeCrons{}}
	f := &File{
		Project: "shop",
		Addons: []AddonSpec{{
			Name: "db", Kind: "postgres",
			Backup: &AddonBackupSpec{Schedule: "0 3 * * *", RetentionDays: intPtr(7)},
		}},
	}
	plan := &Plan{AddonsToCreate: []string{"db"}}
	if _, err := r.Apply(context.Background(), plan, f, ApplyOpts{}); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if len(fa.added) != 1 || fa.added[0] != "db" {
		t.Fatalf("addon not created: %+v", fa.added)
	}
	if len(fa.updated) != 1 || fa.updated[0].name != "db" ||
		fa.updated[0].req.Backup == nil {
		t.Fatalf("addon backup not applied via post-create update: %+v", fa.updated)
	}
}

// --- fakes ---

type projectsCreateCall struct {
	project string
	req     projects.CreateServiceRequest
}

type projectsPatchCall struct {
	project string
	service string
	req     projects.PatchServiceRequest
}

type projectsEnvCall struct {
	project string
	service string
	envVars []projects.EnvVar
}

type fakeProjects struct {
	projectsReconciler // calls a test doesn't fake panic

	projectUpdates []projects.UpdateProjectRequest
	created        []projectsCreateCall
	patched        []projectsPatchCall
	deleted        []string
	copies         map[string][]projects.ServiceCopy
	envSet         []projectsEnvCall
	// existing backs GetService for the mask-sentinel resolution tests:
	// service name → live CR. Names absent from the map return an error.
	existing map[string]*kube.KusoService
}

func (f *fakeProjects) Update(_ context.Context, name string, req projects.UpdateProjectRequest) (*kube.KusoProject, error) {
	f.projectUpdates = append(f.projectUpdates, req)
	return &kube.KusoProject{}, nil
}

func (f *fakeProjects) GetService(_ context.Context, _, service string) (*kube.KusoService, error) {
	if svc, ok := f.existing[service]; ok {
		return svc, nil
	}
	return nil, errNotFoundFake
}

func (f *fakeProjects) AddService(_ context.Context, project string, req projects.CreateServiceRequest) (*kube.KusoService, error) {
	f.created = append(f.created, projectsCreateCall{project: project, req: req})
	return &kube.KusoService{}, nil
}

func (f *fakeProjects) PatchService(_ context.Context, project, service string, req projects.PatchServiceRequest) (*kube.KusoService, error) {
	f.patched = append(f.patched, projectsPatchCall{project: project, service: service, req: req})
	return &kube.KusoService{}, nil
}

func (f *fakeProjects) CheckNoCopies(_ context.Context, project, service string, _ bool) error {
	if copies := f.copies[service]; len(copies) > 0 {
		return &projects.HasCopiesError{Project: project, Service: service, Copies: copies}
	}
	return nil
}

func (f *fakeProjects) DeleteService(_ context.Context, _, service string) error {
	f.deleted = append(f.deleted, service)
	return nil
}

func (f *fakeProjects) SetEnvPending(_ context.Context, project, service string, envVars []projects.EnvVar) error {
	f.envSet = append(f.envSet, projectsEnvCall{project: project, service: service, envVars: envVars})
	return nil
}

type addonsUpdateCall struct {
	name string
	req  addons.UpdateAddonRequest
}

type fakeAddons struct {
	addonsReconciler

	added   []string
	updated []addonsUpdateCall
	deleted []string
	kept    []addons.RetainedAddon
	adopted []string
	back    kube.KusoAddonSpec // what a Reattach brings back
}

func (f *fakeAddons) ListRetained(context.Context, string) ([]addons.RetainedAddon, error) {
	return f.kept, nil
}

func (f *fakeAddons) Reattach(_ context.Context, _, name string, _ addons.ReattachRequest) (*kube.KusoAddon, error) {
	f.adopted = append(f.adopted, name)
	return &kube.KusoAddon{Spec: f.back}, nil
}

func (f *fakeAddons) Add(_ context.Context, _ string, req addons.CreateAddonRequest) (*kube.KusoAddon, error) {
	f.added = append(f.added, req.Name)
	return &kube.KusoAddon{}, nil
}

func (f *fakeAddons) Update(_ context.Context, _, name string, req addons.UpdateAddonRequest) (*kube.KusoAddon, error) {
	f.updated = append(f.updated, addonsUpdateCall{name: name, req: req})
	return &kube.KusoAddon{}, nil
}

func (f *fakeAddons) Delete(_ context.Context, _, addon string) error {
	f.deleted = append(f.deleted, addon)
	return nil
}

type fakeCrons struct {
	cronsReconciler

	createdProject []crons.CreateProjectCronRequest
	updatedProject []string
	deletedProject []string
}

func (f *fakeCrons) AddProject(_ context.Context, _ string, req crons.CreateProjectCronRequest) (*kube.KusoCron, error) {
	f.createdProject = append(f.createdProject, req)
	return &kube.KusoCron{}, nil
}

func (f *fakeCrons) UpdateProject(_ context.Context, _, name string, _ crons.UpdateProjectCronRequest) (*kube.KusoCron, error) {
	f.updatedProject = append(f.updatedProject, name)
	return &kube.KusoCron{}, nil
}

func (f *fakeCrons) DeleteProject(_ context.Context, _, name string) error {
	f.deletedProject = append(f.deletedProject, name)
	return nil
}

// fakeSecrets records SetKeyOpts + MarkGenerated calls and serves a seeded
// existing-key set from ListKeys, so generate-once / rotate / shadow / mark
// behavior can be asserted. shadowKeys names keys that SetKeyOpts treats as
// shadowed when Force is false.
type fakeSecrets struct {
	existing   map[string]bool   // keys ListKeys reports as already present
	setCalls   map[string]string // key → value, every successful SetKeyOpts
	marked     map[string]string // key → kind, every MarkGenerated
	shadowKeys map[string]bool   // keys that shadow a project-shared secret
}

func newFakeSecrets(existing ...string) *fakeSecrets {
	fs := &fakeSecrets{existing: map[string]bool{}, setCalls: map[string]string{}, marked: map[string]string{}, shadowKeys: map[string]bool{}}
	for _, k := range existing {
		fs.existing[k] = true
	}
	return fs
}

func (f *fakeSecrets) ListKeys(_ context.Context, _, _, _ string) ([]string, error) {
	out := make([]string, 0, len(f.existing))
	for k := range f.existing {
		out = append(out, k)
	}
	return out, nil
}

func (f *fakeSecrets) SetKeyOpts(_ context.Context, _, _, _, key, value string, opts secrets.SetOptions) error {
	if f.shadowKeys[key] && !opts.Force {
		return &secrets.ShadowedError{Key: key}
	}
	f.setCalls[key] = value
	f.existing[key] = true
	return nil
}

func (f *fakeSecrets) MarkGenerated(_ context.Context, _, _, key, kind string) error {
	f.marked[key] = kind
	return nil
}

func genEnv() map[string]EnvValue {
	return map[string]EnvValue{"PAYLOAD_SECRET": {Generate: "hex32"}}
}

func TestApply_RotateSecretsRemints(t *testing.T) {
	t.Parallel()
	fp, fs := &fakeProjects{}, newFakeSecrets("PAYLOAD_SECRET") // already exists
	r := &Reconciler{Projects: fp, Addons: &fakeAddons{}, Crons: &fakeCrons{}, Secrets: fs}
	f := &File{Project: "shop", Services: []ServiceSpec{{Name: "api", Runtime: "dockerfile", Env: genEnv()}}}
	if _, err := r.Apply(context.Background(), &Plan{ServicesToUpdate: []string{"api"}}, f, ApplyOpts{RotateSecrets: true}); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if _, set := fs.setCalls["PAYLOAD_SECRET"]; !set {
		t.Fatal("--rotate-secrets must re-mint an existing generated secret")
	}
}

func TestApply_GenerateWithoutSecretsConfiguredErrors(t *testing.T) {
	t.Parallel()
	fp := &fakeProjects{}
	r := &Reconciler{Projects: fp, Addons: &fakeAddons{}, Crons: &fakeCrons{}} // Secrets nil
	f := &File{Project: "shop", Services: []ServiceSpec{{Name: "api", Runtime: "dockerfile", Env: genEnv()}}}
	res, err := r.Apply(context.Background(), &Plan{ServicesToCreate: []string{"api"}}, f, ApplyOpts{})
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if len(res.Errors) == 0 {
		t.Fatal("a generate directive with no secrets backend must surface a step error, not silently skip")
	}
}

func TestApply_MarksGeneratedEvenWhenNotRotated(t *testing.T) {
	t.Parallel()
	// A pre-existing generated key (generate-once skips minting) must still
	// be (re)marked, so a key minted before the marker existed round-trips.
	fp, fs := &fakeProjects{}, newFakeSecrets("PAYLOAD_SECRET")
	r := &Reconciler{Projects: fp, Addons: &fakeAddons{}, Crons: &fakeCrons{}, Secrets: fs}
	f := &File{Project: "shop", Services: []ServiceSpec{{Name: "api", Runtime: "dockerfile", Env: genEnv()}}}
	if _, err := r.Apply(context.Background(), &Plan{ServicesToUpdate: []string{"api"}}, f, ApplyOpts{}); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if _, set := fs.setCalls["PAYLOAD_SECRET"]; set {
		t.Fatal("generate-once violated: re-minted an existing key")
	}
	if fs.marked["PAYLOAD_SECRET"] != "hex32" {
		t.Fatalf("existing generated key must still be marked for export; got %q", fs.marked["PAYLOAD_SECRET"])
	}
}

func TestApply_GeneratedKeyShadowingSurfacesError(t *testing.T) {
	t.Parallel()
	fp, fs := &fakeProjects{}, newFakeSecrets()
	fs.shadowKeys["PAYLOAD_SECRET"] = true // collides with a project-shared key
	r := &Reconciler{Projects: fp, Addons: &fakeAddons{}, Crons: &fakeCrons{}, Secrets: fs}
	f := &File{Project: "shop", Services: []ServiceSpec{{Name: "api", Runtime: "dockerfile", Env: genEnv()}}}
	res, err := r.Apply(context.Background(), &Plan{ServicesToCreate: []string{"api"}}, f, ApplyOpts{})
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if len(res.Errors) == 0 {
		t.Fatal("a generated key shadowing a project-shared secret must surface a step error, not silently override")
	}
	if _, set := fs.setCalls["PAYLOAD_SECRET"]; set {
		t.Fatal("shadowed key must NOT be written without --rotate-secrets")
	}
	// --rotate-secrets (Force) overrides the shadow guard deliberately.
	fs2 := newFakeSecrets()
	fs2.shadowKeys["PAYLOAD_SECRET"] = true
	r2 := &Reconciler{Projects: &fakeProjects{}, Addons: &fakeAddons{}, Crons: &fakeCrons{}, Secrets: fs2}
	if _, err := r2.Apply(context.Background(), &Plan{ServicesToCreate: []string{"api"}}, f, ApplyOpts{RotateSecrets: true}); err != nil {
		t.Fatalf("Apply(rotate): %v", err)
	}
	if _, set := fs2.setCalls["PAYLOAD_SECRET"]; !set {
		t.Fatal("--rotate-secrets must force past the shadow guard")
	}
}

func TestPlan_NamesTheSecretsARotationReplaces(t *testing.T) {
	t.Parallel()
	fs := newFakeSecrets("PAYLOAD_SECRET")
	r := &Reconciler{Projects: &fakeProjects{}, Addons: &fakeAddons{}, Crons: &fakeCrons{}, Secrets: fs}
	env := genEnv()
	env["ADDED_LATER"] = EnvValue{Generate: "hex16"}
	f := &File{Project: "shop", Services: []ServiceSpec{{Name: "api", Env: env}, {Name: "new", Env: genEnv()}, {Name: "plain"}}}
	plan := &Plan{ServicesToCreate: []string{"new"}, ServicesUnchanged: []string{"api", "plain"}}
	if err := r.MarkRotated(context.Background(), plan, f); err != nil {
		t.Fatal(err)
	}
	if want := []ExecChange{{Resource: "service:api", Fields: []string{"PAYLOAD_SECRET"}}}; !reflect.DeepEqual(plan.SecretsToRotate, want) {
		t.Errorf("SecretsToRotate = %+v, want %+v", plan.SecretsToRotate, want)
	}
	if s := plan.Summary(); !strings.Contains(s, "api (PAYLOAD_SECRET)") {
		t.Errorf("summary for the audit row = %q", s)
	}
}

func TestApply_ReportsCronsOfARefusedService(t *testing.T) {
	t.Parallel()
	fc := &fakeCrons{}
	r := &Reconciler{Projects: &fakeProjects{}, Addons: &fakeAddons{}, Crons: fc}
	f := &File{Project: "shop", Services: []ServiceSpec{{Name: "api", Crons: &[]ServiceCronSpec{{Name: "nightly", Schedule: "0 3 * * *", Command: []string{"x"}}}}}}
	plan := &Plan{
		ServicesToCreate: []string{"api"}, CronsToCreate: []string{"api/nightly"},
		Errors: []StepError{{Resource: "service:api", Op: "create", Message: "bad ref"}},
	}
	res, err := r.Apply(context.Background(), plan, f, ApplyOpts{})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(res.Errors, func(e StepError) bool { return e.Resource == "cron:api/nightly" && e.Op == "create" }) {
		t.Errorf("errors = %+v, want the cron that was not created", res.Errors)
	}
}

func TestDiff_HealthcheckDefaultsAreNotAChange(t *testing.T) {
	t.Parallel()
	live := &kube.KusoHealthcheck{Path: "/", InitialDelaySeconds: 5, PeriodSeconds: 10, TimeoutSeconds: 2, FailureThreshold: 3}
	if got, want := renderHealthcheck(&kube.KusoHealthcheck{Path: "/"}), renderHealthcheck(live); got != want {
		t.Errorf("file %s, live %s", got, want)
	}
	if renderHealthcheck(&kube.KusoHealthcheck{Path: "/", PeriodSeconds: 30}) == renderHealthcheck(live) {
		t.Error("a real change is hidden")
	}
}

// Pruning a service must not take staging's database along.
func TestApply_PruneKeepsAnEnvironmentsDatabase(t *testing.T) {
	t.Parallel()
	fp := &fakeProjects{copies: map[string][]projects.ServiceCopy{"old": {{Environment: "qa", Service: "old-qa"}},
		"web": {{Environment: "staging", Service: "web-staging", Addons: []string{"pg-staging"}}}}}
	r := &Reconciler{Projects: fp, Addons: &fakeAddons{}, Crons: &fakeCrons{}}
	res, err := r.Apply(context.Background(), &Plan{ServicesToDelete: []string{"old", "web"}}, &File{Project: "alpha", Prune: true}, ApplyOpts{})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(fp.deleted, []string{"old"}) || len(res.Errors) != 1 || !strings.Contains(res.Errors[0].Message, "staging") {
		t.Errorf("deleted %v, errors %+v; want only old deleted and web refused", fp.deleted, res.Errors)
	}
}
