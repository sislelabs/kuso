package builds

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/kube"
)

// A deploy hook is a secret URL that starts a build of one service: paste
// it into a repo's webhook settings or curl it from CI. It is how a push
// deploys on an install with no GitHub App.

const deployHookTokenKey = "TOKEN"

// deployHookWebhookSecretKey holds the signing secret a git host's webhook
// is set up with. It is not part of the URL, so a delivery signed with it
// proves it came from the host, not from someone who only has the URL.
const deployHookWebhookSecretKey = "WEBHOOK_SECRET"

// DeployHookSecretName is the per-service Secret holding the hook token.
func DeployHookSecretName(project, service string) string {
	return project + "-" + service + "-deploy-hook"
}

// DeployHookToken returns the service's hook token, "" when the hook is
// not enabled.
func (s *Service) DeployHookToken(ctx context.Context, project, service string) (string, error) {
	sec, err := s.deployHookSecret(ctx, project, service)
	if sec == nil || err != nil {
		return "", err
	}
	return string(sec.Data[deployHookTokenKey]), nil
}

// DeployHookWebhookSecret returns the hook's webhook signing secret, ""
// when the hook is off or was made before it had one.
func (s *Service) DeployHookWebhookSecret(ctx context.Context, project, service string) (string, error) {
	sec, err := s.deployHookSecret(ctx, project, service)
	if sec == nil || err != nil {
		return "", err
	}
	return string(sec.Data[deployHookWebhookSecretKey]), nil
}

// deployHookSecret is the service's hook Secret, nil when it has none. The
// name is a concatenation, so "a"/"b-c" and "a-b"/"c" share it in the home
// namespace: one labelled for another project or service is not this one's.
func (s *Service) deployHookSecret(ctx context.Context, project, service string) (*corev1.Secret, error) {
	sec, err := s.Kube.Clientset.CoreV1().Secrets(s.nsFor(ctx, project)).
		Get(ctx, DeployHookSecretName(project, service), metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get deploy hook: %w", err)
	}
	if sec.Labels[kube.LabelProject] != project || sec.Labels[kube.LabelService] != service {
		return nil, nil
	}
	return sec, nil
}

// EnsureDeployHook enables the hook and returns its token. An existing
// token and webhook secret are kept unless rotate is set, so the URL
// already pasted into a repo keeps working; a hook made before webhook
// secrets gets one.
func (s *Service) EnsureDeployHook(ctx context.Context, project, service string, rotate bool) (string, error) {
	ns := s.nsFor(ctx, project)
	if _, err := s.Kube.GetOwnedService(ctx, ns, project, project+"-"+service); err != nil {
		if apierrors.IsNotFound(err) || errors.Is(err, kube.ErrNotOwned) {
			return "", fmt.Errorf("%w: service %s/%s", ErrNotFound, project, service)
		}
		return "", fmt.Errorf("get service: %w", err)
	}
	if !rotate {
		cur, err := s.deployHookSecret(ctx, project, service)
		if err != nil {
			return "", err
		}
		if cur != nil && len(cur.Data[deployHookTokenKey]) > 0 {
			return string(cur.Data[deployHookTokenKey]), s.addWebhookSecret(ctx, cur)
		}
	}
	tok, err := randomHex()
	if err != nil {
		return "", fmt.Errorf("generate deploy hook token: %w", err)
	}
	webhookSecret, err := randomHex()
	if err != nil {
		return "", fmt.Errorf("generate deploy hook webhook secret: %w", err)
	}
	sec := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      DeployHookSecretName(project, service),
			Namespace: ns,
			Labels: map[string]string{
				"app.kubernetes.io/managed-by":   "kuso-server",
				kube.LabelProject:                project,
				kube.LabelService:                service,
				"kuso.sislelabs.com/deploy-hook": "true",
			},
		},
		Type: corev1.SecretTypeOpaque,
		Data: map[string][]byte{deployHookTokenKey: []byte(tok), deployHookWebhookSecretKey: []byte(webhookSecret)},
	}
	secrets := s.Kube.Clientset.CoreV1().Secrets(ns)
	if _, err := secrets.Create(ctx, sec, metav1.CreateOptions{}); apierrors.IsAlreadyExists(err) {
		cur, err := s.deployHookSecret(ctx, project, service)
		if err != nil {
			return "", err
		}
		if cur == nil {
			return "", fmt.Errorf("%w: secret %s belongs to another service", ErrConflict, sec.Name)
		}
		if !rotate {
			// Another enable won the race; its caller already has that URL.
			return string(cur.Data[deployHookTokenKey]), s.addWebhookSecret(ctx, cur)
		}
		sec.ResourceVersion = cur.ResourceVersion
		if _, err := secrets.Update(ctx, sec, metav1.UpdateOptions{}); err != nil {
			return "", fmt.Errorf("rotate deploy hook: %w", err)
		}
	} else if err != nil {
		return "", fmt.Errorf("create deploy hook: %w", err)
	}
	return tok, nil
}

// addWebhookSecret gives a hook Secret made before webhook secrets one.
func (s *Service) addWebhookSecret(ctx context.Context, sec *corev1.Secret) error {
	if len(sec.Data[deployHookWebhookSecretKey]) > 0 {
		return nil
	}
	v, err := randomHex()
	if err != nil {
		return fmt.Errorf("generate deploy hook webhook secret: %w", err)
	}
	sec = sec.DeepCopy()
	if sec.Data == nil {
		sec.Data = map[string][]byte{}
	}
	sec.Data[deployHookWebhookSecretKey] = []byte(v)
	if _, err := s.Kube.Clientset.CoreV1().Secrets(sec.Namespace).Update(ctx, sec, metav1.UpdateOptions{}); err != nil {
		return fmt.Errorf("add deploy hook webhook secret: %w", err)
	}
	return nil
}

func randomHex() (string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw), nil
}

// DeleteDeployHook disables the hook. Deleting a hook that isn't enabled
// is not an error.
func (s *Service) DeleteDeployHook(ctx context.Context, project, service string) error {
	sec, err := s.deployHookSecret(ctx, project, service)
	if sec == nil || err != nil {
		return err
	}
	err = s.Kube.Clientset.CoreV1().Secrets(sec.Namespace).Delete(ctx, sec.Name, metav1.DeleteOptions{
		Preconditions: &metav1.Preconditions{UID: &sec.UID},
	})
	if err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("delete deploy hook: %w", err)
	}
	return nil
}

// VerifyDeployHook reports whether presented is the service's hook token.
func (s *Service) VerifyDeployHook(ctx context.Context, project, service, presented string) bool {
	if presented == "" {
		return false
	}
	want, err := s.DeployHookToken(ctx, project, service)
	if err != nil || want == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(want), []byte(presented)) == 1
}

// DeployedBranches lists the branches a push can deploy for this service:
// the branch of each of its persistent environments. Preview environments
// are excluded; they follow pull requests, not branch pushes.
func (s *Service) DeployedBranches(ctx context.Context, project, service string) ([]string, error) {
	proj, err := s.Kube.GetKusoProject(ctx, s.Namespace, project)
	if err != nil {
		if apierrors.IsNotFound(err) {
			return nil, fmt.Errorf("%w: project %s", ErrNotFound, project)
		}
		return nil, fmt.Errorf("get project: %w", err)
	}
	defaultBranch := "main"
	if proj.Spec.DefaultRepo != nil && proj.Spec.DefaultRepo.DefaultBranch != "" {
		defaultBranch = proj.Spec.DefaultRepo.DefaultBranch
	}
	envs, err := s.serviceEnvs(ctx, s.nsFor(ctx, project), project, service)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var out []string
	for i := range envs {
		if envs[i].Spec.Kind == "preview" {
			continue
		}
		if b := envBranch(&envs[i], defaultBranch); !seen[b] {
			seen[b] = true
			out = append(out, b)
		}
	}
	return out, nil
}

// WatchPaths returns the service's watch paths.
func (s *Service) WatchPaths(ctx context.Context, project, service string) ([]string, error) {
	svc, err := s.Kube.GetOwnedService(ctx, s.nsFor(ctx, project), project, project+"-"+service)
	if err != nil {
		return nil, fmt.Errorf("get service %s/%s: %w", project, service, err)
	}
	return svc.Spec.WatchPaths, nil
}

// PushOnlyAdded reports whether a push that moved a branch of the service's
// repo from before to after only added commits, according to the repo's
// host. false when the host doesn't confirm it.
func (s *Service) PushOnlyAdded(ctx context.Context, project, service, before, after string) bool {
	lineage, ok := s.Remote.(AncestryChecker)
	if !ok || !shaRE.MatchString(before) || !shaRE.MatchString(after) {
		return false
	}
	ns := s.nsFor(ctx, project)
	svc, err := s.Kube.GetOwnedService(ctx, ns, project, project+"-"+service)
	if err != nil {
		return false
	}
	proj, err := s.Kube.GetKusoProject(ctx, s.Namespace, project)
	if err != nil {
		return false
	}
	repoURL, _, err := buildRepo(proj, svc)
	if err != nil {
		return false
	}
	log := slog.Default().With("project", project, "service", service, "before", before, "after", after)
	var login kube.RepoLogin
	if name := repoTokenSecretOf(svc); name != "" {
		if login, err = s.readRepoLogin(ctx, ns, name); err != nil {
			log.Warn("deploy hook: repo token unreadable, treating the push's files as unknown", "err", err)
			return false
		}
	}
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	on, err := lineage.IsAncestor(cctx, repoURL, repoProviderOf(svc), login.Token, before, after)
	if err != nil {
		log.Info("deploy hook: could not confirm the push only added commits, treating its files as unknown", "err", err)
	}
	return on
}

// CommitOnBranchChecker reports whether sha is a branch's head or one of
// its ancestors. The github.Client wired as RepoAccess implements it.
type CommitOnBranchChecker interface {
	CommitOnBranch(ctx context.Context, installationID int64, owner, repo, branch, sha string) (bool, error)
}

// AnnRefOnBranch marks a build whose commit must be its branch's head or
// one of its ancestors: whoever asked for it may not choose the code that
// runs with the service's build-time secrets. The clone step enforces it
// for every git host and fails the build otherwise; checkRefOnBranch is
// only the early answer. Such a build never copies another build's image.
const AnnRefOnBranch = "kuso.sislelabs.com/ref-on-branch"

// checkRefOnBranch refuses a commit GitHub says is not on branch. A host
// or repo the GitHub App can't see, and a failed lookup, pass here: the
// clone step decides.
func (s *Service) checkRefOnBranch(ctx context.Context, installationID int64, repoURL, branch, sha string) error {
	checker, ok := s.RepoAccess.(CommitOnBranchChecker)
	owner, repo := splitGithubURL(repoURL)
	if !ok || owner == "" || installationID == 0 {
		return nil
	}
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	on, err := checker.CommitOnBranch(cctx, installationID, owner, repo, branch, sha)
	if err != nil {
		slog.Default().Warn("build: commit-on-branch lookup failed; the clone step will check", "repo", owner+"/"+repo, "branch", branch, "err", err)
		return nil
	}
	if !on {
		return fmt.Errorf("%w: commit %s is not on branch %s of %s/%s; building any other commit requires the project admin role", ErrForbidden, sha, branch, owner, repo)
	}
	return nil
}
