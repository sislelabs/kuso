// Helpers that materialise the per-build Kubernetes objects the
// kaniko pod consumes: a short-lived clone-token Secret and a
// per-service build-cache PVC. Extracted from builds.go in the v0.12
// refactor pass — these are infra side-effects that don't belong with
// the lifecycle / admission paths.
package builds

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/kube"
)

// ensureCloneTokenSecret upserts the <buildName>-token Secret used by
// the clone init container. We mint a fresh installation token when
// the github client is wired AND an installation id is set; otherwise
// we still write a secret (with empty token) so pods can start and
// surface a clean clone error instead of wedging on
// CreateContainerConfigError.
func (s *Service) ensureCloneTokenSecret(ctx context.Context, ns, buildName string, installationID int64, owner, repo string, repoRef *kube.KusoRepoRef) error {
	login := kube.RepoLogin{}
	// Stored token (GitLab deploy/project/personal token, or a GitHub PAT
	// on an install with no App): copy it from the service's Secret into
	// the <build>-token Secret. No minting — it is long-lived and
	// user-supplied. A GitHub App installation, when there is one, wins below.
	if repoRef != nil && repoRef.TokenSecret != "" {
		l, err := s.readRepoLogin(ctx, ns, repoRef.TokenSecret)
		if err != nil {
			return fmt.Errorf("read repo token: %w", err)
		}
		login = l
	}
	if s.Tokens != nil && installationID > 0 {
		// Only ever a token scoped to the one repo being built, and the
		// submodule repos the service names: a build pod runs untrusted code,
		// so its clone credential must not reach other repos. No installation-wide fallback.
		rs, ok := s.Tokens.(RepoScopedTokenMinter)
		if !ok || owner == "" || repo == "" {
			return fmt.Errorf("mint clone token: cannot scope a token to %s/%s", owner, repo)
		}
		var also []string
		if repoRef != nil {
			for _, r := range kube.SubmodulePaths(repoRef.URL, repoRef.PrivateSubmodules) {
				_, name, _ := strings.Cut(r, "/")
				also = append(also, name)
			}
		}
		t, err := rs.MintRepoScopedToken(ctx, installationID, owner, repo, also...)
		if err != nil {
			return fmt.Errorf("mint repo-scoped token: %w", err)
		}
		login = kube.RepoLogin{Token: t}
	}
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      buildName + "-token",
			Namespace: ns,
			Labels: map[string]string{
				"app.kubernetes.io/managed-by": "kuso-server",
				"kuso.sislelabs.com/build":     buildName,
			},
		},
		Type:       corev1.SecretTypeOpaque,
		StringData: map[string]string{"token": login.Token},
	}
	if login.User != "" {
		secret.StringData["user"] = login.User
	}
	_, err := s.Kube.Clientset.CoreV1().Secrets(ns).Create(ctx, secret, metav1.CreateOptions{})
	if apierrors.IsAlreadyExists(err) {
		// Refresh in place — token is short-lived, so reusing a stale
		// one risks a clone failure on retry.
		_, uerr := s.Kube.Clientset.CoreV1().Secrets(ns).Update(ctx, secret, metav1.UpdateOptions{})
		if apierrors.IsNotFound(uerr) {
			// Concurrent cancel/cleanup deleted the Secret between our
			// Create-returns-409 and the Update. Retry Create — same
			// caller intent (upsert), so we transparently fall back
			// rather than surface a confusing 404 from an Update path.
			_, uerr = s.Kube.Clientset.CoreV1().Secrets(ns).Create(ctx, secret, metav1.CreateOptions{})
		}
		if uerr != nil {
			return fmt.Errorf("upsert clone token secret %s/%s: %w", ns, secret.Name, uerr)
		}
		return nil
	}
	if err != nil {
		return fmt.Errorf("create clone token secret %s/%s: %w", ns, secret.Name, err)
	}
	return nil
}

// readRepoToken is the token of readRepoLogin, for APIs that take only that.
func (s *Service) readRepoToken(ctx context.Context, ns, secretName string) (string, error) {
	l, err := s.readRepoLogin(ctx, ns, secretName)
	return l.Token, err
}

// readRepoLogin reads the clone login from a service's repo TokenSecret
// (key kube.RepoTokenSecretKey). Used for GitLab, where the user stores a
// deploy/project/personal token rather than kuso minting one.
func (s *Service) readRepoLogin(ctx context.Context, ns, secretName string) (kube.RepoLogin, error) {
	sec, err := s.Kube.Clientset.CoreV1().Secrets(ns).Get(ctx, secretName, metav1.GetOptions{})
	if err != nil {
		return kube.RepoLogin{}, fmt.Errorf("get repo token secret %s/%s: %w", ns, secretName, err)
	}
	tok := string(sec.Data[kube.RepoTokenSecretKey])
	if tok == "" {
		return kube.RepoLogin{}, fmt.Errorf("repo token secret %s/%s has no %s key", ns, secretName, kube.RepoTokenSecretKey)
	}
	return kube.RepoLogin{User: string(sec.Data[kube.RepoUserSecretKey]), Token: tok}, nil
}

// strategyUsesCachePVC reports whether a build strategy compiles in the
// build pod and so reads the cache PVC. dockerfile/nixpacks compile in
// buildkitd; giving them an RWO PVC only pins every later build of the
// service to the node the PVC first bound on. Mirrors
// buildcontroller.hasCache.
func strategyUsesCachePVC(strategy string) bool {
	switch strings.ToLower(strings.TrimSpace(strategy)) {
	case "buildpacks", "static":
		return true
	}
	return false
}

// BuildCachePVCName is the build-cache PVC a service's production
// (preview=false) or preview builds mount.
func BuildCachePVCName(fqn string, preview bool) string {
	if preview {
		return fqn + "-build-cache-preview"
	}
	return fqn + "-build-cache"
}

// ensureBuildCachePVC upserts a PVC named <fqn>-build-cache in the
// project's namespace. Each build mounts it at /cache and uses
// /cache/nix as the persistent nix store + /cache/deps as the
// per-language dep cache root. Owned by the KusoService so it
// cascade-deletes when the service is deleted.
//
// Idempotent: returns nil if the PVC already exists. Size is fixed
// at first creation; resizing later requires either kube's volume-
// resize feature flag (which most installs don't have) or manual PV
// recreation.
//
// Best-effort: on any kube error we return "" and log a warn —
// the build still runs without the cache (just slower). The cache
// is a perf optimisation, not a correctness requirement.
//
// Preview builds run PR code in
// containers that mount this cache read-write (static-plan's npm cache,
// the buildctl client's dep caches), so they get their own
// <fqn>-build-cache-preview PVC: a PR can't plant objects the next
// production build consumes (ISO-8). Previews of one service share it.
func (s *Service) ensureBuildCachePVC(ctx context.Context, ns, fqn string, svcCR *kube.KusoService, sizeGi int, preview bool) string {
	if s.Kube == nil {
		return ""
	}
	pvcName := BuildCachePVCName(fqn, preview)
	if sizeGi <= 0 {
		sizeGi = 5
	}
	// OwnerReference back to the KusoService — cascade-delete when
	// the user removes the service.
	owners := []metav1.OwnerReference{}
	if svcCR != nil && svcCR.UID != "" {
		owners = append(owners, metav1.OwnerReference{
			APIVersion: "application.kuso.sislelabs.com/v1alpha1",
			Kind:       "KusoService",
			Name:       svcCR.Name,
			UID:        svcCR.UID,
		})
	}
	pvc := &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{
			Name:            pvcName,
			Namespace:       ns,
			OwnerReferences: owners,
			Labels: map[string]string{
				"app.kubernetes.io/managed-by": "kuso-server",
				"kuso.sislelabs.com/service":   clampLabelValue(fqn),
				"kuso.sislelabs.com/role":      "build-cache",
			},
		},
		Spec: corev1.PersistentVolumeClaimSpec{
			AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
			Resources: corev1.VolumeResourceRequirements{
				Requests: corev1.ResourceList{
					corev1.ResourceStorage: resource.MustParse(fmt.Sprintf("%dGi", sizeGi)),
				},
			},
		},
	}
	_, err := s.Kube.Clientset.CoreV1().PersistentVolumeClaims(ns).Create(ctx, pvc, metav1.CreateOptions{})
	if apierrors.IsAlreadyExists(err) {
		return pvcName
	}
	if err != nil {
		slog.Default().Warn("ensureBuildCachePVC", "ns", ns, "name", pvcName, "err", err)
		return ""
	}
	return pvcName
}
