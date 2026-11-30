package spec

import (
	"context"
	"sort"

	"kuso/server/internal/kube"
	"kuso/server/internal/projects"
)

// refChecker checks the file's ${{ }} refs against what exists plus what
// the file itself declares.
type refChecker struct {
	known projects.KnownRefs
	envs  *envDiffer
	// keysOf reads a live addon's connection keys, once, when first
	// referenced.
	keysOf map[string]func() []string
}

func newRefChecker(ctx context.Context, k *kube.Client, ns string, f *File, svcs []kube.KusoService, liveAddons []kube.KusoAddon, envs *envDiffer) *refChecker {
	c := &refChecker{
		known:  projects.KnownRefs{Services: map[string]bool{}, Addons: map[string][]string{}},
		envs:   envs,
		keysOf: map[string]func() []string{},
	}
	for i := range svcs {
		c.known.Services[svcs[i].Name] = true
		c.known.Services[shortName(f.Project, svcs[i].Name)] = true
	}
	for _, s := range f.Services {
		c.known.Services[s.Name] = true
	}
	for _, a := range f.Addons {
		c.known.Addons[a.Name] = nil
	}
	for i := range liveAddons {
		a := &liveAddons[i]
		if a.Spec.Project != f.Project {
			continue
		}
		conn := a.Name + "-conn"
		for _, name := range []string{a.Name, shortName(f.Project, a.Name)} {
			c.known.Addons[name] = nil
			if k.Clientset != nil {
				c.keysOf[name] = func() []string {
					keys, _ := projects.ConnKeys(ctx, k, ns, conn)
					return keys
				}
			}
		}
	}
	return c
}

// problems lists the refs of a desired service that can't work, and which
// of them are new: one the live service already stores is worth a warning
// but not a refusal.
func (c *refChecker) problems(live *kube.KusoService, desired ServiceSpec) (all, fresh []string) {
	stored := map[string]string{}
	if live != nil {
		for _, e := range live.Spec.EnvVars {
			if canon, ok := c.envs.canonLive(e); ok {
				stored[e.Name] = canon
			}
		}
	}
	names := make([]string, 0, len(desired.Env))
	for name := range desired.Env {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		v := desired.Env[name]
		if v.managedElsewhere() || v.Value == "" {
			continue
		}
		if ref, ok, _ := projects.ParseVarRef(v.Value); ok {
			if read := c.keysOf[ref.Name]; read != nil {
				c.known.Addons[ref.Name] = read()
				delete(c.keysOf, ref.Name)
			}
		}
		err := c.known.Check(name, v.Value)
		if err == nil {
			continue
		}
		all = append(all, err.Error())
		if stored[name] != c.envs.canonDesired(v.Value) {
			fresh = append(fresh, err.Error())
		}
	}
	return all, fresh
}
