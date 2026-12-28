package projects

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/builds"
	"kuso/server/internal/kube"
)

// RenameRefs lists what in the project held an address of the renamed
// service, by variable name. Values never appear in it.
type RenameRefs struct {
	Updated []RenameRef `json:"updated"`
	// Remaining still hold the old address: values kept in a Secret, which
	// a rename doesn't rewrite, and whatever calls the deploy hook's URL.
	Remaining []RenameRef `json:"remaining"`
}

// RenameRef is one object and its variables. Kind is "service",
// "environment", "cron", "secret" or "deploy hook".
type RenameRef struct {
	Kind string   `json:"kind"`
	Name string   `json:"name"`
	Vars []string `json:"vars"`
}

// renameHosts maps the addresses a rename retires to their successors.
type renameHosts struct {
	dotted map[string]string // full host names
	bare   map[string]string // Service names, as used inside the namespace
}

// movedHosts works out the renamed service's addresses: one Service per env,
// and the generated public host. References are stored resolved (varrefs.go),
// also for a sibling's env that doesn't exist yet, so every scope of the
// project counts, not only the envs the service has.
func (r *rename) movedHosts(ctx context.Context) (renameHosts, error) {
	envs, err := r.s.Kube.ListKusoEnvironmentsLive(ctx, r.ns, map[string]string{labelProject: r.project})
	if err != nil {
		return renameHosts{}, fmt.Errorf("list envs: %w", err)
	}
	h := renameHosts{dotted: map[string]string{}, bare: map[string]string{}}
	from, to := serviceCRName(r.project, r.oldN)+"-", serviceCRName(r.project, r.newN)+"-"
	oldHost, newHost := defaultHost(r.oldN, r.project, r.baseDomain), defaultHost(r.newN, r.project, r.baseDomain)
	h.bare[from+"production"] = to + "production"
	for i := range envs {
		e := &envs[i]
		if scope := e.Labels[labelEnv]; scope != "" {
			h.bare[from+scope] = to + scope
		}
		switch e.Labels[labelService] {
		case r.oldN:
			h.bare[e.Name] = r.newEnvName(e)
			if e.Spec.Host == oldHost {
				h.dotted[strings.ToLower(oldHost)] = newHost
			}
		case r.newN:
			// Copied by a rename that was cut off.
			h.bare[from+strings.TrimPrefix(e.Name, to)] = e.Name
			if e.Spec.Host == newHost {
				h.dotted[strings.ToLower(oldHost)] = newHost
			}
		}
	}
	for i := range envs {
		if svc := envs[i].Labels[labelService]; svc != r.oldN && svc != r.newN {
			delete(h.bare, envs[i].Name)
		}
	}
	for old, name := range h.bare {
		for _, suffix := range []string{"." + r.ns, "." + r.ns + ".svc", "." + r.ns + ".svc.cluster.local"} {
			h.dotted[old+suffix] = name + suffix
		}
	}
	return h, nil
}

// bareHostRE matches a value addressing a Service by its bare name, with a
// scheme or a port to tell it from a plain word.
var bareHostRE = regexp.MustCompile(`^((?:https?|wss?|grpc)://)?([a-z0-9-]+)(:[0-9]+)?(?:[/?#]|$)`)

func (h renameHosts) value(v string) (string, bool) {
	out, changed := rewriteProdHosts(v, h.dotted)
	m := bareHostRE.FindStringSubmatchIndex(out)
	if m == nil || (m[2] < 0 && m[6] < 0) {
		return out, changed
	}
	if to := h.bare[out[m[4]:m[5]]]; to != "" {
		return out[:m[4]] + to + out[m[5]:], true
	}
	return out, changed
}

// vars returns in with every address rewritten, and the names that changed.
func (h renameHosts) vars(in []kube.KusoEnvVar) ([]kube.KusoEnvVar, []string) {
	var names []string
	out := slices.Clone(in)
	for i := range out {
		if out[i].ValueFrom != nil {
			continue
		}
		if v, changed := h.value(out[i].Value); changed {
			out[i].Value = v
			names = append(names, out[i].Name)
		}
	}
	return out, names
}

// repointAddresses points the rest of the project at the renamed service's
// new addresses. Services go before their envs: a propagation in between
// stamps the envs from the service.
func (r *rename) repointAddresses(ctx context.Context) error {
	s := r.s
	r.refs = RenameRefs{Updated: []RenameRef{}, Remaining: []RenameRef{}}
	updated := func(kind, name string, vars []string) {
		if len(vars) > 0 {
			r.refs.Updated = append(r.refs.Updated, RenameRef{Kind: kind, Name: name, Vars: vars})
		}
	}
	var errs []error
	failed := func(kind, name string, vars []string, err error) {
		errs = append(errs, fmt.Errorf("%s %s still calls %s by its old address (%s): %w", kind, name, r.oldN, strings.Join(vars, ", "), err))
	}
	oldFQN := serviceCRName(r.project, r.oldN)

	svcs, err := s.Kube.ListKusoServicesLive(ctx, r.ns, map[string]string{labelProject: r.project})
	if err != nil {
		return fmt.Errorf("list services that call %s: %w", r.oldN, err)
	}
	rewriteService := func(svc *kube.KusoService) []string {
		var vars, preview []string
		svc.Spec.EnvVars, vars = r.hosts.vars(svc.Spec.EnvVars)
		if svc.Spec.Previews != nil {
			svc.Spec.Previews.PreviewEnvVars, preview = r.hosts.vars(svc.Spec.Previews.PreviewEnvVars)
		}
		return append(vars, preview...)
	}
	for i := range svcs {
		name := svcs[i].Name
		if name == oldFQN {
			continue
		}
		short := shortServiceName(r.project, name)
		vars := rewriteService(&svcs[i])
		if len(vars) == 0 {
			continue
		}
		if _, err := s.Kube.UpdateKusoServiceWithRetry(ctx, r.ns, name, func(c *kube.KusoService) error {
			vars = rewriteService(c)
			return nil
		}); err != nil {
			failed("service", short, vars, err)
			continue
		}
		updated("service", short, vars)
	}

	envs, err := s.Kube.ListKusoEnvironmentsLive(ctx, r.ns, map[string]string{labelProject: r.project})
	if err != nil {
		return errors.Join(append(errs, fmt.Errorf("list environments that call %s: %w", r.oldN, err))...)
	}
	consumers := map[string]bool{}
	for i := range envs {
		e := &envs[i]
		if e.Labels[labelService] == r.oldN {
			continue
		}
		_, vars := r.hosts.vars(e.Spec.EnvVars)
		if len(vars) == 0 {
			continue
		}
		if _, err := s.Kube.UpdateKusoEnvironmentWithRetry(ctx, r.ns, e.Name, func(c *kube.KusoEnvironment) error {
			c.Spec.EnvVars, vars = r.hosts.vars(c.Spec.EnvVars)
			return nil
		}); err != nil && !apierrors.IsNotFound(err) {
			failed("environment", strings.TrimPrefix(e.Name, r.project+"-"), vars, err)
			continue
		}
		consumers[e.Labels[labelService]] = true
		updated("environment", strings.TrimPrefix(e.Name, r.project+"-"), vars)
	}
	for short := range consumers {
		if err := s.refreshServiceCrons(ctx, r.ns, r.project, short); err != nil {
			errs = append(errs, err)
		}
	}
	crons, err := s.Kube.ListProjectCrons(ctx, r.ns, r.project)
	if err != nil {
		errs = append(errs, fmt.Errorf("list crons that call %s: %w", r.oldN, err))
	}
	for i := range crons {
		if _, hit := r.hosts.value(crons[i].Spec.URL); !hit {
			continue
		}
		short := strings.TrimPrefix(crons[i].Name, r.project+"-")
		if _, err := s.Kube.UpdateKusoCronWithRetry(ctx, r.ns, crons[i].Name, func(c *kube.KusoCron) error {
			c.Spec.URL, _ = r.hosts.value(c.Spec.URL)
			return nil
		}); err != nil {
			failed("cron", short, []string{"url"}, err)
			continue
		}
		updated("cron", short, []string{"url"})
	}
	if err := r.findSecretAddresses(ctx, svcs, envs); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// findSecretAddresses lists the variables kept in the project's own Secrets
// that hold an old address. They are user-typed, and some are shared with
// other consumers, so they are named, not rewritten.
func (r *rename) findSecretAddresses(ctx context.Context, svcs []kube.KusoService, envs []kube.KusoEnvironment) error {
	if r.s.Kube.Clientset == nil {
		return nil
	}
	names := []string{r.project + "-shared"}
	for i := range svcs {
		if short := shortServiceName(r.project, svcs[i].Name); short != r.oldN {
			names = append(names, kube.ServiceSecretName(r.project, short))
		}
	}
	for i := range envs {
		if svc := envs[i].Labels[labelService]; svc != r.oldN {
			for _, n := range envs[i].Spec.EnvFromSecrets {
				if isManagedServiceSecretName(n, r.project, svc) {
					names = append(names, n)
				}
			}
		}
	}
	slices.Sort(names)
	for _, name := range slices.Compact(names) {
		sec, err := r.s.Kube.Clientset.CoreV1().Secrets(r.ns).Get(ctx, name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			continue
		}
		if err != nil {
			return fmt.Errorf("look for the old address in secret %s: %w", name, err)
		}
		if owner := sec.Labels[labelProject]; owner != "" && owner != r.project {
			continue
		}
		var keys []string
		for k, v := range sec.Data {
			if _, hit := r.hosts.value(string(v)); hit {
				keys = append(keys, k)
			}
		}
		if len(keys) > 0 {
			slices.Sort(keys)
			r.refs.Remaining = append(r.refs.Remaining, RenameRef{Kind: "secret", Name: name, Vars: keys})
		}
	}
	return nil
}

// moveDeployHook gives the hook to the new name. Its URL has the service's
// name in it, so what calls it needs the new one.
func (r *rename) moveDeployHook(ctx context.Context) error {
	if r.s.Kube.Clientset == nil {
		return nil
	}
	secrets := r.s.Kube.Clientset.CoreV1().Secrets(r.ns)
	hook, err := secrets.Get(ctx, builds.DeployHookSecretName(r.project, r.oldN), metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read deploy hook: %w", err)
	}
	if hook.Labels[labelProject] != r.project || hook.Labels[labelService] != r.oldN {
		return nil
	}
	if err := r.copySecret(ctx, hook, builds.DeployHookSecretName(r.project, r.newN)); err != nil {
		return err
	}
	if err := secrets.Delete(ctx, hook.Name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &hook.UID}}); err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("delete deploy hook of %s: %w", r.oldN, err)
	}
	r.refs.Remaining = append(r.refs.Remaining, RenameRef{Kind: "deploy hook", Name: r.newN, Vars: []string{"URL"}})
	return nil
}
