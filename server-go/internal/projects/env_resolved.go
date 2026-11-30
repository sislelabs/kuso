package projects

import (
	"context"
	"errors"
	"fmt"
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
	Unresolved []string        `json:"unresolved"`
	Addons     []ResolvedAddon `json:"addons"`
}

// ResolvedEnvVar: Source is "env", "secret", "addon", "shared" or "kuso".
// Exec marks a name that loads or chooses code (IsExecEnvName), which a
// client should not apply to a local process unasked.
type ResolvedEnvVar struct {
	Name   string `json:"name"`
	Value  string `json:"value"`
	Source string `json:"source"`
	Exec   bool   `json:"exec,omitempty"`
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
}

// instanceAddonProject owns the instance-shared servers; the same name as
// instancepg's instanceProject.
const instanceAddonProject = "kuso-instance"

// ResolveEnv returns the plaintext environment of one env. CALLERS MUST
// gate this on secrets:read.
func (s *Service) ResolveEnv(ctx context.Context, project, service, envName string) (*ResolvedEnv, error) {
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

	vals, unresolved, err := s.podEnvValues(ctx, project, ns, env)
	if err != nil {
		return nil, err
	}
	out.Unresolved = append(out.Unresolved, unresolved...)
	for _, v := range vals {
		out.Vars = append(out.Vars, v)
	}
	sort.Slice(out.Vars, func(i, j int) bool { return out.Vars[i].Name < out.Vars[j].Name })
	sort.Strings(out.Unresolved)

	if out.Addons, err = s.resolvedAddons(ctx, project, ns, env); err != nil {
		return nil, err
	}
	return out, nil
}

// podEnvValues is what env's app container gets, by name, and the names
// whose Secret or key is missing.
func (s *Service) podEnvValues(ctx context.Context, project, ns string, env *kube.KusoEnvironment) (map[string]ResolvedEnvVar, []string, error) {
	secrets := map[string]map[string]string{}
	read := func(name string) (map[string]string, error) {
		if d, ok := secrets[name]; ok {
			return d, nil
		}
		sec, gerr := s.Kube.Clientset.CoreV1().Secrets(ns).Get(ctx, name, metav1.GetOptions{})
		if gerr != nil && !apierrors.IsNotFound(gerr) {
			return nil, fmt.Errorf("read secret %s: %w", name, gerr)
		}
		d := map[string]string{}
		if gerr == nil {
			for k, v := range sec.Data {
				if !hiddenSharedKey(name, k) {
					d[k] = string(v)
				}
			}
		}
		secrets[name] = d
		return d, nil
	}

	var unresolved []string
	// Same order as the kubelet: envFrom (a later Secret wins), then env
	// (wins over envFrom), expanding references to what came before.
	vals := map[string]ResolvedEnvVar{}
	set := func(name, value, source string) {
		vals[name] = ResolvedEnvVar{Name: name, Value: value, Source: source, Exec: IsExecEnvName(name)}
	}
	for _, name := range env.Spec.EnvFromSecrets {
		data, rerr := read(name)
		if rerr != nil {
			return nil, nil, rerr
		}
		for k, v := range data {
			set(k, v, secretSource(project, name))
		}
	}
	if env.Spec.Runtime != "worker" && env.Spec.Port > 0 {
		set("PORT", strconv.Itoa(int(env.Spec.Port)), "kuso")
	}
	for _, e := range env.Spec.EnvVars {
		skr := secretKeyRefOf(e)
		if skr == nil && len(e.ValueFrom) == 0 {
			if e.Name != "" {
				set(e.Name, expandEnvRefs(e.Value, vals), "env")
			}
			continue
		}
		if skr != nil {
			data, rerr := read(skr.name)
			if rerr != nil {
				return nil, nil, rerr
			}
			if v, ok := data[skr.key]; ok {
				set(e.Name, v, secretSource(project, skr.name))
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
		for _, suffix := range []string{"-conn", "-readonly"} {
			if cr, ok := strings.CutSuffix(secret, suffix); ok {
				into[cr] = true
			}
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

// expandEnvRefs expands dollar-paren references the way the kubelet does:
// an unknown name stays as written and a doubled dollar is one literal.
func expandEnvRefs(in string, vals map[string]ResolvedEnvVar) string {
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
