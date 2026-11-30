package projects

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/ingressip"
	"kuso/server/internal/kube"
	"kuso/server/internal/platformharden"
)

const maxAllowRanges = 50

// EnvIPAllowList is an environment's address allowlist on the wire.
type EnvIPAllowList struct {
	Enabled bool     `json:"enabled"`
	Ranges  []string `json:"ranges,omitempty"`
	// BehindProxy: clients reach the env through a proxy Traefik trusts, so
	// the address is the last X-Forwarded-For entry.
	BehindProxy bool `json:"behindProxy,omitempty"`
	// Applied: the env's Ingress carries the rule. False right after a
	// change, and for as long as the operator's chart predates it.
	Applied bool `json:"applied,omitempty"`
	// DirectReason and ProxyReason say why a mode can't be turned on here.
	DirectReason string `json:"directReason,omitempty"`
	ProxyReason  string `json:"proxyReason,omitempty"`
}

// SetEnvIPAllowListRequest replaces the list.
type SetEnvIPAllowListRequest struct {
	Ranges      []string `json:"ranges"`
	BehindProxy bool     `json:"behindProxy"`
}

func (s *Service) envIPAllowList(ctx context.Context, ns string, env *kube.KusoEnvironment) EnvIPAllowList {
	var out EnvIPAllowList
	if l := env.Spec.IPAllowList; l != nil && len(l.Ranges) > 0 {
		out = EnvIPAllowList{Enabled: true, Ranges: l.Ranges, BehindProxy: l.BehindProxy, Applied: s.ipAllowListApplied(ctx, ns, env.Name)}
	}
	rep, err := ingressip.Detect(ctx, s.Kube)
	if err != nil {
		slog.WarnContext(ctx, "ip allowlist: read traefik", "err", err)
		out.DirectReason = "kuso could not read Traefik's settings"
		out.ProxyReason = out.DirectReason
		return out
	}
	out.DirectReason, out.ProxyReason = rep.DirectReason, rep.ProxyReason
	return out
}

// ipAllowListApplied reports whether every Ingress of the env names the
// allowlist middleware.
func (s *Service) ipAllowListApplied(ctx context.Context, ns, envCR string) bool {
	ings, err := s.Kube.Clientset.NetworkingV1().Ingresses(ns).List(ctx, metav1.ListOptions{LabelSelector: "app.kubernetes.io/instance=" + envCR})
	if err != nil || len(ings.Items) == 0 {
		return false
	}
	for i := range ings.Items {
		if !strings.Contains(ings.Items[i].Annotations["traefik.ingress.kubernetes.io/router.middlewares"], "-allow@kubernetescrd") {
			return false
		}
	}
	return true
}

// SetEnvIPAllowList lets only the named addresses reach the env's public
// hosts. Refused where Traefik can't tell who the client is: the list would
// shut everyone out, or let anyone in.
func (s *Service) SetEnvIPAllowList(ctx context.Context, project, service, envName string, req SetEnvIPAllowListRequest) (*EnvIPAllowList, error) {
	ranges, err := ingressip.ParseRanges(req.Ranges, maxAllowRanges)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	ctx, rev := s.beginRevision(ctx)
	env, ns, err := s.accessEnv(ctx, project, service, envName)
	if err != nil {
		return nil, err
	}
	if env.Spec.Kind == "preview" {
		return nil, fmt.Errorf("%w: a preview environment's settings are rewritten on every push; protect previews with a password (kuso project previews protect)", ErrConflict)
	}
	if err := requireAccessEnv(env); err != nil {
		return nil, err
	}
	if err := s.requireMiddlewares(ctx, env, "an IP allowlist"); err != nil {
		return nil, err
	}
	rep, err := ingressip.Detect(ctx, s.Kube)
	if err != nil {
		return nil, fmt.Errorf("check client addresses: %w", err)
	}
	switch {
	case req.BehindProxy && !rep.Proxy:
		return nil, fmt.Errorf("%w: an IP allowlist behind a proxy can't be trusted on this instance: %s", ErrConflict, rep.ProxyReason)
	case !req.BehindProxy && !rep.Direct:
		return nil, fmt.Errorf("%w: an IP allowlist can't be trusted on this instance: %s", ErrConflict, rep.DirectReason)
	}
	marker, err := kube.NewIngressAuthMarker()
	if err != nil {
		return nil, err
	}
	mu := s.lockService(project, service)
	defer mu.Unlock()
	updated, err := s.updateOwnedEnvWithRetry(ctx, ns, project, env.Name, func(e *kube.KusoEnvironment) error {
		e.Spec.IPAllowList = &kube.KusoIPAllowList{Ranges: ranges, BehindProxy: req.BehindProxy}
		if e.Spec.BasicAuthMarker == "" {
			e.Spec.BasicAuthMarker = marker
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("update env: %w", err)
	}
	if updated.Spec.IPAllowList == nil {
		return nil, fmt.Errorf("%w: this cluster's KusoEnvironment CRD doesn't know IP allowlists yet; apply the release's crds.yaml", ErrConflict)
	}
	s.recordEnvAccessChange(ctx, rev, project, env, "IP allowlist set")
	out := s.envIPAllowList(ctx, ns, updated)
	return &out, nil
}

// ClearEnvIPAllowList opens the env to every address again.
func (s *Service) ClearEnvIPAllowList(ctx context.Context, project, service, envName string) error {
	mu := s.lockService(project, service)
	defer mu.Unlock()
	ctx, rev := s.beginRevision(ctx)
	env, ns, err := s.accessEnv(ctx, project, service, envName)
	if err != nil {
		return err
	}
	if env.Spec.IPAllowList == nil {
		return nil
	}
	if _, err := s.updateOwnedEnvWithRetry(ctx, ns, project, env.Name, func(e *kube.KusoEnvironment) error {
		e.Spec.IPAllowList = nil
		if e.Spec.BasicAuthSecret == "" {
			e.Spec.BasicAuthMarker = ""
		}
		return nil
	}); err != nil {
		return fmt.Errorf("update env: %w", err)
	}
	s.recordEnvAccessChange(ctx, rev, project, env, "IP allowlist removed")
	return nil
}

// requireMiddlewares refuses what only a Traefik Middleware can do, on an
// env or instance without them.
func (s *Service) requireMiddlewares(ctx context.Context, env *kube.KusoEnvironment, what string) error {
	if c := env.Spec.IngressClassName; c != "" && c != "traefik" {
		return fmt.Errorf("%w: %s needs the traefik ingress class, this environment uses %q", ErrConflict, what, c)
	}
	on, err := platformharden.IngressMiddlewaresOn(ctx, s.Kube)
	if err != nil {
		return fmt.Errorf("check ingress middlewares: %w", err)
	}
	if !on {
		return fmt.Errorf("%w: %s needs Traefik middlewares, which are off on this instance; apply deploy/operator.yaml from the release to turn them on", ErrConflict, what)
	}
	return nil
}
