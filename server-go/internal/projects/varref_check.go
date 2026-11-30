package projects

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/kube"
)

// serviceRefKeys are the keys a ${{ service.KEY }} ref can name
// (IsServiceKey).
var serviceRefKeys = []string{"HOST", "INTERNAL_URL", "PORT", "PUBLIC_HOST", "PUBLIC_URL", "URL"}

// KnownRefs is what a ${{ name.KEY }} ref can point at, by short name.
type KnownRefs struct {
	Services map[string]bool
	// Addons maps an addon to its connection keys; empty while the addon
	// hasn't published them yet, which accepts any key.
	Addons map[string][]string
}

// Check returns why value is not a usable reference for env var name, nil
// for a literal or a good reference.
func (k KnownRefs) Check(name, value string) error {
	ref, ok, err := ParseVarRef(value)
	if err != nil {
		return fmt.Errorf("env var %q: %w", name, err)
	}
	if !ok || (IsServiceKey(ref.Key) && k.Services[ref.Name]) {
		return nil
	}
	if keys, ok := k.Addons[ref.Name]; ok {
		if len(keys) == 0 || slices.Contains(keys, ref.Key) {
			return nil
		}
		return unknownKey(name, ref, keys)
	}
	if k.Services[ref.Name] {
		return fmt.Errorf("env var %q: %w: service %q has no key %s; a service offers %s",
			name, ErrUnknownVarRef, ref.Name, ref.Key, strings.Join(serviceRefKeys, ", "))
	}
	return fmt.Errorf("env var %q: %w (looked up %q; addons: %s; services: %s)",
		name, ErrUnknownVarRef, ref.Name, orNone(mapKeys(k.Addons)), orNone(mapKeys(k.Services)))
}

func unknownKey(name string, ref VarRef, keys []string) error {
	keys = slices.Clone(keys)
	sort.Strings(keys)
	return fmt.Errorf("env var %q: %w: addon %q has no key %s; it offers %s",
		name, ErrUnknownVarRef, ref.Name, ref.Key, strings.Join(keys, ", "))
}

func mapKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func orNone(names []string) string {
	if len(names) == 0 {
		return "none"
	}
	return strings.Join(names, ", ")
}

// checkRefs refuses references that can't work: to nothing in the project,
// or to a key the addon's connection Secret lacks. in is what the caller
// wrote, rewritten the same list resolved. A reference the service already
// stores is left alone, so an old broken one can't block other saves.
func (s *Service) checkRefs(ctx context.Context, ns, project, service string, in, rewritten []EnvVar) error {
	stored := map[string]secretKeyRefParts{}
	if svc, err := s.Kube.GetKusoService(ctx, ns, serviceCRName(project, service)); err == nil {
		for _, e := range svc.Spec.EnvVars {
			if r := secretKeyRefOf(e); r != nil {
				stored[e.Name] = *r
			}
		}
	} else if !apierrors.IsNotFound(err) {
		return fmt.Errorf("read service: %w", err)
	}
	addons := s.buildAddonResolver(ctx, project)
	for i, v := range in {
		ref, ok, _ := ParseVarRef(v.Value)
		if !ok {
			continue
		}
		conn, key := secretRefNameOf(rewritten[i].ValueFrom)
		if conn == "" || stored[v.Name] == (secretKeyRefParts{name: conn, key: key}) {
			continue
		}
		if _, known := addons(ref.Name); !known {
			// The resolver reads the informer; an addon added a moment ago
			// may only be visible live.
			cr := strings.TrimSuffix(conn, "-conn")
			a, err := s.Kube.GetKusoAddon(ctx, ns, cr)
			if err != nil && !apierrors.IsNotFound(err) {
				return fmt.Errorf("look up addon %s: %w", ref.Name, err)
			}
			if err != nil || a.Labels[labelProject] != project {
				return s.unknownRef(ctx, project, ns, v)
			}
		}
		keys, err := s.connKeys(ctx, ns, conn, key)
		if err != nil {
			return err
		}
		if len(keys) > 0 && !slices.Contains(keys, key) {
			return unknownKey(v.Name, ref, keys)
		}
	}
	return nil
}

// unknownRef is KnownRefs.Check's verdict for a ref nothing answers to.
func (s *Service) unknownRef(ctx context.Context, project, ns string, v EnvVar) error {
	known := KnownRefs{Services: map[string]bool{}, Addons: map[string][]string{}}
	if svcs, err := s.listServicesForProject(ctx, project); err == nil {
		for i := range svcs {
			known.Services[shortServiceName(project, svcs[i].Name)] = true
		}
	}
	if set, err := s.ownedAddonConnSet(ctx, project); err == nil {
		for conn := range set {
			known.Addons[strings.TrimPrefix(strings.TrimSuffix(conn, "-conn"), project+"-")] = nil
		}
	}
	if err := known.Check(v.Name, v.Value); err != nil {
		return err
	}
	return fmt.Errorf("env var %q: %w", v.Name, ErrUnknownVarRef)
}

// connKeys lists a connection Secret's keys, nil when it doesn't exist
// yet. A key missing from the cached list is confirmed live.
func (s *Service) connKeys(ctx context.Context, ns, conn, key string) ([]string, error) {
	if s.Kube.Clientset == nil {
		return nil, nil
	}
	keys, err := s.listSecretKeys(ctx, ns, conn)
	if err != nil {
		return nil, fmt.Errorf("read keys of %s: %w", conn, err)
	}
	if slices.Contains(keys, key) {
		return keys, nil
	}
	return ConnKeys(ctx, s.Kube, ns, conn)
}

// ConnKeys reads a connection Secret's key names live, nil when it doesn't
// exist.
func ConnKeys(ctx context.Context, k *kube.Client, ns, conn string) ([]string, error) {
	sec, err := k.Clientset.CoreV1().Secrets(ns).Get(ctx, conn, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read keys of %s: %w", conn, err)
	}
	keys := make([]string, 0, len(sec.Data))
	for key := range sec.Data {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys, nil
}
