package projects

import (
	"context"
	"fmt"
	"strings"

	"golang.org/x/crypto/bcrypt"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/kube"
)

// One password in front of every PR preview of a project. kuso writes the
// htpasswd Secret previews.basicAuthSecret names, so nobody makes one by
// hand.

const previewAuthRole = "preview-auth"

// PreviewPassword: Source is "generated" (set here) or "secret" (a Secret
// somebody named by hand).
type PreviewPassword struct {
	Enabled  bool   `json:"enabled"`
	Username string `json:"username,omitempty"`
	Source   string `json:"source,omitempty"`
	Secret   string `json:"secret,omitempty"`
	// Previews is how many live previews the password is in front of, out
	// of Total.
	Previews int `json:"previews"`
	Total    int `json:"total"`
}

// previewAuthName is the Secret SetPreviewPassword manages. It can't start
// with the project name: the CRD refuses kuso-* and a project may be called
// that.
func previewAuthName(project string) string { return "previews-auth-" + project }

func (s *Service) previewEnvs(ctx context.Context, ns, project string) ([]kube.KusoEnvironment, error) {
	envs, err := s.Kube.ListKusoEnvironmentsByLabels(ctx, ns, map[string]string{labelProject: project})
	if err != nil {
		return nil, fmt.Errorf("list previews: %w", err)
	}
	var out []kube.KusoEnvironment
	for i := range envs {
		if envs[i].Spec.Kind == "preview" && envOwnedByProject(&envs[i], project) {
			out = append(out, envs[i])
		}
	}
	return out, nil
}

// GetPreviewPassword reads the state; never the password or its hash.
func (s *Service) GetPreviewPassword(ctx context.Context, project string) (*PreviewPassword, error) {
	proj, err := s.Get(ctx, project)
	if err != nil {
		return nil, err
	}
	ns, err := s.namespaceFor(ctx, project)
	if err != nil {
		return nil, err
	}
	out := &PreviewPassword{}
	if proj.Spec.Previews != nil {
		out.Secret = proj.Spec.Previews.BasicAuthSecret
	}
	if out.Secret != "" {
		out.Enabled, out.Source = true, "secret"
		sec, err := s.Kube.Clientset.CoreV1().Secrets(ns).Get(ctx, out.Secret, metav1.GetOptions{})
		switch {
		case apierrors.IsNotFound(err):
		case err != nil:
			return nil, fmt.Errorf("read preview password: %w", err)
		case isPreviewAuthSecret(sec, project):
			out.Source = "generated"
			out.Username, _, _ = strings.Cut(string(sec.Data[ingressAuthKey]), ":")
		}
	}
	envs, err := s.previewEnvs(ctx, ns, project)
	if err != nil {
		return nil, err
	}
	out.Total = len(envs)
	for i := range envs {
		if out.Secret != "" && envs[i].Spec.BasicAuthSecret == out.Secret {
			out.Previews++
		}
	}
	return out, nil
}

// SetPreviewPassword puts a password in front of every preview of the
// project: new ones, and the live ones now. Their pods don't restart.
func (s *Service) SetPreviewPassword(ctx context.Context, project string, req SetEnvPasswordRequest) (*SetEnvPasswordResult, error) {
	out, hash, err := newAccessPassword(req)
	if err != nil {
		return nil, err
	}
	if _, err := s.Get(ctx, project); err != nil {
		return nil, err
	}
	ns, err := s.namespaceFor(ctx, project)
	if err != nil {
		return nil, err
	}
	if err := s.requireMiddlewares(ctx, &kube.KusoEnvironment{}, "a preview password"); err != nil {
		return nil, err
	}
	// Serialises with a clear of the same project's password.
	mu := s.lockService(project, "\x00previews")
	defer mu.Unlock()
	name := previewAuthName(project)
	// The Secret lands first: a router whose Secret is missing is dropped.
	if err := s.writePreviewAuthSecret(ctx, ns, project, []byte(out.Username+":"+hash+"\n")); err != nil {
		return nil, err
	}
	if _, err := s.Kube.UpdateKusoProjectWithRetry(ctx, s.Namespace, project, func(p *kube.KusoProject) error {
		if p.Spec.Previews == nil {
			p.Spec.Previews = &kube.KusoPreviewsSpec{}
		}
		p.Spec.Previews.BasicAuthSecret = name
		return nil
	}); err != nil {
		return nil, fmt.Errorf("update project: %w", err)
	}
	if err := s.setPreviewAuth(ctx, ns, project, name); err != nil {
		return nil, err
	}
	return out, nil
}

// ClearPreviewPassword makes the project's previews public. A Secret
// somebody else made is only unlinked.
func (s *Service) ClearPreviewPassword(ctx context.Context, project string) error {
	if _, err := s.Get(ctx, project); err != nil {
		return err
	}
	ns, err := s.namespaceFor(ctx, project)
	if err != nil {
		return err
	}
	mu := s.lockService(project, "\x00previews")
	defer mu.Unlock()
	if _, err := s.Kube.UpdateKusoProjectWithRetry(ctx, s.Namespace, project, func(p *kube.KusoProject) error {
		if p.Spec.Previews != nil {
			p.Spec.Previews.BasicAuthSecret = ""
		}
		return nil
	}); err != nil {
		return fmt.Errorf("update project: %w", err)
	}
	if err := s.setPreviewAuth(ctx, ns, project, ""); err != nil {
		return err
	}
	name := previewAuthName(project)
	sec, err := s.Kube.Clientset.CoreV1().Secrets(ns).Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read preview password: %w", err)
	}
	if !isPreviewAuthSecret(sec, project) {
		return nil
	}
	if err := s.Kube.Clientset.CoreV1().Secrets(ns).Delete(ctx, name, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("delete preview password: %w", err)
	}
	return nil
}

// setPreviewAuth points every live preview at secret ("" = public). Twice:
// a webhook that read the project before the change may have written a
// preview in between.
func (s *Service) setPreviewAuth(ctx context.Context, ns, project, secret string) error {
	for range 2 {
		envs, err := s.previewEnvs(ctx, ns, project)
		if err != nil {
			return err
		}
		for i := range envs {
			if envs[i].Spec.BasicAuthSecret == secret {
				continue
			}
			marker, err := kube.NewIngressAuthMarker()
			if err != nil {
				return err
			}
			if _, err := s.updateOwnedEnvWithRetry(ctx, ns, project, envs[i].Name, func(e *kube.KusoEnvironment) error {
				e.Spec.BasicAuthSecret = secret
				switch {
				case secret == "":
					e.Spec.BasicAuthMarker = ""
				case e.Spec.BasicAuthMarker == "":
					e.Spec.BasicAuthMarker = marker
				}
				return nil
			}); err != nil && !apierrors.IsNotFound(err) {
				return fmt.Errorf("update preview %s: %w", envs[i].Name, err)
			}
		}
	}
	return nil
}

func (s *Service) writePreviewAuthSecret(ctx context.Context, ns, project string, users []byte) error {
	name := previewAuthName(project)
	secrets := s.Kube.Clientset.CoreV1().Secrets(ns)
	want := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name: name, Namespace: ns,
			Labels: map[string]string{
				"app.kubernetes.io/managed-by": "kuso-server",
				labelProject:                   project,
				labelSecretRole:                previewAuthRole,
			},
		},
		Type: corev1.SecretTypeOpaque,
		Data: map[string][]byte{ingressAuthKey: users},
	}
	_, err := secrets.Create(ctx, want, metav1.CreateOptions{})
	if err == nil {
		return nil
	}
	if !apierrors.IsAlreadyExists(err) {
		return fmt.Errorf("create preview password: %w", err)
	}
	cur, err := secrets.Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("read preview password: %w", err)
	}
	if !isPreviewAuthSecret(cur, project) {
		return fmt.Errorf("%w: secret %s already exists and was not created by kuso", ErrConflict, name)
	}
	want.ResourceVersion = cur.ResourceVersion
	if _, err := secrets.Update(ctx, want, metav1.UpdateOptions{}); err != nil {
		return fmt.Errorf("update preview password: %w", err)
	}
	return nil
}

func isPreviewAuthSecret(sec *corev1.Secret, project string) bool {
	return sec.Labels[labelSecretRole] == previewAuthRole && sec.Labels[labelProject] == project
}

// newAccessPassword validates a request, or generates the password, and
// hashes it.
func newAccessPassword(req SetEnvPasswordRequest) (*SetEnvPasswordResult, string, error) {
	username := strings.TrimSpace(req.Username)
	if username == "" {
		username = DefaultAccessUsername
	}
	if !accessUsernameRE.MatchString(username) {
		return nil, "", fmt.Errorf("%w: username must be 1-64 letters, digits or . _ @ -", ErrInvalid)
	}
	out := &SetEnvPasswordResult{Username: username}
	password := req.Password
	if password == "" {
		p, err := randomHex(16)
		if err != nil {
			return nil, "", err
		}
		password = p
		out.Password, out.Generated = p, true
	}
	if err := validateAccessPassword(password); err != nil {
		return nil, "", err
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), accessBcryptCost)
	if err != nil {
		return nil, "", fmt.Errorf("hash password: %w", err)
	}
	return out, string(hash), nil
}
