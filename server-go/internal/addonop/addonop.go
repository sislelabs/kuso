// Package addonop keeps operations on one addon's data apart. A restore, a
// dump, a copy, a password change and a restart each assume the others are
// not under way, and they are started by different packages, on any replica.
//
// Two things are kept. The lock (a Secret, <addon>-operation) is held by
// whoever is starting an operation or, for the ones a server does itself,
// is in the middle of one. What outlives its request is read off the cluster
// (Running). Begin takes the first and refuses by the second.
package addonop

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes"

	"kuso/server/internal/kube"
	"kuso/server/internal/pitr"
)

// Op is an operation on one addon.
type Op string

const (
	Rotate   Op = "credential change"
	Restore  Op = "restore"
	Backup   Op = "backup"
	Copy     Op = "upgrade copy"
	Switch   Op = "upgrade switch"
	Rollback Op = "upgrade rollback"
	Image    Op = "image update"
	PITR     Op = "point-in-time recovery change"
	Resize   Op = "change that restarts it"
	Restart  Op = "restart"
	Create   Op = "create"
	Delete   Op = "delete"
	Purge    Op = "delete with its data"
	// Migrate is a service's release or preview migration using the addon.
	Migrate Op = "migration"
)

// blockedBy lists, per operation, what it may not start next to. A missing
// pair is allowed. See TestMatrix.
var blockedBy = map[Op][]Op{
	// A dump or copy logs in again for every database.
	Rotate:  {Restore, Backup, Copy, Switch, Image, Migrate},
	Restore: {Rotate, Restore, Backup, Copy, Switch, Image, Migrate},
	// Two dumps read two snapshots. A copy's target is nothing to keep, but
	// its source is.
	Backup: {Rotate, Restore, Switch, Image},
	Copy:   {Rotate, Restore, Copy, Switch, Image, Migrate},
	// Making the source read-only disconnects its clients.
	Switch:   {Rotate, Restore, Backup, Copy, Switch, Image, Migrate},
	Rollback: {Rotate, Restore, Backup, Image, Migrate},
	Image:    {Rotate, Restore, Backup, Copy, Switch, Image, Migrate},
	PITR:     {Rotate, Restore, Switch, Image},
	Resize:   {Rotate, Restore, Backup, Copy, Switch, Image, Migrate},
	Restart:  {Rotate, Restore, Copy, Switch, Image},
	// A Job of the addon that had this name before.
	Create: {Rotate, Restore},
	// The data is kept and may be reattached, so it has to be whole.
	Delete: {Rotate, Restore, Switch, Image},
	Purge:  {Switch},
	// Two services may migrate one database; their own hooks serialise them.
	Migrate: {Rotate, Restore, Switch, Image},
}

// ErrBusy says what is in the way.
var ErrBusy = errors.New("addon is busy")

const (
	// LockSuffix ends the lock Secret's name.
	LockSuffix = "-operation"

	lockLabel = "kuso.sislelabs.com/addon-operation"
	annOp     = "kuso.sislelabs.com/operation"
	annUntil  = "kuso.sislelabs.com/operation-until"
	annHolder = "kuso.sislelabs.com/operation-holder"

	labelRole   = "kuso.sislelabs.com/role"
	labelAddon  = "kuso.sislelabs.com/addon"
	labelSource = "kuso.sislelabs.com/source-addon"
	labelClone  = "kuso.sislelabs.com/clone-addon"
	labelDest   = "kuso.sislelabs.com/restore-dest"

	// StartTTL is the hold of an operation that is over, or has left
	// something Running sees, when its request ends.
	StartTTL = 2 * time.Minute
)

// Guard reads the cluster for one caller.
type Guard struct {
	Clientset kubernetes.Interface
	Addons    Addons
}

// Addons reads addons as the apiserver has them.
type Addons interface {
	// Get returns nil for one that doesn't exist.
	Get(ctx context.Context, ns, name string) (*kube.KusoAddon, error)
	// InProject lists project's addons in ns, "" for every namespace.
	InProject(ctx context.Context, ns, project string) ([]kube.KusoAddon, error)
	// On lists the databases on the shared server registered as server.
	On(ctx context.Context, server string) ([]kube.KusoAddon, error)
}

// For is the Guard of a kube client.
func For(k *kube.Client) Guard {
	if k.Dynamic == nil {
		return Guard{Clientset: k.Clientset, Addons: List(nil)}
	}
	return Guard{Clientset: k.Clientset, Addons: liveAddons{k}}
}

type liveAddons struct{ k *kube.Client }

func (l liveAddons) Get(ctx context.Context, ns, name string) (*kube.KusoAddon, error) {
	a, err := l.k.GetKusoAddon(ctx, ns, name)
	if apierrors.IsNotFound(err) {
		return nil, nil
	}
	return a, err
}

func (l liveAddons) InProject(ctx context.Context, ns, project string) ([]kube.KusoAddon, error) {
	crs, err := l.k.LiveProjectCRs(ctx, kube.GVRAddons, ns, project)
	if err != nil {
		return nil, err
	}
	return decode(crs)
}

func (l liveAddons) On(ctx context.Context, server string) ([]kube.KusoAddon, error) {
	var crs []unstructured.Unstructured
	err := l.k.EachLive(ctx, kube.GVRAddons, "", func(u *unstructured.Unstructured) error {
		if on, _, _ := unstructured.NestedString(u.Object, "spec", "useInstanceAddon"); on == server {
			crs = append(crs, *u)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return decode(crs)
}

func decode(crs []unstructured.Unstructured) ([]kube.KusoAddon, error) {
	out := make([]kube.KusoAddon, len(crs))
	for i := range crs {
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(crs[i].Object, &out[i]); err != nil {
			return nil, fmt.Errorf("decode addon %s: %w", crs[i].GetName(), err)
		}
	}
	return out, nil
}

// List is Addons over addons already read.
type List []kube.KusoAddon

func (l List) Get(_ context.Context, ns, name string) (*kube.KusoAddon, error) {
	for i := range l {
		if l[i].Namespace == ns && l[i].Name == name {
			return &l[i], nil
		}
	}
	return nil, nil
}

func (l List) InProject(_ context.Context, ns, project string) ([]kube.KusoAddon, error) {
	return l.where(func(a *kube.KusoAddon) bool {
		return (ns == "" || a.Namespace == ns) && (a.Spec.Project == project || a.Labels[kube.LabelProject] == project)
	}), nil
}

func (l List) On(_ context.Context, server string) ([]kube.KusoAddon, error) {
	return l.where(func(a *kube.KusoAddon) bool { return a.Spec.UseInstanceAddon == server }), nil
}

func (l List) where(ok func(*kube.KusoAddon) bool) []kube.KusoAddon {
	var out []kube.KusoAddon
	for i := range l {
		if ok(&l[i]) {
			out = append(out, l[i])
		}
	}
	return out
}

// Activity is an operation seen running.
type Activity struct {
	Op   Op
	What string
}

// Lock is a held lock.
type Lock struct {
	cs kubernetes.Interface
	// mu guards sec while Keep renews it.
	mu  sync.Mutex
	sec *corev1.Secret
	// inner: part of an operation that holds the lock already.
	inner bool
}

type heldKey struct{ ns, name string }

// Holding makes locks of the same addon taken under ctx part of l.
func (l *Lock) Holding(ctx context.Context) context.Context {
	if l == nil {
		return ctx
	}
	sec := l.secret()
	return context.WithValue(ctx, heldKey{sec.Namespace, strings.TrimSuffix(sec.Name, LockSuffix)}, l)
}

func (l *Lock) secret() *corev1.Secret {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.sec
}

// Begin takes the addon's lock for op and checks that nothing runs which op
// may not run next to. ErrBusy otherwise. The addon may not exist (Create).
func (g Guard) Begin(ctx context.Context, ns, name string, op Op, ttl time.Duration) (*Lock, error) {
	l, err := g.Lock(ctx, ns, name, op, ttl)
	if err != nil {
		return nil, err
	}
	if err := g.Check(ctx, ns, name, op); err != nil {
		l.Release(ctx)
		return nil, err
	}
	return l, nil
}

// BeginWait is Begin, waiting for what is in the way until ctx ends or wait
// is over.
func (g Guard) BeginWait(ctx context.Context, ns, name string, op Op, ttl, wait, every time.Duration) (*Lock, error) {
	deadline := time.Now().Add(wait)
	for {
		l, err := g.Begin(ctx, ns, name, op, ttl)
		if !errors.Is(err, ErrBusy) || time.Now().Add(every).After(deadline) {
			return l, err
		}
		select {
		case <-ctx.Done():
			return nil, errors.Join(err, ctx.Err())
		case <-time.After(every):
		}
	}
}

// Check is the second half of Begin.
func (g Guard) Check(ctx context.Context, ns, name string, op Op) error {
	if len(blockedBy[op]) == 0 {
		return nil
	}
	running, err := g.Running(ctx, ns, name)
	if err != nil {
		return err
	}
	for _, a := range running {
		if slices.Contains(blockedBy[op], a.Op) {
			return fmt.Errorf("%w: no %s of %s now: %s", ErrBusy, op, name, a.What)
		}
	}
	return nil
}

// Blocked is Check that also counts whoever holds the addon's lock, for a
// caller that does not take it.
func (g Guard) Blocked(ctx context.Context, ns, name string, op Op) error {
	sec, err := g.Clientset.CoreV1().Secrets(ns).Get(ctx, name+LockSuffix, metav1.GetOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("read operation lock: %w", err)
	}
	if err == nil && held(sec) && slices.Contains(blockedBy[op], Op(sec.Annotations[annOp])) {
		return fmt.Errorf("%w: a %s of %s is under way", ErrBusy, sec.Annotations[annOp], name)
	}
	return g.Check(ctx, ns, name, op)
}

// Lock takes the lock alone. For finishing an operation that was cut off,
// and for names that are no addon's (an environment's volumes).
func (g Guard) Lock(ctx context.Context, ns, name string, op Op, ttl time.Duration) (*Lock, error) {
	if l, ok := ctx.Value(heldKey{ns, name}).(*Lock); ok {
		return &Lock{cs: l.cs, sec: l.secret(), inner: true}, nil
	}
	secrets := g.Clientset.CoreV1().Secrets(ns)
	want := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name: name + LockSuffix, Namespace: ns,
			Labels: map[string]string{lockLabel: "true", "app.kubernetes.io/managed-by": "kuso-server"},
			Annotations: map[string]string{
				annOp: string(op), annUntil: time.Now().Add(ttl).UTC().Format(time.RFC3339Nano), annHolder: uuid.NewString(),
			},
		},
		Type: corev1.SecretTypeOpaque,
	}
	if proc := Process(); proc != "" && ttl == KeepTTL {
		want.Annotations[annProc] = proc
	}
	got, err := secrets.Create(ctx, want, metav1.CreateOptions{})
	if apierrors.IsAlreadyExists(err) {
		var cur *corev1.Secret
		cur, err = secrets.Get(ctx, want.Name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			return nil, fmt.Errorf("%w: another operation on %s has just ended; try again", ErrBusy, name)
		}
		if err != nil {
			return nil, fmt.Errorf("read operation lock: %w", err)
		}
		if cur.Labels[lockLabel] == "" {
			return nil, fmt.Errorf("take operation lock: Secret %s exists and is not kuso's", want.Name)
		}
		if held(cur) && !ProcessGone(ctx, g.Clientset, cur.Annotations[annProc]) {
			return nil, fmt.Errorf("%w: a %s of %s is under way", ErrBusy, cur.Annotations[annOp], name)
		}
		want.ResourceVersion = cur.ResourceVersion
		got, err = secrets.Update(ctx, want, metav1.UpdateOptions{})
		if apierrors.IsConflict(err) || apierrors.IsNotFound(err) {
			return nil, fmt.Errorf("%w: another operation on %s was started just before", ErrBusy, name)
		}
	}
	if err != nil {
		return nil, fmt.Errorf("take operation lock: %w", err)
	}
	return &Lock{cs: g.Clientset, sec: got}, nil
}

// Release gives the lock back. Safe on nil and after its time ran out.
func (l *Lock) Release(ctx context.Context) {
	if l == nil || l.inner {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	l.mu.Lock()
	defer l.mu.Unlock()
	drop := func() error {
		return l.cs.CoreV1().Secrets(l.sec.Namespace).Delete(ctx, l.sec.Name, metav1.DeleteOptions{
			Preconditions: &metav1.Preconditions{UID: &l.sec.UID, ResourceVersion: &l.sec.ResourceVersion},
		})
	}
	err := drop()
	if apierrors.IsConflict(err) && l.refresh(ctx) {
		err = drop()
	}
	if err != nil && !apierrors.IsNotFound(err) && !apierrors.IsConflict(err) {
		slog.WarnContext(ctx, "addon operation: drop lock; it runs out on its own", "lock", l.sec.Namespace+"/"+l.sec.Name, "err", err)
	}
}

// KeepTTL is the hold of a lock kept by Keep: how long after its server died
// it is free again.
const KeepTTL = 2 * time.Minute

// Keep renews a lock taken for KeepTTL until stop. The context ends when the
// lock is lost, so the work under it must stop.
func (l *Lock) Keep(ctx context.Context) (_ context.Context, stop func()) {
	if l == nil || l.inner {
		return ctx, func() {}
	}
	ctx, cancel := context.WithCancelCause(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		until := time.Now().Add(KeepTTL)
		t := time.NewTicker(KeepTTL / 6)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
			next := time.Now().Add(KeepTTL)
			err := l.setUntil(ctx, next)
			if err == nil {
				until = next
				continue
			}
			if apierrors.IsConflict(err) || apierrors.IsNotFound(err) || time.Now().Add(KeepTTL/6).After(until) {
				cancel(fmt.Errorf("lost the operation lock: %w", err))
				return
			}
		}
	}()
	return ctx, func() { cancel(nil); <-done }
}

func (l *Lock) setUntil(ctx context.Context, until time.Time) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	write := func() error {
		upd := l.sec.DeepCopy()
		metav1.SetMetaDataAnnotation(&upd.ObjectMeta, annUntil, until.UTC().Format(time.RFC3339Nano))
		got, err := l.cs.CoreV1().Secrets(upd.Namespace).Update(ctx, upd, metav1.UpdateOptions{})
		if err == nil {
			l.sec = got
		}
		return err
	}
	err := write()
	if apierrors.IsConflict(err) && l.refresh(ctx) {
		err = write()
	}
	return err
}

// refresh re-reads the lock after a conflict and reports whether it is still
// this holder's: a write of its own whose answer was lost conflicts with the
// next one. Called with mu held.
func (l *Lock) refresh(ctx context.Context) bool {
	cur, err := l.cs.CoreV1().Secrets(l.sec.Namespace).Get(ctx, l.sec.Name, metav1.GetOptions{})
	if err != nil || cur.UID != l.sec.UID || cur.Annotations[annHolder] == "" || cur.Annotations[annHolder] != l.sec.Annotations[annHolder] {
		return false
	}
	l.sec = cur
	return true
}

// Abandon frees the lock and leaves it behind, for Abandoned to find: the
// operation was cut off and has to be finished.
func (l *Lock) Abandon(ctx context.Context) {
	if l == nil || l.inner {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	_ = l.setUntil(ctx, time.Now().Add(-time.Second))
}

// Abandoned reports whether an op of the addon was cut off and nobody has
// taken it up since.
func (g Guard) Abandoned(ctx context.Context, ns, name string, op Op) (bool, error) {
	sec, err := g.Clientset.CoreV1().Secrets(ns).Get(ctx, name+LockSuffix, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read operation lock: %w", err)
	}
	return sec.Annotations[annOp] == string(op) && !held(sec), nil
}

// IsLock reports whether sec is an operation's lock.
func IsLock(sec *corev1.Secret) bool { return sec.Labels[lockLabel] != "" }

// DataJobs names the unfinished Jobs, in every namespace, that a restart of
// the node under them or under their database would leave half done.
func DataJobs(ctx context.Context, cs kubernetes.Interface) ([]string, error) {
	list, err := cs.BatchV1().Jobs(metav1.NamespaceAll).List(ctx, metav1.ListOptions{
		LabelSelector: labelRole + " in (restore,volume-restore,addon-upgrade,release)",
	})
	if err != nil {
		return nil, fmt.Errorf("list jobs: %w", err)
	}
	var out []string
	for i := range list.Items {
		if j := &list.Items[i]; j.DeletionTimestamp == nil && !finished(j) {
			out = append(out, j.Namespace+"/"+j.Name)
		}
	}
	return out, nil
}

func held(sec *corev1.Secret) bool {
	until, err := time.Parse(time.RFC3339Nano, sec.Annotations[annUntil])
	return err == nil && time.Now().Before(until)
}

// Running lists what is under way on the addon, apart from what only its
// lock says.
func (g Guard) Running(ctx context.Context, ns, name string) ([]Activity, error) {
	self, err := g.Addons.Get(ctx, ns, name)
	if err != nil {
		return nil, fmt.Errorf("read addon: %w", err)
	}
	out, err := g.jobs(ctx, ns, name, self)
	if err != nil {
		return nil, err
	}
	if self == nil {
		return out, nil
	}
	project := self.Spec.Project
	if project == "" {
		project = self.Labels[kube.LabelProject]
	}
	siblings, err := g.Addons.InProject(ctx, ns, project)
	if err != nil {
		return nil, fmt.Errorf("list addons: %w", err)
	}
	out = append(out, upgrades(self, siblings)...)
	if self.Spec.RestoreFrom != nil {
		what, err := g.pitrRestoring(ctx, ns, self)
		if err != nil {
			return nil, err
		}
		if what != "" {
			out = append(out, Activity{Restore, what})
		}
	}
	// A database on the shared server shares that server's fate, both ways.
	switch {
	case self.Spec.UseInstanceAddon != "":
		servers, err := g.Addons.InProject(ctx, "", pitr.InstanceProject)
		if err != nil {
			return nil, fmt.Errorf("list addons: %w", err)
		}
		for i := range servers {
			if srv := &servers[i]; shortName(srv) == self.Spec.UseInstanceAddon {
				sec, err := g.Clientset.CoreV1().Secrets(srv.Namespace).Get(ctx, srv.Name+LockSuffix, metav1.GetOptions{})
				if err != nil && !apierrors.IsNotFound(err) {
					return nil, fmt.Errorf("read operation lock: %w", err)
				}
				if op := Op(""); err == nil && held(sec) {
					op = Op(sec.Annotations[annOp])
					out = append(out, Activity{op, fmt.Sprintf("a %s of the shared server %s is under way", op, srv.Name)})
				}
				// The lock ends when the operation's Job exists.
				more, err := g.jobs(ctx, srv.Namespace, srv.Name, srv)
				if err != nil {
					return nil, err
				}
				out = append(out, more...)
			}
		}
	case isInstanceServer(self):
		tenants, err := g.Addons.On(ctx, shortName(self))
		if err != nil {
			return nil, fmt.Errorf("list addons: %w", err)
		}
		for i := range tenants {
			t := &tenants[i]
			more, err := g.jobs(ctx, t.Namespace, t.Name, t)
			if err != nil {
				return nil, err
			}
			sec, err := g.Clientset.CoreV1().Secrets(t.Namespace).Get(ctx, t.Name+LockSuffix, metav1.GetOptions{})
			if err != nil && !apierrors.IsNotFound(err) {
				return nil, fmt.Errorf("read operation lock: %w", err)
			}
			if err == nil && held(sec) {
				op := Op(sec.Annotations[annOp])
				more = append(more, Activity{op, fmt.Sprintf("a %s of %s, which lives on it, is under way", op, t.Name)})
			}
			out = append(out, more...)
		}
	}
	return out, nil
}

func isInstanceServer(a *kube.KusoAddon) bool {
	return a.Spec.Project == pitr.InstanceProject || a.Labels[kube.LabelProject] == pitr.InstanceProject
}

func shortName(a *kube.KusoAddon) string { return strings.TrimPrefix(a.Name, a.Spec.Project+"-") }

// jobs classifies the unfinished Jobs that use the addon.
func (g Guard) jobs(ctx context.Context, ns, name string, self *kube.KusoAddon) ([]Activity, error) {
	var out []Activity
	err := kube.EachJob(ctx, g.Clientset, ns, func(j *batchv1.Job) {
		if j.DeletionTimestamp != nil || finished(j) {
			return
		}
		if op := classify(j, name, self); op != "" {
			out = append(out, Activity{op, fmt.Sprintf("%s job %s is running; wait for it to finish, or delete it", op, j.Name)})
		}
	})
	return out, err
}

func classify(j *batchv1.Job, name string, self *kube.KusoAddon) Op {
	for _, o := range j.OwnerReferences {
		if o.Kind == "CronJob" && o.Name == name+"-backup" {
			return Backup
		}
	}
	names := []string{name}
	project := j.Labels[kube.LabelProject]
	if self != nil {
		project = self.Spec.Project
		names = append(names, shortName(self))
	}
	is := func(label string) bool {
		v := j.Labels[label]
		// Short names only mean something within their project.
		return v != "" && slices.Contains(names, v) && (v == name || j.Labels[kube.LabelProject] == project)
	}
	switch j.Labels[labelRole] {
	case "restore":
		if dest := j.Labels[labelDest]; dest == name || (dest == "" && is(labelAddon)) {
			return Restore
		}
	case "snapshot":
		if is(labelAddon) {
			return Backup
		}
	case "addon-upgrade":
		if j.Labels[labelSource] == name {
			return Copy
		}
		for _, o := range j.OwnerReferences {
			if o.Kind == "KusoAddon" && o.Name == name {
				return Copy
			}
		}
	case "preview-seed":
		if is(labelClone) {
			return Restore
		}
		if is(labelSource) {
			return Backup
		}
	case "preview-migrate", "release":
		conn := name + "-conn"
		for _, cs := range [][]corev1.Container{j.Spec.Template.Spec.InitContainers, j.Spec.Template.Spec.Containers} {
			for k := range cs {
				if usesSecret(&cs[k], conn) {
					return Migrate
				}
			}
		}
	}
	return ""
}

func usesSecret(c *corev1.Container, name string) bool {
	for _, f := range c.EnvFrom {
		if f.SecretRef != nil && f.SecretRef.Name == name {
			return true
		}
	}
	for _, e := range c.Env {
		if e.ValueFrom != nil && e.ValueFrom.SecretKeyRef != nil && e.ValueFrom.SecretKeyRef.Name == name {
			return true
		}
	}
	return false
}

func finished(j *batchv1.Job) bool {
	for _, c := range j.Status.Conditions {
		if (c.Type == batchv1.JobComplete || c.Type == batchv1.JobFailed) && c.Status == corev1.ConditionTrue {
			return true
		}
	}
	return j.Status.CompletionTime != nil
}

// JobName is "<addon>-<what>-<seconds>", with a long addon name cut so that
// the result still fits a Job's 63 characters and stays the addon's own.
func JobName(addon, what string, at time.Time) string {
	suffix := "-" + what + "-" + strconv.FormatInt(at.Unix(), 10)
	if len(addon)+len(suffix) <= 63 {
		return addon + suffix
	}
	sum := sha256.Sum256([]byte(addon))
	h := "-" + hex.EncodeToString(sum[:])[:8]
	return strings.TrimRight(addon[:63-len(suffix)-len(h)], "-.") + h + suffix
}

// upgrades reads the Postgres upgrades the addon is a side of.
func upgrades(self *kube.KusoAddon, all []kube.KusoAddon) []Activity {
	var out []Activity
	for i := range all {
		t := &all[i]
		if t.Namespace != self.Namespace {
			continue
		}
		var st struct{ Phase, Source string }
		if raw := t.Annotations[kube.AnnotationPGUpgrade]; raw == "" || json.Unmarshal([]byte(raw), &st) != nil {
			continue
		}
		if t.Name != self.Name && st.Source != self.Name {
			continue
		}
		if op := UpgradePhase(st.Phase); op != "" {
			out = append(out, Activity{op, fmt.Sprintf("the upgrade of %s into %s is %s", st.Source, t.Name, st.Phase)})
		}
	}
	return out
}

// UpgradePhase is what a pgupgrade phase amounts to, "" for a settled one.
func UpgradePhase(phase string) Op {
	switch phase {
	case "starting", "copying":
		return Copy
	case "freezing", "final-copying", "switching", "rolling-back":
		return Switch
	}
	return ""
}

// pitrRestoring says what a point-in-time restore still filling a is doing.
func (g Guard) pitrRestoring(ctx context.Context, ns string, a *kube.KusoAddon) (string, error) {
	if time.Since(a.CreationTimestamp.Time) > pitrRestoreBudget {
		return "", nil
	}
	res, err := pitr.RestoreStatus(ctx, &kube.Client{Clientset: g.Clientset}, ns, a)
	if err != nil || res.Phase != pitr.RestoreRunning {
		return "", err
	}
	return fmt.Sprintf("the point-in-time restore that fills %s is running: %s", a.Name, res.Message), nil
}

// pitrRestoreBudget bounds how long a restore that never reports back counts
// as running.
const pitrRestoreBudget = 24 * time.Hour
