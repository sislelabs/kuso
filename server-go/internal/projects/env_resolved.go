package projects

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strconv"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/kube"
)

// ResolvedEnv is what one environment's app container sees, in plaintext,
// plus the addons its values may point at.
type ResolvedEnv struct {
	Environment string `json:"environment"`
	Name        string `json:"name"`
	Production  bool   `json:"production"`

	Vars []ResolvedEnvVar `json:"vars"`
	// Unresolved names refs whose Secret or key is missing. The pod would
	// not start on one, so no value is invented for it.
	Unresolved []string `json:"unresolved"`
	// Withheld names values the caller may not read (ResolveLimit).
	Withheld []string        `json:"withheld,omitempty"`
	Addons   []ResolvedAddon `json:"addons"`
}

// ResolvedEnvVar: Source is "env", "secret", "addon", "shared" or "kuso".
// Exec marks a name that loads or chooses code (IsExecEnvName), which a
// client should not apply to a local process unasked.
type ResolvedEnvVar struct {
	Name   string `json:"name"`
	Value  string `json:"value"`
	Source string `json:"source"`
	Exec   bool   `json:"exec,omitempty"`
	// origins are the Secrets the value came from, literalOrigin for text
	// in the spec, or kusoOrigin; more than one when it expands others.
	origins map[string]bool
}

const (
	literalOrigin = "literal:" // + variable name
	kusoOrigin    = "kuso:"
)

// ResolveLimit narrows ResolveEnv to what a caller who can't read every
// value of the service may see. A value is returned when everything it is
// made of is allowed, else its name is listed as withheld.
type ResolveLimit struct {
	// Own allows values that belong to this environment alone: its own
	// overrides, and Secrets no other environment uses.
	Own bool
	// Addon allows an addon's connection values, by CR name.
	Addon func(cr string) bool
}

// ResolvedAddon is an addon a client can tunnel to: values that name Host,
// a Service derived from it ("<host>-rw", "<host>-pooler") or one of its
// pods ("<host>-0.<host>") belong to (Project, Name).
type ResolvedAddon struct {
	Project   string `json:"project"`
	Name      string `json:"name"`
	Kind      string `json:"kind"`
	Host      string `json:"host"`
	Namespace string `json:"namespace"`
	HA        bool   `json:"ha,omitempty"`
	// InCluster is false for external and instance-shared addons, which
	// have no Service of their own.
	InCluster bool `json:"inCluster"`
	// Mounted: this environment reads the addon's conn Secret.
	Mounted bool `json:"mounted"`
	// UsedByProduction: so does a production environment.
	UsedByProduction bool `json:"usedByProduction"`
	// Tunnel: the caller may open a tunnel to it.
	Tunnel bool `json:"tunnel"`
}

// instanceAddonProject owns the instance-shared servers; the same name as
// instancepg's instanceProject.
const instanceAddonProject = "kuso-instance"

// ResolveEnv returns the plaintext environment of one env. CALLERS MUST
// gate this on secrets:read, or pass a limit.
func (s *Service) ResolveEnv(ctx context.Context, project, service, envName string, limit *ResolveLimit) (*ResolvedEnv, error) {
	env, ns, err := s.accessEnv(ctx, project, service, envName)
	if err != nil {
		return nil, err
	}
	if s.Kube.Clientset == nil {
		return nil, errors.New("resolve env: no kube client")
	}

	out := &ResolvedEnv{
		Environment: env.Name,
		Name:        env.Labels[labelEnv],
		Production:  isProductionEnv(env),
		Vars:        []ResolvedEnvVar{},
		Unresolved:  []string{},
		Addons:      []ResolvedAddon{},
	}
	if out.Name == "" {
		out.Name = envName
	}

	vals, unresolved, err := podEnvValues(project, env, s.secretReader(ctx, ns, project))
	if err != nil {
		return nil, err
	}
	out.Unresolved = append(out.Unresolved, unresolved...)
	allowed := func(string) bool { return true }
	var copied map[string]bool
	var copySecrets []string
	if limit != nil {
		if allowed, err = s.limitOrigins(ctx, project, ns, env, limit); err != nil {
			return nil, err
		}
		if copySecrets, copied, err = s.productionCopies(ctx, ns, project, env); err != nil {
			return nil, err
		}
	}
	for _, v := range vals {
		ok := !(copied[v.Name] && slices.ContainsFunc(copySecrets, func(n string) bool { return v.origins[n] }))
		for o := range v.origins {
			ok = ok && allowed(o)
		}
		if ok {
			out.Vars = append(out.Vars, v)
		} else {
			out.Withheld = append(out.Withheld, v.Name)
		}
	}
	sort.Strings(out.Withheld)
	sort.Slice(out.Vars, func(i, j int) bool { return out.Vars[i].Name < out.Vars[j].Name })
	sort.Strings(out.Unresolved)

	if out.Addons, err = s.resolvedAddons(ctx, project, ns, env); err != nil {
		return nil, err
	}
	return out, nil
}

// limitOrigins reports which origins of env's values limit allows.
func (s *Service) limitOrigins(ctx context.Context, project, ns string, env *kube.KusoEnvironment, limit *ResolveLimit) (func(origin string) bool, error) {
	label := env.Labels[labelEnv]
	own := limit.Own && !isProductionEnv(env)
	foreign := map[string]bool{} // Secrets another environment uses
	upstream := map[string]bool{}
	if own {
		envs, err := s.Kube.ListKusoEnvironmentsByLabels(ctx, ns, map[string]string{labelProject: project})
		if err != nil {
			return nil, fmt.Errorf("list envs: %w", err)
		}
		crons, err := s.Kube.ListProjectCrons(ctx, ns, project)
		if err != nil {
			return nil, fmt.Errorf("list crons: %w", err)
		}
		for i := range crons {
			if crons[i].Spec.Project == project {
				envs = append(envs, *cronAsEnv(&crons[i]))
			}
		}
		for i := range envs {
			if envs[i].Labels[labelEnv] == label {
				continue
			}
			for _, n := range envs[i].Spec.EnvFromSecrets {
				foreign[n] = true
			}
			for _, e := range envs[i].Spec.EnvVars {
				if skr := secretKeyRefOf(e); skr != nil {
					foreign[skr.name] = true
				}
			}
		}
		svc, err := s.Kube.GetOwnedService(ctx, ns, project, env.Spec.Service)
		if err != nil {
			return nil, fmt.Errorf("get service: %w", err)
		}
		// An env-group clone's service is the environment's own; any other
		// service hands its variables to every environment.
		if svc.Labels[labelEnv] != label {
			for _, e := range svc.Spec.EnvVars {
				upstream[e.Name] = true
			}
			for _, k := range svc.Spec.SharedEnvKeys {
				upstream[k] = true
			}
			for _, n := range env.Spec.EnvOverrides {
				delete(upstream, n)
			}
			foreign[kube.ServiceSecretName(project, kube.ServiceShort(project, svc.Name))] = true
		}
	}
	return func(origin string) bool {
		if origin == kusoOrigin {
			return true
		}
		if name, ok := strings.CutPrefix(origin, literalOrigin); ok {
			return own && !upstream[name]
		}
		if cr, ok := addonOfSecret(origin); ok {
			return limit.Addon != nil && limit.Addon(cr)
		}
		return own && !foreign[origin] && secretSource(project, origin) != "shared"
	}, nil
}

// ProductionCopiedKeys names the keys of an environment's own managed
// Secrets that still hold the value production's service has: environment
// create copies them, and kuso keeps no record of which were changed since,
// so a value equal to production's is treated as production's. Nil for an
// environment that holds no such copy. An error means it could not be told,
// and the caller must not show the values.
func (s *Service) ProductionCopiedKeys(ctx context.Context, project, service, envName string) (map[string]bool, error) {
	env, ns, err := s.accessEnv(ctx, project, service, envName)
	if err != nil {
		return nil, err
	}
	_, keys, err := s.productionCopies(ctx, ns, project, env)
	return keys, err
}

// productionCopies returns env's Secrets that were made from production's,
// and their keys that still hold production's value.
func (s *Service) productionCopies(ctx context.Context, ns, project string, env *kube.KusoEnvironment) ([]string, map[string]bool, error) {
	copies, prodSecret, err := s.copiedSecrets(ctx, ns, project, env)
	if err != nil || len(copies) == 0 {
		return nil, nil, err
	}
	read := s.secretReader(ctx, ns, project)
	prod, err := read(prodSecret)
	if err != nil {
		return nil, nil, err
	}
	out := map[string]bool{}
	for _, name := range copies {
		data, err := read(name)
		if err != nil {
			return nil, nil, err
		}
		for k, v := range data {
			if pv, ok := prod[k]; ok && v != "" && v == pv {
				out[k] = true
			}
		}
	}
	return copies, out, nil
}

// copiedSecrets names env's own Secrets that hold a copy of the service's,
// and the Secret they were copied from: an env that lists its Secrets, or
// the env of a service copied for its group.
func (s *Service) copiedSecrets(ctx context.Context, ns, project string, env *kube.KusoEnvironment) ([]string, string, error) {
	owned, err := s.Kube.WithOwnedSecrets(ctx, ns, project, env)
	if err != nil {
		return nil, "", fmt.Errorf("read the secrets of %s: %w", env.Name, err)
	}
	env = owned
	if _, listed := env.Annotations[kube.AnnManagedSecrets]; listed && !isProductionEnv(env) {
		return kube.EnvOwnSecrets(project, env), kube.ServiceSecretName(project, shortServiceName(project, env.Spec.Service)), nil
	}
	svc, err := s.Kube.GetOwnedService(ctx, ns, project, env.Spec.Service)
	if err != nil {
		return nil, "", fmt.Errorf("read service %s: %w", env.Spec.Service, err)
	}
	src := svc.Annotations[kube.AnnEnvGroupSource]
	if g := svc.Labels[labelEnv]; src == "" || g == "" || g == "production" {
		return nil, "", nil
	}
	return []string{kube.ServiceSecretName(project, shortServiceName(project, svc.Name))}, kube.ServiceSecretName(project, shortServiceName(project, src)), nil
}

// secretReader reads Secrets of ns once each, without the keys no tenant
// sees. A missing one reads as empty, and so does another project's under
// a name kuso derived for project (a home-namespace collision).
func (s *Service) secretReader(ctx context.Context, ns, project string) func(name string) (map[string]string, error) {
	secrets := map[string]map[string]string{}
	return func(name string) (map[string]string, error) {
		if d, ok := secrets[name]; ok {
			return d, nil
		}
		sec, gerr := s.Kube.Clientset.CoreV1().Secrets(ns).Get(ctx, name, metav1.GetOptions{})
		if gerr == nil && strings.HasPrefix(name, project+"-") {
			if _, gerr = s.Kube.GetOwnedSecret(ctx, ns, project, name); errors.Is(gerr, kube.ErrNotOwned) {
				sec = nil
				gerr = nil
			}
		}
		if gerr != nil && !apierrors.IsNotFound(gerr) {
			return nil, fmt.Errorf("read secret %s: %w", name, gerr)
		}
		d := map[string]string{}
		if gerr == nil && sec != nil {
			for k, v := range sec.Data {
				if !hiddenSharedKey(name, k) {
					d[k] = string(v)
				}
			}
		}
		secrets[name] = d
		return d, nil
	}
}

// podEnvValues is what env's app container gets, by name, and the names
// whose Secret or key is missing.
func podEnvValues(project string, env *kube.KusoEnvironment, read func(name string) (map[string]string, error)) (map[string]ResolvedEnvVar, []string, error) {
	var unresolved []string
	// Same order as the kubelet: envFrom (a later Secret wins), then env
	// (wins over envFrom), expanding references to what came before.
	vals := map[string]ResolvedEnvVar{}
	set := func(name, value, source string, origins map[string]bool) {
		vals[name] = ResolvedEnvVar{Name: name, Value: value, Source: source, Exec: IsExecEnvName(name), origins: origins}
	}
	for _, name := range env.Spec.EnvFromSecrets {
		data, rerr := read(name)
		if rerr != nil {
			return nil, nil, rerr
		}
		for k, v := range data {
			if env.Unsets(name, k) {
				continue
			}
			set(k, v, secretSource(project, name), map[string]bool{name: true})
		}
	}
	if env.Spec.Runtime != "worker" && env.Spec.Port > 0 {
		set("PORT", strconv.Itoa(int(env.Spec.Port)), "kuso", map[string]bool{kusoOrigin: true})
	}
	for _, e := range env.Spec.EnvVars {
		skr := secretKeyRefOf(e)
		if skr == nil && len(e.ValueFrom) == 0 {
			if e.Name != "" {
				origins := map[string]bool{literalOrigin + e.Name: true}
				set(e.Name, expandEnvRefs(e.Value, vals, origins), "env", origins)
			}
			continue
		}
		if skr != nil {
			data, rerr := read(skr.name)
			if rerr != nil {
				return nil, nil, rerr
			}
			if v, ok := data[skr.key]; ok {
				set(e.Name, v, secretSource(project, skr.name), map[string]bool{skr.name: true})
				continue
			}
		}
		if len(e.ValueFrom) > 0 {
			delete(vals, e.Name)
			unresolved = append(unresolved, e.Name)
		}
	}
	return vals, unresolved, nil
}

// isProductionEnv goes by the group label: spec.kind is "production" on
// env-group clones too. An env with no label counts as production.
func isProductionEnv(env *kube.KusoEnvironment) bool {
	l := env.Labels[labelEnv]
	return l == "" || l == "production"
}

func secretSource(project, name string) string {
	switch {
	case name == instanceSharedSecretName || name == project+"-shared":
		return "shared"
	case strings.HasSuffix(name, "-conn") || strings.HasSuffix(name, "-readonly"):
		return "addon"
	}
	return "secret"
}

func (s *Service) resolvedAddons(ctx context.Context, project, ns string, env *kube.KusoEnvironment) ([]ResolvedAddon, error) {
	all, err := s.Kube.ListKusoAddonsByLabels(ctx, ns, map[string]string{labelProject: project})
	if err != nil {
		return nil, fmt.Errorf("list addons: %w", err)
	}
	envs, err := s.listEnvsForProject(ctx, project)
	if err != nil {
		return nil, fmt.Errorf("list envs: %w", err)
	}
	prod := map[string]bool{}
	for i := range envs {
		if isProductionEnv(&envs[i]) {
			addEnvAddonCRs(prod, &envs[i])
		}
	}
	mine := map[string]bool{}
	addEnvAddonCRs(mine, env)

	out := []ResolvedAddon{}
	instance := map[string]bool{}
	for i := range all {
		a := &all[i]
		if a.Spec.Project != "" && a.Spec.Project != project {
			continue
		}
		out = append(out, ResolvedAddon{
			Project:          project,
			Name:             strings.TrimPrefix(a.Name, project+"-"),
			Kind:             a.Spec.Kind,
			Host:             a.Name,
			Namespace:        ns,
			HA:               a.Spec.HA,
			InCluster:        a.Spec.External == nil && a.Spec.UseInstanceAddon == "",
			Mounted:          mine[a.Name],
			UsedByProduction: prod[a.Name],
		})
		if a.Spec.UseInstanceAddon != "" && mine[a.Name] {
			instance[a.Spec.UseInstanceAddon] = true
		}
	}
	for name := range instance {
		host := instanceAddonProject + "-" + name
		srv, gerr := s.Kube.GetKusoAddon(ctx, s.Namespace, host)
		if apierrors.IsNotFound(gerr) {
			continue // an external shared server
		}
		if gerr != nil {
			return nil, fmt.Errorf("get instance addon %s: %w", host, gerr)
		}
		out = append(out, ResolvedAddon{
			Project: instanceAddonProject, Name: name, Kind: srv.Spec.Kind,
			Host: host, Namespace: s.Namespace, HA: srv.Spec.HA, InCluster: true,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Host < out[j].Host })
	return out, nil
}

// addEnvAddonCRs adds the addon CR names whose Secrets env reads.
func addEnvAddonCRs(into map[string]bool, env *kube.KusoEnvironment) {
	add := func(secret string) {
		if cr, ok := addonOfSecret(secret); ok {
			into[cr] = true
		}
	}
	for _, n := range env.Spec.EnvFromSecrets {
		add(n)
	}
	for _, e := range env.Spec.EnvVars {
		if skr := secretKeyRefOf(e); skr != nil {
			add(skr.name)
		}
	}
}

// addonOfSecret is the CR name of the addon a Secret's name says it is of.
func addonOfSecret(secret string) (cr string, ok bool) {
	for _, suffix := range []string{"-conn", "-readonly", "-root", "-admin"} {
		if cr, ok := strings.CutSuffix(secret, suffix); ok {
			return cr, true
		}
	}
	return "", false
}

// expandEnvRefs expands dollar-paren references the way the kubelet does:
// an unknown name stays as written and a doubled dollar is one literal. It
// adds the origins of what it expands.
func expandEnvRefs(in string, vals map[string]ResolvedEnvVar, origins map[string]bool) string {
	var b strings.Builder
	for i := 0; i < len(in); i++ {
		if in[i] != '$' || i+1 == len(in) {
			b.WriteByte(in[i])
			continue
		}
		if in[i+1] == '$' {
			b.WriteByte('$')
			i++
			continue
		}
		if in[i+1] == '(' {
			if end := strings.IndexByte(in[i:], ')'); end > 0 {
				if v, ok := vals[in[i+2:i+end]]; ok {
					b.WriteString(v.Value)
					maps.Copy(origins, v.origins)
				} else {
					b.WriteString(in[i : i+end+1])
				}
				i += end
				continue
			}
		}
		b.WriteByte('$')
	}
	return b.String()
}
