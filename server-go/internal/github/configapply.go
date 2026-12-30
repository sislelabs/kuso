package github

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"kuso/server/internal/audit"
	"kuso/server/internal/kube"
	"kuso/server/internal/projects"
	"kuso/server/internal/spec"
)

// configFileNames are the kuso.yaml file names tried, in order, at the
// repo root. The first one that exists wins.
var configFileNames = []string{"kuso.yaml", "kuso.yml"}

// fetchFunc retrieves a file from a repo at a ref. ok=false means the
// file does not exist (a 404) — the common, non-error case.
type fetchFunc func(ctx context.Context, owner, repo, ref, path string) (content []byte, ok bool, err error)

// applyFunc plans+applies an already-parsed kuso.yaml. applyConfigFromRepo
// parses (and project-mismatch-checks) the file once and hands the
// resulting *spec.File here — the closure must not re-parse.
type applyFunc func(ctx context.Context, f *spec.File) error

// applyConfigFromRepo fetches kuso.yaml (then kuso.yml) from the repo
// at the pushed ref and applies it. A missing file is not an error.
// The file's project must match the resolved project — a mismatch is
// rejected so a webhook can never mutate a different project. The file
// is parsed exactly once here; the apply closure receives the parsed
// *spec.File.
func applyConfigFromRepo(ctx context.Context, fetch fetchFunc, apply applyFunc, owner, repo, ref, project string) error {
	raw, err := fetchConfig(ctx, fetch, owner, repo, ref)
	if err != nil || raw == nil {
		return err // a repo without a config file has nothing to do
	}
	f, err := spec.Parse(raw)
	if err != nil {
		return configFileError{fmt.Errorf("parse kuso.yaml: %w", err)}
	}
	if f.Project != project {
		return configFileError{otherProjectError{file: f.Project, repo: project}}
	}
	return apply(ctx, f)
}

// fetchConfig returns the repo's kuso.yaml at ref, nil when it has none.
func fetchConfig(ctx context.Context, fetch fetchFunc, owner, repo, ref string) ([]byte, error) {
	for _, name := range configFileNames {
		content, ok, err := fetch(ctx, owner, repo, ref, name)
		if err != nil {
			return nil, fmt.Errorf("fetch %s: %w", name, err)
		}
		if ok {
			return append([]byte{}, content...), nil
		}
	}
	return nil, nil
}

// splitFullName splits a GitHub "owner/repo" full name into its two
// parts. Returns empty strings when the input is not in that form.
func splitFullName(fullName string) (owner, repo string) {
	parts := strings.SplitN(strings.TrimSpace(fullName), "/", 2)
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return "", ""
	}
	return parts[0], parts[1]
}

// configBoundRepos is the set of GitHub repos ("owner/name", lower-cased)
// a push-applied kuso.yaml may point services at: the project's default
// repo, every repo its services already build from, and the pushed repo
// itself. The App token is instance-wide, so anything else would let a
// pusher of one repo get another, possibly private, repo cloned into a
// build they control.
func configBoundRepos(proj *kube.KusoProject, svcs []unstructured.Unstructured, pushedFullName string) map[string]bool {
	bound := map[string]bool{}
	add := func(u string) {
		if id := kube.RepoIdentity(u); id != "" {
			bound[id] = true
		}
	}
	if proj != nil && proj.Spec.DefaultRepo != nil {
		add(proj.Spec.DefaultRepo.URL)
	}
	for i := range svcs {
		if u, _, _ := unstructured.NestedString(svcs[i].Object, "spec", "repo", "url"); u != "" {
			add(u)
		}
	}
	if pushedFullName != "" {
		bound["github.com/"+strings.ToLower(pushedFullName)] = true
	}
	return bound
}

// checkConfigRepoBinding refuses a kuso.yaml whose services name a repo
// outside bound, on any host: a new repo picks the code a service's
// secrets run with, App token or not (SEC-1).
func checkConfigRepoBinding(f *spec.File, bound map[string]bool) error {
	for _, s := range f.Services {
		repo, _, _ := strings.Cut(s.Repo, "#") // repo#path shorthand
		r := kube.RepoIdentity(repo)
		if r == "" {
			continue
		}
		if !bound[r] {
			return fmt.Errorf("%w: kuso.yaml service %q points at %s, which project %q doesn't use yet; add it from the dashboard or `kuso apply` as an instance admin or editor first",
				ErrConfigRepoNotBound, s.Name, r, f.Project)
		}
	}
	return nil
}

// ErrConfigRepoNotBound marks a push-applied kuso.yaml refused by the
// repo-binding gate.
var ErrConfigRepoNotBound = errors.New("config-as-code: repo not bound to project")

// ErrConfigExecNotAllowed marks a push-applied kuso.yaml refused because
// it changes how a service it doesn't build runs.
var ErrConfigExecNotAllowed = errors.New("config-as-code: execution change outside the pushed repo")

// checkConfigExecChanges refuses a push-applied kuso.yaml whose
// execution-bearing changes (command, image, release hook, build command:
// spec.Plan.ExecChanges) reach a service the pushed repo doesn't build.
// Pushing to a service's own repo already runs arbitrary code with that
// service's secrets (its Dockerfile, its start script), so kuso.yaml adds
// nothing there. For any other service, an image service above all, it
// would hand a repo pusher a capability a kuso editor no longer has
// (SEC-1); `kuso apply` by a project admin is the way to make that change.
//
// Env changes count too on a service the pushed repo doesn't build (SEC-3):
// a redirected DATABASE_URL or HTTPS_PROXY there is as much a takeover as
// a new command. And on any service, a push may not add a ${{ addon.KEY }}
// ref to an existing addon the service doesn't already use, nor
// list one under addons, which would hand the pusher that addon's
// credentials; an addon the same push
// creates is fine, it holds no data yet. The same goes for a shared secret
// key the service doesn't already get, and for what only an instance admin
// may change (spec.Plan.AdminChanges): a pusher isn't one.
func checkConfigExecChanges(plan *spec.Plan, f *spec.File, proj *kube.KusoProject, svcs []unstructured.Unstructured, pushed string) error {
	if plan == nil {
		return nil
	}
	if proj == nil {
		proj = &kube.KusoProject{}
	}
	desired, live, builtByPushed := pushBuilds(f, proj, svcs, pushed)
	newAddons := map[string]bool{}
	for _, a := range plan.AddonsToCreate {
		newAddons[a] = true
	}
	isService := func(n string) bool { _, d := desired[n]; return d || live[n] != nil }

	exec := map[string][]string{}
	var order []string
	note := func(res string, fields ...string) {
		if _, seen := exec[res]; !seen {
			order = append(order, res)
		}
		exec[res] = append(exec[res], fields...)
	}
	for _, c := range plan.ExecChanges {
		note(c.Resource, c.Fields...)
	}
	envFields := map[string][]string{}
	var badRefs []string
	refCheck := func(svc, key, value string) {
		ref, ok, _ := projects.ParseVarRef(value)
		if !ok || (projects.IsServiceKey(ref.Key) && isService(ref.Name)) || newAddons[ref.Name] ||
			serviceUsesAddon(live[svc], f.Project, ref.Name) {
			return
		}
		badRefs = append(badRefs, fmt.Sprintf("service:%s env.%s (%s)", svc, key, strings.TrimSpace(value)))
	}
	for _, c := range plan.Changes {
		name, ok := strings.CutPrefix(c.Resource, "service:")
		if !ok || c.NotApplied {
			continue
		}
		for _, fc := range c.Fields {
			if key, isEnv := strings.CutPrefix(fc.Field, "env."); isEnv {
				envFields[name] = append(envFields[name], fc.Field)
				refCheck(name, key, fc.To)
			}
		}
	}
	var newKeys []string
	for _, name := range append(slices.Clone(plan.ServicesToCreate), plan.ServicesToUpdate...) {
		if desired[name].SharedEnvKeys == nil {
			continue
		}
		for _, k := range *desired[name].SharedEnvKeys {
			if !serviceUsesSharedKey(live[name], k) {
				newKeys = append(newKeys, fmt.Sprintf("service:%s (%s)", name, k))
			}
		}
	}
	for _, name := range append(slices.Clone(plan.ServicesToCreate), plan.ServicesToUpdate...) {
		if desired[name].Addons == nil {
			continue
		}
		for _, a := range *desired[name].Addons {
			if !newAddons[a] && !serviceUsesAddon(live[name], f.Project, a) {
				badRefs = append(badRefs, fmt.Sprintf("service:%s addons (%s)", name, a))
			}
		}
	}
	// An environment's overrides run with that environment's secrets, like
	// the service's own variables.
	for _, name := range append(slices.Clone(plan.EnvironmentsToCreate), plan.EnvironmentsToUpdate...) {
		for svc, s := range f.Environments[name].Services {
			for key, v := range s.Env {
				if !environmentChanges(plan, name, svc, key) {
					continue
				}
				field := "environments." + name + ".env." + key
				refCheck(svc, field, v.Value)
				if !builtByPushed(svc) {
					note("service:"+svc, field)
				}
			}
		}
	}
	for _, name := range plan.ServicesToCreate {
		for key, v := range desired[name].Env {
			envFields[name] = append(envFields[name], "env."+key)
			refCheck(name, key, v.Value)
		}
	}
	for name, fields := range envFields {
		if !builtByPushed(name) {
			sort.Strings(fields)
			note("service:"+name, fields...)
		}
	}

	var refused, adminOnly []string
	for _, c := range plan.AdminChanges {
		adminOnly = append(adminOnly, c.Resource+" ("+strings.Join(c.Fields, ", ")+")")
	}
	for _, res := range order {
		name, ok := strings.CutPrefix(res, "service:")
		if !ok || !builtByPushed(name) {
			refused = append(refused, res+" ("+strings.Join(exec[res], ", ")+")")
		}
	}
	sort.Strings(badRefs)
	if len(refused) == 0 && len(badRefs) == 0 && len(newKeys) == 0 && len(adminOnly) == 0 {
		return nil
	}
	var msg []string
	if len(adminOnly) > 0 {
		msg = append(msg, "kuso.yaml changes "+strings.Join(adminOnly, "; ")+", which only an instance admin may")
	}
	if len(refused) > 0 {
		msg = append(msg, fmt.Sprintf("kuso.yaml changes %s, which %s doesn't build", strings.Join(refused, "; "), pushed))
	}
	if len(badRefs) > 0 {
		msg = append(msg, "kuso.yaml wires existing addons the service doesn't use yet: "+strings.Join(badRefs, "; "))
	}
	if len(newKeys) > 0 {
		msg = append(msg, "kuso.yaml gives services shared secret keys they don't have yet: "+strings.Join(newKeys, "; "))
	}
	who := "a project admin"
	if len(adminOnly) > 0 {
		who = "an instance admin"
	}
	return fmt.Errorf("%w: %s; %s has to apply that with `kuso apply`",
		ErrConfigExecNotAllowed, strings.Join(msg, "; "), who)
}

// pushBuilds indexes the file's and the live services by short name, with
// whether the pushed repo builds a service. An existing service is judged by
// what it builds now, not by what the push asks for: otherwise the push could
// repoint a service at the pushed repo (or flip it off runtime=image) and then
// pass as "built by the pushed repo" (SEC-1).
func pushBuilds(f *spec.File, proj *kube.KusoProject, svcs []unstructured.Unstructured, pushed string) (map[string]spec.ServiceSpec, map[string]*unstructured.Unstructured, func(string) bool) {
	desired := make(map[string]spec.ServiceSpec, len(f.Services))
	for _, s := range f.Services {
		desired[s.Name] = s
	}
	live := make(map[string]*unstructured.Unstructured, len(svcs))
	for i := range svcs {
		live[strings.TrimPrefix(svcs[i].GetName(), f.Project+"-")] = &svcs[i]
	}
	return desired, live, func(name string) bool {
		var runtime, repo string
		if l := live[name]; l != nil {
			runtime, _, _ = unstructured.NestedString(l.Object, "spec", "runtime")
			repo, _ = serviceEffectiveRepo(l, proj)
		} else {
			d := desired[name]
			runtime = d.Runtime
			repo, _, _ = strings.Cut(d.Repo, "#")
			if repo == "" {
				repo, _ = serviceEffectiveRepo(nil, proj)
			}
		}
		return runtime != "image" && repoMatches(repo, pushed)
	}
}

// serviceUsesSharedKey reports whether svc already gets the project's shared
// secret key. A service without a list gets every one.
func serviceUsesSharedKey(svc *unstructured.Unstructured, key string) bool {
	if svc == nil {
		return false
	}
	keys, found, _ := unstructured.NestedStringSlice(svc.Object, "spec", "sharedEnvKeys")
	return !found || keys == nil || slices.Contains(keys, key)
}

// environmentChanges reports whether the plan sets one override: always for
// an environment it creates.
func environmentChanges(plan *spec.Plan, env, svc, key string) bool {
	if slices.Contains(plan.EnvironmentsToCreate, env) {
		return true
	}
	for _, c := range plan.Changes {
		if c.Resource != "environment:"+env {
			continue
		}
		for _, f := range c.Fields {
			if f.Field == svc+".env."+key {
				return true
			}
		}
	}
	return false
}

// serviceUsesAddon reports whether a live service already has access to
// the addon's connection Secret: a legacy (nil) subscription mounts every
// addon, an explicit one lists it, or an env var already refs its conn.
func serviceUsesAddon(svc *unstructured.Unstructured, project, addon string) bool {
	if svc == nil {
		return false
	}
	subs, found, _ := unstructured.NestedStringSlice(svc.Object, "spec", "subscribedAddons")
	if !found || subs == nil {
		return true
	}
	for _, s := range subs {
		if s == addon {
			return true
		}
	}
	envs, _, _ := unstructured.NestedSlice(svc.Object, "spec", "envVars")
	for _, e := range envs {
		em, _ := e.(map[string]any)
		name, _, _ := unstructured.NestedString(em, "valueFrom", "secretKeyRef", "name")
		if name == addon+"-conn" || name == project+"-"+addon+"-conn" {
			return true
		}
	}
	return false
}

// auditConfigApply writes one audit row per push-driven kuso.yaml apply.
// The pusher has no kuso account, so the row is attributed to the system
// user and names the GitHub pusher and commit in the message.
func (d *Dispatcher) auditConfigApply(ctx context.Context, project, pusher, sha, msg, severity string) {
	if d.Audit == nil {
		return
	}
	if pusher == "" {
		pusher = "unknown"
	}
	d.Audit.Log(ctx, audit.Entry{
		Severity: severity,
		Action:   "project.configAsCode.push",
		Pipeline: project,
		Resource: "kusoproject",
		Message:  fmt.Sprintf("kuso.yaml from push by GitHub user %s at %s: %s", pusher, sha, msg),
	})
}

// configPruneAllowed reports whether a push may honour `prune: true`.
// Deleting services, addons and crons from a git push is opt-in per
// project (spec.configAsCode.allowPrune); `kuso apply` is unaffected.
func configPruneAllowed(proj *kube.KusoProject) bool {
	return proj != nil && proj.Spec.ConfigAsCode != nil && proj.Spec.ConfigAsCode.AllowPrune
}

// configAsCodeEnabled reports whether the project opts into the
// kuso.yaml-on-push behaviour. Nil block = default-on.
func configAsCodeEnabled(proj *kube.KusoProject) bool {
	if proj == nil {
		return false
	}
	return proj.Spec.ConfigAsCode == nil || proj.Spec.ConfigAsCode.Enabled
}

// applyPushedConfig is what a push does with the kuso.yaml it carries:
// gate it, then apply it. proj and svcs are the project as the push found it.
func (d *Dispatcher) applyPushedConfig(ctx context.Context, proj *kube.KusoProject, svcs []unstructured.Unstructured, pushed, pusher, sha string, parsed *spec.File) error {
	notApplied := func(err error) error {
		d.auditConfigApply(ctx, proj.Name, pusher, sha, "not applied: "+err.Error(), "warn")
		return err
	}
	if err := checkConfigRepoBinding(parsed, configBoundRepos(proj, svcs, pushed)); err != nil {
		return notApplied(err)
	}
	note := ""
	if parsed.Prune && !configPruneAllowed(proj) {
		parsed.Prune = false
		note = "; prune ignored (set spec.configAsCode.allowPrune to let pushes delete)"
		d.Logger.Warn("config-as-code: prune:true ignored on push; project hasn't opted in", "project", proj.Name)
	}
	parsed.DefaultRepo = proj.Spec.DefaultRepo
	ns := d.nsFor(ctx, proj.Name)
	plan, err := d.Reconciler.Plan(ctx, d.Kube, ns, parsed)
	if err != nil {
		return notApplied(fmt.Errorf("plan: %w", err))
	}
	if !configPruneAllowed(proj) {
		if held := plan.HoldAddonLosses(); len(held) > 0 {
			note += "; addon changes that lose backups, a pooler or a public port ignored (" + strings.Join(held, ", ") + ")"
			d.Logger.Warn("config-as-code: destructive addon changes ignored on push", "project", proj.Name, "addons", held)
		}
		// Files written while apply ignored baseDomain may name an old one,
		// and moving it moves every generated host.
		if plan.HoldBaseDomain() {
			note += "; baseDomain change ignored (a person has to run `kuso apply` to move the generated hosts)"
			d.Logger.Warn("config-as-code: baseDomain change ignored on push", "project", proj.Name)
		}
	}
	mounting, err := d.listMountedAddons(ctx, ns, proj.Name, svcs)
	if err != nil {
		return notApplied(err)
	}
	err = checkConfigExecChanges(plan, parsed, proj, mounting, pushed)
	if err == nil {
		err = d.checkConfigPushScope(ctx, ns, plan, parsed, proj, svcs, pushed)
	}
	if err != nil {
		return notApplied(err)
	}
	// GitHub-driven applies never rotate generated secrets (generate-once):
	// a push to main must not silently roll PAYLOAD_SECRET and log everyone out.
	// The pusher may have no kuso account, so nothing new gets production's
	// secrets.
	res, err := d.Reconciler.Apply(ctx, plan, parsed, spec.ApplyOpts{FromPush: true, WithholdSecrets: true, By: "kuso.yml push"})
	if res != nil {
		held := withheldNotes(proj.Name, res)
		for _, h := range held {
			d.Logger.Warn("config-as-code: "+h, "project", proj.Name)
		}
		note = strings.Join(append([]string{note}, held...), "; ")
	}
	if err != nil {
		return notApplied(err)
	}
	msg := "applied " + plan.Summary() + note
	severity := "info"
	if parsed.Prune {
		severity = "warn" // a prune-capable push can delete services, addons and crons
	}
	if res != nil && len(res.Errors) > 0 {
		err = configStepErrors(res.Errors)
		msg += "; " + err.Error()
		severity = "warn"
	}
	d.auditConfigApply(ctx, proj.Name, pusher, sha, msg, severity)
	return err
}

// withheldNotes says what the new services and environments of a push were
// not given, and how to grant it.
func withheldNotes(project string, res *spec.ApplyResult) []string {
	var out []string
	for _, w := range res.Withheld {
		var parts []string
		if len(w.SharedKeys) > 0 {
			parts = append(parts, fmt.Sprintf("the shared secrets %s (grant with `kuso env share %s %s KEY`)", strings.Join(w.SharedKeys, ", "), project, w.Service))
		}
		if len(w.Addons) > 0 {
			parts = append(parts, fmt.Sprintf("the addons %s (grant with `kuso project addon subscribe %s %s ADDON`)", strings.Join(w.Addons, ", "), project, w.Service))
		}
		out = append(out, fmt.Sprintf("new service %s was not given %s, or list them in kuso.yml and run `kuso apply`", w.Service, strings.Join(parts, " or ")))
	}
	for _, env := range res.Plan.EnvironmentsToCreate {
		if slices.ContainsFunc(res.Errors, func(e spec.StepError) bool { return e.Resource == "environment:"+env && e.Op == "create" }) {
			continue
		}
		out = append(out, fmt.Sprintf("new environment %s was not given production's secrets (set its own with `kuso secret set %s SERVICE KEY - --env %s`)", env, project, env))
	}
	return out
}

// listMountedAddons gives each service without a subscription list the list
// of addons its production env mounts: such a service gets every addon except
// the ones held for a subscription (kube.AnnotationMountOnRequest), and those
// are not its to use.
func (d *Dispatcher) listMountedAddons(ctx context.Context, ns, project string, svcs []unstructured.Unstructured) ([]unstructured.Unstructured, error) {
	out := slices.Clone(svcs)
	for i := range out {
		if subs, found, _ := unstructured.NestedStringSlice(out[i].Object, "spec", "subscribedAddons"); found && subs != nil {
			continue
		}
		env, err := d.Kube.GetKusoEnvironment(ctx, ns, out[i].GetName()+"-production")
		if apierrors.IsNotFound(err) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("get %s's production env: %w", out[i].GetName(), err)
		}
		mounted := []any{}
		for _, sec := range env.Spec.EnvFromSecrets {
			if conn, ok := strings.CutSuffix(sec, "-conn"); ok {
				mounted = append(mounted, strings.TrimPrefix(conn, project+"-"))
			}
		}
		svc := out[i].DeepCopy()
		if err := unstructured.SetNestedSlice(svc.Object, mounted, "spec", "subscribedAddons"); err != nil {
			return nil, err
		}
		out[i] = *svc
	}
	return out, nil
}
