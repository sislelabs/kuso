// Package config wraps the KusoConfig CR (CRD `Kuso`, plural `kusoes`)
// and the runpacks/podsizes seeded into the SQLite DB on first boot.
//
// Two surfaces:
//   - Settings: read/write the entire spec of the singleton Kuso CR
//     (admin /api/config endpoints).
//   - Feature flags: env-var-driven toggles the auth + UI surface reads
//     (localauth/github/oauth2 enabled, sleep, metrics, console, etc.).
//     Some flags also depend on the CR contents — those load on boot.
package config

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"kuso/server/internal/kube"
)

// Service holds the in-memory mirror of the Kuso CR plus boolean flags
// that change rarely. ReloadInterval=0 means manual-only reload (call
// Reload from a hook); >0 means the Run goroutine refreshes the cache
// on that cadence.
type Service struct {
	Kube      *kube.Client
	Namespace string

	mu       sync.RWMutex
	settings map[string]any // last successful read of Kuso.spec
	features Features
}

// Features tracks toggles whose value changes rarely. The auth/session
// surface reads these on every request, so they're kept in memory.
type Features struct {
	Sleep          bool
	Metrics        bool
	BuildPipeline  bool
	ConsoleEnabled bool
	AuditEnabled   bool
	AdminDisabled  bool
	GithubAuth     bool
	OAuth2Auth     bool
	// ShellDisabled refuses every route that runs a process in a pod.
	ShellDisabled bool
}

// New constructs a Service. namespace falls back to "kuso".
func New(k *kube.Client, namespace string) *Service {
	if namespace == "" {
		namespace = "kuso"
	}
	return &Service{Kube: k, Namespace: namespace, features: featuresFromEnv()}
}

// featuresFromEnv reads the env-driven boolean flags. The Kuso-CR-driven
// fields (sleep, banner, console.enabled, admin.disabled, shell.disabled) are folded in
// by Reload from the live CR.
//
// GithubAuth mirrors auth.NewGithubOAuth's fallback chain: when the
// dedicated GITHUB_CLIENT_* vars aren't set, fall back to the App's
// GITHUB_APP_CLIENT_{ID,SECRET} (every GitHub App carries OAuth client
// credentials too) + a callback URL synthesised from KUSO_DOMAIN. The
// /api/auth/methods endpoint reads from this so the login page only
// shows the GitHub button when the full chain resolves.
func featuresFromEnv() Features {
	githubID := firstNonEmpty(
		os.Getenv("GITHUB_CLIENT_ID"),
		os.Getenv("GITHUB_APP_CLIENT_ID"),
	)
	githubSecret := firstNonEmpty(
		os.Getenv("GITHUB_CLIENT_SECRET"),
		os.Getenv("GITHUB_APP_CLIENT_SECRET"),
	)
	githubCallback := os.Getenv("GITHUB_CLIENT_CALLBACKURL")
	if githubCallback == "" {
		if domain := os.Getenv("KUSO_DOMAIN"); domain != "" {
			githubCallback = "https://" + domain + "/api/auth/github/callback"
		}
	}
	return Features{
		BuildPipeline:  os.Getenv("KUSO_BUILD_REGISTRY") != "",
		ConsoleEnabled: os.Getenv("KUSO_CONSOLE_ENABLED") == "true",
		AuditEnabled:   os.Getenv("KUSO_AUDIT_ENABLED") != "false",
		AdminDisabled:  os.Getenv("KUSO_ADMIN_DISABLED") == "true",
		ShellDisabled:  os.Getenv("KUSO_SHELL_DISABLED") == "true",
		GithubAuth:     githubID != "" && githubSecret != "" && githubCallback != "",
		OAuth2Auth: os.Getenv("OAUTH2_CLIENT_AUTH_URL") != "" &&
			os.Getenv("OAUTH2_CLIENT_TOKEN_URL") != "" &&
			os.Getenv("OAUTH2_CLIENT_ID") != "" &&
			os.Getenv("OAUTH2_CLIENT_SECRET") != "" &&
			os.Getenv("OAUTH2_CLIENT_CALLBACKURL") != "",
	}
}

// fallbackBaseDomain is the last-ditch served-app domain used only
// when KUSO_DOMAIN is unset. It matches the historical hardcoded
// literal so behaviour is byte-identical on the original install; a
// correctly-installed cluster always has KUSO_DOMAIN set (install.sh
// requires --domain and the deploy manifest injects it) and never
// reaches this value.
const fallbackBaseDomain = "kuso.sislelabs.com"

// DefaultBaseDomain returns the instance's default served-app domain —
// the suffix used to build "<service>.<project>.<domain>" hosts for any
// project that hasn't set its own spec.baseDomain. Sourced from the
// KUSO_DOMAIN env var (set at install, injected into the server pod),
// so a cluster installed on apps.example.com serves apps there with no
// code changes. Falls back to the legacy literal only if unset.
func DefaultBaseDomain() string {
	return firstNonEmpty(os.Getenv("KUSO_DOMAIN"), fallbackBaseDomain)
}

// firstNonEmpty returns the first non-empty string from its args.
// Local copy (auth package has the same helper); kept private so the
// config package has no auth dependency.
func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

// Features returns a copy of the current flag set.
func (s *Service) Features() Features {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.features
}

// Settings returns a copy of the cached Kuso.spec map.
func (s *Service) Settings() map[string]any {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make(map[string]any, len(s.settings))
	for k, v := range s.settings {
		out[k] = v
	}
	return out
}

// Reload refreshes the cached Kuso CR + zeropod check. Safe to call
// concurrently — guarded by the same lock the readers take.
func (s *Service) Reload(ctx context.Context) error {
	if s.Kube == nil {
		return nil
	}
	spec := map[string]any{}
	kusoes, err := s.Kube.ListKusoes(ctx, s.Namespace)
	if err != nil {
		return fmt.Errorf("config: list kusoes: %w", err)
	}
	if len(kusoes) > 0 {
		spec = kusoes[0].Spec
	}

	sleep := false
	// zeropod-system namespace presence is the cheap heuristic the TS
	// server uses for "sleep mode is supported".
	if s.Kube.Clientset != nil {
		_, nsErr := s.Kube.Clientset.CoreV1().Namespaces().Get(ctx, "zeropod-system", metav1Get())
		sleep = nsErr == nil
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.settings = spec
	// CR-driven feature flags overlay the env-driven base, not the last
	// reload's: a setting removed from the CR stops applying.
	s.features = featuresFromEnv()
	s.features.Sleep = sleep
	if kusoMap, ok := spec["kuso"].(map[string]any); ok {
		if console, ok := kusoMap["console"].(map[string]any); ok {
			if v, ok := console["enabled"].(bool); ok {
				s.features.ConsoleEnabled = v
			}
		}
		if admin, ok := kusoMap["admin"].(map[string]any); ok {
			if v, ok := admin["disabled"].(bool); ok {
				s.features.AdminDisabled = v
			}
		}
		if shell, ok := kusoMap["shell"].(map[string]any); ok {
			if v, ok := shell["disabled"].(bool); ok {
				s.features.ShellDisabled = v
			}
		}
	}
	return nil
}

// Run reloads on Interval until ctx is cancelled. Best-effort — errors
// are surfaced via the logger but don't stop the loop.
func (s *Service) Run(ctx context.Context, interval time.Duration, onErr func(error)) {
	if interval <= 0 {
		interval = 60 * time.Second
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	if err := s.Reload(ctx); err != nil && onErr != nil {
		onErr(err)
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if err := s.Reload(ctx); err != nil && onErr != nil {
				onErr(err)
			}
		}
	}
}

// UpdateSettings replaces the Kuso CR's spec with the provided map and
// refreshes the cache. Refuses when admin is disabled.
func (s *Service) UpdateSettings(ctx context.Context, spec map[string]any) error {
	if s.Features().AdminDisabled {
		return ErrAdminDisabled
	}
	kusoes, err := s.Kube.ListKusoes(ctx, s.Namespace)
	if err != nil {
		return fmt.Errorf("list kusoes: %w", err)
	}
	var cr *kube.Kuso
	if len(kusoes) == 0 {
		created, err := s.createSettings(ctx, spec)
		if err == nil || !apierrors.IsAlreadyExists(err) {
			return err
		}
		// The cache hadn't caught up with a CR created moments ago.
		if cr, err = s.Kube.GetKuso(ctx, s.Namespace, created); err != nil {
			return fmt.Errorf("get kuso: %w", err)
		}
	} else {
		cr = &kusoes[0]
	}
	// Merge top-level keys instead of replacing the spec: a settings
	// form that sends only the keys it edits used to wipe the rest
	// (banner, registry, templates). A null value removes a key.
	merged := make(map[string]any, len(cr.Spec)+len(spec))
	for k, v := range cr.Spec {
		merged[k] = v
	}
	for k, v := range spec {
		if v == nil {
			delete(merged, k)
			continue
		}
		merged[k] = v
	}
	cr.Spec = merged
	if _, err := s.Kube.Dynamic.Resource(kube.GVRKuso).Namespace(s.Namespace).
		Update(ctx, toUnstructuredKuso(cr), metav1Update()); err != nil {
		if apierrors.IsNotFound(err) {
			return ErrNotFound
		}
		return fmt.Errorf("update kuso: %w", err)
	}
	return s.Reload(ctx)
}

// createSettings makes the singleton CR on installs that never created
// one, which would otherwise refuse every settings write.
func (s *Service) createSettings(ctx context.Context, spec map[string]any) (string, error) {
	clean := make(map[string]any, len(spec))
	for k, v := range spec {
		if v != nil {
			clean[k] = v
		}
	}
	cr := &kube.Kuso{
		ObjectMeta: objectMeta("kuso", s.Namespace),
		Spec:       clean,
	}
	if _, err := s.Kube.Dynamic.Resource(kube.GVRKuso).Namespace(s.Namespace).
		Create(ctx, toUnstructuredKuso(cr), metav1Create()); err != nil {
		return cr.Name, fmt.Errorf("create kuso: %w", err)
	}
	return cr.Name, s.Reload(ctx)
}

// Errors mirroring sibling packages.
var (
	ErrAdminDisabled = errors.New("config: admin disabled")
	ErrNotFound      = errors.New("config: not found")
)
