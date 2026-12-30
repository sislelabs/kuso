// Package trash is the recycle bin. Deleting a service, environment, env
// group, addon or project moves it here instead: everything stays in the cluster, its
// workloads go to zero replicas, its crons and backups stop, and it is
// marked with kube.AnnInBin so lists hide it and writes to it are refused.
// Nothing is removed, so a restore only undoes those steps. When its time
// in the bin is up (Retention), Purge runs the same delete the API ran
// before the bin existed, with the options the delete asked for.
package trash

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"

	"kuso/server/internal/addonop"
	"kuso/server/internal/addons"
	"kuso/server/internal/db"
	"kuso/server/internal/kube"
	"kuso/server/internal/projects"
)

// Kinds of bin items.
const (
	KindService     = "service"
	KindEnvironment = "environment"
	KindAddon       = "addon"
	KindProject     = "project"
	// KindEnvGroup is a named environment of the whole project (staging):
	// its environments, the services and addons copied for it.
	KindEnvGroup = "envgroup"
	kindCron     = "cron"
)

var (
	// ErrNotFound: no such object, or no such bin item in the project.
	ErrNotFound = errors.New("not found")
	// ErrInBin: the object is in the bin already.
	ErrInBin = errors.New("already in the recycle bin")
	// ErrNotKept: this object is deleted right away, never kept in the bin.
	ErrNotKept = errors.New("not kept in the recycle bin")
	// ErrBusy: another delete, restore or purge of the object is under way.
	ErrBusy = errors.New("another delete, restore or purge of it is under way")
	// ErrNotPurged: the item's objects are not in the bin, so a purge left
	// them alone.
	ErrNotPurged = errors.New("nothing was deleted")
)

// DefaultRetention is how long a deleted object is kept.
const DefaultRetention = 48 * time.Hour

// Service is the recycle bin.
type Service struct {
	DB        *db.DB
	Kube      *kube.Client
	Namespace string
	Projects  *projects.Service
	Addons    *addons.Service
	// Retention is how long an item stays; 0 deletes right away.
	Retention time.Duration
	// ProjectPurged clears what the database keeps about a deleted
	// project (grants, mutes, logs); the API's project delete does the same.
	ProjectPurged func(ctx context.Context, project string) error
	// Event reports a purge for the audit log and notifications.
	Event  func(ctx context.Context, it *db.TrashItem, action, msg string)
	Logger *slog.Logger
	now    func() time.Time
}

// Enabled reports whether deletes go to the bin.
func (s *Service) Enabled() bool { return s != nil && s.DB != nil && s.Retention > 0 }

func (s *Service) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now().UTC()
}

func (s *Service) logger() *slog.Logger {
	if s.Logger != nil {
		return s.Logger
	}
	return slog.Default()
}

func (s *Service) namespace(ctx context.Context, project string) (string, error) {
	p, err := s.Kube.GetKusoProject(ctx, s.Namespace, project)
	if apierrors.IsNotFound(err) {
		return "", fmt.Errorf("%w: project %s", ErrNotFound, project)
	}
	if err != nil {
		return "", err
	}
	if p.Spec.Namespace != "" {
		return p.Spec.Namespace, nil
	}
	return s.Namespace, nil
}

// PutOptions tune Put. Force moves an addon that variables still reference,
// and lets its purge go through too.
type PutOptions struct {
	PurgeData bool
	Force     bool
}

// Put moves an object into the bin. name is the service's or addon's short
// name, the environment's CR name or the env group's name; "" for a project.
func (s *Service) Put(ctx context.Context, kind, project, name, by string, opts PutOptions) (*db.TrashItem, error) {
	ns, err := s.namespace(ctx, project)
	if err != nil {
		return nil, err
	}
	if kind == KindProject {
		name = project
	}
	ctx, unlock, err := s.hold(ctx, project, kind, name)
	if err != nil {
		return nil, err
	}
	defer unlock()
	old, err := s.DB.TrashItemOf(ctx, project, kind, name)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if old != nil && old.Claimed && !old.Cut {
		return nil, fmt.Errorf("%w: %s %s", ErrBusy, kind, name)
	}
	if err := s.check(ctx, kind, ns, project, name); err != nil && !(errors.Is(err, ErrInBin) && old != nil && old.Cut) {
		return nil, err
	}
	if kind == KindAddon && !opts.Force && s.Addons != nil {
		if err := s.Addons.CheckUnreferenced(ctx, project, name); err != nil {
			return nil, err
		}
	}
	now := s.clock()
	it := &db.TrashItem{Kind: kind, Project: project, Name: name, Namespace: ns, PurgeData: opts.PurgeData,
		DeletedBy: by, DeletedAt: now, PurgeAt: now.Add(s.Retention)}
	// Claimed until the move is done, so a restore can't run against a
	// half-moved object and leave the rest marked under no item (C8-1).
	if old != nil {
		// Its delete was cut short, or the row outlived a restore. The same
		// id, because objects may carry its mark already.
		it.ID = old.ID
		if old.Cut {
			it.Changes = old.Changes
		}
		err = s.DB.ReclaimTrashItem(ctx, it)
	} else {
		err = s.DB.InsertClaimedTrashItem(ctx, it)
	}
	if errors.Is(err, db.ErrTrashExists) {
		return nil, fmt.Errorf("%w: %s %s", ErrInBin, kind, name)
	}
	if err != nil {
		return nil, err
	}
	m := &mover{s: s, it: it, changes: it.Changes, force: opts.Force}
	if err := m.move(ctx); err != nil {
		// Leave nothing half-moved: put back what was stopped.
		uerr := s.undo(context.WithoutCancel(ctx), it, m.changes)
		if uerr == nil {
			_, uerr = s.DB.DeleteTrashItem(context.WithoutCancel(ctx), it.ID)
		}
		if uerr != nil {
			// Half moved: the next delete finishes it, a restore undoes it.
			_ = s.DB.ExpireTrashClaim(context.WithoutCancel(ctx), project, kind, name)
		}
		return nil, errors.Join(err, uerr)
	}
	it.Changes = m.changes
	if err := s.DB.ReleaseTrashItem(context.WithoutCancel(ctx), it.ID); err != nil {
		// The claim lapses after trashClaimTTL; until then restore says busy.
		s.logger().Warn("trash: release after move", "item", it.ID, "err", err)
	}
	return it, nil
}

// check refuses what can't go to the bin.
func (s *Service) check(ctx context.Context, kind, ns, project, name string) error {
	switch kind {
	case KindService:
		svc, err := s.Projects.GetService(ctx, project, name)
		if err != nil {
			return err
		}
		if kube.InBin(svc.Annotations) {
			return fmt.Errorf("%w: service %s", ErrInBin, name)
		}
	case KindEnvironment:
		env, err := s.Kube.GetOwnedEnv(ctx, ns, project, "", name)
		if err != nil {
			return notFound(err, "environment "+name)
		}
		if kube.InBin(env.Annotations) {
			return fmt.Errorf("%w: environment %s", ErrInBin, name)
		}
		label := env.Labels[kube.LabelEnv]
		if label == "" {
			label = env.Spec.Kind
		}
		if label == "production" {
			return fmt.Errorf("%w: cannot delete production environment %s", projects.ErrInvalid, name)
		}
		// A pull request's preview comes and goes with the pull request.
		if strings.HasPrefix(label, "preview-") {
			return fmt.Errorf("%w: %s is a pull request preview", ErrNotKept, name)
		}
	case KindAddon:
		a, err := s.Kube.GetKusoAddon(ctx, ns, addons.CRName(project, name))
		if err != nil {
			return notFound(err, "addon "+name)
		}
		if a.Spec.Project != project && a.Labels[kube.LabelProject] != project {
			return fmt.Errorf("%w: addon %s", ErrNotFound, name)
		}
		if kube.InBin(a.Annotations) {
			return fmt.Errorf("%w: addon %s", ErrInBin, name)
		}
		if a.Labels["kuso.sislelabs.com/preview-pr"] != "" {
			return fmt.Errorf("%w: %s is a pull request preview's copy", ErrNotKept, name)
		}
	case KindEnvGroup:
		if name == "production" {
			return fmt.Errorf("%w: cannot delete production env", projects.ErrInvalid)
		}
		if strings.HasPrefix(name, "preview-") {
			return fmt.Errorf("%w: %s is a pull request preview", ErrNotKept, name)
		}
		envs, err := s.Kube.ListKusoEnvironmentsLive(ctx, ns, groupLabels(project, name))
		if err != nil {
			return fmt.Errorf("list environments of %s: %w", name, err)
		}
		if len(envs) == 0 {
			return fmt.Errorf("%w: environment %s", ErrNotFound, name)
		}
		for i := range envs {
			if kube.InBin(envs[i].Annotations) {
				return fmt.Errorf("%w: environment %s", ErrInBin, envs[i].Name)
			}
		}
	case KindProject:
		p, err := s.Projects.Get(ctx, project)
		if err != nil {
			return err
		}
		if kube.InBin(p.Annotations) {
			return fmt.Errorf("%w: project %s", ErrInBin, project)
		}
	default:
		return fmt.Errorf("%w: kind %q", projects.ErrInvalid, kind)
	}
	return nil
}

func notFound(err error, what string) error {
	if apierrors.IsNotFound(err) || errors.Is(err, kube.ErrNotOwned) {
		return fmt.Errorf("%w: %s", ErrNotFound, what)
	}
	return err
}

// mover stops one item's objects and records each step as it lands.
type mover struct {
	force   bool
	s       *Service
	it      *db.TrashItem
	changes []db.TrashChange
}

// record notes that an object is about to be stopped and returns what it was
// before the bin: what an earlier try recorded, as that try stopped it.
func (m *mover) record(ctx context.Context, kind, name string, was bool) (bool, error) {
	for _, c := range m.changes {
		if c.Kind == kind && c.Name == name {
			return c.Was, nil
		}
	}
	m.changes = append(m.changes, db.TrashChange{Kind: kind, Name: name, Was: was})
	return was, m.s.DB.UpdateTrashChanges(ctx, m.it.ID, m.changes)
}

func (m *mover) move(ctx context.Context) error {
	it := m.it
	switch it.Kind {
	case KindService:
		return m.serviceWithCopies(ctx)
	case KindEnvironment:
		return m.environment(ctx)
	case KindAddon:
		fqn := addons.CRName(it.Project, it.Name)
		if err := m.stop(ctx, kube.GVRAddons, KindAddon, fqn, "stopped"); err != nil {
			return err
		}
		if m.force {
			if err := m.s.mark(ctx, kube.GVRAddons, it.Namespace, fqn, map[string]any{addons.AnnDeleteForced: "true"}, nil); err != nil {
				return err
			}
		}
		return m.s.mounts(ctx, it.Project, fqn, true)
	case KindProject:
		return m.project(ctx)
	case KindEnvGroup:
		return m.envGroup(ctx)
	}
	return nil
}

func groupLabels(project, group string) map[string]string {
	return map[string]string{kube.LabelProject: project, kube.LabelEnv: group}
}

// envGroup stops the group's environments, the services copied for it
// with their crons, and its addons.
func (m *mover) envGroup(ctx context.Context) error {
	project, ns, labels := m.it.Project, m.it.Namespace, groupLabels(m.it.Project, m.it.Name)
	envs, err := m.s.Kube.ListKusoEnvironmentsLive(ctx, ns, labels)
	if err != nil {
		return fmt.Errorf("list environments: %w", err)
	}
	for i := range envs {
		if envs[i].Spec.Project != project || kube.InBin(envs[i].Annotations) {
			continue
		}
		if err := m.stop(ctx, kube.GVREnvironments, KindEnvironment, envs[i].Name, "stopped"); err != nil {
			return err
		}
	}
	svcs, err := m.s.Kube.ListKusoServicesLive(ctx, ns, labels)
	if err != nil {
		return fmt.Errorf("list services: %w", err)
	}
	for i := range svcs {
		if svcs[i].Spec.Project != project || kube.InBin(svcs[i].Annotations) {
			continue
		}
		if err := m.service(ctx, svcs[i].Name); err != nil {
			return err
		}
	}
	list, err := m.s.Kube.ListKusoAddonsLive(ctx, ns, labels)
	if err != nil {
		return fmt.Errorf("list addons: %w", err)
	}
	for i := range list {
		if kube.InBin(list[i].Annotations) {
			continue
		}
		if err := m.stop(ctx, kube.GVRAddons, KindAddon, list[i].Name, "stopped"); err != nil {
			return err
		}
	}
	return nil
}

// environment stops the environment and the addons made for it that no
// other environment outside the bin uses: its purge deletes them too.
func (m *mover) environment(ctx context.Context) error {
	own, err := m.s.Projects.EnvScopeAddons(ctx, m.it.Project, m.it.Name)
	if err != nil {
		return fmt.Errorf("list the environment's addons: %w", err)
	}
	if err := m.stop(ctx, kube.GVREnvironments, KindEnvironment, m.it.Name, "stopped"); err != nil {
		return err
	}
	for i := range own {
		if kube.InBin(own[i].Annotations) {
			continue
		}
		if err := m.stop(ctx, kube.GVRAddons, KindAddon, own[i].Name, "stopped"); err != nil {
			return err
		}
	}
	return nil
}

// serviceWithCopies stops the service and the copies env groups made of
// it, which run with its secrets and data.
func (m *mover) serviceWithCopies(ctx context.Context) error {
	copies, err := m.s.Projects.EnvGroupCopies(ctx, m.it.Project, m.it.Name)
	if err != nil {
		return err
	}
	for i := range copies {
		if kube.InBin(copies[i].Annotations) {
			continue
		}
		if err := m.service(ctx, copies[i].Name); err != nil {
			return err
		}
	}
	return m.service(ctx, kube.ServiceFQN(m.it.Project, m.it.Name))
}

// service stops a service and suspends its crons. The service is marked last,
// so one with this item's mark is done.
func (m *mover) service(ctx context.Context, fqn string) error {
	svc, err := m.s.Kube.GetKusoService(ctx, m.it.Namespace, fqn)
	if err != nil {
		return err
	}
	if svc.Annotations[kube.AnnInBin] == m.it.ID {
		return nil
	}
	crons, err := m.s.Kube.ListKusoCronsLive(ctx, m.it.Namespace, map[string]string{kube.LabelProject: m.it.Project})
	if err != nil {
		return fmt.Errorf("list crons: %w", err)
	}
	for i := range crons {
		c := &crons[i]
		if c.Spec.Service != fqn || c.Spec.Project != m.it.Project || kube.InBin(c.Annotations) {
			continue
		}
		if err := m.stop(ctx, kube.GVRCrons, kindCron, c.Name, "suspend"); err != nil {
			return err
		}
	}
	was, err := m.record(ctx, KindService, fqn, svc.Spec.Stopped)
	if err != nil {
		return err
	}
	if !was {
		if err := m.s.Projects.StopService(ctx, m.it.Project, strings.TrimPrefix(fqn, m.it.Project+"-")); err != nil {
			return fmt.Errorf("stop service: %w", err)
		}
	}
	if err := m.pinnedEnvs(ctx, fqn); err != nil {
		return err
	}
	return m.mark(ctx, kube.GVRServices, m.it.Namespace, fqn, was, nil)
}

// pinnedEnvs stops the service's environments that keep a stopped setting
// of their own: they don't stop with the service.
func (m *mover) pinnedEnvs(ctx context.Context, fqn string) error {
	envs, err := m.s.Kube.ListKusoEnvironmentsLive(ctx, m.it.Namespace, map[string]string{kube.LabelProject: m.it.Project})
	if err != nil {
		return fmt.Errorf("list environments: %w", err)
	}
	for i := range envs {
		e := &envs[i]
		if e.Spec.Service != fqn || e.Spec.Project != m.it.Project || e.Spec.Stopped || kube.InBin(e.Annotations) ||
			!e.Spec.Overrides.HasField(projects.OverrideStopped) {
			continue
		}
		if err := m.stop(ctx, kube.GVREnvironments, KindEnvironment, e.Name, "stopped"); err != nil {
			return err
		}
	}
	return nil
}

// stop sets field (stopped or suspend) of a CR and marks it.
func (m *mover) stop(ctx context.Context, gvr schema.GroupVersionResource, kind, name, field string) error {
	u, err := m.s.Kube.Dynamic.Resource(gvr).Namespace(m.it.Namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return notFound(err, kind+" "+name)
	}
	was, _, _ := unstructuredBool(u.Object, "spec", field)
	if was, err = m.record(ctx, kind, name, was); err != nil {
		return err
	}
	return m.mark(ctx, gvr, m.it.Namespace, name, was, map[string]any{field: true})
}

// project stops every service, addon and cron of the project that isn't
// in the bin already, then marks the project.
func (m *mover) project(ctx context.Context) error {
	project, ns := m.it.Project, m.it.Namespace
	// Live lists: a service or cron created a moment ago that the informer
	// hasn't seen would stay running in a binned project.
	svcs, err := m.s.Kube.ListKusoServicesLive(ctx, ns, map[string]string{kube.LabelProject: project})
	if err != nil {
		return fmt.Errorf("list services: %w", err)
	}
	for i := range svcs {
		if svcs[i].Spec.Project != project || kube.InBin(svcs[i].Annotations) {
			continue
		}
		if err := m.service(ctx, svcs[i].Name); err != nil {
			return err
		}
	}
	list, err := m.s.Kube.ListKusoAddonsLive(ctx, ns, map[string]string{kube.LabelProject: project})
	if err != nil {
		return fmt.Errorf("list addons: %w", err)
	}
	for i := range list {
		if kube.InBin(list[i].Annotations) {
			continue
		}
		if err := m.stop(ctx, kube.GVRAddons, KindAddon, list[i].Name, "stopped"); err != nil {
			return err
		}
	}
	crons, err := m.s.Kube.ListKusoCronsLive(ctx, ns, map[string]string{kube.LabelProject: project})
	if err != nil {
		return fmt.Errorf("list crons: %w", err)
	}
	for i := range crons {
		if crons[i].Spec.Project != project || kube.InBin(crons[i].Annotations) {
			continue
		}
		if err := m.stop(ctx, kube.GVRCrons, kindCron, crons[i].Name, "suspend"); err != nil {
			return err
		}
	}
	if _, err := m.record(ctx, KindProject, project, false); err != nil {
		return err
	}
	return m.mark(ctx, kube.GVRProjects, m.s.Namespace, project, false, nil)
}

// binMark is what kube.AnnInBinItem records on each object an item
// stopped: the item, and whether that object was stopped already.
type binMark struct {
	Kind      string    `json:"kind"`
	Project   string    `json:"project"`
	Name      string    `json:"name"`
	Namespace string    `json:"namespace"`
	PurgeData bool      `json:"purgeData,omitempty"`
	DeletedBy string    `json:"deletedBy,omitempty"`
	DeletedAt time.Time `json:"deletedAt"`
	Was       bool      `json:"was,omitempty"`
}

func (m *mover) mark(ctx context.Context, gvr schema.GroupVersionResource, ns, name string, was bool, spec map[string]any) error {
	it := m.it
	rec, err := json.Marshal(binMark{Kind: it.Kind, Project: it.Project, Name: it.Name, Namespace: it.Namespace,
		PurgeData: it.PurgeData, DeletedBy: it.DeletedBy, DeletedAt: it.DeletedAt, Was: was})
	if err != nil {
		return err
	}
	return m.s.mark(ctx, gvr, ns, name, map[string]any{kube.AnnInBin: it.ID, kube.AnnInBinItem: string(rec)}, spec)
}

// mark sets the bin annotations (nil clears them) and spec fields.
func (s *Service) mark(ctx context.Context, gvr schema.GroupVersionResource, ns, name string, ann map[string]any, spec map[string]any) error {
	if ann == nil {
		ann = map[string]any{kube.AnnInBin: nil, kube.AnnInBinItem: nil, addons.AnnDeleteForced: nil}
	}
	patch := map[string]any{"metadata": map[string]any{"annotations": ann}}
	if len(spec) > 0 {
		patch["spec"] = spec
	}
	body, err := json.Marshal(patch)
	if err != nil {
		return err
	}
	_, err = s.Kube.Dynamic.Resource(gvr).Namespace(ns).Patch(ctx, name, types.MergePatchType, body, metav1.PatchOptions{})
	return err
}

// Restore puts everything the item stopped back as it was and drops it
// from the bin.
func (s *Service) Restore(ctx context.Context, project, id string) (*db.TrashItem, error) {
	it, err := s.Get(ctx, project, id)
	if err != nil {
		return nil, err
	}
	ctx, unlock, err := s.claim(ctx, it)
	if err != nil {
		return nil, err
	}
	defer unlock()
	if marked, seen, err := s.recorded(ctx, it); err != nil {
		_ = s.DB.ReleaseTrashItem(context.WithoutCancel(ctx), it.ID)
		return nil, err
	} else if !marked && !seen && len(it.Changes) > 0 {
		// Deleted for good since it went to the bin: undo would skip every
		// missing object and report a restore of nothing.
		if _, err := s.DB.DeleteTrashItem(ctx, it.ID); err != nil {
			return nil, err
		}
		kept := ""
		if it.PurgeData {
			// Data may be left under the name, and a new object may use it
			// by now, so nothing erases it without being asked again.
			kept = " Data it kept is not erased with it; delete with --purge-data --now to erase that"
		}
		return nil, fmt.Errorf("%w: %s %s no longer exists, so there is nothing to restore; it was deleted for good after it went to the recycle bin.%s",
			ErrNotFound, it.Kind, it.Name, kept)
	}
	if err := s.undo(ctx, it, it.Changes); err != nil {
		// Half restored: a delete must go on from what the item recorded.
		_ = s.DB.ExpireTrashClaim(context.WithoutCancel(ctx), it.Project, it.Kind, it.Name)
		return nil, err
	}
	if it.Kind == KindEnvironment {
		if err := s.scopeAddons(ctx, it); err != nil {
			_ = s.DB.ExpireTrashClaim(context.WithoutCancel(ctx), it.Project, it.Kind, it.Name)
			return nil, err
		}
	}
	if _, err := s.DB.DeleteTrashItem(ctx, it.ID); err != nil {
		_ = s.DB.ExpireTrashClaim(context.WithoutCancel(ctx), it.Project, it.Kind, it.Name)
		return nil, err
	}
	return it, nil
}

// scopeAddons starts the addons of a restored environment's own scope
// (staging's database) that the delete of a sibling environment stopped. That
// delete found this one in the bin and so no user of them, and its item, or
// nothing once it was purged, still held them stopped.
func (s *Service) scopeAddons(ctx context.Context, it *db.TrashItem) error {
	env, err := s.Kube.GetKusoEnvironment(ctx, it.Namespace, it.Name)
	if err != nil {
		return nil
	}
	scope := env.Labels[kube.LabelEnv]
	if scope == "" || scope == "production" || strings.HasPrefix(scope, "preview-") {
		return nil
	}
	list, err := s.Kube.ListKusoAddonsLive(ctx, it.Namespace, map[string]string{kube.LabelProject: it.Project, kube.LabelEnv: scope})
	if err != nil {
		return fmt.Errorf("list the environment's addons: %w", err)
	}
	for i := range list {
		a := &list[i]
		id := a.Annotations[kube.AnnInBin]
		var m binMark
		// Only what an environment's delete stopped: an addon, group or
		// project in the bin by itself stays there.
		if id == "" || json.Unmarshal([]byte(a.Annotations[kube.AnnInBinItem]), &m) != nil || m.Kind != KindEnvironment {
			continue
		}
		if err := s.mark(ctx, kube.GVRAddons, it.Namespace, a.Name, nil, map[string]any{"stopped": m.Was}); err != nil {
			return fmt.Errorf("addon %s: %w", a.Name, err)
		}
		if err := s.mounts(ctx, it.Project, a.Name, false); err != nil {
			return fmt.Errorf("addon %s: %w", a.Name, err)
		}
		other, err := s.DB.GetTrashItem(ctx, id)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return err
		}
		left := slices.DeleteFunc(slices.Clone(other.Changes), func(c db.TrashChange) bool { return c.Kind == KindAddon && c.Name == a.Name })
		if err := s.DB.UpdateTrashChanges(ctx, other.ID, left); err != nil {
			return err
		}
	}
	return nil
}

// Forget drops the item of an object that a delete outside the bin has just
// removed for good (?now=true, or a purge of data after a plain delete), so
// the bin doesn't go on offering a restore of it. cancelled reports an item
// that was to erase the data when this delete (purged false) kept it: the
// purge is called off, never left to run against whatever has the name later.
func (s *Service) Forget(ctx context.Context, kind, project, name string, purged bool) (cancelled bool, _ error) {
	if s == nil || s.DB == nil {
		return false, nil
	}
	if kind == KindProject {
		name = project
	}
	it, err := s.DB.TrashItemOf(ctx, project, kind, name)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	_, err = s.DB.DeleteTrashItem(ctx, it.ID)
	return err == nil && it.PurgeData && !purged, err
}

// LockName is the operation lock of one object's deletes, restores and purges.
func LockName(project, kind, name string) string {
	sum := sha256.Sum256([]byte(project + "/" + kind + "/" + name))
	return "bin-" + hex.EncodeToString(sum[:10])
}

const binAction addonop.Op = "recycle bin action"

// hold keeps deletes, restores and purges of one object apart. The claim in
// the database says that one is under way; this says whether its server is
// still alive, so a claim left by one that isn't can be marked cut.
func (s *Service) hold(ctx context.Context, project, kind, name string) (context.Context, func(), error) {
	if s.Kube.Clientset == nil {
		return ctx, func() {}, nil
	}
	lock := LockName(project, kind, name)
	_, err := s.Kube.Clientset.CoreV1().Secrets(s.Namespace).Get(ctx, lock+addonop.LockSuffix, metav1.GetOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		return ctx, nil, fmt.Errorf("read recycle bin lock: %w", err)
	}
	left := err == nil
	l, err := addonop.For(s.Kube).Lock(ctx, s.Namespace, lock, binAction, addonop.KeepTTL)
	if errors.Is(err, addonop.ErrBusy) {
		return ctx, nil, fmt.Errorf("%w: %s %s", ErrBusy, kind, name)
	}
	if err != nil {
		return ctx, nil, err
	}
	if left {
		if err := s.DB.ExpireTrashClaim(ctx, project, kind, name); err != nil {
			l.Abandon(ctx)
			return ctx, nil, err
		}
	}
	held, stop := l.Keep(l.Holding(ctx))
	return held, func() { stop(); l.Release(ctx) }, nil
}

// claim takes the item for one restore or purge and re-reads it, so a second
// one at the same time, or a purge round holding an old copy of it, does
// nothing.
func (s *Service) claim(ctx context.Context, it *db.TrashItem) (context.Context, func(), error) {
	held, unlock, err := s.hold(ctx, it.Project, it.Kind, it.Name)
	if err != nil {
		return ctx, nil, err
	}
	cur, err := s.DB.GetTrashItem(ctx, it.ID)
	if err == nil {
		err = s.DB.ClaimTrashItem(ctx, it.ID)
	}
	if err == nil {
		*it = *cur
		return held, unlock, nil
	}
	unlock()
	switch {
	case errors.Is(err, db.ErrTrashBusy):
		err = fmt.Errorf("%w: %s %s", ErrBusy, it.Kind, it.Name)
	case errors.Is(err, sql.ErrNoRows):
		err = fmt.Errorf("%w: %s %s is no longer in the bin", ErrNotFound, it.Kind, it.Name)
	}
	return ctx, nil, err
}

// undo reverses changes, last first. An object marked by another item, or
// gone, is left alone.
func (s *Service) undo(ctx context.Context, it *db.TrashItem, changes []db.TrashChange) error {
	var errs []error
	for i := len(changes) - 1; i >= 0; i-- {
		c := changes[i]
		var err error
		switch c.Kind {
		case KindProject:
			err = s.unmark(ctx, kube.GVRProjects, s.Namespace, c.Name, it.ID, nil)
		case KindService:
			err = s.unmark(ctx, kube.GVRServices, it.Namespace, c.Name, it.ID, nil)
			if err == nil && !c.Was {
				err = s.Projects.StartService(ctx, it.Project, strings.TrimPrefix(c.Name, it.Project+"-"))
			}
		case KindEnvironment:
			err = s.unmark(ctx, kube.GVREnvironments, it.Namespace, c.Name, it.ID, map[string]any{"stopped": c.Was})
		case KindAddon:
			err = s.unmark(ctx, kube.GVRAddons, it.Namespace, c.Name, it.ID, map[string]any{"stopped": c.Was})
			if err == nil {
				err = s.mounts(ctx, it.Project, c.Name, false)
			}
		case kindCron:
			err = s.unmark(ctx, kube.GVRCrons, it.Namespace, c.Name, it.ID, map[string]any{"suspend": c.Was})
		}
		if err != nil && !apierrors.IsNotFound(err) && !errors.Is(err, projects.ErrNotFound) {
			errs = append(errs, fmt.Errorf("%s %s: %w", c.Kind, c.Name, err))
		}
	}
	return errors.Join(errs...)
}

// mounts unmounts an addon going into the bin from its services' envs, or
// mounts one coming out back where it was. The envs are rewritten in the
// background when that outlasts the request, so ErrEnvRefresh is no failure.
func (s *Service) mounts(ctx context.Context, project, fqn string, detach bool) error {
	if s.Addons == nil {
		return nil
	}
	var err error
	if detach {
		err = s.Addons.DetachBinned(ctx, project, fqn)
	} else {
		err = s.Addons.RemountRestored(ctx, project, fqn)
	}
	if errors.Is(err, addons.ErrEnvRefresh) {
		s.logger().Warn("trash: addon mounts still being updated", "project", project, "addon", fqn, "err", err)
		return nil
	}
	return err
}

func (s *Service) unmark(ctx context.Context, gvr schema.GroupVersionResource, ns, name, id string, spec map[string]any) error {
	u, err := s.Kube.Dynamic.Resource(gvr).Namespace(ns).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return err
	}
	if got := u.GetAnnotations()[kube.AnnInBin]; got != "" && got != id {
		return nil
	}
	return s.mark(ctx, gvr, ns, name, nil, spec)
}

// Get returns project's bin item id.
func (s *Service) Get(ctx context.Context, project, id string) (*db.TrashItem, error) {
	it, err := s.DB.GetTrashItem(ctx, id)
	if errors.Is(err, sql.ErrNoRows) || err == nil && it.Project != project {
		return nil, fmt.Errorf("%w: nothing in the bin of %s with id %s", ErrNotFound, project, id)
	}
	return it, err
}

// List lists project's bin, or every project's when "".
func (s *Service) List(ctx context.Context, project string) ([]db.TrashItem, error) {
	return s.DB.ListTrash(ctx, project)
}

// Purge deletes the item's object for good, the way the API deleted it
// before the bin, and drops the item. force purges an addon that variables
// still reference.
func (s *Service) Purge(ctx context.Context, it *db.TrashItem, force bool) error {
	return s.purgeItem(ctx, it, false, force)
}

func (s *Service) purgeItem(ctx context.Context, it *db.TrashItem, due, force bool) error {
	ctx, unlock, err := s.claim(ctx, it)
	if err != nil {
		return err
	}
	defer unlock()
	stale, err := s.stale(ctx, it)
	switch {
	case err != nil:
	case stale && it.Cut && !due:
		err = fmt.Errorf("%w: the delete or restore of %s %s was cut short, so it is not in the recycle bin. Delete it again, or restore it",
			ErrNotPurged, it.Kind, it.Name)
	case stale:
		// Nobody finished it in all its time in the bin, or a control-plane
		// database restored to before the item's restore brought the row back
		// for objects that are live again: drop the row, never the objects.
		s.logger().Warn("trash: item's objects are not in the bin, dropping only the row", "item", it.ID, "kind", it.Kind, "name", it.Name)
		if _, err := s.DB.DeleteTrashItem(ctx, it.ID); err != nil {
			return err
		}
		return fmt.Errorf("%w: %s %s is no longer in the recycle bin", ErrNotPurged, it.Kind, it.Name)
	default:
		err = s.purge(ctx, it, force)
	}
	if err != nil && it.Cut {
		_ = s.DB.ExpireTrashClaim(context.WithoutCancel(ctx), it.Project, it.Kind, it.Name)
	} else if err != nil {
		_ = s.DB.ReleaseTrashItem(context.WithoutCancel(ctx), it.ID)
	}
	return err
}

func (s *Service) purge(ctx context.Context, it *db.TrashItem, force bool) error {
	var err error
	switch it.Kind {
	case KindService:
		err = s.Projects.DeleteService(ctx, it.Project, it.Name)
	case KindEnvironment:
		err = s.Projects.DeleteEnvironment(ctx, it.Project, it.Name)
	case KindAddon:
		err = s.Addons.DeleteWith(ctx, it.Project, it.Name, addons.DeleteOptions{PurgeData: it.PurgeData, Force: force})
		if errors.Is(err, addons.ErrEnvRefresh) {
			s.logger().Warn("trash: addon purged, env refresh failed", "project", it.Project, "addon", it.Name, "err", err)
			err = nil
		}
	case KindEnvGroup:
		err = s.Projects.DeleteEnvGroup(ctx, it.Project, it.Name)
		if errors.Is(err, projects.ErrOperationPending) {
			s.logger().Info("trash: env group purge goes on in the background", "project", it.Project, "group", it.Name)
			err = nil
		}
	case KindProject:
		err = s.Projects.DeleteWithOptions(ctx, it.Project, projects.DeleteProjectOptions{PurgeData: it.PurgeData})
		if errors.Is(err, projects.ErrCleanupOrphans) {
			s.logger().Warn("trash: project purged with leftovers", "project", it.Project, "err", err)
			err = nil
		}
		if err == nil && s.ProjectPurged != nil {
			err = s.ProjectPurged(ctx, it.Project)
		}
	}
	if err != nil && !apierrors.IsNotFound(err) && !errors.Is(err, projects.ErrNotFound) && !errors.Is(err, addons.ErrNotFound) {
		return err
	}
	_, derr := s.DB.DeleteTrashItem(ctx, it.ID)
	return derr
}

// PurgeDue purges every item whose time is up; failures stay for the next
// round with their error recorded.
func (s *Service) PurgeDue(ctx context.Context) {
	due, err := s.DB.DueTrash(ctx, s.clock())
	if err != nil {
		s.logger().Warn("trash: list due items", "err", err)
		return
	}
	for i := range due {
		it := &due[i]
		err := s.purgeItem(ctx, it, true, false)
		if errors.Is(err, ErrBusy) || errors.Is(err, ErrNotFound) || errors.Is(err, ErrNotPurged) {
			continue
		}
		if err != nil {
			s.logger().Warn("trash: purge failed; retrying next round", "kind", it.Kind, "project", it.Project, "name", it.Name, "err", err)
			_ = s.DB.SetTrashError(ctx, it.ID, err.Error())
			// It waits for a person: say so once, not every round.
			waiting := errors.Is(err, addons.ErrReferenced) && it.LastError == err.Error()
			if s.Event != nil && !waiting {
				s.Event(ctx, it, "trash.purge_failed", err.Error())
			}
			continue
		}
		if s.Event != nil {
			s.Event(ctx, it, "trash.purge", fmt.Sprintf("purged %s %s of %s after %s in the recycle bin", it.Kind, it.Name, it.Project, s.Retention))
		}
	}
}

// PurgeInterval is how often Run looks for items whose time is up.
const PurgeInterval = 5 * time.Minute

// Run rebuilds lost items, stops what was created under a deleted parent and purges due ones until ctx ends. Leader-only.
func (s *Service) Run(ctx context.Context) {
	t := time.NewTicker(PurgeInterval)
	defer t.Stop()
	for {
		s.Recover(ctx)
		s.Sweep(ctx)
		s.PurgeDue(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func unstructuredBool(obj map[string]any, path ...string) (bool, bool, error) {
	cur := obj
	for i, p := range path {
		v, ok := cur[p]
		if !ok {
			return false, false, nil
		}
		if i == len(path)-1 {
			b, ok := v.(bool)
			return b, ok, nil
		}
		if cur, ok = v.(map[string]any); !ok {
			return false, false, nil
		}
	}
	return false, false, nil
}

// ParseRetention reads KUSO_TRASH_RETENTION: a Go duration or a number of
// days ("2d"); "" is DefaultRetention, "0" turns the bin off.
func ParseRetention(v string) (time.Duration, error) {
	v = strings.TrimSpace(v)
	switch {
	case v == "":
		return DefaultRetention, nil
	case v == "0":
		return 0, nil
	case strings.HasSuffix(v, "d"):
		var days float64
		if _, err := fmt.Sscanf(strings.TrimSuffix(v, "d"), "%g", &days); err != nil || days < 0 {
			return 0, fmt.Errorf("KUSO_TRASH_RETENTION %q: want a duration such as 48h or 2d", v)
		}
		return time.Duration(days * float64(24*time.Hour)), nil
	}
	d, err := time.ParseDuration(v)
	if err != nil || d < 0 {
		return 0, fmt.Errorf("KUSO_TRASH_RETENTION %q: want a duration such as 48h or 2d", v)
	}
	return d, nil
}

// stale reports an item none of whose recorded objects that still exist
// carries its mark: they were restored after the row was saved.
func (s *Service) stale(ctx context.Context, it *db.TrashItem) (bool, error) {
	marked, seen, err := s.recorded(ctx, it)
	return seen && !marked, err
}

// recorded looks at the objects the item recorded: marked when one carries
// its mark, seen when one exists without it.
func (s *Service) recorded(ctx context.Context, it *db.TrashItem) (marked, seen bool, _ error) {
	for _, c := range it.Changes {
		gvr, ns := kube.GVRProjects, s.Namespace
		switch c.Kind {
		case KindService:
			gvr, ns = kube.GVRServices, it.Namespace
		case KindEnvironment:
			gvr, ns = kube.GVREnvironments, it.Namespace
		case KindAddon:
			gvr, ns = kube.GVRAddons, it.Namespace
		case kindCron:
			gvr, ns = kube.GVRCrons, it.Namespace
		case KindProject:
		default:
			continue
		}
		u, err := s.Kube.Dynamic.Resource(gvr).Namespace(ns).Get(ctx, c.Name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			continue
		}
		if err != nil {
			return false, false, fmt.Errorf("check %s %s is still in the bin: %w", c.Kind, c.Name, err)
		}
		if u.GetAnnotations()[kube.AnnInBin] == it.ID {
			return true, seen, nil
		}
		seen = true
	}
	return false, seen, nil
}
