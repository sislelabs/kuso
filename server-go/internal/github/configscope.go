package github

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"kuso/server/internal/kube"
	"kuso/server/internal/projects"
	"kuso/server/internal/spec"
)

// checkConfigPushScope refuses a push-applied kuso.yaml that reaches past
// the services the pushed repo builds (S6-1). checkConfigExecChanges judges
// fields that run code; this judges the rest by owner: a push may change only
// the services its repo builds, may not take a host (or a path of one) that
// another repo's service serves, and may not change what those services share
// with it (the addons they use, the project's settings, a new environment of
// every service). A project admin makes those changes with `kuso apply`.
func (d *Dispatcher) checkConfigPushScope(ctx context.Context, ns string, plan *spec.Plan, f *spec.File, proj *kube.KusoProject, svcs []unstructured.Unstructured, pushed string) error {
	if plan == nil {
		return nil
	}
	if proj == nil {
		proj = &kube.KusoProject{}
	}
	desired, live, builtByPushed := pushBuilds(f, proj, svcs, pushed)
	var foreign []string
	for name := range live {
		if !builtByPushed(name) {
			foreign = append(foreign, name)
		}
	}
	slices.Sort(foreign)
	if len(foreign) == 0 {
		return nil
	}

	var refused []string
	refuse := func(format string, a ...any) { refused = append(refused, fmt.Sprintf(format, a...)) }
	for _, list := range [][]string{plan.ServicesToCreate, plan.ServicesToUpdate, plan.ServicesToDelete} {
		for _, name := range list {
			if !builtByPushed(name) {
				refuse("service:%s", name)
			}
		}
	}
	for _, list := range [][]string{plan.CronsToCreate, plan.CronsToUpdate, plan.CronsToDelete} {
		for _, key := range list {
			// A project cron runs as production, next to every service.
			if svc, _, ok := strings.Cut(key, "/"); !ok || !builtByPushed(svc) {
				refuse("cron:%s", key)
			}
		}
	}
	for _, c := range plan.Changes {
		env, ok := strings.CutPrefix(c.Resource, "environment:")
		if !ok || c.NotApplied {
			continue
		}
		for _, fc := range c.Fields {
			if svc, _, _ := strings.Cut(fc.Field, "."); !builtByPushed(svc) {
				refuse("environment:%s %s", env, fc.Field)
			}
		}
	}
	// A new environment is a copy of every service, with the addons and
	// shared keys the file picks for it.
	for _, env := range plan.EnvironmentsToCreate {
		refuse("environment:%s (a new environment of %s)", env, strings.Join(foreign, ", "))
	}
	for _, list := range [][]string{plan.AddonsToUpdate, plan.AddonsToDelete} {
		for _, a := range list {
			for _, svc := range foreign {
				if serviceUsesAddon(live[svc], f.Project, a) {
					refuse("addon:%s (used by %s)", a, svc)
					break
				}
			}
		}
	}
	refused = append(refused, projectSettingChanges(f, proj)...)

	taken, err := d.hostsTaken(ctx, ns, f, desired, live, builtByPushed)
	if err != nil {
		return fmt.Errorf("check hosts: %w", err)
	}
	refused = append(refused, taken...)

	if len(refused) == 0 {
		return nil
	}
	return fmt.Errorf("%w: kuso.yaml pushed to %s changes %s, which also belong to %s (built from another repo); a project admin has to apply that with `kuso apply`",
		ErrConfigExecNotAllowed, pushed, strings.Join(refused, "; "), strings.Join(foreign, ", "))
}

// projectSettingChanges lists the project-wide settings the file changes:
// they apply to every service of the project.
func projectSettingChanges(f *spec.File, proj *kube.KusoProject) []string {
	var out []string
	if f.Uptime != nil && f.Uptime.Disabled != (proj.Spec.Uptime != nil && proj.Spec.Uptime.Disabled) {
		out = append(out, "project uptime")
	}
	if p := f.Previews; p != nil {
		var skip bool
		var label string
		if proj.Spec.Previews != nil {
			skip, label = proj.Spec.Previews.SkipDrafts, proj.Spec.Previews.RequireLabel
		}
		if p.SkipDrafts != skip || p.RequireLabel != label {
			out = append(out, "project previews")
		}
	}
	if r := f.RequestLimits; r != nil {
		var cur kube.KusoRequestLimits
		if proj.Spec.RequestLimits != nil {
			cur = *proj.Spec.RequestLimits
		}
		if (kube.KusoRequestLimits{MaxConcurrent: r.MaxConcurrent, RatePerSecond: r.RatePerSecond, Burst: r.Burst}) != cur {
			out = append(out, "project requestLimits")
		}
	}
	return out
}

// hostsTaken lists the domains the file gives the pushed repo's services that
// an environment of another repo's service serves, or covers by a wildcard:
// two services of one project may split a host by path, and an exact host
// beats a wildcard, so either would take traffic (and its cookies) from that
// service. Domains a service already has are not judged again.
func (d *Dispatcher) hostsTaken(ctx context.Context, ns string, f *spec.File, desired map[string]spec.ServiceSpec, live map[string]*unstructured.Unstructured, builtByPushed func(string) bool) ([]string, error) {
	type claim struct{ svc, host, path string }
	var claims []claim
	for _, name := range slices.Sorted(maps.Keys(desired)) {
		if !builtByPushed(name) {
			continue
		}
		had := map[string]bool{}
		if l := live[name]; l != nil {
			doms, _, _ := unstructured.NestedSlice(l.Object, "spec", "domains")
			for _, x := range doms {
				m, _ := x.(map[string]any)
				h, _ := m["host"].(string)
				p, _ := m["path"].(string)
				had[normHost(h)+p] = true
			}
		}
		for _, dom := range desired[name].Domains {
			if h := normHost(dom.Host); h != "" && !had[h+dom.Path] {
				claims = append(claims, claim{name, h, dom.Path})
			}
		}
	}
	if len(claims) == 0 {
		return nil, nil
	}
	envs, err := d.Kube.ListKusoEnvironmentsByLabels(ctx, ns, map[string]string{kube.LabelProject: f.Project})
	if err != nil {
		return nil, err
	}
	var out []string
	for _, c := range claims {
		for i := range envs {
			e := &envs[i]
			owner := strings.TrimPrefix(e.Spec.Service, f.Project+"-")
			if e.Spec.Project != f.Project || builtByPushed(owner) {
				continue
			}
			exact := slices.ContainsFunc(append([]string{e.Spec.Host}, e.Spec.AdditionalHosts...), func(h string) bool { return normHost(h) == c.host })
			wild := slices.ContainsFunc(e.Spec.WildcardDomains, func(w kube.KusoWildcardDomain) bool {
				return projects.WildcardCovers(normHost(w.Host), c.host)
			})
			if exact || wild {
				out = append(out, fmt.Sprintf("service:%s domain %s%s (served by %s)", c.svc, c.host, c.path, e.Name))
				break
			}
		}
	}
	return out, nil
}

func normHost(h string) string { return strings.ToLower(strings.TrimSpace(h)) }
