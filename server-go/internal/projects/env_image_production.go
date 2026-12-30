package projects

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/imagerelease"
	"kuso/server/internal/kube"
)

// The image twin of the branch rule (NewEnvExecFields): a caller who may
// not read production's secrets may not pick the code that runs with them.
// For an image service the code is the tag, so in production, and in any
// environment that runs with production's secret values, such a caller may
// deploy only an image production has run.

// imageGate is what a refusal tells the caller to do instead.
type imageGate struct {
	// promoteFrom is the environment a promotion takes the image from.
	promoteFrom string
	// pinned: the caller named the digest, which then has to be one the
	// tag resolves to, or production's.
	pinned bool
}

// requireRanInProduction refuses img on env unless nothing new would run
// with production's secrets.
func (s *Service) requireRanInProduction(ctx context.Context, project string, svc *kube.KusoService, env *kube.KusoEnvironment, img kube.KusoImage, g imageGate) error {
	if sameImage(env.Spec.Image, &img) {
		return nil
	}
	prodShort := kube.ServiceShort(project, svc.Name)
	if src := env.Annotations[annEnvGroupSource]; src != "" {
		prodShort = kube.ServiceShort(project, src)
	}
	prodSvc, err := s.GetService(ctx, project, prodShort)
	if err != nil {
		return err
	}
	// A service that runs only outside production has no production to
	// have run anything.
	prod, err := s.ResolveDeployEnv(ctx, project, prodShort, "production")
	if errors.Is(err, ErrNotFound) || err == nil && !kube.IsProductionEnv(prod) {
		prod, err = nil, nil
	}
	if err != nil {
		return err
	}
	isProd := kube.IsProductionEnv(env)
	if !isProd {
		shares, err := s.runsWithProductionSecrets(ctx, project, env, prod)
		if err != nil {
			return fmt.Errorf("check what %s runs with: %w", envGroupOf(env), err)
		}
		if !shares {
			return nil
		}
	}
	if prod != nil {
		ran, err := s.productionRan(ctx, prodSvc, prod, img, g.pinned)
		if err != nil || ran {
			return err
		}
	}
	short := kube.ServiceShort(project, env.Spec.Service)
	if src := env.Annotations[annEnvGroupSource]; src != "" {
		short = prodShort
	}
	if g.promoteFrom != "" {
		to := ""
		if !isProd {
			to = " --to " + envGroupOf(env)
		}
		return fmt.Errorf("%w: production has never run %s; promoting an image production hasn't run requires the project admin role, so ask one to run `kuso promote %s %s --from %s%s`",
			ErrForbidden, img.TagRef(), project, short, g.promoteFrom, to)
	}
	if isProd {
		return fmt.Errorf("%w: deploying %s, which production has never run, into production requires the project admin role, so ask one to run `kuso deploy image %s %s --tag %s`",
			ErrForbidden, img.TagRef(), project, short, img.Tag)
	}
	return fmt.Errorf("%w: production has never run %s, and %s runs with production's secrets; deploying it there requires the project admin role, so ask one to run `kuso deploy image %s %s --env %s --tag %s`, or try it in an environment whose secrets start empty (`kuso environment create %s <name>`)",
		ErrForbidden, img.TagRef(), envGroupOf(env), project, short, envGroupOf(env), img.Tag, project)
}

// productionRan reports whether prod has run img: the tag it runs, has run
// or the service names, and with pinned the digest it runs or the one the
// tag resolves to now.
func (s *Service) productionRan(ctx context.Context, prodSvc *kube.KusoService, prod *kube.KusoEnvironment, img kube.KusoImage, pinned bool) (bool, error) {
	ref := img.TagRef()
	if !sameTag(prod.Spec.Image, &img) && !sameTag(prodSvc.Spec.Image, &img) && !imagerelease.RanLive(prod, ref) {
		return false, nil
	}
	if !pinned || img.Digest == "" {
		return true, nil
	}
	if prod.Spec.Image != nil && sameTag(prod.Spec.Image, &img) && prod.Spec.Image.Digest == img.Digest {
		return true, nil
	}
	now := kube.KusoImage{Repository: img.Repository, Tag: img.Tag, PullSecret: img.PullSecret}
	d, err := s.resolveDigest(ctx, prod, &now, true)
	return err == nil && d != "" && d == img.Digest, err
}

// runsWithProductionSecrets reports whether env reads a Secret production
// reads, the project's shared ones, another production service's, or its
// own copy still holding production's secret values.
func (s *Service) runsWithProductionSecrets(ctx context.Context, project string, env, prod *kube.KusoEnvironment) (bool, error) {
	if len(env.Spec.SharedEnvKeys) > 0 {
		return true, nil
	}
	reads := secretsRead(env)
	held := map[string]bool{}
	if prod != nil {
		held = secretsRead(prod)
	}
	for _, n := range kube.SharedSecretNames(project) {
		held[n] = true
	}
	services, err := s.ListServices(ctx, project)
	if err != nil {
		return false, err
	}
	for i := range services {
		if l := services[i].Labels[labelEnv]; l == "" || l == "production" {
			held[kube.ServiceSecretName(project, kube.ServiceShort(project, services[i].Name))] = true
		}
	}
	for n := range reads {
		if held[n] {
			return true, nil
		}
	}
	if prod == nil {
		return false, nil
	}
	if _, listed := env.Annotations[kube.AnnManagedSecrets]; listed {
		if env, err = s.Kube.WithOwnedSecrets(ctx, env.Namespace, project, env); err != nil {
			return false, err
		}
		for _, own := range kube.EnvOwnSecrets(project, env) {
			if !reads[own] {
				continue
			}
			if held, err := s.holdsProductionValues(ctx, env.Namespace, own, kube.ServiceSecretName(project, kube.ServiceShort(project, prod.Spec.Service))); held || err != nil {
				return held, err
			}
		}
		return false, nil
	}
	if env.Annotations[annEnvGroupSource] == "" || prod.Spec.Service == env.Spec.Service {
		return false, nil
	}
	own := kube.ServiceSecretName(project, kube.ServiceShort(project, env.Spec.Service))
	if !reads[own] {
		return false, nil
	}
	return s.holdsProductionValues(ctx, env.Namespace, own, kube.ServiceSecretName(project, kube.ServiceShort(project, prod.Spec.Service)))
}

// holdsProductionValues: a secret value of copy equals production's (an
// env group a project admin made with production's values). Plain values
// are no secret.
func (s *Service) holdsProductionValues(ctx context.Context, ns, copyName, prodName string) (bool, error) {
	if s.Kube.Clientset == nil {
		return false, nil
	}
	get := func(name string) (map[string][]byte, map[string]string, error) {
		sec, err := s.Kube.Clientset.CoreV1().Secrets(ns).Get(ctx, name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			return nil, nil, nil
		}
		if err != nil {
			return nil, nil, err
		}
		return sec.Data, envValueKinds(sec), nil
	}
	copied, _, err := get(copyName)
	if err != nil || len(copied) == 0 {
		return false, err
	}
	orig, kinds, err := get(prodName)
	if err != nil {
		return false, err
	}
	for k, v := range orig {
		if len(v) == 0 || !bytes.Equal(copied[k], v) {
			continue
		}
		if p := plainState(kinds, k, string(v)); p != nil && *p {
			continue
		}
		return true, nil
	}
	return false, nil
}

// secretsRead is every Secret e mounts or reads a variable from.
func secretsRead(e *kube.KusoEnvironment) map[string]bool {
	out := map[string]bool{}
	for _, n := range e.Spec.EnvFromSecrets {
		out[strings.TrimSpace(n)] = true
	}
	for _, v := range e.Spec.EnvVars {
		if ref, ok := v.ValueFrom["secretKeyRef"].(map[string]any); ok {
			if n, _ := ref["name"].(string); n != "" {
				out[n] = true
			}
		}
	}
	return out
}
