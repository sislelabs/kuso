package projects

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/kube"
)

// envBaseline is how the variables a review covers were stored when it was
// checked. The service lock only holds on this replica, so the writes compare
// against it on the object they are about to replace.
type envBaseline struct {
	onService map[string]string // name to its entry; absent when there is none
	inSecret  map[string]string
	names     map[string]bool
}

type envBaselineKey struct{}

func (s *Service) withEnvBaseline(ctx context.Context, ns, project, service string, seen map[string]*EnvVar) (context.Context, *envBaseline, error) {
	b := &envBaseline{onService: map[string]string{}, inSecret: map[string]string{}, names: map[string]bool{}}
	for name := range seen {
		b.names[strings.TrimSpace(name)] = true
	}
	// An update that changes nothing is a read past the informer cache.
	if _, err := s.updateOwnedServiceWithRetry(ctx, ns, project, service, func(svc *kube.KusoService) error {
		b.onService = map[string]string{}
		for _, e := range svc.Spec.EnvVars {
			b.onService[e.Name] = storedEnvVar(e)
		}
		return nil
	}); err != nil {
		return ctx, nil, err
	}
	if s.Kube.Clientset != nil {
		sec, err := s.Kube.Clientset.CoreV1().Secrets(ns).Get(ctx, kube.ServiceSecretName(project, service), metav1.GetOptions{})
		if err != nil && !apierrors.IsNotFound(err) {
			return ctx, nil, fmt.Errorf("read service secret: %w", err)
		}
		if err == nil {
			for k, v := range sec.Data {
				b.inSecret[k] = string(v)
			}
		}
	}
	return context.WithValue(ctx, envBaselineKey{}, b), b, nil
}

// written stops comparing a variable this request has just written itself.
func (b *envBaseline) written(name string) {
	if b != nil {
		delete(b.names, strings.TrimSpace(name))
	}
}

func checkServiceVarBaseline(ctx context.Context, svc *kube.KusoService, name string) error {
	b, _ := ctx.Value(envBaselineKey{}).(*envBaseline)
	if b == nil || !b.names[name] {
		return nil
	}
	now, has := "", false
	for _, e := range svc.Spec.EnvVars {
		if e.Name == name {
			now, has = storedEnvVar(e), true
			break
		}
	}
	return b.compare(b.onService, name, now, has)
}

func checkSecretVarBaseline(ctx context.Context, data map[string][]byte, name string) error {
	b, _ := ctx.Value(envBaselineKey{}).(*envBaseline)
	if b == nil || !b.names[name] {
		return nil
	}
	now, has := data[name]
	return b.compare(b.inSecret, name, string(now), has)
}

func (b *envBaseline) compare(was map[string]string, name, now string, has bool) error {
	if before, had := was[name]; had == has && before == now {
		return nil
	}
	return fmt.Errorf("%w: %s changed while this was being applied. Check the current value and deploy again", ErrConflict, name)
}

func storedEnvVar(e kube.KusoEnvVar) string {
	out, _ := json.Marshal(e)
	return string(out)
}
