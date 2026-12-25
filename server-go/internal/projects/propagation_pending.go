// Owed propagation: the record that a service's envs still lag its spec.
//
// A service save and the env writes that carry it to the pods are separate
// API calls, and the second can fail (a run of 409s while the operator
// patches, the request's deadline, the server dying). The save therefore
// writes a marker annotation naming the changed fields into the same
// service update, propagation clears it, and a leader-elected loop replays
// whatever is left. Services without a marker are never touched.

package projects

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"kuso/server/internal/kube"
)

const annPropagation = "kuso.sislelabs.com/propagation-pending"

// ErrPropagationPending: the service spec is saved, but not every env has
// it yet. The repair loop keeps retrying.
var ErrPropagationPending = errors.New("projects: saved, but not yet applied to every environment (kuso keeps retrying in the background)")

type pendingPropagation struct {
	ID       string    `json:"id"`
	At       time.Time `json:"at"`
	Attempts int       `json:"attempts,omitempty"`
	// Fields are the changedFields flags that are set. A name this binary
	// doesn't know (written by a newer one) is ignored.
	Fields     []string `json:"fields,omitempty"`
	SecretsRev string   `json:"secretsRev,omitempty"`
	BranchFrom string   `json:"branchFrom,omitempty"`
	BranchTo   string   `json:"branchTo,omitempty"`
	// Envs are the env CRs left to write; nil means all of them. Narrowed
	// after a partial failure so the envs that took the change are left
	// alone by the replay.
	Envs []string `json:"envs"`
	// Since is when the newest save the marker carries was made; At moves
	// with every attempt. Zero on markers written before it.
	Since time.Time `json:"since,omitzero"`
}

// savedAt is when what the marker owes was decided. A deploy to an env
// after it is newer than the marker, and its replay must leave that alone.
func (p *pendingPropagation) savedAt() time.Time {
	if p == nil {
		return time.Time{}
	}
	if !p.Since.IsZero() {
		return p.Since
	}
	return p.At
}

func readPropagation(svc *kube.KusoService) *pendingPropagation {
	raw := svc.Annotations[annPropagation]
	if raw == "" {
		return nil
	}
	var p pendingPropagation
	if err := json.Unmarshal([]byte(raw), &p); err != nil || p.ID == "" {
		return nil
	}
	return &p
}

func (p *pendingPropagation) changed() changedFields {
	var c changedFields
	if p == nil {
		return c
	}
	v := reflect.ValueOf(&c).Elem()
	for _, name := range p.Fields {
		if f := v.FieldByName(name); f.IsValid() && f.Kind() == reflect.Bool {
			f.SetBool(true)
		}
	}
	c.SecretsRev, c.BranchFrom, c.BranchTo = p.SecretsRev, p.BranchFrom, p.BranchTo
	return c
}

func (p *pendingPropagation) set(svc *kube.KusoService, c changedFields) {
	p.Fields = nil
	v := reflect.ValueOf(c)
	for i := 0; i < v.NumField(); i++ {
		if v.Field(i).Kind() == reflect.Bool && v.Field(i).Bool() {
			p.Fields = append(p.Fields, v.Type().Field(i).Name)
		}
	}
	p.SecretsRev, p.BranchFrom, p.BranchTo = c.SecretsRev, c.BranchFrom, c.BranchTo
	raw, err := json.Marshal(p)
	if err != nil {
		return
	}
	if svc.Annotations == nil {
		svc.Annotations = map[string]string{}
	}
	svc.Annotations[annPropagation] = string(raw)
}

// covers reports whether the marker still owes the named env a write.
func (p *pendingPropagation) covers(env string) bool {
	return p != nil && (p.Envs == nil || slices.Contains(p.Envs, env))
}

// nextTry spaces replays out. The first wait leaves a save that is still
// propagating alone.
func (p *pendingPropagation) nextTry() time.Time {
	return p.At.Add(min(30*time.Second<<min(p.Attempts, 5), 15*time.Minute))
}

// markPropagation records inside a service update that its envs owe c, on
// top of anything an earlier save still owes. Call it in the mutate closure
// that changes the spec.
func markPropagation(svc *kube.KusoService, c changedFields) {
	if c.none() {
		return
	}
	now := time.Now().UTC()
	p := pendingPropagation{ID: uuid.NewString(), At: now, Since: now}
	p.set(svc, readPropagation(svc).changed().union(c))
}

// owePropagation records a failed pass: envs still owe c. prev is the marker
// the pass started from; a marker written since then is merged with, not
// replaced. Detached from the caller's context, whose deadline is a common
// reason for the failure.
func (s *Service) owePropagation(ctx context.Context, ns, name string, c changedFields, prev *pendingPropagation, envs []string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	_, err := s.Kube.UpdateKusoServiceWithRetry(ctx, ns, name, func(svc *kube.KusoService) error {
		live := readPropagation(svc)
		p := pendingPropagation{ID: uuid.NewString(), At: time.Now().UTC()}
		p.Since = p.At
		switch {
		case live != nil && (prev == nil || live.ID != prev.ID):
			c = live.changed().union(c)
			p.Since = live.savedAt()
		default:
			p.Envs = envs
			if prev != nil {
				p.Attempts = prev.Attempts + 1
				p.Since = prev.savedAt()
			}
		}
		p.set(svc, c)
		return nil
	})
	if err != nil {
		slog.ErrorContext(ctx, "propagate: could not record owed propagation", "service", name, "err", err)
	}
}

func (s *Service) clearPropagation(ctx context.Context, ns, name string, done *pendingPropagation) {
	if done == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	_, err := s.Kube.UpdateKusoServiceWithRetry(ctx, ns, name, func(svc *kube.KusoService) error {
		if live := readPropagation(svc); live == nil || live.ID != done.ID {
			return kube.ErrAbortRetry
		}
		delete(svc.Annotations, annPropagation)
		return nil
	})
	if err != nil && !errors.Is(err, kube.ErrAbortRetry) {
		slog.WarnContext(ctx, "propagate: could not clear the propagation marker; the repair loop will", "service", name, "err", err)
	}
}

// propagationRepairInterval is how often the leader looks for markers. The
// service list comes from the informer.
const propagationRepairInterval = 30 * time.Second

// RunPropagationRepair replays owed propagations until ctx ends. Leader-only.
func (s *Service) RunPropagationRepair(ctx context.Context) {
	t := time.NewTicker(propagationRepairInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.repairPropagation(ctx, time.Now())
			s.renewUnsetMounts(ctx)
		}
	}
}

func (s *Service) repairPropagation(ctx context.Context, now time.Time) {
	s.repairBaseDomains(ctx)
	svcs, err := s.Kube.ListKusoServices(ctx, "")
	if err != nil {
		slog.WarnContext(ctx, "propagation repair: list services", "err", err)
		return
	}
	s.settleCreates(ctx, svcs)
	s.repairDomains(ctx, svcs)
	for i := range svcs {
		svc := &svcs[i]
		p := readPropagation(svc)
		if p == nil || svc.DeletionTimestamp != nil || now.Before(p.nextTry()) {
			continue
		}
		if err := s.repairService(ctx, svc, now); err != nil {
			slog.WarnContext(ctx, "propagation repair: envs still lag the service",
				"project", svc.Spec.Project, "service", svc.Name, "fields", p.Fields, "envs", p.Envs, "attempts", p.Attempts, "err", err)
		} else {
			slog.InfoContext(ctx, "propagation repair: envs brought level",
				"project", svc.Spec.Project, "service", svc.Name, "fields", p.Fields)
		}
	}
}

func (s *Service) repairService(ctx context.Context, listed *kube.KusoService, now time.Time) error {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	project := listed.Spec.Project
	short := listed.Labels[labelService]
	if short == "" {
		short = shortServiceName(project, listed.Name)
	}
	mu := s.lockService(project, short)
	defer mu.Unlock()
	svc, err := s.Kube.GetKusoService(ctx, listed.Namespace, listed.Name)
	if err != nil {
		return err
	}
	p := readPropagation(svc)
	if p == nil || now.Before(p.nextTry()) {
		return nil
	}
	if proj, err := s.Kube.GetKusoProject(ctx, s.Namespace, project); err == nil && kube.ProjectDeleting(proj) {
		return nil
	}
	return s.propagate(ctx, listed.Namespace, project, short, svc, changedFields{}, p)
}

// pendingFieldNames lists a marker's fields the way DriftReport names them.
func pendingFieldNames(p *pendingPropagation) []string {
	var out []string
	for _, f := range p.Fields {
		out = append(out, strings.ToLower(f[:1])+f[1:])
	}
	if p.BranchTo != "" {
		out = append(out, "branch")
	}
	if p.SecretsRev != "" {
		out = append(out, "secretsRev")
	}
	return out
}
