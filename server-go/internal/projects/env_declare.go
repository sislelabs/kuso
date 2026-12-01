package projects

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"kuso/server/internal/kube"
)

// ValidEnvGroupName reports whether name may be an environment's name.
func ValidEnvGroupName(name string) bool { return envGroupNameRE.MatchString(name) }

// EnvSourceService is the short name of the service an env belongs to; for
// an env group's clone (web-staging), the service it was cloned from (web).
func EnvSourceService(project string, e *kube.KusoEnvironment) string {
	if src := e.Annotations[annEnvGroupSource]; src != "" {
		return kube.ServiceShort(project, src)
	}
	return kube.ServiceShort(project, e.Spec.Service)
}

// EnvGroupAddonPolicy is the addon policy an env group was created with,
// nil when e doesn't record it.
func EnvGroupAddonPolicy(e *kube.KusoEnvironment) map[string]AddonPolicy {
	raw := e.Annotations[envGroupAddonPolicyAnnotation]
	if raw == "" {
		return nil
	}
	var out map[string]AddonPolicy
	if json.Unmarshal([]byte(raw), &out) != nil {
		return nil
	}
	return out
}

// AddonCloneSource is the CR name of the addon that a, a copy made for env,
// was copied from; "" when it isn't a copy.
func AddonCloneSource(a *kube.KusoAddon, project, env string) string {
	conn := recordedCloneSource(a, project)
	if conn == "" {
		conn = cloneSourceConnName(a.Name+"-conn", env)
	}
	src := strings.TrimSuffix(conn, "-conn")
	if src == a.Name {
		return ""
	}
	return src
}

// EnvAddonOrigins maps the short names of env's addon copies to the short
// names of the addons they were copied from.
func (s *Service) EnvAddonOrigins(ctx context.Context, project, env string) (map[string]string, error) {
	ns, err := s.namespaceFor(ctx, project)
	if err != nil {
		return nil, err
	}
	list, err := s.Kube.ListKusoAddonsByLabels(ctx, ns, map[string]string{labelProject: project, labelEnv: env})
	if err != nil {
		return nil, fmt.Errorf("list addons: %w", err)
	}
	out := map[string]string{}
	for i := range list {
		if src := AddonCloneSource(&list[i], project, env); src != "" {
			out[kube.ServiceShort(project, list[i].Name)] = kube.ServiceShort(project, src)
		}
	}
	return out, nil
}

// SetEnvironmentBranch sets the branch env deploys for service.
func (s *Service) SetEnvironmentBranch(ctx context.Context, project, service, env, branch string) error {
	if branch == "" {
		return fmt.Errorf("%w: branch required", ErrInvalid)
	}
	ctx, rev := s.beginRevision(ctx)
	cur, err := s.ResolveDeployEnv(ctx, project, service, env)
	if err != nil {
		return err
	}
	if err := s.setEnvBranch(ctx, rev, cur.Namespace, project, cur.Name, branch); err != nil {
		return err
	}
	return s.setCloneServiceBranch(ctx, cur.Namespace, cur.Spec.Service, cur.Labels[labelEnv], branch)
}
