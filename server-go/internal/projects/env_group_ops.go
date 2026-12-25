package projects

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"kuso/server/internal/kube"
	"kuso/server/internal/safego"
)

// Creating or deleting an env group is hundreds of API calls, more than a
// request has time for. Both run detached from their request, which waits for
// the result and gets ErrOperationPending if it comes first. What is under
// way is recorded on the project CR, so any replica can show it and the
// leader takes up what a server that died left. Every object a create makes
// carries the operation's id: a second run adopts them, a failed one removes
// them, and neither touches anything else.

// ErrOperationPending: the operation goes on in the background.
var ErrOperationPending = errors.New("projects: still running in the background")

const (
	annEnvGroupOpPrefix = kube.AnnotationEnvGroupOpPrefix
	// annEnvGroupOp is the id of the create an object belongs to.
	annEnvGroupOp = "kuso.sislelabs.com/env-group-op"
	// annEnvGroupDB marks a clone whose database on the shared server exists.
	annEnvGroupDB = "kuso.sislelabs.com/env-group-database"

	EnvGroupOpCreate = "create"
	EnvGroupOpDelete = "delete"

	OpRunning   = "running"
	OpSucceeded = "succeeded"
	OpFailed    = "failed"

	// envGroupOpKeep is how long a finished operation can be asked about.
	envGroupOpKeep = time.Hour
	maxOpNotes     = 200
)

var (
	// envGroupOpBudget bounds one run, envGroupRollbackBudget undoing it.
	envGroupOpBudget       = 10 * time.Minute
	envGroupRollbackBudget = 2 * time.Minute
	// Of the latter, how much goes to waiting for the operator to finish
	// installing the copied addons, and then to uninstall them.
	addonInstallWait = 30 * time.Second
	addonGoneWait    = time.Minute
)

// EnvGroupOperation is a create or delete of an env group: the one under way,
// or the last one for a while.
type EnvGroupOperation struct {
	ID    string `json:"id"`
	Kind  string `json:"kind"`  // "create" | "delete"
	State string `json:"state"` // "running" | "succeeded" | "failed"
	// Done and Total count the group's services.
	Done  int    `json:"done"`
	Total int    `json:"total"`
	Error string `json:"error,omitempty"`
	// Attempts counts the times a server tried to take it up and could not.
	Attempts   int        `json:"attempts,omitempty"`
	StartedAt  time.Time  `json:"startedAt"`
	FinishedAt *time.Time `json:"finishedAt,omitempty"`
}

// envGroupOp is the record on the project.
type envGroupOp struct {
	EnvGroupOperation
	Request *CreateEnvGroupRequest `json:"request,omitempty"`
	// ReadSecrets is the request's, which its JSON leaves out.
	ReadSecrets bool     `json:"readSecrets,omitempty"`
	Rewritten   []string `json:"rewritten,omitempty"`
	Warnings    []string `json:"warnings,omitempty"`
}

func envGroupOpsOf(annotations map[string]string) map[string]*envGroupOp {
	out := map[string]*envGroupOp{}
	for k, v := range annotations {
		group, ok := strings.CutPrefix(k, annEnvGroupOpPrefix)
		var op envGroupOp
		if ok && json.Unmarshal([]byte(v), &op) == nil && op.ID != "" {
			out[group] = &op
		}
	}
	return out
}

func newEnvGroupOp(kind string, total int) *envGroupOp {
	return &envGroupOp{EnvGroupOperation: EnvGroupOperation{
		ID: uuid.NewString(), Kind: kind, State: OpRunning, Total: total, StartedAt: time.Now().UTC(),
	}}
}

// saveEnvGroupOp writes the record; a project without a CR has none. An
// unfinished record of another operation is replaced only by its start.
func (s *Service) saveEnvGroupOp(ctx context.Context, project, group string, op *envGroupOp) error {
	_, err := s.Kube.UpdateKusoProjectWithRetry(ctx, s.Namespace, project, func(p *kube.KusoProject) error {
		if cur := envGroupOpsOf(p.Annotations)[group]; op.State != OpRunning && cur != nil && cur.ID != op.ID {
			return kube.ErrAbortRetry
		}
		// The project's delete waits for the operations it saw running;
		// one recorded after that would run on.
		if op.State == OpRunning && kube.ProjectDeleting(p) {
			return fmt.Errorf("%w: project %s is being deleted", ErrConflict, project)
		}
		raw, err := json.Marshal(op)
		if err != nil {
			return err
		}
		if p.Annotations == nil {
			p.Annotations = map[string]string{}
		}
		p.Annotations[annEnvGroupOpPrefix+group] = string(raw)
		return nil
	})
	if err == nil && op.State == OpRunning {
		markRecorded(ctx)
	}
	if err == nil || apierrors.IsNotFound(err) || errors.Is(err, kube.ErrAbortRetry) {
		return nil
	}
	return fmt.Errorf("record the operation: %w", err)
}

// finishEnvGroupOp records how op ended. A delete that succeeded leaves
// nothing to ask about.
func (s *Service) finishEnvGroupOp(ctx context.Context, project, group string, op *envGroupOp, cause error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	now := time.Now().UTC()
	op.State, op.FinishedAt, op.Request = OpSucceeded, &now, nil
	if cause != nil {
		op.State, op.Error = OpFailed, opErrorText(cause)
	}
	op.Rewritten, op.Warnings = op.Rewritten[:min(len(op.Rewritten), maxOpNotes)], op.Warnings[:min(len(op.Warnings), maxOpNotes)]
	var err error
	if op.Kind == EnvGroupOpDelete && cause == nil {
		err = s.dropEnvGroupOp(ctx, project, group, op.ID)
	} else {
		err = s.saveEnvGroupOp(ctx, project, group, op)
	}
	if err != nil {
		slog.WarnContext(ctx, "env group: record the end of an operation", "project", project, "group", group, "kind", op.Kind, "err", err)
	}
}

func (s *Service) dropEnvGroupOp(ctx context.Context, project, group, id string) error {
	_, err := s.Kube.UpdateKusoProjectWithRetry(ctx, s.Namespace, project, func(p *kube.KusoProject) error {
		if cur := envGroupOpsOf(p.Annotations)[group]; cur == nil || cur.ID != id {
			return kube.ErrAbortRetry
		}
		delete(p.Annotations, annEnvGroupOpPrefix+group)
		return nil
	})
	if err == nil || apierrors.IsNotFound(err) || errors.Is(err, kube.ErrAbortRetry) {
		return nil
	}
	return err
}

// opErrorText is what a caller may read of err. Kube errors name CRs and
// Secrets and stay in the log, as they do for a synchronous call.
func opErrorText(err error) string {
	for _, known := range []error{ErrInvalid, ErrConflict, ErrNotFound} {
		if errors.Is(err, known) {
			return clip(err.Error(), 500)
		}
	}
	step, _, _ := strings.Cut(err.Error(), ": ")
	return clip(step, 200) + " failed; the server's log says why"
}

func clip(s string, n int) string {
	if len(s) > n {
		return strings.ToValidUTF8(s[:n], "") + "…"
	}
	return s
}

// recordedKey carries the func a detached operation calls once it is
// recorded where a client can see it.
type recordedKey struct{}

// markRecorded tells detach the operation can now be polled.
func markRecorded(ctx context.Context) {
	if f, ok := ctx.Value(recordedKey{}).(func()); ok {
		f()
	}
}

// detach runs work to its end whatever becomes of ctx, and waits for it as
// long as ctx lasts. A caller whose ctx ends first gets ErrOperationPending,
// but only once work has recorded the operation (markRecorded) or ended: a
// client that polls right after must find it.
func detach[T any](ctx context.Context, name string, work func(context.Context) (T, error)) (T, error) {
	type result struct {
		val T
		err error
	}
	done := make(chan result, 1)
	recorded := make(chan struct{})
	var once sync.Once
	safego.Go(nil, name, func() {
		res := result{err: errors.New(name + " stopped")}
		defer func() { done <- res }()
		base := context.WithValue(context.WithoutCancel(ctx), recordedKey{}, func() { once.Do(func() { close(recorded) }) })
		wctx, cancel := context.WithTimeout(base, envGroupOpBudget)
		defer cancel()
		res.val, res.err = work(wctx)
		if res.err != nil && ctx.Err() != nil {
			slog.WarnContext(wctx, "background operation failed", "operation", name, "err", res.err)
		}
	})
	select {
	case res := <-done:
		return res.val, res.err
	case <-ctx.Done():
	}
	select {
	case res := <-done:
		return res.val, res.err
	case <-recorded:
		var zero T
		return zero, ErrOperationPending
	}
}

// opObjects finds what the create id made in the group, live.
func (s *Service) opObjects(ctx context.Context, gvr schema.GroupVersionResource, ns, project, group, id string) (map[string]*unstructured.Unstructured, error) {
	list, err := s.Kube.Dynamic.Resource(gvr).Namespace(ns).List(ctx, metav1.ListOptions{
		LabelSelector: kube.LabelSelector(map[string]string{labelProject: project, labelEnv: group}),
	})
	if err != nil {
		return nil, fmt.Errorf("list %s of %s: %w", gvr.Resource, group, err)
	}
	out := map[string]*unstructured.Unstructured{}
	for i := range list.Items {
		if u := &list.Items[i]; u.GetAnnotations()[annEnvGroupOp] == id && u.GetDeletionTimestamp() == nil {
			out[u.GetName()] = u
		}
	}
	return out, nil
}

// rollbackEnvGroup removes what the create id made. Every child is attempted
// whatever happened to the others; what stayed is in the error.
func (s *Service) rollbackEnvGroup(ctx context.Context, ns, project, group, id string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), envGroupRollbackBudget)
	defer cancel()
	var errs []error
	fail := func(kind, name string, err error) {
		if err == nil || apierrors.IsNotFound(err) {
			return
		}
		slog.WarnContext(ctx, "env-group create rollback: delete failed; resource orphaned",
			"project", project, "group", group, "ns", ns, "kind", kind, "name", name, "err", err)
		errs = append(errs, fmt.Errorf("%s %s/%s: %w", kind, ns, name, err))
	}
	each := func(gvr schema.GroupVersionResource, kind string, f func(name string, u *unstructured.Unstructured)) {
		objs, err := s.opObjects(ctx, gvr, ns, project, group, id)
		if err != nil {
			fail(kind+"List", group, err)
		}
		for name := range maps.Keys(objs) {
			f(name, objs[name])
		}
	}
	each(kube.GVRCrons, "KusoCron", func(n string, _ *unstructured.Unstructured) {
		fail("KusoCron", n, s.Kube.DeleteKusoCron(ctx, ns, n))
	})
	each(kube.GVREnvironments, "KusoEnvironment", func(n string, _ *unstructured.Unstructured) {
		fail("KusoEnvironment", n, s.Kube.DeleteKusoEnvironment(ctx, ns, n))
	})
	each(kube.GVRServices, "KusoService", func(n string, _ *unstructured.Unstructured) {
		// The copy of production's managed secret values: never leave it
		// behind ownerless.
		short := strings.TrimPrefix(n, project+"-")
		secret := kube.ServiceSecretName(project, short)
		if s.Kube.Clientset != nil {
			sec, err := s.Kube.Clientset.CoreV1().Secrets(ns).Get(ctx, secret, metav1.GetOptions{})
			fail("Secret", secret, err)
			if err == nil && sec.Labels[labelProject] == project {
				fail("Secret", secret, s.Kube.DeleteManagedSecret(ctx, ns, project, short, secret, metav1.DeleteOptions{}))
			}
		}
		fail("KusoService", n, s.Kube.DeleteKusoService(ctx, ns, n))
	})
	// The operator adds its finalizer after it has installed an addon. Before
	// that a delete takes effect at once, and what the install still makes (the
	// disk, the conn Secret) stays and refuses the next group of that name.
	ictx, stopWait := context.WithTimeout(ctx, addonInstallWait)
	defer stopWait()
	var gone []string
	each(kube.GVRAddons, "KusoAddon", func(n string, u *unstructured.Unstructured) {
		// The database and role before the CR: CleanupInstanceAddon reads
		// the CR's spec.useInstanceAddon to find the shared server.
		left := false
		if u.GetAnnotations()[annEnvGroupDB] != "" && s.CleanupInstanceAddon != nil {
			short := strings.TrimPrefix(n, project+"-")
			cerr := s.CleanupInstanceAddon(ctx, project, short)
			left = cerr != nil && !apierrors.IsNotFound(cerr)
			fail("InstanceAddon", short, cerr)
		}
		poll(ictx, func() bool {
			a, err := s.Kube.GetKusoAddon(ictx, ns, n)
			return apierrors.IsNotFound(err) || err == nil && len(a.Finalizers) > 0
		})
		err := s.Kube.DeleteKusoAddon(ctx, ns, n)
		fail("KusoAddon", n, err)
		// Its database is still there: keep the credentials that reach it.
		if !left && (err == nil || apierrors.IsNotFound(err)) {
			gone = append(gone, n)
		}
	})
	wctx, stop := context.WithTimeout(ctx, addonGoneWait)
	defer stop()
	for _, n := range gone {
		if !poll(wctx, func() bool { _, err := s.Kube.GetKusoAddon(wctx, ns, n); return apierrors.IsNotFound(err) }) {
			fail("KusoAddon", n, errors.New("the operator has not uninstalled it yet; its disk may stay behind"))
		}
		for _, err := range s.reclaimCloneAddonData(ctx, ns, n) {
			fail("CloneAddonData", n, err)
		}
	}
	// A disk goes once its pod has; the next group must not find it.
	for _, n := range gone {
		poll(wctx, func() bool { return s.addonDisksGone(wctx, ns, n) })
	}
	return errors.Join(errs...)
}

func (s *Service) addonDisksGone(ctx context.Context, ns, name string) bool {
	if s.Kube.Clientset == nil {
		return true
	}
	list, err := s.Kube.Clientset.CoreV1().PersistentVolumeClaims(ns).List(ctx, metav1.ListOptions{LabelSelector: "app.kubernetes.io/instance=" + name})
	return err == nil && len(list.Items) == 0
}

// withEnvGroupOps adds the operations recorded on the project to groups.
func (s *Service) withEnvGroupOps(ctx context.Context, project string, groups map[string]*EnvGroupSummary) {
	p, warm := s.Kube.Cache.GetKusoProject(s.Namespace, project)
	if !warm {
		var err error
		if p, err = s.Kube.GetKusoProject(ctx, s.Namespace, project); err != nil {
			return
		}
	}
	for name, rec := range envGroupOpsOf(p.Annotations) {
		g := groups[name]
		if g == nil {
			g = &EnvGroupSummary{Name: name, Project: project, Kind: "custom", Services: []string{}, Addons: []string{}, Warnings: []string{}}
			groups[name] = g
		}
		op := rec.EnvGroupOperation
		switch {
		case op.State == OpSucceeded:
			op.Done = op.Total
			g.RewrittenEnvVars, g.Warnings = rec.Rewritten, append([]string{}, rec.Warnings...)
		case op.Kind == EnvGroupOpCreate:
			op.Done = min(len(g.Services), op.Total)
		default:
			op.Done = max(op.Total-len(g.Services), 0)
		}
		g.Operation = &op
	}
}

const envGroupOpsInterval = 30 * time.Second

// RunEnvGroupOps takes up operations a server that died left running, until
// ctx ends. Leader-only.
func (s *Service) RunEnvGroupOps(ctx context.Context) {
	t := time.NewTicker(envGroupOpsInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.resumeEnvGroupOps(ctx, time.Now())
		}
	}
}

// resumeEnvGroupOps runs one pass. An operation is still under way while its
// lock is held, which its server renews.
func (s *Service) resumeEnvGroupOps(ctx context.Context, now time.Time) {
	list, err := s.Kube.ListKusoProjects(ctx, s.Namespace)
	if err != nil {
		slog.WarnContext(ctx, "env group operations: list projects", "err", err)
		return
	}
	for i := range list {
		p := &list[i]
		if kube.ProjectDeleting(p) {
			continue
		}
		for group, op := range envGroupOpsOf(p.Annotations) {
			if op.State != OpRunning {
				if op.FinishedAt == nil || now.Sub(*op.FinishedAt) > envGroupOpKeep {
					if err := s.dropEnvGroupOp(ctx, p.Name, group, op.ID); err != nil {
						slog.WarnContext(ctx, "env group operations: drop a finished one", "project", p.Name, "group", group, "err", err)
					}
				}
				continue
			}
			s.resumeEnvGroupOp(ctx, p.Name, group, op)
		}
	}
}

func (s *Service) resumeEnvGroupOp(ctx context.Context, project, group string, op *envGroupOp) {
	ctx, cancel := context.WithTimeout(ctx, envGroupOpBudget)
	defer cancel()
	var err error
	switch {
	case op.Kind == EnvGroupOpDelete:
		err = s.deleteEnvGroup(ctx, project, group, op)
	case op.Request != nil:
		_, err = s.createEnvGroup(ctx, project, *op.Request, op)
	}
	switch {
	case errors.Is(err, errOpElsewhere):
	case err != nil:
		slog.WarnContext(ctx, "env group: resumed operation failed", "project", project, "group", group, "kind", op.Kind, "err", err)
	default:
		slog.InfoContext(ctx, "env group: finished an operation another server started", "project", project, "group", group, "kind", op.Kind)
	}
}

// errOpElsewhere: the operation to take up is running, or over.
var errOpElsewhere = errors.New("the operation is under way elsewhere")

const maxResumeAttempts = 10

// resumeRefused ends a create that can't be taken up, or leaves it for the
// next pass when the reason may pass.
func (s *Service) resumeRefused(ctx context.Context, ns, project, group string, op *envGroupOp, cause error) {
	if op.Attempts++; op.Attempts < maxResumeAttempts &&
		!errors.Is(cause, ErrInvalid) && !errors.Is(cause, ErrConflict) && !errors.Is(cause, ErrNotFound) {
		sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		if err := s.saveEnvGroupOp(sctx, project, group, op); err != nil {
			slog.WarnContext(ctx, "env group: count a resume attempt", "project", project, "group", group, "err", err)
		}
		return
	}
	if err := s.rollbackEnvGroup(ctx, ns, project, group, op.ID); err != nil {
		cause = errors.Join(cause, fmt.Errorf("rollback incomplete, orphans left behind: %w", err))
	}
	s.finishEnvGroupOp(ctx, project, group, op, cause)
}

// takeUpEnvGroupOp re-reads op under its lock.
func (s *Service) takeUpEnvGroupOp(ctx context.Context, project, group string, op *envGroupOp) error {
	p, err := s.Kube.GetKusoProject(ctx, s.Namespace, project)
	if err != nil {
		return err
	}
	if cur := envGroupOpsOf(p.Annotations)[group]; cur == nil || cur.ID != op.ID || cur.State != OpRunning {
		return errOpElsewhere
	}
	return nil
}
