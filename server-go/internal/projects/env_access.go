package projects

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/crypto/bcrypt"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/kube"
	"kuso/server/internal/platformharden"
)

// Environment access: an ingress password and maintenance mode. Both live
// on the env CR only, so one env can be private or down while the
// service's others aren't, and no propagation writes them.

const (
	// DefaultAccessUsername is used when the caller names none.
	DefaultAccessUsername = "visitor"
	minAccessPassword     = 8
	// bcrypt ignores anything past 72 bytes.
	maxAccessPassword = 72
	// Traefik checks the hash on every request, so the cost is CPU spent
	// in the shared ingress per page asset. 5 is htpasswd -B's default.
	accessBcryptCost = 5

	maxMaintenanceMessage    = 280
	maxMaintenanceRetryAfter = 86400

	labelSecretRole   = "kuso.sislelabs.com/secret-role"
	ingressAuthRole   = "ingress-auth"
	ingressAuthKey    = "users"
	ingressAuthHelper = "kuso environment protect"
)

var accessUsernameRE = regexp.MustCompile(`^[A-Za-z0-9._@-]{1,64}$`)

// EnvAccess is the readable access state of one environment. It never
// carries a password or hash.
type EnvAccess struct {
	Password    EnvPassword    `json:"password"`
	Maintenance EnvMaintenance `json:"maintenance"`
}

// EnvPassword: Source is "environment" (set here) or "project" (a preview
// behind previews.basicAuthSecret, or a Secret set by hand).
type EnvPassword struct {
	Enabled  bool   `json:"enabled"`
	Username string `json:"username,omitempty"`
	Source   string `json:"source,omitempty"`
}

// EnvMaintenance is the maintenance setting on the wire.
type EnvMaintenance struct {
	Enabled           bool   `json:"enabled"`
	Message           string `json:"message,omitempty"`
	RetryAfterSeconds int    `json:"retryAfterSeconds,omitempty"`
}

// SetEnvPasswordRequest: an empty Password asks for a generated one.
type SetEnvPasswordRequest struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

// SetEnvPasswordResult carries Password only when it was generated.
type SetEnvPasswordResult struct {
	Username  string `json:"username"`
	Password  string `json:"password,omitempty"`
	Generated bool   `json:"generated"`
}

// accessEnv resolves the env (service, envName) addresses, env-group clones
// included ("web --env staging" reaches web-staging), and checks it belongs
// to the project.
func (s *Service) accessEnv(ctx context.Context, project, service, envName string) (*kube.KusoEnvironment, string, error) {
	ns, err := s.namespaceFor(ctx, project)
	if err != nil {
		return nil, "", err
	}
	env, err := s.Kube.ResolveServiceEnv(ctx, ns, project, service, envName)
	if errors.Is(err, kube.ErrEnvNotFound) {
		return nil, "", fmt.Errorf("%w: environment %q of service %s/%s", ErrNotFound, envName, project, service)
	}
	if err != nil {
		return nil, "", fmt.Errorf("resolve env: %w", err)
	}
	return env, ns, nil
}

// requireAccessEnv refuses envs the feature can't apply to. A preview's
// spec is rewritten from the project on every push, so it would lose both
// settings.
func requireAccessEnv(env *kube.KusoEnvironment) error {
	switch {
	case env.Spec.Kind == "preview":
		return fmt.Errorf("%w: preview environments take their password from the project (previews.basicAuthSecret) and have no maintenance mode", ErrConflict)
	case env.Spec.Runtime == "worker":
		return fmt.Errorf("%w: a worker has no public endpoint", ErrInvalid)
	case env.Spec.Internal:
		return fmt.Errorf("%w: an internal-only service has no public endpoint", ErrInvalid)
	}
	return nil
}

// GetEnvAccess reads an env's password and maintenance state.
func (s *Service) GetEnvAccess(ctx context.Context, project, service, envName string) (*EnvAccess, error) {
	env, ns, err := s.accessEnv(ctx, project, service, envName)
	if err != nil {
		return nil, err
	}
	out := &EnvAccess{Maintenance: maintenanceOf(env)}
	if env.Spec.BasicAuthSecret == "" {
		return out, nil
	}
	out.Password = EnvPassword{Enabled: true, Source: "project"}
	if env.Spec.BasicAuthSecret != kube.IngressAuthSecretName(env.Name) {
		return out, nil
	}
	out.Password.Source = "environment"
	sec, err := s.Kube.Clientset.CoreV1().Secrets(ns).Get(ctx, env.Spec.BasicAuthSecret, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return out, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read password secret: %w", err)
	}
	if sec.Labels[labelSecretRole] == ingressAuthRole {
		out.Password.Username, _, _ = strings.Cut(string(sec.Data[ingressAuthKey]), ":")
	}
	return out, nil
}

// SetEnvPassword puts an htpasswd-protected Traefik middleware in front of
// one env. Only the bcrypt hash is stored.
func (s *Service) SetEnvPassword(ctx context.Context, project, service, envName string, req SetEnvPasswordRequest) (*SetEnvPasswordResult, error) {
	username := strings.TrimSpace(req.Username)
	if username == "" {
		username = DefaultAccessUsername
	}
	if !accessUsernameRE.MatchString(username) {
		return nil, fmt.Errorf("%w: username must be 1-64 letters, digits or . _ @ -", ErrInvalid)
	}
	out := &SetEnvPasswordResult{Username: username}
	password := req.Password
	if password == "" {
		p, err := randomHex(16)
		if err != nil {
			return nil, err
		}
		password = p
		out.Password, out.Generated = p, true
	}
	if err := validateAccessPassword(password); err != nil {
		return nil, err
	}
	ctx, rev := s.beginRevision(ctx)
	env, ns, err := s.accessEnv(ctx, project, service, envName)
	if err != nil {
		return nil, err
	}
	if err := requireAccessEnv(env); err != nil {
		return nil, err
	}
	if c := env.Spec.IngressClassName; c != "" && c != "traefik" {
		return nil, fmt.Errorf("%w: password protection needs the traefik ingress class, this environment uses %q", ErrConflict, c)
	}
	on, err := platformharden.IngressMiddlewaresOn(ctx, s.Kube)
	if err != nil {
		return nil, fmt.Errorf("check ingress middlewares: %w", err)
	}
	if !on {
		return nil, fmt.Errorf("%w: password protection needs Traefik middlewares, which are off on this instance; apply deploy/operator.yaml from the release to turn them on", ErrConflict)
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), accessBcryptCost)
	if err != nil {
		return nil, fmt.Errorf("hash password: %w", err)
	}
	mu := s.lockService(project, service)
	defer mu.Unlock()
	users := []byte(username + ":" + string(hash) + "\n")
	if err := s.writeIngressAuthSecret(ctx, ns, project, env, users); err != nil {
		return nil, err
	}
	marker, err := kube.NewIngressAuthMarker()
	if err != nil {
		return nil, err
	}
	// The Secret lands first: an Ingress naming a missing one loses its
	// router until it appears.
	name := kube.IngressAuthSecretName(env.Name)
	if _, err := s.updateOwnedEnvWithRetry(ctx, ns, project, env.Name, func(e *kube.KusoEnvironment) error {
		e.Spec.BasicAuthSecret = name
		if e.Spec.BasicAuthMarker == "" {
			e.Spec.BasicAuthMarker = marker
		}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("update env: %w", err)
	}
	// Again, now that the env points at it: a clear on another replica that
	// read the first write deletes either that (this puts it back) or
	// nothing (it only deletes what it read).
	if err := s.writeIngressAuthSecret(ctx, ns, project, env, users); err != nil {
		return nil, err
	}
	s.recordEnvAccessChange(ctx, rev, project, env, "password protection set")
	return out, nil
}

// ClearEnvPassword makes the env public again. A password that isn't the
// env's own (a preview's, set on the project) is refused.
func (s *Service) ClearEnvPassword(ctx context.Context, project, service, envName string) error {
	mu := s.lockService(project, service)
	defer mu.Unlock()
	ctx, rev := s.beginRevision(ctx)
	env, ns, err := s.accessEnv(ctx, project, service, envName)
	if err != nil {
		return err
	}
	if env.Spec.Kind == "preview" {
		return requireAccessEnv(env)
	}
	// Read before the env is cleared: a password set on another replica
	// meanwhile rewrites the Secret, which must then stay.
	sec, err := s.ownIngressAuthSecret(ctx, ns, project, env.Name)
	if err != nil {
		return err
	}
	if env.Spec.BasicAuthSecret != "" {
		if _, err := s.updateOwnedEnvWithRetry(ctx, ns, project, env.Name, func(e *kube.KusoEnvironment) error {
			e.Spec.BasicAuthSecret, e.Spec.BasicAuthMarker = "", ""
			return nil
		}); err != nil {
			return fmt.Errorf("update env: %w", err)
		}
		s.recordEnvAccessChange(ctx, rev, project, env, "password protection removed")
	}
	return s.deleteIngressAuthSecret(ctx, sec)
}

// SetEnvMaintenance turns the env's maintenance page on or off. Pods are
// not touched.
func (s *Service) SetEnvMaintenance(ctx context.Context, project, service, envName string, req EnvMaintenance) (*EnvMaintenance, error) {
	msg := strings.TrimSpace(req.Message)
	if utf8.RuneCountInString(msg) > maxMaintenanceMessage {
		return nil, fmt.Errorf("%w: message is over %d characters", ErrInvalid, maxMaintenanceMessage)
	}
	if req.RetryAfterSeconds < 0 || req.RetryAfterSeconds > maxMaintenanceRetryAfter {
		return nil, fmt.Errorf("%w: retryAfterSeconds must be between 0 and %d", ErrInvalid, maxMaintenanceRetryAfter)
	}
	ctx, rev := s.beginRevision(ctx)
	env, ns, err := s.accessEnv(ctx, project, service, envName)
	if err != nil {
		return nil, err
	}
	if req.Enabled {
		if err := requireAccessEnv(env); err != nil {
			return nil, err
		}
	}
	var want *kube.KusoMaintenance
	if req.Enabled {
		want = &kube.KusoMaintenance{Enabled: true, Message: msg, RetryAfterSeconds: req.RetryAfterSeconds}
	}
	was := env.Spec.InMaintenance()
	// Already routed to the activator: the chart renders the same, so the
	// write must not read as a rollout (see FieldManagerBookkeeping).
	routed := env.Spec.Stopped || env.Spec.AutoSleep || (env.Spec.Sleep != nil && env.Spec.Sleep.Enabled)
	update := s.Kube.UpdateKusoEnvironmentWithRetry
	if routed || was == req.Enabled {
		update = s.Kube.UpdateKusoEnvironmentBookkeeping
	}
	updated, err := update(ctx, ns, env.Name, func(e *kube.KusoEnvironment) error {
		if !envOwnedByProject(e, project) {
			return fmt.Errorf("%w: environment %s/%s", ErrNotFound, project, env.Name)
		}
		e.Spec.Maintenance = want
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("update env: %w", err)
	}
	switch {
	case req.Enabled && !was:
		s.recordEnvAccessChange(ctx, rev, project, env, "maintenance on")
	case req.Enabled:
		s.recordEnvAccessChange(ctx, rev, project, env, "maintenance updated")
	case was:
		s.recordEnvAccessChange(ctx, rev, project, env, "maintenance off")
	}
	out := maintenanceOf(updated)
	return &out, nil
}

func maintenanceOf(env *kube.KusoEnvironment) EnvMaintenance {
	if !env.Spec.InMaintenance() {
		return EnvMaintenance{}
	}
	m := env.Spec.Maintenance
	return EnvMaintenance{Enabled: true, Message: m.Message, RetryAfterSeconds: m.RetryAfterSeconds}
}

func validateAccessPassword(p string) error {
	if utf8.RuneCountInString(p) < minAccessPassword {
		return fmt.Errorf("%w: password must be at least %d characters", ErrInvalid, minAccessPassword)
	}
	if len(p) > maxAccessPassword {
		return fmt.Errorf("%w: password must be at most %d bytes", ErrInvalid, maxAccessPassword)
	}
	for _, r := range p {
		if r < 0x20 || r == 0x7f {
			return fmt.Errorf("%w: password must not contain control characters", ErrInvalid)
		}
	}
	return nil
}

func randomHex(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("random: %w", err)
	}
	return hex.EncodeToString(b), nil
}

// writeIngressAuthSecret upserts the env's managed htpasswd Secret. The
// env CR owns it, so every path that removes the env removes it. A Secret
// of that name kuso didn't write is left alone.
func (s *Service) writeIngressAuthSecret(ctx context.Context, ns, project string, env *kube.KusoEnvironment, users []byte) error {
	name := kube.IngressAuthSecretName(env.Name)
	secrets := s.Kube.Clientset.CoreV1().Secrets(ns)
	want := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: ns,
			Labels: map[string]string{
				"app.kubernetes.io/managed-by": "kuso-server",
				labelProject:                   project,
				labelService:                   shortServiceName(project, env.Spec.Service),
				labelSecretRole:                ingressAuthRole,
			},
			// Makes every write a new resourceVersion.
			Annotations:     map[string]string{"kuso.sislelabs.com/set-at": time.Now().UTC().Format(time.RFC3339Nano)},
			OwnerReferences: []metav1.OwnerReference{kube.OwnerRefForEnvironment(env)},
		},
		Type: corev1.SecretTypeOpaque,
		Data: map[string][]byte{ingressAuthKey: users},
	}
	if scope := env.Labels[labelEnv]; scope != "" {
		want.Labels[labelEnv] = scope
	}
	_, err := secrets.Create(ctx, want, metav1.CreateOptions{})
	if err == nil {
		return nil
	}
	if !apierrors.IsAlreadyExists(err) {
		return fmt.Errorf("create password secret: %w", err)
	}
	cur, err := secrets.Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("read password secret: %w", err)
	}
	if !isOwnIngressAuthSecret(cur, project) {
		return fmt.Errorf("%w: secret %s already exists and was not created by %s", ErrConflict, name, ingressAuthHelper)
	}
	want.ResourceVersion = cur.ResourceVersion
	if _, err := secrets.Update(ctx, want, metav1.UpdateOptions{}); err != nil {
		return fmt.Errorf("update password secret: %w", err)
	}
	return nil
}

func isOwnIngressAuthSecret(sec *corev1.Secret, project string) bool {
	return sec.Labels[labelSecretRole] == ingressAuthRole && sec.Labels[labelProject] == project
}

// ownIngressAuthSecret is the env's managed password Secret, nil when there
// is none.
func (s *Service) ownIngressAuthSecret(ctx context.Context, ns, project, envCR string) (*corev1.Secret, error) {
	if s.Kube.Clientset == nil {
		return nil, nil
	}
	name := kube.IngressAuthSecretName(envCR)
	cur, err := s.Kube.Clientset.CoreV1().Secrets(ns).Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read password secret %s: %w", name, err)
	}
	if !isOwnIngressAuthSecret(cur, project) {
		return nil, nil
	}
	return cur, nil
}

// deleteIngressAuthSecret removes sec unless it was rewritten since.
func (s *Service) deleteIngressAuthSecret(ctx context.Context, sec *corev1.Secret) error {
	if sec == nil {
		return nil
	}
	err := s.Kube.Clientset.CoreV1().Secrets(sec.Namespace).Delete(ctx, sec.Name, metav1.DeleteOptions{
		Preconditions: &metav1.Preconditions{UID: &sec.UID, ResourceVersion: &sec.ResourceVersion},
	})
	if err != nil && !apierrors.IsNotFound(err) && !apierrors.IsConflict(err) {
		return fmt.Errorf("delete password secret %s: %w", sec.Name, err)
	}
	return nil
}

// copyIngressAuthForRename gives the renamed env its own copy of the old
// env's password Secret; the old one goes with the old env.
func (s *Service) copyIngressAuthForRename(ctx context.Context, ns, project string, oldEnv, newEnv *kube.KusoEnvironment) error {
	if s.Kube.Clientset == nil || oldEnv.Spec.BasicAuthSecret != kube.IngressAuthSecretName(oldEnv.Name) {
		return nil
	}
	src, err := s.Kube.Clientset.CoreV1().Secrets(ns).Get(ctx, oldEnv.Spec.BasicAuthSecret, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		// Already blocked before the rename; it stays blocked.
		slog.WarnContext(ctx, "rename: env password secret missing, set the password again", "env", newEnv.Name)
		return nil
	}
	if err != nil {
		return fmt.Errorf("read password secret: %w", err)
	}
	if !isOwnIngressAuthSecret(src, project) {
		return errors.New("password secret belongs to another project")
	}
	return s.writeIngressAuthSecret(ctx, ns, project, newEnv, src.Data[ingressAuthKey])
}

// recordEnvAccessChange adds a record-only revision: the password can't be
// replayed, and a maintenance toggle is its own undo.
func (s *Service) recordEnvAccessChange(ctx context.Context, rev *revisionScope, project string, env *kube.KusoEnvironment, what string) {
	short, suffix, ok := kube.ServiceEnvRef(project, env)
	if !ok {
		short, suffix = shortServiceName(project, env.Spec.Service), env.Name
	}
	rev.record(ctx, project, "environment", envRevisionName(project, short, suffix), "env "+suffix+": "+what,
		revisionSnapshot{Op: revOpEnvAccess, Informational: true, Service: short, Env: suffix})
}
