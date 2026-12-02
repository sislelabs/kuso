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
// token is kept unless rotate is set, so the URL already pasted into a
// repo keeps working.
func (s *Service) EnsureDeployHook(ctx context.Context, project, service string, rotate bool) (string, error) {
	ns := s.nsFor(ctx, project)
	if _, err := s.Kube.GetOwnedService(ctx, ns, project, project+"-"+service); err != nil {
		if apierrors.IsNotFound(err) || errors.Is(err, kube.ErrNotOwned) {
			return "", fmt.Errorf("%w: service %s/%s", ErrNotFound, project, service)
		}
		return "", fmt.Errorf("get service: %w", err)
	}
	if !rotate {
		if tok, err := s.DeployHookToken(ctx, project, service); err != nil || tok != "" {
			return tok, err
		}
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("generate deploy hook token: %w", err)
	}
	tok := hex.EncodeToString(raw)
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
		Data: map[string][]byte{deployHookTokenKey: []byte(tok)},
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
			return string(cur.Data[deployHookTokenKey]), nil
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
