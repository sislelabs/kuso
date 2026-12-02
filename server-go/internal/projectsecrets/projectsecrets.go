// Package projectsecrets implements project-level secret storage —
// env vars that get auto-attached to every service in the project
// via envFromSecrets. Use case: integrations like Resend, Postmark,
// Stripe, OpenAI — anything every service in the same SaaS needs.
//
// Backed by one kube Secret per project named "<project>-shared".
// Created lazily on first SetKey. The kuso-server pre-populates
// every new env's envFromSecrets list to include the shared secret
// alongside the addon connection secrets.
package projectsecrets

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/retry"

	"kuso/server/internal/kube"
	"kuso/server/internal/secrets"
)

type Service struct {
	Kube       *kube.Client
	Namespace  string
	NSResolver *kube.ProjectNamespaceResolver
	// OnKeyRemoved runs after a key is deleted from the shared Secret and
	// BEFORE dependent envs are rolled. Wired to
	// projects.DropSharedKeyFromServices: a subscribed key is a non-optional
	// secretKeyRef on the pod, so rolling without first removing the
	// subscription fails every dependent pod with CreateContainerConfigError.
	// nil = legacy roll-only behaviour (tests). Returns how many services it
	// unsubscribed so the caller can report it — those services restart via
	// propagation, not via the envFrom roll below, so they'd otherwise be
	// invisible in the "rolled" count.
	OnKeyRemoved func(ctx context.Context, project, key string) (int, error)
	// OnKeySet runs after a key is written and BEFORE dependent envs are
	// rolled. Wired to projects.ResyncSharedKeySubscribers: a service that
	// subscribed to the key before it existed has no secretKeyRef for it
	// (unresolvable keys are dropped on propagation), so neither the roll
	// below nor a restart would ever deliver the value. Re-propagating adds
	// the ref, which restarts the pod. Returns how many services it
	// re-propagated. nil = roll-only (tests).
	OnKeySet func(ctx context.Context, project, key string) (int, error)
}

// UnsetResult says what an UnsetKey actually touched. Rolled counts envs
// that mount the shared Secret wholesale (envFrom) and got a secretsRev
// bump; Unsubscribed counts services that had subscribed to the key
// individually (sharedEnvKeys) and were re-propagated without it.
type UnsetResult struct {
	Rolled       int `json:"rolled"`
	Unsubscribed int `json:"unsubscribed"`
	// Missing: there was no such key, so nothing changed.
	Missing bool `json:"missing,omitempty"`
}

func New(k *kube.Client, namespace string) *Service {
	if namespace == "" {
		namespace = "kuso"
	}
	return &Service{Kube: k, Namespace: namespace}
}

func (s *Service) nsFor(ctx context.Context, project string) string {
	if s.NSResolver == nil || project == "" {
		return s.Namespace
	}
	return s.NSResolver.NamespaceFor(ctx, project)
}

// SecretName returns the canonical project-shared Secret name.
// Exported because the projects package needs it to wire into
// envFromSecrets.
func SecretName(project string) string {
	return project + "-shared"
}

var (
	ErrInvalid  = errors.New("projectsecrets: invalid")
	ErrNotFound = errors.New("projectsecrets: not found")
	// ErrRollPending: the value is saved, but some environments still run
	// with the old one. Doing the same again restarts them.
	ErrRollPending = errors.New("saved, but some environments still run the old value; do the same again to restart them")
)

// ListKeys returns the keys (no values) currently stored. Empty
// slice when the Secret doesn't exist yet.
func (s *Service) ListKeys(ctx context.Context, project string) ([]string, error) {
	sec, err := s.read(ctx, s.nsFor(ctx, project), SecretName(project))
	if err != nil {
		if apierrors.IsNotFound(err) {
			// No Secret yet is normal for a fresh project, but for an
			// unknown project it must be a 404, not an empty list that
			// reads as "no secrets" on a typo.
			if _, perr := s.Kube.GetKusoProject(ctx, s.Namespace, project); apierrors.IsNotFound(perr) {
				return nil, fmt.Errorf("%w: project %s", ErrNotFound, project)
			}
			return []string{}, nil
		}
		return nil, fmt.Errorf("read shared secret: %w", err)
	}
	out := make([]string, 0, len(sec.Data))
	for k := range sec.Data {
		out = append(out, k)
	}
	return out, nil
}

// SetOptions controls SetKey behavior. Force=true bypasses the
// shadow guard (see CheckSharedSetShadow) — use when the caller has
// explicitly accepted that a service-scoped copy of the same key
// will override the new shared value.
type SetOptions struct {
	Force bool
}

// SetResult says who a SetKey reaches. Rolled counts envs whose pods were
// restarted to pick the value up (kube resolves envFrom and secretKeyRef at
// pod start, so a Secret-only update is invisible to running pods).
// Subscribers are the short names of services that receive the key:
// subscribed by name in sharedEnvKeys, or nil sharedEnvKeys (legacy
// mount-all). Never nil, so a JSON client can tell "none" from an older
// server that doesn't report it.
type SetResult struct {
	Rolled      int      `json:"rolled"`
	Subscribers []string `json:"subscribers"`
	// Resynced counts services subscribed by name whose envs were
	// re-propagated so the key's ref is present (see OnKeySet).
	Resynced int `json:"resynced,omitempty"`
}

// SetKey upserts a single env-var-style entry. Creates the Secret
// when it doesn't exist yet, then rolls the envs that consume the key.
//
// When any service in the project has the same key in its service-
// scoped Secret, the new shared value would be silently invisible
// (kube's "last source wins" envFrom semantics + the chart mounting
// service-scoped AFTER shared). SetKey refuses with a *ShadowedError
// in that case unless opts.Force is true. Callers usually surface
// the error to the user with a "unset the service-scoped copy or
// pass --force" message — silent shadowing is exactly the trap this
// guard exists to prevent.
func (s *Service) SetKey(ctx context.Context, project, key, value string, opts SetOptions) (SetResult, error) {
	if key == "" {
		return SetResult{}, fmt.Errorf("%w: key required", ErrInvalid)
	}
	ns := s.nsFor(ctx, project)
	if !opts.Force {
		shadow, _ := secrets.CheckSharedSetShadow(ctx, s.Kube, project, ns, key)
		if shadow != nil {
			return SetResult{}, shadow
		}
	}
	name := SecretName(project)
	// Re-read + write under RetryOnConflict so concurrent SetKey/UnsetKey
	// on this project's shared Secret can't clobber each other through a
	// stale resourceVersion. The dependent-env rollout runs once after,
	// outside the loop, since it's idempotent and doesn't touch the Secret.
	if err := retry.RetryOnConflict(retry.DefaultBackoff, func() error {
		sec, err := s.read(ctx, ns, name)
		if apierrors.IsNotFound(err) {
			// Create fresh.
			fresh := &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Name:      name,
					Namespace: ns,
					Labels: map[string]string{
						"kuso.sislelabs.com/project": project,
						"kuso.sislelabs.com/role":    "shared-project-envs",
					},
				},
				Data: map[string][]byte{key: []byte(value)},
				Type: corev1.SecretTypeOpaque,
			}
			if _, cerr := s.Kube.CreateProjectSecret(ctx, ns, fresh); cerr != nil {
				// A racing create won: retry into the read+update path.
				if apierrors.IsAlreadyExists(cerr) {
					return apierrors.NewConflict(corev1.Resource("secrets"), name, cerr)
				}
				return fmt.Errorf("create shared secret: %w", cerr)
			}
			return nil
		}
		if err != nil {
			return fmt.Errorf("read shared secret: %w", err)
		}
		if sec.Data == nil {
			sec.Data = map[string][]byte{}
		}
		sec.Data[key] = []byte(value)
		if _, uerr := s.Kube.Clientset.CoreV1().Secrets(ns).Update(ctx, sec, metav1.UpdateOptions{}); uerr != nil {
			return fmt.Errorf("update shared secret: %w", uerr)
		}
		return nil
	}); err != nil {
		return SetResult{}, err
	}
	var resynced int
	if s.OnKeySet != nil {
		n, err := s.OnKeySet(ctx, project, key)
		if err != nil {
			return SetResult{}, fmt.Errorf("attach %q to subscribed services: %w", key, err)
		}
		resynced = n
	}
	rolled, err := s.rollDependentEnvs(ctx, project, ns, name, key)
	if err != nil {
		return SetResult{}, err
	}
	subs, err := s.subscribers(ctx, project, ns, key)
	if err != nil {
		return SetResult{}, err
	}
	return SetResult{Rolled: rolled, Subscribers: subs, Resynced: resynced}, nil
}

// subscribers returns the sorted short names of the project's services
// that receive key: nil sharedEnvKeys (legacy mount-all) or key listed.
func (s *Service) subscribers(ctx context.Context, project, ns, key string) ([]string, error) {
	svcs, err := s.Kube.ListKusoServicesByLabels(ctx, ns, map[string]string{kube.LabelProject: project})
	if err != nil {
		return nil, fmt.Errorf("list services: %w", err)
	}
	out := []string{}
	for _, svc := range svcs {
		if svc.Spec.SharedEnvKeys != nil && !slices.Contains(svc.Spec.SharedEnvKeys, key) {
			continue
		}
		short := svc.Labels[kube.LabelService]
		if short == "" {
			short = strings.TrimPrefix(svc.Name, project+"-")
		}
		out = append(out, short)
	}
	sort.Strings(out)
	return out, nil
}

// UnsetKey removes one entry. No-op (rolled=0) when the key (or the
// whole Secret) doesn't exist — matches the "delete is idempotent"
// expectation for kuso secrets. When a key is actually removed, rolls
// every env that has the shared Secret attached so the removal takes
// effect on already-running pods.
func (s *Service) UnsetKey(ctx context.Context, project, key string) (UnsetResult, error) {
	ns := s.nsFor(ctx, project)
	name := SecretName(project)
	// missing tracks whether the key (or whole Secret) was absent, so we
	// can skip the dependent-env rollout — there's nothing to propagate.
	var missing bool
	if err := retry.RetryOnConflict(retry.DefaultBackoff, func() error {
		sec, err := s.read(ctx, ns, name)
		if apierrors.IsNotFound(err) {
			missing = true
			return nil
		}
		if err != nil {
			return fmt.Errorf("read shared secret: %w", err)
		}
		if sec.Data == nil {
			missing = true
			return nil
		}
		if _, ok := sec.Data[key]; !ok {
			missing = true
			return nil
		}
		missing = false
		delete(sec.Data, key)
		if _, uerr := s.Kube.Clientset.CoreV1().Secrets(ns).Update(ctx, sec, metav1.UpdateOptions{}); uerr != nil {
			return fmt.Errorf("update shared secret: %w", uerr)
		}
		return nil
	}); err != nil {
		return UnsetResult{}, err
	}
	if missing {
		return UnsetResult{Missing: true}, nil
	}
	var res UnsetResult
	if s.OnKeyRemoved != nil {
		n, err := s.OnKeyRemoved(ctx, project, key)
		if err != nil {
			return UnsetResult{}, fmt.Errorf("unsubscribe services from %q: %w", key, err)
		}
		res.Unsubscribed = n
	}
	// key "" = envFrom mounts only: OnKeyRemoved has already re-propagated
	// the per-key subscribers without the ref, which restarts them.
	rolled, err := s.rollDependentEnvs(ctx, project, ns, name, "")
	if err != nil {
		return UnsetResult{}, err
	}
	res.Rolled = rolled
	return res, nil
}

// rollDependentEnvs bumps spec.secretsRev on every KusoEnvironment in
// the project whose pods consume the named Secret via envFromSecrets or,
// when key is non-empty, via a per-key secretKeyRef to that key (a
// sharedEnvKeys subscription).
// The kusoenvironment chart projects spec.secretsRev onto the pod
// template's annotations (kuso.sislelabs.com/secrets-rev), which
// kubelet treats as a template change → rolling restart.
//
// Without this, kube's envFrom semantics leave running pods stale:
// they hold the env they were launched with, even after the backing
// Secret changes. New pods get the new value; existing ones don't.
//
// A patch error on one env doesn't stop the others; the secret write
// stands, and the misses come back as ErrRollPending.
//
// Returns the number of envs successfully rolled.
func (s *Service) rollDependentEnvs(ctx context.Context, project, ns, secretName, key string) (int, error) {
	envs, err := s.Kube.ListKusoEnvironmentsByLabels(ctx, ns, map[string]string{
		kube.LabelProject: project,
	})
	if err != nil {
		return 0, fmt.Errorf("list envs: %w", err)
	}
	rev := strconv.FormatInt(time.Now().UnixMilli(), 10)
	patch := fmt.Sprintf(`{"spec":{"secretsRev":%q}}`, rev)
	rolled := 0
	var missed []error
	for _, e := range envs {
		hasIt := slices.Contains(e.Spec.EnvFromSecrets, secretName)
		if !hasIt && key != "" {
			hasIt = slices.ContainsFunc(e.Spec.EnvVars, func(v kube.KusoEnvVar) bool {
				ref, _ := v.ValueFrom["secretKeyRef"].(map[string]any)
				return ref != nil && ref["name"] == secretName && ref["key"] == key
			})
		}
		if !hasIt {
			continue
		}
		_, perr := s.Kube.Dynamic.Resource(kube.GVREnvironments).Namespace(ns).
			Patch(ctx, e.Name, types.MergePatchType, []byte(patch), metav1.PatchOptions{})
		if perr != nil {
			missed = append(missed, fmt.Errorf("env %s: %w", e.Name, perr))
			continue
		}
		rolled++
	}
	if len(missed) > 0 {
		slog.Warn("projectsecrets: bump secretsRev failed", "project", project, "err", errors.Join(missed...))
		return rolled, fmt.Errorf("%w: %w", ErrRollPending, errors.Join(missed...))
	}
	return rolled, nil
}

func (s *Service) read(ctx context.Context, ns, name string) (*corev1.Secret, error) {
	return s.Kube.Clientset.CoreV1().Secrets(ns).Get(ctx, name, metav1.GetOptions{})
}
