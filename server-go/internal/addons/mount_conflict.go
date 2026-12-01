package addons

import (
	"context"
	"fmt"
	"slices"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/kube"
)

// connKeys lists the variables each kind's conn Secret holds. It mirrors the
// kusoaddon chart (TestConnKeysMatchChart).
var connKeys = map[string][]string{
	"postgres": {"DATABASE_URL", "DIRECT_URL", "POOLER_HOST", "POOLER_PORT", "POOLER_URL", "POSTGRES_DB", "POSTGRES_HOST",
		"POSTGRES_PASSWORD", "POSTGRES_PORT", "POSTGRES_USER", "READONLY_DATABASE_URL"},
	"mysql":    {"DATABASE_URL", "MYSQL_DB", "MYSQL_HOST", "MYSQL_PASSWORD", "MYSQL_PORT", "MYSQL_URL", "MYSQL_USER"},
	"mongodb":  {"DATABASE_URL", "MONGODB_URI", "MONGO_DB", "MONGO_HOST", "MONGO_PASSWORD", "MONGO_PORT", "MONGO_URL", "MONGO_USER"},
	"redis":    {"REDIS_HOST", "REDIS_MASTER_NAME", "REDIS_PASSWORD", "REDIS_PORT", "REDIS_SENTINEL_HOST", "REDIS_SENTINEL_PORT", "REDIS_SENTINEL_URL", "REDIS_URL"},
	"valkey":   {"REDIS_HOST", "REDIS_PASSWORD", "REDIS_PORT", "REDIS_URL", "VALKEY_HOST", "VALKEY_PORT", "VALKEY_URL"},
	"rabbitmq": {"AMQP_URL", "RABBITMQ_HOST", "RABBITMQ_PASSWORD", "RABBITMQ_PORT", "RABBITMQ_URL", "RABBITMQ_USER"},
	"redpanda": {"KAFKA_BROKERS", "KAFKA_HOST", "KAFKA_PORT", "REDPANDA_ADMIN_URL", "REDPANDA_PROXY_URL", "REDPANDA_SCHEMA_REGISTRY_URL", "REDPANDA_URL"},
	"clickhouse": {"CLICKHOUSE_DATABASE", "CLICKHOUSE_HOST", "CLICKHOUSE_HTTP_PORT", "CLICKHOUSE_NATIVE_PORT", "CLICKHOUSE_NATIVE_URL",
		"CLICKHOUSE_PASSWORD", "CLICKHOUSE_URL", "CLICKHOUSE_USER"},
	"nats":        {"NATS_HOST", "NATS_MONITOR_URL", "NATS_PORT", "NATS_TOKEN", "NATS_URL"},
	"meilisearch": {"MEILI_HOST", "MEILI_MASTER_KEY", "MEILI_PORT", "MEILI_URL"},
	"mailpit": {"MAILPIT_UI_URL", "MAIL_ENCRYPTION", "MAIL_HOST", "MAIL_PASSWORD", "MAIL_PORT", "MAIL_USERNAME",
		"SMTP_FROM", "SMTP_HOST", "SMTP_PORT"},
	"s3": {"AWS_ACCESS_KEY_ID", "AWS_DEFAULT_REGION", "AWS_REGION", "AWS_SECRET_ACCESS_KEY",
		"S3_ACCESS_KEY_ID", "S3_BUCKET", "S3_ENDPOINT", "S3_REGION", "S3_SECRET_ACCESS_KEY"},
}

// KindsCollide reports whether addons of the two kinds publish a common key.
func KindsCollide(a, b string) bool {
	return slices.ContainsFunc(connKeys[a], func(k string) bool { return slices.Contains(connKeys[b], k) })
}

// GuardAutoMounts drops from next each addon conn the env doesn't mount yet
// (prev) whose keys an addon it mounts already publishes: envFrom is
// last-source-wins, so mounting it unasked would repoint the running pods.
// It is for envs without a subscription list. Of several new conns that
// collide with each other the oldest addon's is kept. An env's own clone
// stands where its source would, so it is never dropped here.
func GuardAutoMounts(prev, next []string, all []kube.KusoAddon) []string {
	byConn := make(map[string]*kube.KusoAddon, len(all))
	for i := range all {
		byConn[connSecretName(all[i].Name)] = &all[i]
	}
	var held, fresh []*kube.KusoAddon
	for _, n := range next {
		switch a := byConn[n]; {
		case a == nil:
		case slices.Contains(prev, n) || a.Labels[kube.LabelEnv] != "":
			held = append(held, a)
		default:
			fresh = append(fresh, a)
		}
	}
	slices.SortStableFunc(fresh, olderAddon)
	drop := map[string]bool{}
	for _, a := range fresh {
		if slices.ContainsFunc(held, func(h *kube.KusoAddon) bool { return KindsCollide(a.Spec.Kind, h.Spec.Kind) }) {
			drop[connSecretName(a.Name)] = true
			continue
		}
		held = append(held, a)
	}
	return slices.DeleteFunc(slices.Clone(next), func(n string) bool { return drop[n] })
}

func olderAddon(a, b *kube.KusoAddon) int {
	if c := a.CreationTimestamp.Compare(b.CreationTimestamp.Time); c != 0 {
		return c
	}
	return strings.Compare(a.Name, b.Name)
}

// mountConflict says what already provides the keys a new addon of this kind
// publishes, "" when nothing does: another addon services mount unasked, or
// any Secret mounted by an env without a subscription list. A failed check
// counts as a conflict.
func (s *Service) mountConflict(ctx context.Context, ns, project, conn, kind string) string {
	why, err := s.findMountConflict(ctx, ns, project, conn, kind)
	if err != nil {
		return "could not check which variables its services already have: " + err.Error()
	}
	return why
}

func (s *Service) findMountConflict(ctx context.Context, ns, project, conn, kind string) (string, error) {
	keys, err := s.secretKeySet(ctx, ns, conn)
	if err != nil {
		return "", err
	}
	for _, k := range connKeys[kind] {
		keys[k] = true
	}
	shared := func(other map[string]bool) string {
		var hit []string
		for k := range keys {
			if other[k] {
				hit = append(hit, k)
			}
		}
		slices.Sort(hit)
		if len(hit) > 3 {
			hit = append(hit[:3], "...")
		}
		return strings.Join(hit, ", ")
	}

	all, err := s.listLive(ctx, project)
	if err != nil {
		return "", err
	}
	read := map[string]bool{conn: true}
	for i := range all {
		a := &all[i]
		other := connSecretName(a.Name)
		if other == conn || a.Labels[kube.LabelEnv] != "" || !a.AutoMounts() {
			continue
		}
		read[other] = true
		have := map[string]bool{}
		// The chart of one kuso runs writes these and no others.
		if connKeys[a.Spec.Kind] == nil || isExternal(a) || a.Spec.UseInstanceAddon != "" {
			if have, err = s.secretKeySet(ctx, ns, other); err != nil {
				return "", err
			}
		}
		for _, k := range connKeys[a.Spec.Kind] {
			have[k] = true
		}
		if hit := shared(have); hit != "" {
			return fmt.Sprintf("addon %s already provides %s", ShortName(project, a.Name), hit), nil
		}
	}

	envs, err := s.Kube.ListKusoEnvironmentsLive(ctx, ns, map[string]string{kube.LabelProject: project})
	if err != nil {
		return "", fmt.Errorf("list envs: %w", err)
	}
	svcSubs := s.serviceSubscriptions(ctx, ns, project)
	for i := range envs {
		e := &envs[i]
		if IsPreviewEnv(e) || effectiveSubscription(e.Spec.SubscribedAddons, svcSubs[e.Spec.Service], project) != nil {
			continue
		}
		for _, name := range e.Spec.EnvFromSecrets {
			if read[name] {
				continue
			}
			read[name] = true
			have, err := s.secretKeySet(ctx, ns, name)
			if err != nil {
				return "", err
			}
			if hit := shared(have); hit != "" {
				return fmt.Sprintf("%s already gets %s from %s", e.Name, hit, name), nil
			}
		}
	}
	return "", nil
}

func (s *Service) secretKeySet(ctx context.Context, ns, name string) (map[string]bool, error) {
	out := map[string]bool{}
	if s.Kube.Clientset == nil {
		return out, nil
	}
	sec, err := s.Kube.Clientset.CoreV1().Secrets(ns).Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return out, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read secret %s: %w", name, err)
	}
	for k := range sec.Data {
		out[k] = true
	}
	return out, nil
}

// holdIfRaced stops a new addon from being mounted unasked when an older one
// with the same keys was created next to it, so neither Add saw the other.
func (s *Service) holdIfRaced(ctx context.Context, ns, project string, created *kube.KusoAddon) (*kube.KusoAddon, error) {
	all, err := s.listLive(ctx, project)
	if err != nil {
		return created, err
	}
	for i := range all {
		a := &all[i]
		if a.Name == created.Name || a.Labels[kube.LabelEnv] != "" || !a.AutoMounts() ||
			olderAddon(a, created) > 0 || !KindsCollide(a.Spec.Kind, created.Spec.Kind) {
			continue
		}
		held, err := s.Kube.UpdateKusoAddonWithRetry(ctx, ns, created.Name, func(live *kube.KusoAddon) error {
			holdMount(live, fmt.Sprintf("addon %s already provides the same variables", ShortName(project, a.Name)))
			return nil
		})
		if err != nil {
			return created, err
		}
		return held, nil
	}
	return created, nil
}

func holdMount(a *kube.KusoAddon, why string) {
	ann := make(map[string]string, len(a.Annotations)+1)
	for k, v := range a.Annotations {
		ann[k] = v
	}
	ann[kube.AnnotationMountOnRequest] = why
	a.Annotations = ann
}

// cloneForOwnEnvs gives every named env made to have its own addons a copy of
// a new project addon that its services would otherwise mount from
// production.
func (s *Service) cloneForOwnEnvs(ctx context.Context, ns, project string, a *kube.KusoAddon) error {
	if s.CloneForEnv == nil || !a.AutoMounts() || isExternal(a) || !slices.Contains(EnvCloneKinds, a.Spec.Kind) {
		return nil
	}
	envs, err := s.Kube.ListKusoEnvironmentsLive(ctx, ns, map[string]string{kube.LabelProject: project})
	if err != nil {
		return fmt.Errorf("list envs: %w", err)
	}
	svcSubs := s.serviceSubscriptions(ctx, ns, project)
	done := map[string]bool{}
	for i := range envs {
		e := &envs[i]
		scope := e.Labels[kube.LabelEnv]
		if scope == "" || scope == "production" || done[scope] || IsPreviewEnv(e) || !OwnsAddons(e.Annotations) ||
			slices.Contains(ExcludedAddonConns(e.Annotations), connSecretName(a.Name)) ||
			effectiveSubscription(e.Spec.SubscribedAddons, svcSubs[e.Spec.Service], project) != nil {
			continue
		}
		done[scope] = true
		if err := s.CloneForEnv(ctx, project, scope, []string{a.Spec.Kind}); err != nil {
			return fmt.Errorf("copy for environment %s: %w", scope, err)
		}
	}
	return nil
}

// NamedEnvsMounting names the non-production envs that mount the addon's own
// conn, so share its data with production.
func (s *Service) NamedEnvsMounting(ctx context.Context, project string, a *kube.KusoAddon) ([]string, error) {
	if a.Labels[kube.LabelEnv] != "" {
		return nil, nil
	}
	envs, err := s.Kube.ListKusoEnvironmentsLive(ctx, s.nsFor(ctx, project), map[string]string{kube.LabelProject: project})
	if err != nil {
		return nil, fmt.Errorf("list envs: %w", err)
	}
	var out []string
	for i := range envs {
		e := &envs[i]
		scope := e.Labels[kube.LabelEnv]
		if scope == "" || scope == "production" || IsPreviewEnv(e) || !slices.Contains(e.Spec.EnvFromSecrets, connSecretName(a.Name)) {
			continue
		}
		out = append(out, strings.TrimPrefix(e.Name, project+"-"))
	}
	return out, nil
}
