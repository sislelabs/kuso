package projects

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/kube"
)

// attachServiceSecretToEnvs adds the managed <project>-<service>-secrets
// Secret to spec.envFromSecrets on every NON-preview env of the service
// that doesn't already mount it. Previews are excluded on purpose — the
// same fresh-slate rule secrets.attachToAllEnvs applies.
//
// This is the missing half of the unified env write (the koreni bug):
// upsertManagedSecretKey stored values in the Secret while assuming the
// mount already existed on the env CRs — but nothing ever created it, so
// pods silently ran without the vars. Idempotent; call on every secret
// write.
func (s *Service) attachServiceSecretToEnvs(ctx context.Context, ns, project, service string) error {
	secretName := kube.ServiceSecretName(project, service)
	envs, err := s.Kube.ListKusoEnvironmentsByLabels(ctx, ns, map[string]string{
		labelProject: project,
		labelService: service,
	})
	if err != nil {
		return fmt.Errorf("list envs for secret attach: %w", err)
	}
	for i := range envs {
		env := &envs[i]
		if !kube.EnvMountsManagedSecret(project, env, secretName) {
			continue
		}
		if hasEnvFromSecret(env.Spec.EnvFromSecrets, secretName) {
			continue
		}
		// RMW, not a merge patch of the full array: a concurrent writer
		// (addon provision appending a clone-conn, AddEnvironment) that
		// lands between our List and the write must not get its entry
		// clobbered by our stale snapshot. Mutating the LIVE object and
		// letting updateWithRetry re-read on conflict keeps both edits.
		if _, uerr := s.Kube.UpdateKusoEnvironmentWithRetry(ctx, ns, env.Name, func(live *kube.KusoEnvironment) error {
			if !hasEnvFromSecret(live.Spec.EnvFromSecrets, secretName) {
				live.Spec.EnvFromSecrets = append(live.Spec.EnvFromSecrets, secretName)
				if only := envOnlyConns(live, envs); len(only) > 0 {
					live.Spec.EnvFromSecrets = kube.ServiceSecretWins(live.Spec.EnvFromSecrets, live.Labels[kube.LabelEnv], secretName, only)
				}
				live.Spec.EnvFromSecrets = kube.CloneConnsLast(live.Spec.EnvFromSecrets, live.Labels[kube.LabelEnv], secretName)
			}
			return nil
		}); uerr != nil {
			return fmt.Errorf("attach %s to env %s: %w", secretName, env.Name, uerr)
		}
	}
	// The managed secret is mounted whole, so crons need the mount too;
	// a cron refresh failure must not fail the secret write itself.
	if err := s.refreshServiceCrons(ctx, ns, project, service); err != nil {
		slog.WarnContext(ctx, "secret attach: refresh service crons failed",
			"project", project, "service", service, "err", err)
	}
	return nil
}

// raiseServiceSecret makes the service's value of name win in the envs where a
// Secret mounted after it (an addon subscribed later) publishes name too. An
// env's own clone still wins, and so do an addon only it subscribes to and a
// read-only key: the value set for the service can be production's.
func (s *Service) raiseServiceSecret(ctx context.Context, ns, project, service, name string) error {
	secretName := kube.ServiceSecretName(project, service)
	envs, err := s.Kube.ListKusoEnvironmentsLive(ctx, ns, map[string]string{labelProject: project, labelService: service})
	if err != nil {
		return fmt.Errorf("list envs for the order of their secrets: %w", err)
	}
	for j := range envs {
		env := &envs[j]
		mounts, scope := env.Spec.EnvFromSecrets, env.Labels[labelEnv]
		i := slices.Index(mounts, secretName)
		inOrder := slices.Equal(mounts, kube.CloneConnsLast(mounts, scope, secretName))
		if i < 0 || i == len(mounts)-1 && inOrder {
			continue
		}
		winners, err := s.envFromWinners(ctx, ns, env)
		if err != nil {
			return fmt.Errorf("read what %s mounts: %w", env.Name, err)
		}
		from := winners[name]
		keep := from == "" || strings.HasSuffix(from, "-secrets") || strings.HasSuffix(from, "-readonly") ||
			kube.IsEnvScopedConn(from, scope) || envOnlyConns(env, envs)[from]
		if keep && inOrder {
			continue
		}
		if _, err := s.Kube.UpdateKusoEnvironmentWithRetry(ctx, ns, env.Name, func(live *kube.KusoEnvironment) error {
			if keep {
				live.Spec.EnvFromSecrets = kube.CloneConnsLast(live.Spec.EnvFromSecrets, scope, secretName)
			} else {
				live.Spec.EnvFromSecrets = kube.ServiceSecretWins(live.Spec.EnvFromSecrets, scope, secretName, envOnlyConns(live, envs))
			}
			return nil
		}); err != nil {
			return fmt.Errorf("mount %s after %s in env %s: %w", secretName, from, env.Name, err)
		}
	}
	return nil
}

// envOnlyConns are the addon conns env mounts by a subscription of its own
// that production, among envs, doesn't have.
func envOnlyConns(env *kube.KusoEnvironment, envs []kube.KusoEnvironment) map[string]bool {
	if isProductionEnv(env) || !env.Spec.Overrides.HasField(OverrideSubscriptions) {
		return nil
	}
	out := map[string]bool{}
	for _, n := range env.Spec.EnvFromSecrets {
		if strings.HasSuffix(n, "-conn") {
			out[n] = true
		}
	}
	for i := range envs {
		if isProductionEnv(&envs[i]) {
			for _, n := range envs[i].Spec.EnvFromSecrets {
				delete(out, n)
			}
		}
	}
	return out
}

// envServesServiceSecret reports whether env gets the managed service Secret:
// it already mounts it, or it is a non-preview env attachServiceSecretToEnvs
// mounts it on. Only on such an env can an env-CR literal "shadow" the
// Secret; on a preview the literal is the env's only copy of the value.
func envServesServiceSecret(project string, env *kube.KusoEnvironment, secretName string) bool {
	return hasEnvFromSecret(env.Spec.EnvFromSecrets, secretName) || kube.EnvMountsManagedSecret(project, env, secretName)
}

func hasEnvFromSecret(list []string, name string) bool {
	for _, s := range list {
		if s == name {
			return true
		}
	}
	return false
}

// HealManagedSecretMounts is the boot-time sweep for services that hit
// the pre-fix window: their managed <service>-secrets Secret exists (the
// unified write created it) but no env CR mounts it, so every literal
// env var is silently absent from the pods. For each project/service
// whose managed Secret exists, re-run the idempotent attach. Best-effort:
// failures are logged and don't block boot.
func (s *Service) HealManagedSecretMounts(ctx context.Context, logger *slog.Logger) {
	if s.Kube == nil || s.Kube.Clientset == nil {
		return
	}
	projects, err := s.Kube.ListKusoProjects(ctx, s.Namespace)
	if err != nil {
		if logger != nil {
			logger.Warn("managed-secret heal: list projects failed", "err", err)
		}
		return
	}
	healed := 0
	for i := range projects {
		project := projects[i].Name
		ns, nerr := s.namespaceFor(ctx, project)
		if nerr != nil {
			if logger != nil {
				logger.Warn("managed-secret heal: resolve namespace failed — project skipped unhealed",
					"project", project, "err", nerr)
			}
			continue
		}
		services, serr := s.ListServices(ctx, project)
		if serr != nil {
			if logger != nil {
				logger.Warn("managed-secret heal: list services failed", "project", project, "err", serr)
			}
			continue
		}
		for j := range services {
			svcShort := services[j].Labels[labelService]
			if svcShort == "" {
				continue
			}
			secretName := kube.ServiceSecretName(project, svcShort)
			if _, gerr := s.Kube.Clientset.CoreV1().Secrets(ns).
				Get(ctx, secretName, metav1.GetOptions{}); gerr != nil {
				if !apierrors.IsNotFound(gerr) && logger != nil {
					logger.Warn("managed-secret heal: read secret failed",
						"project", project, "service", svcShort, "err", gerr)
				}
				continue // no managed Secret → nothing to mount
			}
			if aerr := s.attachServiceSecretToEnvs(ctx, ns, project, svcShort); aerr != nil {
				if logger != nil {
					logger.Warn("managed-secret heal: attach failed",
						"project", project, "service", svcShort, "err", aerr)
				}
				continue
			}
			// Second half of the heal: a literal on an env CR SHADOWS the
			// managed Secret (inline `env` beats `envFrom`), so a key
			// present in both served its stale CR value while `env list`
			// reported the new one. Writes clear this going forward; this
			// sweep fixes services already desynced.
			if n, cerr := s.clearShadowedEnvLiterals(ctx, ns, project, svcShort, secretName); cerr != nil {
				if logger != nil {
					logger.Warn("managed-secret heal: clear shadowed literals failed",
						"project", project, "service", svcShort, "err", cerr)
				}
			} else if n > 0 && logger != nil {
				logger.Info("managed-secret heal: cleared shadowing env literals",
					"project", project, "service", svcShort, "keys", n)
			}
			healed++
		}
	}
	if logger != nil && healed > 0 {
		logger.Info("managed-secret heal: swept services with managed secrets", "services", healed)
	}
}

// clearShadowedEnvLiterals removes env-CR literals whose name also exists as
// a key in the service's managed Secret. Such a literal wins over the
// envFrom mount, so the pod serves the OLD value while the API reports the
// new one — the desync that made a GitHub OAuth secret rotation silently
// no-op. Only plain literals are cleared: a valueFrom entry is an explicit
// wiring the user chose, not an accident of a superseded write.
// Returns how many keys were cleared.
func (s *Service) clearShadowedEnvLiterals(ctx context.Context, ns, project, service, secretName string) (int, error) {
	sec, err := s.Kube.Clientset.CoreV1().Secrets(ns).Get(ctx, secretName, metav1.GetOptions{})
	if err != nil || len(sec.Data) == 0 {
		return 0, nil
	}
	envs, err := s.Kube.ListKusoEnvironmentsByLabels(ctx, ns, map[string]string{
		labelProject: project,
		labelService: service,
	})
	if err != nil {
		return 0, err
	}
	cleared := 0
	for i := range envs {
		if !envServesServiceSecret(project, &envs[i], secretName) {
			continue
		}
		var shadowed []string
		for _, ev := range envs[i].Spec.EnvVars {
			if ev.ValueFrom != nil || slices.Contains(envs[i].Spec.EnvOverrides, ev.Name) {
				continue // explicit wiring or a deliberate per-env pin
			}
			if _, inSecret := sec.Data[ev.Name]; inSecret {
				shadowed = append(shadowed, ev.Name)
			}
		}
		if len(shadowed) == 0 {
			continue
		}
		drop := make(map[string]bool, len(shadowed))
		for _, n := range shadowed {
			drop[n] = true
		}
		if _, uerr := s.updateOwnedEnvWithRetry(ctx, ns, project, envs[i].Name, func(env *kube.KusoEnvironment) error {
			out := env.Spec.EnvVars[:0]
			for _, ev := range env.Spec.EnvVars {
				if ev.ValueFrom != nil || !drop[ev.Name] {
					out = append(out, ev)
				}
			}
			env.Spec.EnvVars = out
			return nil
		}); uerr != nil {
			return cleared, fmt.Errorf("clear shadowed literals on env %s: %w", envs[i].Name, uerr)
		}
		cleared += len(shadowed)
	}
	return cleared, nil
}
