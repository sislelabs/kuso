package github

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/builds"
	"kuso/server/internal/kube"
)

// branchDB records the branch clones the dispatcher asks for.
type branchDB struct {
	slugs, seeds []string
}

func (*branchDB) EnsurePRAddons(context.Context, string, int, string) ([]string, map[string]string, error) {
	return nil, nil, nil
}

func (b *branchDB) EnsureBranchAddons(_ context.Context, project, slug, seedFrom string) ([]string, map[string]string, error) {
	b.slugs = append(b.slugs, slug)
	b.seeds = append(b.seeds, seedFrom)
	clone := project + "-db-br-" + slug + "-conn"
	return []string{clone}, map[string]string{project + "-db-conn": clone}, nil
}

func (*branchDB) DeletePRAddons(context.Context, string, int, func(context.Context) bool) error {
	return nil
}

func branchProj(pattern string, max int) seed {
	p := &kube.KusoProject{
		ObjectMeta: metav1.ObjectMeta{Name: "alpha", Namespace: "kuso"},
		Spec: kube.KusoProjectSpec{
			DefaultRepo: &kube.KusoRepoRef{URL: "https://github.com/example/alpha", DefaultBranch: "main"},
			BaseDomain:  "alpha.example.com",
			// PR previews stay off: branch envs are their own opt-in.
			Previews: &kube.KusoPreviewsSpec{BranchEnvs: &kube.KusoBranchEnvsSpec{Pattern: pattern, Max: max}},
		},
	}
	return typedSeed(kube.GVRProjects, "KusoProject", p)
}

func seedBranchEnv(service, branch string) seed {
	slug := kube.BranchSlug(branch)
	return seedEnvCR(&kube.KusoEnvironment{
		ObjectMeta: metav1.ObjectMeta{
			Name:   "alpha-" + service + "-br-" + slug,
			Labels: map[string]string{kube.LabelProject: "alpha", kube.LabelService: service, kube.LabelEnv: kube.BranchEnvScopePrefix + slug},
		},
		Spec: kube.KusoEnvironmentSpec{Project: "alpha", Service: "alpha-" + service, Kind: "preview", Branch: branch},
	})
}

func readPayload(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestBranchPush_CreatesIsolatedBranchEnv(t *testing.T) {
	t.Parallel()
	d := newDispatcher(t, branchProj("agent/*", 0), seedSvc("alpha", "api"), prodEnvWithSecret())
	db := &branchDB{}
	d.PreviewDB = db
	d.AddonConnSecrets = func(context.Context, string) ([]string, error) { return []string{"alpha-db-conn"}, nil }
	seedSecret(t, d, "alpha-api-staging-secrets", map[string]string{"SITE": "https://api-staging.alpha.example.com"})
	ctx := context.Background()
	slug := kube.BranchSlug("agent/fix-login")

	before := time.Now().UTC().Add(-time.Second)
	if err := d.Dispatch(ctx, "push", readPayload(t, "push_agent_branch.json")); err != nil {
		t.Fatalf("Dispatch push: %v", err)
	}
	env, err := d.Kube.GetKusoEnvironment(ctx, "kuso", "alpha-api-br-"+slug)
	if err != nil {
		t.Fatalf("branch env not created: %v", err)
	}
	if env.Spec.Kind != "preview" || env.Spec.PullRequest != nil || env.Spec.Branch != "agent/fix-login" {
		t.Errorf("kind/pr/branch = %q/%v/%q", env.Spec.Kind, env.Spec.PullRequest, env.Spec.Branch)
	}
	if got := env.Labels[kube.LabelEnv]; got != "preview-br-"+slug {
		t.Errorf("env label = %q", got)
	}
	if env.Spec.Host != "api-"+slug+".alpha.example.com" {
		t.Errorf("host = %q, want api-%s.alpha.example.com", env.Spec.Host, slug)
	}
	if !slices.Equal(db.slugs, []string{slug}) || !slices.Equal(db.seeds, []string{"staging"}) {
		t.Errorf("clones asked for %v seeded from %v, want %s from staging", db.slugs, db.seeds, slug)
	}
	if !slices.Contains(env.Spec.EnvFromSecrets, "alpha-db-br-"+slug+"-conn") || slices.Contains(env.Spec.EnvFromSecrets, "alpha-db-conn") {
		t.Errorf("env does not mount its own database clone only: %v", env.Spec.EnvFromSecrets)
	}
	for _, n := range []string{"alpha-api-production-secrets", "alpha-api-secrets", "alpha-api-staging-secrets"} {
		if slices.Contains(env.Spec.EnvFromSecrets, n) {
			t.Errorf("branch env mounts %s: %v", n, env.Spec.EnvFromSecrets)
		}
	}
	if !slices.Contains(env.Spec.EnvFromSecrets, "alpha-api-br-"+slug+"-secrets") {
		t.Errorf("branch env lacks its own copy of staging's secret: %v", env.Spec.EnvFromSecrets)
	}
	exp, err := time.Parse(time.RFC3339, env.Spec.TTL.ExpiresAt)
	if err != nil || exp.Before(before.Add(kube.DefaultBranchEnvTTL)) || exp.After(time.Now().Add(kube.DefaultBranchEnvTTL+time.Minute)) {
		t.Errorf("expiresAt = %q, want ~72h from now", env.Spec.TTL.ExpiresAt)
	}
	if env.Annotations[kube.AnnLastPushAt] == "" {
		t.Error("last push not recorded")
	}
	bs, _ := d.Builds.List(ctx, "alpha", "api")
	if len(bs) != 1 || bs[0].Annotations[builds.AnnPreviewEnv] != env.Name || bs[0].Spec.Ref != "5f3c2d1e0b9a8f7e6d5c4b3a2918070605040302" {
		t.Fatalf("want one build of the pushed commit for the branch env, got %d: %+v", len(bs), bs)
	}
}

func TestBranchPush_OtherBranchesGetNothing(t *testing.T) {
	t.Parallel()
	d := newDispatcher(t, branchProj("agent/*", 0), seedSvc("alpha", "api"))
	d.PreviewDB = &branchDB{}
	ctx := context.Background()
	body := strings.ReplaceAll(string(readPayload(t, "push_agent_branch.json")), "agent/fix-login", "feature/fix-login")
	if err := d.Dispatch(ctx, "push", []byte(body)); err != nil {
		t.Fatal(err)
	}
	envs, _ := d.Kube.ListKusoEnvironmentsByLabels(ctx, "kuso", map[string]string{kube.LabelProject: "alpha"})
	for _, e := range envs {
		if e.Spec.Kind == "preview" {
			t.Errorf("non-matching branch got env %s", e.Name)
		}
	}
	if bs, _ := d.Builds.List(ctx, "alpha", "api"); len(bs) != 0 {
		t.Errorf("non-matching branch built: %d", len(bs))
	}
}

// A second push to the branch refreshes the env and its last-push stamp,
// clearing a pending reclaim warning; it doesn't make a second env or a
// non-preview build (branch envs must not widen the push gate).
func TestBranchPush_RepeatPushRefreshes(t *testing.T) {
	t.Parallel()
	d := newDispatcher(t, branchProj("agent/*", 0), seedSvc("alpha", "api"))
	d.PreviewDB = &branchDB{}
	ctx := context.Background()
	payload := readPayload(t, "push_agent_branch.json")
	if err := d.Dispatch(ctx, "push", payload); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Kube.UpdateKusoEnvironmentWithRetry(ctx, "kuso", "alpha-api-br-"+kube.BranchSlug("agent/fix-login"), func(e *kube.KusoEnvironment) error {
		e.Annotations[kube.AnnLastPushAt] = "2020-01-01T00:00:00Z"
		e.Annotations[kube.AnnReclaimWarnedAt] = "2020-01-07T00:00:00Z"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	second := strings.ReplaceAll(string(payload), "5f3c2d1e0b9a8f7e6d5c4b3a2918070605040302", "6a4d3e2f1c0b9a8f7e6d5c4b3a29180706050403")
	if err := d.Dispatch(ctx, "push", []byte(second)); err != nil {
		t.Fatal(err)
	}
	env, err := d.Kube.GetKusoEnvironment(ctx, "kuso", "alpha-api-br-"+kube.BranchSlug("agent/fix-login"))
	if err != nil {
		t.Fatal(err)
	}
	if env.Annotations[kube.AnnLastPushAt] == "2020-01-01T00:00:00Z" || env.Annotations[kube.AnnReclaimWarnedAt] != "" {
		t.Errorf("push not recorded: %v", env.Annotations)
	}
	bs, _ := d.Builds.List(ctx, "alpha", "api")
	if len(bs) != 2 {
		t.Fatalf("want 2 builds (one per push), got %d", len(bs))
	}
	for _, b := range bs {
		if b.Annotations[builds.AnnPreviewEnv] != env.Name {
			t.Errorf("build %s is not a branch env build: %v", b.Name, b.Annotations)
		}
	}
}

func TestBranchPush_DeleteRemovesEnvsWithTheirData(t *testing.T) {
	t.Parallel()
	d := newDispatcher(t, branchProj("agent/*", 0), seedSvc("alpha", "api"), seedSvc("alpha", "web"),
		seedBranchEnv("api", "agent/fix-login"), seedBranchEnv("web", "agent/fix-login"), seedBranchEnv("api", "agent/other"))
	var deleted []string
	d.DeleteEnvironment = func(_ context.Context, project, env string) error {
		if project != "alpha" {
			t.Errorf("project = %q", project)
		}
		deleted = append(deleted, env)
		return nil
	}
	if err := d.Dispatch(context.Background(), "push", readPayload(t, "push_agent_branch_deleted.json")); err != nil {
		t.Fatal(err)
	}
	slices.Sort(deleted)
	if want := []string{"alpha-api-br-" + kube.BranchSlug("agent/fix-login"), "alpha-web-br-" + kube.BranchSlug("agent/fix-login")}; !slices.Equal(deleted, want) {
		t.Errorf("deleted %v, want %v", deleted, want)
	}
}

// Branch envs whose project turned the feature off still go with their branch.
func TestBranchPush_DeleteAfterFeatureTurnedOff(t *testing.T) {
	t.Parallel()
	d := newDispatcher(t, branchProj("", 0), seedSvc("alpha", "api"), seedBranchEnv("api", "agent/fix-login"))
	var deleted []string
	d.DeleteEnvironment = func(_ context.Context, _, env string) error { deleted = append(deleted, env); return nil }
	if err := d.Dispatch(context.Background(), "push", readPayload(t, "push_agent_branch_deleted.json")); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(deleted, []string{"alpha-api-br-" + kube.BranchSlug("agent/fix-login")}) {
		t.Errorf("deleted %v", deleted)
	}
}

func TestBranchPush_LimitRefusesNewBranch(t *testing.T) {
	t.Parallel()
	d := newDispatcher(t, branchProj("agent/*", 1), seedSvc("alpha", "api"), seedBranchEnv("api", "agent/other"))
	d.PreviewDB = &branchDB{}
	rec := &recordingEmitter{}
	d.Notifier = rec
	ctx := context.Background()
	if err := d.Dispatch(ctx, "push", readPayload(t, "push_agent_branch.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Kube.GetKusoEnvironment(ctx, "kuso", "alpha-api-br-"+kube.BranchSlug("agent/fix-login")); !apierrors.IsNotFound(err) {
		t.Fatalf("env created past the limit (err=%v)", err)
	}
	if len(rec.events) != 1 || !strings.Contains(rec.events[0].Body, "branch environments") {
		t.Errorf("refusal not reported: %+v", rec.events)
	}
}

func TestDispatchHookBranchPush_SkipsWhatGetsNoEnv(t *testing.T) {
	t.Parallel()
	d := newDispatcher(t, branchProj("agent/*", 0), seedSvc("alpha", "api"))
	ctx := context.Background()
	for _, c := range []struct {
		branch  string
		deleted bool
	}{{"feature/x", false}, {"agent/never-deployed", true}} {
		if err := d.DispatchHookBranchPush(ctx, "alpha", "api", c.branch, "abc", "", "", PushChanges{}, c.deleted, nil); !errors.Is(err, ErrHookSkipped) {
			t.Errorf("%s (deleted %v): err = %v, want skipped", c.branch, c.deleted, err)
		}
	}
	if err := d.DispatchHookBranchPush(ctx, "alpha", "api", "agent/x", "abc", "", "", PushChanges{}, false, nil); err != nil {
		t.Errorf("matching branch refused: %v", err)
	}
}

// ops-3, ops-6: a push the deploy hook delivers answers with an error while
// the API server fails, and the same delivery sent again finishes the job.
func TestDispatchHookBranchPush_FailureIsReturned(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, verb, res string
		deleted         bool
	}{
		{"services unreadable", "list", "kusoservices", false},
		{"env create fails", "create", "kusoenvironments", false},
		{"branch deleted, services unreadable", "list", "kusoservices", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			seeds := []seed{branchProj("agent/*", 0), seedSvc("alpha", "api")}
			if tc.deleted {
				seeds = append(seeds, seedBranchEnv("api", "agent/x"))
			} else {
				seeds = append(seeds, prodEnvWithSecret())
			}
			d := newDispatcher(t, seeds...)
			d.PreviewDB = &branchDB{}
			seedSecret(t, d, "alpha-api-staging-secrets", map[string]string{"SITE": "x"})
			removed := 0
			d.DeleteEnvironment = func(context.Context, string, string) error { removed++; return nil }
			rec := &recordingEmitter{}
			d.Notifier = rec
			down := true
			failWhile(d, &down, tc.verb, tc.res)
			push := func() error {
				return d.DispatchHookBranchPush(context.Background(), "alpha", "api", "agent/x", "5f3c2d1e0b9a8f7e6d5c4b3a2918070605040302", "", "", PushChanges{}, tc.deleted, nil)
			}
			if err := push(); err == nil || errors.Is(err, ErrHookSkipped) {
				t.Fatalf("err = %v, want the failure", err)
			}
			if len(rec.events) != 1 || !strings.Contains(rec.events[0].Title, "Deploy hook delivery failed") {
				t.Errorf("failure not reported once: %+v", rec.events)
			}
			down = false
			if err := push(); err != nil {
				t.Fatalf("redelivery: %v", err)
			}
			if tc.deleted {
				if removed != 1 {
					t.Errorf("redelivery removed %d envs, want 1", removed)
				}
			} else if !envExists(d, "alpha-api-br-"+kube.BranchSlug("agent/x")) {
				t.Error("redelivery left no env")
			}
		})
	}
}

// D7-1: "agent/fix-login" and "agent-fix-login" get envs of their own.
func TestBranchPush_LookalikeBranchesGetTheirOwnEnv(t *testing.T) {
	t.Parallel()
	d := newDispatcher(t, branchProj("agent*", 0), seedSvc("alpha", "api"), seedBranchEnv("api", "agent-fix-login"))
	d.PreviewDB = &branchDB{}
	ctx := context.Background()
	if err := d.Dispatch(ctx, "push", readPayload(t, "push_agent_branch.json")); err != nil {
		t.Fatal(err)
	}
	if env, err := d.Kube.GetKusoEnvironment(ctx, "kuso", "alpha-api-br-agent-fix-login"); err != nil || env.Spec.Branch != "agent-fix-login" {
		t.Errorf("lookalike branch took the env over: %+v err=%v", env, err)
	}
	if env, err := d.Kube.GetKusoEnvironment(ctx, "kuso", "alpha-api-br-"+kube.BranchSlug("agent/fix-login")); err != nil || env.Spec.Branch != "agent/fix-login" {
		t.Errorf("pushed branch has no env of its own: %+v err=%v", env, err)
	}
}

// seedLegacyBranchEnv is an env made before every changed name got a hash.
func seedLegacyBranchEnv(service, branch string) seed {
	slug := kube.LegacyBranchSlug(branch)
	return seedEnvCR(&kube.KusoEnvironment{
		ObjectMeta: metav1.ObjectMeta{
			Name:   "alpha-" + service + "-br-" + slug,
			Labels: map[string]string{kube.LabelProject: "alpha", kube.LabelService: service, kube.LabelEnv: kube.BranchEnvScopePrefix + slug},
		},
		Spec: kube.KusoEnvironmentSpec{Project: "alpha", Service: "alpha-" + service, Kind: "preview", Branch: branch},
	})
}

// An env from before the hash keeps serving its own branch, and a lookalike
// branch that now slugs to its name neither takes it over nor deletes it.
func TestBranchPush_LegacyEnvKeepsItsBranch(t *testing.T) {
	t.Parallel()
	d := newDispatcher(t, branchProj("agent*", 0), seedSvc("alpha", "api"), seedLegacyBranchEnv("api", "agent/fix-login"))
	d.PreviewDB = &branchDB{}
	var deleted []string
	d.DeleteEnvironment = func(_ context.Context, _, env string) error { deleted = append(deleted, env); return nil }
	ctx := context.Background()
	if err := d.Dispatch(ctx, "push", readPayload(t, "push_agent_branch.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Kube.GetKusoEnvironment(ctx, "kuso", "alpha-api-br-"+kube.BranchSlug("agent/fix-login")); !apierrors.IsNotFound(err) {
		t.Errorf("a push of agent/fix-login made a second env next to its legacy one (err=%v)", err)
	}
	env, err := d.Kube.GetKusoEnvironment(ctx, "kuso", "alpha-api-br-agent-fix-login")
	if err != nil || env.Annotations[kube.AnnLastPushAt] == "" {
		t.Fatalf("legacy env not refreshed by its branch: %+v err=%v", env, err)
	}
	lookalike := strings.ReplaceAll(string(readPayload(t, "push_agent_branch.json")), "agent/fix-login", "agent-fix-login")
	if err := d.Dispatch(ctx, "push", []byte(lookalike)); err != nil {
		t.Fatal(err)
	}
	if env, err := d.Kube.GetKusoEnvironment(ctx, "kuso", "alpha-api-br-agent-fix-login"); err != nil || env.Spec.Branch != "agent/fix-login" {
		t.Errorf("lookalike branch took the legacy env over: %+v err=%v", env, err)
	}
	gone := strings.ReplaceAll(string(readPayload(t, "push_agent_branch_deleted.json")), "agent/fix-login", "agent-fix-login")
	if err := d.Dispatch(ctx, "push", []byte(gone)); err != nil {
		t.Fatal(err)
	}
	if len(deleted) != 0 {
		t.Errorf("deleting the lookalike branch tore down %v", deleted)
	}
	if err := d.Dispatch(ctx, "push", readPayload(t, "push_agent_branch_deleted.json")); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(deleted, []string{"alpha-api-br-agent-fix-login"}) {
		t.Errorf("deleting agent/fix-login removed %v, want its legacy env", deleted)
	}
}

// S9-2: a deploy-hook payload's SHA isn't the App's word, so the branch
// env build must find it on the branch at clone time; an App push isn't
// marked.
func TestDispatchHookBranchPush_BuildChecksTheSHAIsOnTheBranch(t *testing.T) {
	t.Parallel()
	d := newDispatcher(t, branchProj("agent/*", 0), seedSvc("alpha", "api"), prodEnvWithSecret())
	d.PreviewDB = &branchDB{}
	seedSecret(t, d, "alpha-api-staging-secrets", map[string]string{"SITE": "x"})
	ctx := context.Background()
	const sha = "5f3c2d1e0b9a8f7e6d5c4b3a2918070605040302"
	if err := d.DispatchHookBranchPush(ctx, "alpha", "api", "agent/fix-login", sha, "dev", "msg", PushChanges{}, false, nil); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	d.serial.submit("push:"+strings.ToLower(kube.RepoIdentity("https://github.com/example/alpha"))+"@refs/heads/agent/fix-login", func() { close(done) })
	<-done
	bs, _ := d.Builds.List(ctx, "alpha", "api")
	if len(bs) != 1 || bs[0].Spec.Ref != sha || bs[0].Annotations[builds.AnnRefOnBranch] == "" {
		t.Fatalf("want one build of %s checked against its branch, got %+v", sha, bs)
	}

	app := newDispatcher(t, branchProj("agent/*", 0), seedSvc("alpha", "api"), prodEnvWithSecret())
	app.PreviewDB = &branchDB{}
	seedSecret(t, app, "alpha-api-staging-secrets", map[string]string{"SITE": "x"})
	if err := app.Dispatch(ctx, "push", readPayload(t, "push_agent_branch.json")); err != nil {
		t.Fatal(err)
	}
	if bs, _ := app.Builds.List(ctx, "alpha", "api"); len(bs) != 1 || bs[0].Annotations[builds.AnnRefOnBranch] != "" {
		t.Errorf("App push build marked: %+v", bs)
	}
}

func TestTagPush_DeploysNothing(t *testing.T) {
	t.Parallel()
	d := newDispatcher(t, branchProj("*", 0), seedSvc("alpha", "api"), prodEnvWithSecret())
	d.PreviewDB = &branchDB{}
	d.AddonConnSecrets = func(context.Context, string) ([]string, error) { return nil, nil }
	seedSecret(t, d, "alpha-api-staging-secrets", map[string]string{"SITE": "x"})
	ctx := context.Background()
	body := strings.Replace(string(readPayload(t, "push_agent_branch.json")), "refs/heads/agent/fix-login", "refs/tags/v1.2.0", 1)
	if err := d.Dispatch(ctx, "push", []byte(body)); err != nil {
		t.Fatal(err)
	}
	envs, err := d.Kube.ListKusoEnvironments(ctx, "kuso")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range envs {
		if e.Name != "alpha-api-production" && e.Name != "alpha-api-staging" {
			t.Errorf("a tag push created environment %s for branch %q", e.Name, e.Spec.Branch)
		}
	}
	if got, err := d.Builds.List(ctx, "alpha", "api"); err != nil || len(got) != 0 {
		t.Errorf("a tag push built %d times (err %v)", len(got), err)
	}
}
