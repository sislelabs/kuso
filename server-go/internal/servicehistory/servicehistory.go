// Package servicehistory keeps what kuso recorded about a service (builds,
// logs, errors, requests, deploy checks, usage) with it when it is renamed.
// The rows name the service, so without this they stay behind and show up on
// the next service that takes the old name.
package servicehistory

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"kuso/server/internal/db"
	"kuso/server/internal/kube"
)

const (
	interval = time.Minute
	// stragglers: how long after a rename pods of the old name may still
	// write their last lines.
	stragglers = time.Minute
)

// Store is the part of db.DB this needs.
type Store interface {
	RecordServiceRename(ctx context.Context, project, from, to string, at time.Time) (db.RecordedRename, error)
	ListServiceRenames(ctx context.Context) ([]db.RecordedRename, error)
	UnrecordedServiceRenames(ctx context.Context) ([]db.RecordedRename, error)
	MoveServiceHistory(ctx context.Context, r db.RecordedRename, until time.Time) error
	MoveServiceLines(ctx context.Context, r db.RecordedRename, until time.Time) error
	MarkServiceHistoryMoved(ctx context.Context, id int64) error
}

// Mover finishes what db.DB.RenameServiceHistory starts during a rename: it
// brings the logs, requests and errors.
type Mover struct {
	Store Store
	// Services lists a project's services.
	Services func(ctx context.Context, project string) ([]kube.KusoService, error)
	Logger   *slog.Logger
}

// Run moves what renames left, first taking up those only the revision
// history knows, until ctx ends. Leader-only.
func (m *Mover) Run(ctx context.Context) {
	adopted := false
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		if !adopted {
			err := m.adopt(ctx)
			adopted = err == nil
			if err != nil {
				m.Logger.Warn("service history: read earlier renames", "err", err)
			}
		}
		if err := m.pass(ctx, time.Now()); err != nil {
			m.Logger.Warn("service history: move", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (m *Mover) adopt(ctx context.Context) error {
	old, err := m.Store.UnrecordedServiceRenames(ctx)
	if err != nil {
		return err
	}
	for _, r := range old {
		if _, err := m.Store.RecordServiceRename(ctx, r.Project, r.From, r.To, r.At); err != nil {
			return err
		}
	}
	return nil
}

// pass goes through the renames oldest first: a service renamed twice brings
// its first name's rows along in two steps.
func (m *Mover) pass(ctx context.Context, now time.Time) error {
	all, err := m.Store.ListServiceRenames(ctx)
	if err != nil {
		return err
	}
	services := map[string]map[string]*kube.KusoService{}
	for i, r := range all {
		if r.HistoryMoved || now.Sub(r.At) < stragglers {
			continue
		}
		byName, ok := services[r.Project]
		if !ok {
			list, err := m.Services(ctx, r.Project)
			if err != nil {
				return fmt.Errorf("list services of %s: %w", r.Project, err)
			}
			byName = map[string]*kube.KusoService{}
			for j := range list {
				byName[kube.ServiceShort(r.Project, list[j].Name)] = &list[j]
			}
			services[r.Project] = byName
		}
		// The service this rename led to, under the name it has now. One
		// created after the rename is another service: this one is deleted,
		// and its rows are nobody's to show.
		if svc := byName[finalName(all[i:])]; svc != nil && !kube.ServiceSince(svc).After(r.At) {
			until := r.At.Add(stragglers)
			if taker := byName[r.From]; taker != nil && taker.CreationTimestamp.After(r.At) && taker.CreationTimestamp.Time.Before(until) {
				until = taker.CreationTimestamp.Time
			}
			if err := m.Store.MoveServiceHistory(ctx, r, until); err != nil {
				return err
			}
			if err := m.Store.MoveServiceLines(ctx, r, until); err != nil {
				return err
			}
			m.Logger.Info("service history: moved to the new name", "project", r.Project, "from", r.From, "to", r.To)
		}
		if err := m.Store.MarkServiceHistoryMoved(ctx, r.ID); err != nil {
			return err
		}
	}
	return nil
}

// finalName follows renames[0] through the renames after it.
func finalName(renames []db.RecordedRename) string {
	project, name := renames[0].Project, renames[0].To
	for _, r := range renames[1:] {
		if r.Project == project && r.From == name {
			name = r.To
		}
	}
	return name
}
