package projects

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"kuso/server/internal/addonop"
	"kuso/server/internal/kube"
)

const (
	hostChange addonop.Op = "domain change"

	// hostChangesSecret lists the domain changes of the last hostChangeAge,
	// far longer than an informer lags behind.
	hostChangesSecret = "kuso-host-changes"
	hostChangeAge     = 5 * time.Minute
)

// hostNote says that a host of an environment was about to change.
type hostNote struct {
	Namespace string    `json:"namespace"`
	Env       string    `json:"env"`
	Host      string    `json:"host"`
	At        time.Time `json:"at"`
}

func (n hostNote) key() string { return hostSum(n.Namespace + "/" + n.Env + "/" + n.Host) }

func hostSum(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:8])
}

// hostHold is what the holder of lockHosts knows: the parent domains it holds,
// the hosts it noted itself and the notes others left before it.
type hostHold struct {
	parents map[string]bool
	own     map[string]bool
	recent  []hostNote
}

type hostHoldKey struct{}

// lockHosts keeps the check that a host is free and the write that gives it
// to env (or takes it away) together, on every replica: two projects adding
// one host at the same moment both found it free. A wildcard covers one label,
// so all hosts that can overlap have the same parent domain, and that is what
// is locked. Take it before the service lock.
func (s *Service) lockHosts(ctx context.Context, ns, env string, hosts ...string) (context.Context, func(), error) {
	outer, _ := ctx.Value(hostHoldKey{}).(*hostHold)
	if outer == nil {
		outer = &hostHold{}
	}
	var parents []string
	var notes []hostNote
	for _, h := range hosts {
		h = strings.ToLower(strings.TrimSpace(h))
		_, parent, ok := strings.Cut(h, ".")
		if !ok {
			parent = h
		}
		parents = append(parents, parent)
		note := hostNote{Namespace: ns, Env: env, Host: h, At: time.Now().UTC()}
		if !outer.own[note.key()] {
			notes = append(notes, note)
		}
	}
	if len(notes) == 0 {
		return ctx, func() {}, nil
	}
	slices.Sort(parents)
	var unlocks []func()
	unlock := func() {
		for _, u := range slices.Backward(unlocks) {
			u()
		}
	}
	parents = slices.DeleteFunc(slices.Compact(parents), func(p string) bool { return outer.parents[p] })
	for _, parent := range parents {
		leave, err := s.queueForHosts(ctx, parent)
		if err != nil {
			unlock()
			return ctx, nil, err
		}
		unlocks = append(unlocks, leave)
		held, done, err := s.lockEnv(ctx, s.Namespace, "host-"+hostSum(parent), hostChange)
		if err != nil {
			unlock()
			if errors.Is(err, addonop.ErrBusy) {
				return ctx, nil, fmt.Errorf("%w: another domain under %s is being changed; try again", ErrConflict, parent)
			}
			return ctx, nil, err
		}
		ctx, unlocks = held, append(unlocks, done)
	}
	hold, err := s.noteHosts(ctx, notes)
	if err != nil {
		unlock()
		return ctx, nil, fmt.Errorf("note domain change: %w", err)
	}
	maps.Copy(hold.own, outer.own)
	maps.Copy(hold.parents, outer.parents)
	for _, p := range parents {
		hold.parents[p] = true
	}
	return context.WithValue(ctx, hostHoldKey{}, hold), unlock, nil
}

// queueForHosts lets one change of a parent domain at a time go for its lock:
// the others on this replica would only keep asking the apiserver for it.
func (s *Service) queueForHosts(ctx context.Context, parent string) (leave func(), err error) {
	v, _ := s.hostQueues.LoadOrStore(parent, make(chan struct{}, 1))
	queue := v.(chan struct{})
	select {
	case queue <- struct{}{}:
		return func() { <-queue }, nil
	default:
	}
	timeout := time.NewTimer(envLockWait)
	defer timeout.Stop()
	select {
	case queue <- struct{}{}:
		return func() { <-queue }, nil
	case <-ctx.Done():
	case <-timeout.C:
	}
	return nil, fmt.Errorf("%w: another domain under %s is being changed; try again", ErrConflict, parent)
}

// lockServiceHosts is lockHosts for the environment that serves the domains of
// a service.
func (s *Service) lockServiceHosts(ctx context.Context, project, service string, hosts ...string) (context.Context, func(), error) {
	ns, err := s.namespaceFor(ctx, project)
	if err != nil {
		return ctx, nil, err
	}
	service, env := s.envTarget(ctx, project, service, "production")
	return s.lockHosts(ctx, ns, envCRNameFor(project, service, env), hosts...)
}

// noteHosts reads the notes of the holders before and adds its own, before
// anything is written.
func (s *Service) noteHosts(ctx context.Context, notes []hostNote) (*hostHold, error) {
	hold := &hostHold{parents: map[string]bool{}, own: map[string]bool{}}
	if s.Kube == nil || s.Kube.Clientset == nil {
		return hold, nil
	}
	secrets := s.Kube.Clientset.CoreV1().Secrets(s.Namespace)
	sec, err := secrets.Get(ctx, hostChangesSecret, metav1.GetOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		return nil, err
	}
	missing := err != nil
	data := map[string]any{}
	if !missing {
		for k, raw := range sec.Data {
			var n hostNote
			if json.Unmarshal(raw, &n) != nil || time.Since(n.At) > hostChangeAge {
				data[k] = nil
				continue
			}
			hold.recent = append(hold.recent, n)
		}
	}
	for _, n := range notes {
		raw, err := json.Marshal(n)
		if err != nil {
			return nil, err
		}
		data[n.key()], hold.own[n.key()] = raw, true
	}
	if missing {
		_, err := secrets.Create(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: hostChangesSecret}}, metav1.CreateOptions{})
		if err != nil && !apierrors.IsAlreadyExists(err) {
			return nil, err
		}
	}
	// Each holder patches only its own keys, so holders of other domains
	// don't conflict.
	patch, err := json.Marshal(map[string]any{"data": data})
	if err != nil {
		return nil, err
	}
	_, err = secrets.Patch(ctx, hostChangesSecret, types.MergePatchType, patch, metav1.PatchOptions{})
	return hold, err
}

// envsOverlapping is EnvsOverlapping that, under lockHosts, includes what the
// holders before wrote, which the informer may not have yet.
func (s *Service) envsOverlapping(ctx context.Context, hosts ...string) ([]kube.KusoEnvironment, error) {
	envs, err := EnvsOverlapping(ctx, s.Kube, hosts...)
	hold, _ := ctx.Value(hostHoldKey{}).(*hostHold)
	if err != nil || hold == nil {
		return envs, err
	}
	read := map[string]bool{}
	for _, n := range hold.recent {
		if id := n.Namespace + "/" + n.Env; hostOverlaps(n.Host, hosts) && !read[id] {
			read[id] = true
			live, err := s.envOrNil(ctx, n.Namespace, n.Env)
			if err != nil {
				return nil, err
			}
			envs = slices.DeleteFunc(envs, func(e kube.KusoEnvironment) bool { return e.Namespace == n.Namespace && e.Name == n.Env })
			if live != nil {
				envs = append(envs, *live)
			}
		}
	}
	return envs, nil
}
