package spec

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"
	"time"

	"kuso/server/internal/kube"
	"kuso/server/internal/projects"
)

// EnvironmentSpec is one non-production environment of the project. A
// missing one is created as an env group (its own copy of every service);
// apply never deletes one.
type EnvironmentSpec struct {
	// Addons says, at creation, which addons production's copy is used for
	// ("shared"); every other one gets an empty copy ("fresh").
	Addons map[string]string `yaml:"addons,omitempty"`
	// SharedKeys, at creation: "inherit" or "none".
	SharedKeys string `yaml:"sharedKeys,omitempty"`
	// Services are settings of single services in this environment. What is
	// left out keeps its live value.
	Services map[string]EnvironmentServiceSpec `yaml:"services,omitempty"`
}

// EnvironmentServiceSpec is one service in one environment.
type EnvironmentServiceSpec struct {
	// Branch the environment deploys. Left out = keep.
	Branch string `yaml:"branch,omitempty"`
	// Env is exactly the variables this environment overrides. Left out =
	// keep; present, an override that isn't listed is removed.
	Env map[string]EnvValue `yaml:"env,omitempty"`
}

func parseEnvironments(f *File) error {
	for _, name := range slices.Sorted(maps.Keys(f.Environments)) {
		e := f.Environments[name]
		if name == "production" || strings.HasPrefix(name, "pr-") || strings.HasPrefix(name, "preview-") {
			return fmt.Errorf("%w: environments.%s: production and pull request previews can't be declared here", ErrInvalid, name)
		}
		if !projects.ValidEnvGroupName(name) {
			return fmt.Errorf("%w: environments.%s: a name is lowercase letters, digits and dashes (32 at most)", ErrInvalid, name)
		}
		switch e.SharedKeys {
		case "", projects.SharedKeysInherit, projects.SharedKeysNone:
		default:
			return fmt.Errorf("%w: environments.%s.sharedKeys must be inherit or none", ErrInvalid, name)
		}
		for a, p := range e.Addons {
			if p != string(projects.AddonFresh) && p != string(projects.AddonShared) {
				return fmt.Errorf("%w: environments.%s.addons.%s must be fresh or shared", ErrInvalid, name, a)
			}
		}
		for svc, s := range e.Services {
			for k, v := range s.Env {
				field := fmt.Sprintf("environments.%s.services.%s.env.%s", name, svc, k)
				switch {
				case v.IsGenerated():
					return fmt.Errorf("%w: %s: generate is not supported per environment; use kuso secret set --env %s", ErrInvalid, field, name)
				case v.Secret:
				case v.Value == "":
					return fmt.Errorf("%w: %s: an environment can't override a variable with an empty value", ErrInvalid, field)
				}
				if ref, ok, _ := projects.ParseVarRef(v.Value); ok && projects.IsServiceKey(ref.Key) {
					return fmt.Errorf("%w: %s: ${{ %s.%s }} is not supported per environment; references on the service already follow the environment", ErrInvalid, field, ref.Name, ref.Key)
				}
			}
		}
	}
	return nil
}

// envView is one environment as it is live.
type envView struct {
	services map[string]*kube.KusoEnvironment // by the service's own name
	shared   []string                         // addons shared with production
}

// liveEnvironments reads the project's named environments. A group's clone
// (web-staging) is listed under the service it was cloned from (web).
func liveEnvironments(ctx context.Context, k *kube.Client, ns, project string) (map[string]*envView, error) {
	envs, err := k.ListProjectEnvironments(ctx, ns, project)
	if err != nil {
		return nil, fmt.Errorf("list environments: %w", err)
	}
	return environmentViews(project, envs), nil
}

func environmentViews(project string, envs []kube.KusoEnvironment) map[string]*envView {
	out := map[string]*envView{}
	for i := range envs {
		e := &envs[i]
		group := e.Labels[kube.LabelEnv]
		if e.Spec.Project != project || group == "" || group == "production" ||
			e.Spec.Kind == "preview" || strings.HasPrefix(group, "preview-") {
			continue
		}
		v := out[group]
		if v == nil {
			v = &envView{services: map[string]*kube.KusoEnvironment{}}
			out[group] = v
		}
		v.services[projects.EnvSourceService(project, e)] = e
		if p := projects.EnvGroupAddonPolicy(e); p != nil {
			for a, policy := range p {
				if policy == projects.AddonShared {
					v.shared = append(v.shared, a)
				}
			}
			sort.Strings(v.shared)
		}
	}
	return out
}

// overridesOf is an environment's own variables in their canonical form
// (see envDiffer), an addon copy read as the addon it was copied from.
func overridesOf(project string, e *kube.KusoEnvironment, origin map[string]string) map[string]string {
	d := &envDiffer{project: project}
	out := map[string]string{}
	for _, v := range e.Spec.EnvVars {
		if !slices.Contains(e.Spec.EnvOverrides, v.Name) {
			continue
		}
		c, ok := d.canonLive(v)
		if !ok {
			continue
		}
		if addon, key, isRef := strings.Cut(strings.TrimPrefix(c, "ref:"), "."); isRef && strings.HasPrefix(c, "ref:") {
			if src := origin[addon]; src != "" {
				c = "ref:" + src + "." + key
			}
		}
		out[v.Name] = c
	}
	return out
}

// addonOrigins maps the addon copies of one environment to the addon each
// was copied from, by short name.
func addonOrigins(project, env string, all []kube.KusoAddon) map[string]string {
	out := map[string]string{}
	for i := range all {
		a := &all[i]
		if a.Spec.Project != project || a.Labels[kube.LabelEnv] != env {
			continue
		}
		if src := projects.AddonCloneSource(a, project, env); src != "" {
			out[shortName(project, a.Name)] = shortName(project, src)
		}
	}
	return out
}

// planEnvironments diffs the file's environments against the live ones.
// services maps each service to the variables it publishes.
func planEnvironments(ctx context.Context, k *kube.Client, ns string, f *File, plan *Plan, addonsLive []kube.KusoAddon, services map[string][]string) error {
	if f.Environments == nil {
		return nil
	}
	live, err := liveEnvironments(ctx, k, ns, f.Project)
	if err != nil {
		return err
	}
	for _, name := range slices.Sorted(maps.Keys(f.Environments)) {
		want, res := f.Environments[name], "environment:"+name
		cur := live[name]
		for svc := range want.Services {
			if _, ok := services[svc]; !ok {
				plan.Errors = append(plan.Errors, StepError{Resource: res, Op: "update", Message: fmt.Sprintf("there is no service %q in this project", svc)})
			}
		}
		if cur == nil {
			plan.EnvironmentsToCreate = append(plan.EnvironmentsToCreate, name)
			for _, svc := range slices.Sorted(maps.Keys(want.Services)) {
				if want.Services[svc].Branch != "" {
					plan.ExecChanges = append(plan.ExecChanges, ExecChange{Resource: "service:" + svc, Fields: []string{"environments." + name + ".branch"}})
				}
				plan.noteEnvExec(svc, services[svc], want.Services[svc].Env, slices.Sorted(maps.Keys(want.Services[svc].Env)))
			}
			continue
		}
		var fields []FieldChange
		origin := addonOrigins(f.Project, name, addonsLive)
		for _, svc := range slices.Sorted(maps.Keys(want.Services)) {
			w, e := want.Services[svc], cur.services[svc]
			if _, ok := services[svc]; !ok {
				continue
			}
			if e == nil {
				plan.Errors = append(plan.Errors, StepError{Resource: res, Op: "update", Message: fmt.Sprintf("service %s does not run in %s; add it with kuso environment add %s %s %s --branch <branch>", svc, name, f.Project, svc, name)})
				continue
			}
			if w.Branch != "" && w.Branch != e.Spec.Branch {
				fields = append(fields, FieldChange{Field: svc + ".branch", From: orNone(e.Spec.Branch), To: w.Branch})
				plan.ExecChanges = append(plan.ExecChanges, ExecChange{Resource: "service:" + svc, Fields: []string{"environments." + name + ".branch"}})
			}
			if w.Env == nil {
				continue
			}
			envFields, set := diffOverrides(overridesOf(f.Project, e, origin), w.Env, f.Project)
			for _, c := range envFields {
				c.Field = svc + "." + c.Field
				fields = append(fields, c)
			}
			plan.noteEnvExec(svc, services[svc], w.Env, set)
		}
		if len(fields) == 0 {
			plan.EnvironmentsUnchanged = append(plan.EnvironmentsUnchanged, name)
			continue
		}
		plan.EnvironmentsToUpdate = append(plan.EnvironmentsToUpdate, name)
		plan.Changes = append(plan.Changes, ResourceChange{Resource: res, Fields: fields})
	}
	return nil
}

// noteEnvExec gates overrides that choose code (NODE_OPTIONS and the like)
// the way the service's own variables are gated.
func (p *Plan) noteEnvExec(svc string, publicEnv []string, env map[string]EnvValue, names []string) {
	ex := projects.ExecEnvNameFields(names...)
	for _, n := range names {
		if f := projects.ExecEnvValueField(n, env[n].Value, nil, publicEnv, nil); f != "" {
			ex = append(ex, f)
		}
	}
	if len(ex) > 0 {
		p.ExecChanges = append(p.ExecChanges, ExecChange{Resource: "service:" + svc, Fields: ex})
	}
}

// diffOverrides returns the field changes and the names apply would set.
func diffOverrides(live map[string]string, want map[string]EnvValue, project string) (fields []FieldChange, set []string) {
	d := &envDiffer{project: project}
	keys := map[string]bool{}
	for k := range live {
		keys[k] = true
	}
	for k := range want {
		keys[k] = true
	}
	for _, k := range sortedKeys(keys) {
		w, listed := want[k]
		// Held in a Secret, kept as stored, or a hand-made Secret reference
		// the file has no form for.
		if w.Secret || w.Value == projects.EnvMaskSentinel && live[k] != "" || !listed && strings.HasPrefix(live[k], "from:") {
			continue
		}
		to := ""
		if listed {
			to = d.canonDesired(w.Value)
		}
		if from := live[k]; from != to {
			c := FieldChange{Field: "env." + k, From: displayEnv(from), To: displayEnv(to)}
			if to == "" {
				c.To, c.Destructive = "(removed; the service's value takes effect)", true
			} else {
				set = append(set, k)
				if c.From == "(value)" && c.To == "(value)" {
					c.To = "(new value)"
				}
			}
			fields = append(fields, c)
		}
	}
	return fields, set
}

// applyEnvironments creates and updates the planned environments.
func (r *Reconciler) applyEnvironments(ctx context.Context, plan *Plan, f *File, opts ApplyOpts, out *ApplyResult) {
	fail := func(name, op string, err error) {
		out.Errors = append(out.Errors, StepError{Resource: "environment:" + name, Op: op, Message: err.Error()})
	}
	refused := map[string]string{}
	for _, e := range plan.Errors {
		if name, ok := strings.CutPrefix(e.Resource, "environment:"); ok {
			refused[name] = e.Message
		}
	}
	for _, name := range plan.EnvironmentsToCreate {
		if msg := refused[name]; msg != "" {
			fail(name, "create", errors.New(msg))
			continue
		}
		e := f.Environments[name]
		req := projects.CreateEnvGroupRequest{Name: name, SharedKeys: e.SharedKeys, AddonPolicy: map[string]projects.AddonPolicy{}, ReadSecrets: !opts.WithholdSecrets}
		for a, p := range e.Addons {
			req.AddonPolicy[a] = projects.AddonPolicy(p)
		}
		if _, err := r.Projects.CreateEnvGroup(ctx, f.Project, req); err != nil {
			fail(name, "create", err)
			continue
		}
		r.applyEnvironment(ctx, f.Project, name, e, func(err error) { fail(name, "update", err) })
	}
	for _, name := range plan.EnvironmentsToUpdate {
		if msg := refused[name]; msg != "" {
			fail(name, "update", errors.New(msg))
			continue
		}
		r.applyEnvironment(ctx, f.Project, name, f.Environments[name], func(err error) { fail(name, "update", err) })
	}
}

// liveEnv reads one environment, waiting for a just created one to reach
// the informer.
func (r *Reconciler) liveEnv(ctx context.Context, project, svc, name string) (*kube.KusoEnvironment, error) {
	for attempt := 0; ; attempt++ {
		e, err := r.Projects.ResolveDeployEnv(ctx, project, svc, name)
		if !errors.Is(err, projects.ErrNotFound) || attempt >= 10 {
			return e, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(300 * time.Millisecond):
		}
	}
}

func (r *Reconciler) applyEnvironment(ctx context.Context, project, name string, e EnvironmentSpec, fail func(error)) {
	for _, svc := range slices.Sorted(maps.Keys(e.Services)) {
		s := e.Services[svc]
		cur, err := r.liveEnv(ctx, project, svc, name)
		if err != nil {
			fail(err)
			continue
		}
		if s.Branch != "" && s.Branch != cur.Spec.Branch {
			if err := r.Projects.SetEnvironmentBranch(ctx, project, svc, name, s.Branch); err != nil {
				fail(fmt.Errorf("%s branch: %w", svc, err))
			}
		}
		if s.Env == nil {
			continue
		}
		origin, err := r.Projects.EnvAddonOrigins(ctx, project, name)
		if err != nil {
			fail(err)
			continue
		}
		short, suffix, ok := kube.ServiceEnvRef(project, cur)
		if !ok {
			fail(fmt.Errorf("%s: environment %s has an unexpected name", svc, cur.Name))
			continue
		}
		fields, set := diffOverrides(overridesOf(project, cur, origin), s.Env, project)
		for _, k := range set {
			if s.Env[k].Value == projects.EnvMaskSentinel {
				fail(fmt.Errorf("%s env %s: value is the masked placeholder and nothing is stored to keep", svc, k))
				continue
			}
			if _, err := r.Projects.SetEnvScopedVar(ctx, project, short, suffix, k, projects.SetEnvVarRequest{Value: s.Env[k].Value}); err != nil {
				fail(fmt.Errorf("%s env %s: %w", svc, k, err))
			}
		}
		for _, c := range fields {
			k := strings.TrimPrefix(c.Field, "env.")
			if slices.Contains(set, k) {
				continue
			}
			if _, err := r.Projects.UnsetEnvScopedVar(ctx, project, short, suffix, k); err != nil {
				fail(fmt.Errorf("%s env %s: %w", svc, k, err))
			}
		}
	}
}

// exportEnvironments maps the live environments back into the file's form.
func exportEnvironments(project string, live map[string]*envView, addonsLive []kube.KusoAddon) map[string]EnvironmentSpec {
	if len(live) == 0 {
		return nil
	}
	out := map[string]EnvironmentSpec{}
	for name, v := range live {
		e := EnvironmentSpec{Services: map[string]EnvironmentServiceSpec{}}
		for _, a := range v.shared {
			if e.Addons == nil {
				e.Addons = map[string]string{}
			}
			e.Addons[a] = string(projects.AddonShared)
		}
		origin := addonOrigins(project, name, addonsLive)
		for svc, env := range v.services {
			s := EnvironmentServiceSpec{Branch: env.Spec.Branch}
			for key, c := range overridesOf(project, env, origin) {
				var val EnvValue
				switch {
				case strings.HasPrefix(c, "lit:"):
					val.Value = strings.TrimPrefix(c, "lit:")
				case strings.HasPrefix(c, "ref:"):
					val.Value = displayEnv(c)
				default:
					continue // a hand-made secret ref has no form here
				}
				if s.Env == nil {
					s.Env = map[string]EnvValue{}
				}
				s.Env[key] = val
			}

			e.Services[svc] = s
		}
		out[name] = e
	}
	return out
}
