// Package pgupgrade moves a Postgres addon onto a new one: a newer major
// version, a bigger disk, another variant or an HA cluster. It copies into a new addon,
// compares the two, and only on request makes the source read-only, copies
// once more and points every service at the new addon. The source is never
// deleted, so the switch can be undone.
package pgupgrade

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/addonop"
	"kuso/server/internal/addons"
	"kuso/server/internal/audit"
	"kuso/server/internal/backup"
	"kuso/server/internal/kube"
	"kuso/server/internal/pitr"
)

const (
	// stateAnnotation, on the new addon, holds its State as JSON.
	stateAnnotation = kube.AnnotationPGUpgrade
	jobRole         = "addon-upgrade"
)

// Phases, in order. Every "-ing" phase is the server's to finish.
const (
	Starting     = "starting"      // waiting for the new database
	Copying      = "copying"       // copying, the source still in use
	Copied       = "copied"        // ready to switch
	Failed       = "failed"        // the copy failed
	Freezing     = "freezing"      // making the source read-only
	FinalCopying = "final-copying" // copying the read-only source
	Switching    = "switching"     // moving the services
	Switched     = "switched"      // done; the source is kept, read-only
	SwitchFailed = "switch-failed" // nothing moved, the source is writable or about to be (View.SourceReadOnly)
	RollingBack  = "rolling-back"  // moving the services back
	RolledBack   = "rolled-back"   // the source is in use again
)

// Busy reports whether the server is still working on a phase.
func Busy(phase string) bool {
	switch phase {
	case Starting, Copying, Freezing, FinalCopying, Switching, RollingBack:
		return true
	}
	return false
}

// frozen: phases in which the source must be read-only.
func frozen(phase string) bool {
	switch phase {
	case Freezing, FinalCopying, Switching, Switched:
		return true
	}
	return false
}

// State is what is recorded on the new addon.
type State struct {
	Phase string `json:"phase"`
	// Source is the CR name of the addon being copied.
	Source  string    `json:"source"`
	Job     string    `json:"job,omitempty"`
	Since   time.Time `json:"since"`
	Message string    `json:"message,omitempty"`
	Tables  *int64    `json:"tables,omitempty"`
	Rows    *int64    `json:"rows,omitempty"`
	// Drift: the live source changed while it was copied.
	Drift    bool     `json:"drift,omitempty"`
	Services []string `json:"services,omitempty"`
	Warnings []string `json:"warnings,omitempty"`
	// HoldsData: services have used the new addon since the last copy into
	// it, so another copy would erase what only it has.
	HoldsData bool `json:"holdsData,omitempty"`
	// Snapshot is the backup Job the next step waits for.
	Snapshot string `json:"snapshot,omitempty"`
}

// holdsData also covers a state saved before HoldsData was recorded.
func holdsData(st State) bool {
	switch st.Phase {
	case Switching, Switched, RollingBack, RolledBack:
		return true
	}
	return st.HoldsData
}

// View is State plus what a client needs to act on it.
type View struct {
	State
	SourceAddon   string `json:"sourceAddon"`
	TargetAddon   string `json:"targetAddon"`
	SourceVersion string `json:"sourceVersion"`
	TargetVersion string `json:"targetVersion"`
	TargetHA      bool   `json:"targetHA,omitempty"`
	Busy          bool   `json:"busy"`
	// SourceReadOnly: the source takes no writes now.
	SourceReadOnly bool `json:"sourceReadOnly,omitempty"`
	// Blockers must be gone before a switch.
	Blockers []string `json:"blockers"`
}

// Switcher moves services between addons (projects.Service).
type Switcher interface {
	SwitchAddon(ctx context.Context, project, from, to string) ([]string, error)
}

// Addons is what it needs of addons.Service.
type Addons interface {
	GetOwned(ctx context.Context, project, name string) (*kube.KusoAddon, error)
	List(ctx context.Context, project string) ([]kube.KusoAddon, error)
	AddUpgradeTarget(ctx context.Context, project string, src *kube.KusoAddon, t addons.UpgradeTarget) (*kube.KusoAddon, error)
	UpgradeBlockers(ctx context.Context, project string, src *kube.KusoAddon) ([]string, error)
	EnvsReading(ctx context.Context, project, addonCR string) ([]string, error)
	SetReadOnly(ctx context.Context, ns, fqn string, on bool) error
	SetStandby(ctx context.Context, ns, fqn string, on bool) error
	HAReady(ctx context.Context, ns, fqn string) (bool, error)
	PrepareHATarget(ctx context.Context, ns, src, dst string) error
}

type Service struct {
	Kube     *kube.Client
	Addons   Addons
	Switcher Switcher
	// Snapshot starts a backup of an addon and returns its Job, or why there
	// can't be one.
	Snapshot func(ctx context.Context, ns string, a *kube.KusoAddon) (job, why string, err error)
	Audit    *audit.Service
	Logger   *slog.Logger
	Now      func() time.Time
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

// Request starts an upgrade.
type Request struct {
	To          string  `json:"to,omitempty"`
	Into        string  `json:"into"`
	Variant     *string `json:"variant,omitempty"`
	Size        *string `json:"size,omitempty"`
	StorageSize *string `json:"storageSize,omitempty"`
	// HA makes the new addon an HA cluster.
	HA bool `json:"ha,omitempty"`
	Replace
}

// Replace allows a copy into an addon that holds data of its own.
type Replace struct {
	// ConfirmReplace repeats the new addon's name.
	ConfirmReplace string `json:"confirmReplace,omitempty"`
	// SkipSnapshot replaces the data without a backup of it first.
	SkipSnapshot bool `json:"skipSnapshot,omitempty"`
}

// allowReplace lets a copy into target go ahead: when it holds data of its
// own, only with the caller's word for it and a backup of it started.
func (s *Service) allowReplace(ctx context.Context, project string, target *kube.KusoAddon, st State, r Replace) (holds bool, snapshot string, err error) {
	reading, err := s.Addons.EnvsReading(ctx, project, target.Name)
	if err != nil {
		return false, "", err
	}
	if !holdsData(st) && len(reading) == 0 {
		return false, "", nil
	}
	name := addons.ShortName(project, target.Name)
	if r.ConfirmReplace != name && r.ConfirmReplace != target.Name {
		return false, "", fmt.Errorf("%w: %s holds data written by services that used it; copying again erases that data. Set \"confirmReplace\":%q (CLI --confirm-replace %s) to go ahead, or copy into another addon", addons.ErrInvalid, name, name, name)
	}
	if r.SkipSnapshot {
		return true, "", nil
	}
	why := "backups are not available"
	if s.Snapshot != nil {
		if snapshot, why, err = s.Snapshot(ctx, target.Namespace, target); err != nil {
			return false, "", fmt.Errorf("back up %s before replacing its data: %w", name, err)
		}
	}
	if snapshot == "" {
		return false, "", fmt.Errorf("%w: %s can't be backed up before its data is replaced (%s); give it a backup schedule, or set \"skipSnapshot\":true (CLI --skip-snapshot)", addons.ErrInvalid, name, why)
	}
	return true, snapshot, nil
}

func stateOf(a *kube.KusoAddon) (State, bool) {
	var st State
	raw := a.Annotations[stateAnnotation]
	if raw == "" || json.Unmarshal([]byte(raw), &st) != nil || st.Source == "" {
		return State{}, false
	}
	return st, true
}

func encode(st State) string {
	raw, _ := json.Marshal(st)
	return string(raw)
}

func (s *Service) jobName(target string) string {
	suffix := fmt.Sprintf("-upgrade-%d", s.now().Unix())
	if len(target)+len(suffix) > 63 {
		target = strings.TrimRight(target[:63-len(suffix)], "-.")
	}
	return target + suffix
}

// find resolves an upgrade by either of its addons.
func (s *Service) find(ctx context.Context, project, name string) (target *kube.KusoAddon, st State, err error) {
	a, err := s.Addons.GetOwned(ctx, project, name)
	if err != nil {
		return nil, st, err
	}
	if own, ok := stateOf(a); ok {
		target, st = a, own
	}
	list, err := s.Addons.List(ctx, project)
	if err != nil {
		return nil, st, err
	}
	for i := range list {
		if c, ok := stateOf(&list[i]); ok && c.Source == a.Name && (target == nil || target.Name == a.Name || c.Since.After(st.Since)) {
			target, st = &list[i], c
		}
	}
	if target == nil {
		return nil, st, fmt.Errorf("%w: no upgrade of %s", addons.ErrNotFound, name)
	}
	return target, st, nil
}

func (s *Service) view(ctx context.Context, project string, target *kube.KusoAddon, st State) (*View, error) {
	v := &View{State: st, TargetAddon: addons.ShortName(project, target.Name), SourceAddon: addons.ShortName(project, st.Source),
		TargetVersion: target.Spec.Version, TargetHA: target.Spec.HA, Busy: Busy(st.Phase), Blockers: []string{}}
	src, err := s.Addons.GetOwned(ctx, project, st.Source)
	if err != nil {
		if errors.Is(err, addons.ErrNotFound) {
			return v, nil
		}
		return nil, err
	}
	v.SourceVersion = strconv.Itoa(pitr.Major(src))
	v.SourceReadOnly = src.Annotations[kube.AnnotationFrozenFor] != ""
	if st.Phase == Copied || st.Phase == SwitchFailed || st.Phase == RolledBack || st.Phase == Copying || st.Phase == Starting {
		if v.Blockers, err = s.Addons.UpgradeBlockers(ctx, project, src); err != nil {
			return nil, err
		}
		if v.Blockers == nil {
			v.Blockers = []string{}
		}
	}
	reading, err := s.Addons.EnvsReading(ctx, project, target.Name)
	if err != nil {
		return nil, err
	}
	v.HoldsData = holdsData(st) || len(reading) > 0
	return v, nil
}

// Get returns the upgrade an addon takes part in.
func (s *Service) Get(ctx context.Context, project, name string) (*View, error) {
	target, st, err := s.find(ctx, project, name)
	if err != nil {
		return nil, err
	}
	return s.view(ctx, project, target, st)
}

// Start creates the new addon and copies into it, or copies again into an
// earlier upgrade's addon.
func (s *Service) Start(ctx context.Context, project, name string, req Request) (*View, error) {
	src, err := s.Addons.GetOwned(ctx, project, name)
	if err != nil {
		return nil, err
	}
	if why := addons.UpgradeUnsupported(src); why != "" {
		return nil, fmt.Errorf("%w: %s", addons.ErrInvalid, why)
	}
	if req.Into == "" {
		return nil, fmt.Errorf("%w: into (the new addon's name) is required", addons.ErrInvalid)
	}
	if src.Annotations[kube.AnnotationFrozenFor] != "" {
		return nil, fmt.Errorf("%w: %s is already being upgraded into %s", addons.ErrConflict, name, addons.ShortName(project, src.Annotations[kube.AnnotationFrozenFor]))
	}
	ctx, done, err := s.begin(ctx, src.Namespace, addonop.Copy, src.Name)
	if err != nil {
		return nil, err
	}
	defer done()
	if t, err := s.Addons.GetOwned(ctx, project, req.Into); err == nil {
		st, ok := stateOf(t)
		if !ok || st.Source != src.Name {
			return nil, fmt.Errorf("%w: addon %s already exists and is not an upgrade of %s", addons.ErrConflict, req.Into, name)
		}
		if st.Phase != Copied && st.Phase != Failed && st.Phase != SwitchFailed && st.Phase != RolledBack {
			return nil, fmt.Errorf("%w: the upgrade into %s is %s", addons.ErrConflict, req.Into, st.Phase)
		}
		if req.To != "" && req.To != t.Spec.Version {
			return nil, fmt.Errorf("%w: %s runs Postgres %s", addons.ErrConflict, req.Into, t.Spec.Version)
		}
		if req.HA && !t.Spec.HA {
			return nil, fmt.Errorf("%w: %s is not an HA addon; copy into another name", addons.ErrConflict, req.Into)
		}
		ctx, done, err := s.begin(ctx, t.Namespace, addonop.Copy, t.Name)
		if err != nil {
			return nil, err
		}
		defer done()
		holds, snapshot, err := s.allowReplace(ctx, project, t, st, req.Replace)
		if err != nil {
			return nil, err
		}
		return s.transition(ctx, project, t, st.Phase, State{Phase: Starting, Source: src.Name, Job: s.jobName(t.Name), Since: s.now(), HoldsData: holds, Snapshot: snapshot})
	} else if !errors.Is(err, addons.ErrNotFound) {
		return nil, err
	}
	st := State{Phase: Starting, Source: src.Name, Since: s.now()}
	st.Job = s.jobName(addons.CRName(project, req.Into))
	if src.PITREnabled() {
		st.Warnings = append(st.Warnings, "point-in-time recovery stays with the old addon; enable it on the new one after the switch")
	}
	if p := src.Spec.PublicTCP; p != nil && p.Enabled {
		st.Warnings = append(st.Warnings, "the public TCP endpoint stays with the old addon; enable one on the new addon after the switch")
	}
	t, err := s.Addons.AddUpgradeTarget(ctx, project, src, addons.UpgradeTarget{
		Name: req.Into, Version: req.To, Variant: req.Variant, Size: req.Size, StorageSize: req.StorageSize, HA: req.HA,
		Annotations: map[string]string{stateAnnotation: encode(st), kube.AnnotationStandby: "true"},
	})
	if err != nil {
		return nil, err
	}
	return s.view(ctx, project, t, st)
}

// Switch makes the source read-only, copies it once more and moves every
// service to the new addon.
func (s *Service) Switch(ctx context.Context, project, name string, r Replace) (*View, error) {
	target, st, err := s.find(ctx, project, name)
	if err != nil {
		return nil, err
	}
	if st.Phase != Copied && st.Phase != SwitchFailed && st.Phase != RolledBack {
		return nil, fmt.Errorf("%w: nothing to switch: the upgrade is %s", addons.ErrConflict, st.Phase)
	}
	src, err := s.Addons.GetOwned(ctx, project, st.Source)
	if err != nil {
		return nil, err
	}
	ctx, done, err := s.begin(ctx, target.Namespace, addonop.Switch, src.Name, target.Name)
	if err != nil {
		return nil, err
	}
	defer done()
	blockers, err := s.Addons.UpgradeBlockers(ctx, project, src)
	if err != nil {
		return nil, err
	}
	if len(blockers) > 0 {
		return nil, fmt.Errorf("%w: %s", addons.ErrConflict, strings.Join(blockers, "; "))
	}
	holds, snapshot, err := s.allowReplace(ctx, project, target, st, r)
	if err != nil {
		return nil, err
	}
	next := State{Phase: Freezing, Source: st.Source, Job: s.jobName(target.Name), Since: s.now(), Warnings: st.Warnings, HoldsData: holds, Snapshot: snapshot}
	return s.transition(ctx, project, target, st.Phase, next)
}

// Rollback moves every service back to the source.
func (s *Service) Rollback(ctx context.Context, project, name string) (*View, error) {
	target, st, err := s.find(ctx, project, name)
	if err != nil {
		return nil, err
	}
	if st.Phase != Switched && st.Phase != Switching {
		return nil, fmt.Errorf("%w: nothing to roll back: the upgrade is %s", addons.ErrConflict, st.Phase)
	}
	src, err := s.Addons.GetOwned(ctx, project, st.Source)
	if err != nil {
		return nil, err
	}
	ctx, done, err := s.begin(ctx, target.Namespace, addonop.Rollback, src.Name, target.Name)
	if err != nil {
		return nil, err
	}
	defer done()
	next := State{Phase: RollingBack, Source: st.Source, Since: s.now(), Warnings: st.Warnings, HoldsData: true}
	return s.transition(ctx, project, target, st.Phase, next)
}

// begin holds op on every named addon.
func (s *Service) begin(ctx context.Context, ns string, op addonop.Op, names ...string) (context.Context, func(), error) {
	slices.Sort(names)
	var locks []*addonop.Lock
	done := func() {
		for _, l := range locks {
			l.Release(ctx)
		}
	}
	held := ctx
	for _, n := range names {
		l, err := addonop.For(s.Kube).Begin(ctx, ns, n, op, addonop.StartTTL)
		if err != nil {
			done()
			if errors.Is(err, addonop.ErrBusy) {
				err = fmt.Errorf("%w: %w", addons.ErrConflict, err)
			}
			return ctx, nil, err
		}
		locks = append(locks, l)
		held = l.Holding(held)
	}
	return held, done, nil
}

func (s *Service) transition(ctx context.Context, project string, target *kube.KusoAddon, from string, next State) (*View, error) {
	updated, err := s.save(ctx, target, from, next)
	if err != nil {
		return nil, err
	}
	return s.view(ctx, project, updated, next)
}

// save writes next unless the phase moved on from `from` meanwhile.
func (s *Service) save(ctx context.Context, target *kube.KusoAddon, from string, next State) (*kube.KusoAddon, error) {
	return s.Kube.UpdateKusoAddonWithRetry(ctx, target.Namespace, target.Name, func(a *kube.KusoAddon) error {
		cur, ok := stateOf(a)
		if !ok || cur.Phase != from {
			return fmt.Errorf("%w: the upgrade is now %s", addons.ErrConflict, cur.Phase)
		}
		a.Annotations[stateAnnotation] = encode(next)
		return nil
	})
}

func (s *Service) audit(ctx context.Context, action, project, addon, sev, msg string) {
	if s.Audit != nil {
		s.Audit.Log(ctx, audit.Entry{User: "system", Severity: sev, Action: action, Pipeline: project, App: addon, Resource: "kusoaddon", Message: msg})
	}
}

// Interval between passes of Run.
const Interval = 10 * time.Second

const (
	readyBudget  = 30 * time.Minute
	freezeBudget = 2 * time.Minute
	// snapshotBudget is how long the backup of data about to be replaced may take.
	snapshotBudget = 2 * time.Hour
)

// Run finishes started upgrades. Leader only.
func (s *Service) Run(ctx context.Context) {
	t := time.NewTicker(Interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		s.Tick(ctx)
	}
}

// Tick advances every upgrade by at most one step.
func (s *Service) Tick(ctx context.Context) {
	list, err := s.Kube.ListKusoAddons(ctx, metav1.NamespaceAll)
	if err != nil {
		s.Logger.Warn("addon upgrade: list addons", "err", err)
		return
	}
	for i := range list {
		a := &list[i]
		if st, ok := stateOf(a); ok && Busy(st.Phase) && a.DeletionTimestamp == nil {
			sctx, cancel := context.WithTimeout(ctx, 90*time.Second)
			if err := s.step(sctx, a, st); err != nil {
				s.Logger.Warn("addon upgrade", "addon", a.Name, "phase", st.Phase, "err", err)
			}
			cancel()
		}
		if a.Annotations[kube.AnnotationFrozenFor] != "" {
			sctx, cancel := context.WithTimeout(ctx, 60*time.Second)
			if err := s.thaw(sctx, a, list); err != nil {
				s.Logger.Warn("addon upgrade: make the source writable again (will retry)", "addon", a.Name, "err", err)
			}
			cancel()
		}
	}
}

// thaw makes a source writable once nothing needs it frozen any more.
func (s *Service) thaw(ctx context.Context, src *kube.KusoAddon, list []kube.KusoAddon) error {
	want := src.Annotations[kube.AnnotationFrozenFor]
	for i := range list {
		if t := &list[i]; t.Namespace == src.Namespace && t.Name == want && t.DeletionTimestamp == nil {
			// Live read: the list may predate the freeze.
			live, err := s.Kube.GetKusoAddon(ctx, t.Namespace, t.Name)
			if err != nil {
				return err
			}
			if st, ok := stateOf(live); ok && st.Source == src.Name && frozen(st.Phase) {
				return nil
			}
		}
	}
	return s.unfreeze(ctx, src)
}

// unfreeze is a no-op on a source that is not frozen: it disconnects clients.
func (s *Service) unfreeze(ctx context.Context, src *kube.KusoAddon) error {
	if src.Annotations[kube.AnnotationFrozenFor] == "" {
		return nil
	}
	if err := s.Addons.SetReadOnly(ctx, src.Namespace, src.Name, false); err != nil {
		return err
	}
	_, err := s.Kube.UpdateKusoAddonWithRetry(ctx, src.Namespace, src.Name, func(a *kube.KusoAddon) error {
		delete(a.Annotations, kube.AnnotationFrozenFor)
		return nil
	})
	return err
}

func (s *Service) step(ctx context.Context, target *kube.KusoAddon, st State) error {
	project := target.Spec.Project
	to := func(phase, msg string) error {
		next := st
		next.Phase, next.Message, next.Since = phase, msg, s.now()
		if _, err := s.save(ctx, target, st.Phase, next); err != nil {
			return err
		}
		s.Logger.Info("addon upgrade", "addon", target.Name, "source", st.Source, "phase", phase, "message", msg)
		if !Busy(phase) {
			sev := "info"
			if phase == Failed || phase == SwitchFailed {
				sev = "error"
			}
			s.audit(ctx, "addon.upgrade_"+strings.ReplaceAll(phase, "-", "_"), project, target.Name, sev, strings.TrimSpace(st.Source+" → "+target.Name+" "+msg))
		}
		return nil
	}
	src, err := s.Kube.GetKusoAddon(ctx, target.Namespace, st.Source)
	if apierrors.IsNotFound(err) {
		switch st.Phase {
		case Starting, Copying:
			return to(Failed, "the source addon is gone")
		case Switching, RollingBack:
			// Some services have moved, so "nothing moved" would be a lie,
			// and the target holds the only data left: finish moving there.
			if err := s.move(ctx, target, project, addons.ShortName(project, st.Source), addons.ShortName(project, target.Name), "", target.Name, &st); err != nil {
				return s.note(ctx, target, st, err)
			}
			msg := st.Source + " was deleted while services were being moved, so there is no way back; check that every service is subscribed to " + target.Name
			st.Warnings = append(st.Warnings, msg)
			return to(Switched, msg)
		}
		return to(SwitchFailed, "the source addon is gone")
	}
	if err != nil {
		return err
	}
	if src.Spec.Project != project {
		return to(Failed, "the source addon belongs to another project")
	}
	from, into := addons.ShortName(project, st.Source), addons.ShortName(project, target.Name)
	// giveUp is for failures the next tick would see again, so the source can
	// be made writable before they are announced. The final copy's blockers
	// are not: cut off in between, it would find them gone and move services
	// off a source that has taken writes since.
	giveUp := func(phase, msg string) error {
		if phase == SwitchFailed {
			if err := s.unfreeze(ctx, src); err != nil {
				s.Logger.Warn("addon upgrade: make the source writable again (will retry)", "addon", src.Name, "err", err)
			}
		}
		return to(phase, msg)
	}
	if st.Snapshot != "" {
		failed := map[string]string{Starting: Failed, Freezing: SwitchFailed}[st.Phase]
		saved, why, err := s.snapshotDone(ctx, target, st)
		switch {
		case err != nil:
			return err
		case why != "":
			st.Snapshot = ""
			return giveUp(failed, "the data in "+into+" was not replaced: "+why)
		case !saved:
			return nil
		}
		next := st
		next.Snapshot, next.Since = "", s.now()
		_, err = s.save(ctx, target, st.Phase, next)
		return err
	}
	switch st.Phase {
	case Starting:
		ready, err := s.ready(ctx, target)
		if err != nil {
			return err
		}
		if !ready {
			if s.now().Sub(st.Since) > readyBudget {
				return to(Failed, "the new addon never became ready; see its pods")
			}
			return nil
		}
		if err := s.prepare(ctx, target, st); errors.Is(err, addons.ErrExtension) {
			return to(Failed, err.Error())
		} else if err != nil {
			return s.note(ctx, target, st, err)
		}
		if err := s.createJob(ctx, target, st, false); err != nil {
			return err
		}
		return to(Copying, "")
	case Copying, FinalCopying:
		failed := map[string]string{Copying: Failed, FinalCopying: SwitchFailed}[st.Phase]
		job, err := s.Kube.Clientset.BatchV1().Jobs(target.Namespace).Get(ctx, st.Job, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			return giveUp(failed, "the copy Job is gone")
		}
		if err != nil {
			return err
		}
		switch jobPhase(job) {
		case batchv1.JobFailed:
			return giveUp(failed, s.jobFailure(ctx, job))
		case batchv1.JobComplete:
			parseResult(s.jobLog(ctx, job), &st)
			st.HoldsData = false
			if st.Phase == Copying {
				return to(Copied, "")
			}
			// The final copy can take hours: an environment made meanwhile
			// must not be left paired with the old addon.
			blockers, err := s.Addons.UpgradeBlockers(ctx, project, src)
			if err != nil {
				return err
			}
			if len(blockers) > 0 {
				return to(SwitchFailed, strings.Join(blockers, "; "))
			}
			st.HoldsData = true
			return to(Switching, "")
		}
		return nil
	case Freezing:
		if err := s.freeze(ctx, src, target); err != nil {
			if s.now().Sub(st.Since) > freezeBudget {
				return giveUp(SwitchFailed, "the source could not be made read-only: "+err.Error())
			}
			return err
		}
		if err := s.prepare(ctx, target, st); err != nil {
			if s.now().Sub(st.Since) > freezeBudget || errors.Is(err, addons.ErrExtension) {
				return giveUp(SwitchFailed, err.Error())
			}
			return err
		}
		if err := s.createJob(ctx, target, st, true); err != nil {
			return err
		}
		return to(FinalCopying, "")
	case Switching:
		if err := s.move(ctx, target, project, from, into, src.Name, target.Name, &st); err != nil {
			return s.note(ctx, target, st, err)
		}
		return to(Switched, "")
	case RollingBack:
		if err := s.unfreeze(ctx, src); err != nil {
			return s.note(ctx, target, st, err)
		}
		if err := s.move(ctx, target, project, into, from, target.Name, src.Name, &st); err != nil {
			return s.note(ctx, target, st, err)
		}
		return to(RolledBack, "")
	}
	return nil
}

// snapshotDone reports whether the backup the step waits for is stored, or
// why it never will be.
func (s *Service) snapshotDone(ctx context.Context, target *kube.KusoAddon, st State) (saved bool, why string, err error) {
	job, err := s.Kube.Clientset.BatchV1().Jobs(target.Namespace).Get(ctx, st.Snapshot, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return false, "its backup Job " + st.Snapshot + " is gone", nil
	}
	if err != nil {
		return false, "", err
	}
	switch jobPhase(job) {
	case batchv1.JobComplete:
		return true, "", nil
	case batchv1.JobFailed:
		return false, "its backup failed; see the log of Job " + st.Snapshot, nil
	}
	if s.now().Sub(st.Since) > snapshotBudget {
		return false, "its backup did not finish in " + snapshotBudget.String(), nil
	}
	return false, "", nil
}

// note records why a step that keeps being retried has not finished.
func (s *Service) note(ctx context.Context, target *kube.KusoAddon, st State, cause error) error {
	if st.Message != cause.Error() {
		st.Message = cause.Error()
		if _, err := s.save(ctx, target, st.Phase, st); err != nil {
			return err
		}
	}
	return cause
}

// move points every service at another addon and checks that it took. An
// empty fromCR is an addon that no longer exists.
func (s *Service) move(ctx context.Context, target *kube.KusoAddon, project, from, to, fromCR, toCR string, st *State) error {
	if err := s.Addons.SetStandby(ctx, target.Namespace, toCR, false); err != nil {
		return err
	}
	if fromCR != "" {
		if err := s.Addons.SetStandby(ctx, target.Namespace, fromCR, true); err != nil {
			return err
		}
	}
	moved, err := s.Switcher.SwitchAddon(ctx, project, from, to)
	if len(moved) > 0 {
		st.Services = moved
	}
	if err != nil {
		return err
	}
	left, err := s.Addons.EnvsReading(ctx, project, addons.CRName(project, from))
	if err != nil {
		return err
	}
	if len(left) > 0 {
		return fmt.Errorf("still on %s: %s", from, strings.Join(left, ", "))
	}
	return nil
}

func (s *Service) ready(ctx context.Context, a *kube.KusoAddon) (bool, error) {
	if _, err := s.Kube.Clientset.CoreV1().Secrets(a.Namespace).Get(ctx, addons.ConnSecretName(a.Name), metav1.GetOptions{}); err != nil {
		if apierrors.IsNotFound(err) {
			return false, nil
		}
		return false, err
	}
	if a.Spec.HA {
		// All of them: services move onto a cluster that can already fail over.
		return s.Addons.HAReady(ctx, a.Namespace, a.Name)
	}
	ss, err := s.Kube.Clientset.AppsV1().StatefulSets(a.Namespace).Get(ctx, a.Name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return false, nil
	}
	return err == nil && ss.Status.ReadyReplicas >= 1, err
}

// prepare does what the copy Job can't do itself on an HA target.
func (s *Service) prepare(ctx context.Context, target *kube.KusoAddon, st State) error {
	if !target.Spec.HA {
		return nil
	}
	return s.Addons.PrepareHATarget(ctx, target.Namespace, st.Source, target.Name)
}

func (s *Service) freeze(ctx context.Context, src, target *kube.KusoAddon) error {
	// Marked first: a crash in between leaves a marker thaw acts on.
	if _, err := s.Kube.UpdateKusoAddonWithRetry(ctx, src.Namespace, src.Name, func(a *kube.KusoAddon) error {
		if cur := a.Annotations[kube.AnnotationFrozenFor]; cur != "" && cur != target.Name {
			return fmt.Errorf("%w: %s is being upgraded into %s", addons.ErrConflict, src.Name, cur)
		}
		if a.Annotations == nil {
			a.Annotations = map[string]string{}
		}
		a.Annotations[kube.AnnotationFrozenFor] = target.Name
		return nil
	}); err != nil {
		return err
	}
	return s.Addons.SetReadOnly(ctx, src.Namespace, src.Name, true)
}

func jobPhase(j *batchv1.Job) batchv1.JobConditionType {
	for _, c := range j.Status.Conditions {
		if c.Status == corev1.ConditionTrue && (c.Type == batchv1.JobComplete || c.Type == batchv1.JobFailed) {
			return c.Type
		}
	}
	return ""
}

func (s *Service) jobLog(ctx context.Context, job *batchv1.Job) string {
	pods, err := s.Kube.Clientset.CoreV1().Pods(job.Namespace).List(ctx, metav1.ListOptions{LabelSelector: "job-name=" + job.Name})
	if err != nil || len(pods.Items) == 0 {
		return ""
	}
	tail := int64(200)
	raw, err := s.Kube.Clientset.CoreV1().Pods(job.Namespace).GetLogs(pods.Items[0].Name, &corev1.PodLogOptions{TailLines: &tail}).DoRaw(ctx)
	if err != nil {
		return ""
	}
	return string(raw)
}

var (
	resultRe = regexp.MustCompile(`(?m)^UPGRADE_RESULT tables=(\d+) rows=(\d+)$`)
	errorRe  = regexp.MustCompile(`(?m)^UPGRADE_ERROR: (.*)$`)
	psqlRe   = regexp.MustCompile(`(?m)^.*(?:ERROR|FATAL): +(.*)$`)
)

func parseResult(log string, st *State) {
	if m := resultRe.FindStringSubmatch(log); m != nil {
		t, _ := strconv.ParseInt(m[1], 10, 64)
		r, _ := strconv.ParseInt(m[2], 10, 64)
		st.Tables, st.Rows = &t, &r
	}
	st.Drift = strings.Contains(log, "\nUPGRADE_DRIFT: ")
}

func (s *Service) jobFailure(ctx context.Context, job *batchv1.Job) string {
	log := s.jobLog(ctx, job)
	if m := errorRe.FindStringSubmatch(log); m != nil {
		return m[1]
	}
	if m := psqlRe.FindStringSubmatch(log); m != nil {
		return m[1]
	}
	return "the copy failed; see the log of Job " + job.Name
}

func secretEnv(name, secret, key string, optional bool) corev1.EnvVar {
	return corev1.EnvVar{Name: name, ValueFrom: &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{
		LocalObjectReference: corev1.LocalObjectReference{Name: secret}, Key: key, Optional: &optional}}}
}

func (s *Service) createJob(ctx context.Context, target *kube.KusoAddon, st State, final bool) error {
	_, err := s.Kube.Clientset.BatchV1().Jobs(target.Namespace).Create(ctx, buildJob(target, st, final), metav1.CreateOptions{})
	if apierrors.IsAlreadyExists(err) {
		return nil
	}
	return err
}

func buildJob(target *kube.KusoAddon, st State, final bool) *batchv1.Job {
	no, zero, deadline, ttl := false, int32(0), int64(6*60*60), int32(7*24*3600)
	env := []corev1.EnvVar{{Name: "UPGRADE_VOLUME_BYTES", Value: strconv.FormatInt(addons.DiskBytes(target.Spec), 10)}}
	if final {
		env = append(env, corev1.EnvVar{Name: "UPGRADE_FROZEN", Value: "1"})
	}
	for prefix, conn := range map[string]string{"SRC_": addons.ConnSecretName(st.Source), "DST_": addons.ConnSecretName(target.Name)} {
		for _, k := range []string{"HOST", "PORT", "USER", "PASSWORD", "DB"} {
			env = append(env, secretEnv(prefix+k, conn, "POSTGRES_"+k, k == "PORT"))
		}
	}
	env = append(env,
		secretEnv("SRC_ADMIN_USER", st.Source+"-admin", "ADMIN_USER", true),
		secretEnv("SRC_ADMIN_PASSWORD", st.Source+"-admin", "ADMIN_PASSWORD", true),
		secretEnv("DST_ADMIN_USER", target.Name+"-admin", "ADMIN_USER", true),
		secretEnv("DST_ADMIN_PASSWORD", target.Name+"-admin", "ADMIN_PASSWORD", true))
	labels := map[string]string{"kuso.sislelabs.com/role": jobRole, kube.LabelProject: target.Spec.Project}
	return &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name: st.Job, Namespace: target.Namespace,
			Labels: map[string]string{
				"app.kubernetes.io/managed-by": "kuso-server", "kuso.sislelabs.com/role": jobRole,
				kube.LabelProject: target.Spec.Project, "kuso.sislelabs.com/source-addon": st.Source,
			},
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "application.kuso.sislelabs.com/v1alpha1", Kind: "KusoAddon", Name: target.Name, UID: target.UID,
				BlockOwnerDeletion: &no, Controller: &no,
			}},
		},
		Spec: batchv1.JobSpec{
			BackoffLimit: &zero, ActiveDeadlineSeconds: &deadline, TTLSecondsAfterFinished: &ttl,
			Template: corev1.PodTemplateSpec{
				// The project label puts the pod inside the project's
				// NetworkPolicies, which is how it reaches both databases.
				ObjectMeta: metav1.ObjectMeta{Labels: labels},
				Spec: corev1.PodSpec{
					RestartPolicy: corev1.RestartPolicyNever, AutomountServiceAccountToken: &no, EnableServiceLinks: &no,
					SecurityContext: &corev1.PodSecurityContext{SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault}},
					Containers: []corev1.Container{{
						Name: "copy", Image: backup.Image(), ImagePullPolicy: backup.ImagePullPolicy(backup.Image()),
						Command: []string{"sh", "-c"}, Args: []string{backup.UpgradeScript()}, Env: env,
						SecurityContext: &corev1.SecurityContext{AllowPrivilegeEscalation: &no, Capabilities: &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}}},
					}},
				},
			},
		},
	}
}
