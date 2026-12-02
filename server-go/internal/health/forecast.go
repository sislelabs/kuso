package health

import (
	"context"
	"fmt"
	"strings"
	"time"

	"kuso/server/internal/db"
	"kuso/server/internal/forecast"
	"kuso/server/internal/notify"
)

// ForecastStore keeps the volume readings the capacity forecast fits
// (*db.DB satisfies it).
type ForecastStore interface {
	InsertVolumeUsage(ctx context.Context, v db.VolumeUsage) error
	ListVolumeUsageSince(ctx context.Context, since time.Time) ([]db.VolumeUsage, error)
	ListNodeMetricsSince(ctx context.Context, since time.Time) ([]db.NodeMetric, error)
}

// recordVolume stores one database volume reading for the forecast.
func (w *Watcher) recordVolume(ctx context.Context, v dataVolume, used, capacity int64) {
	if w.Forecasts == nil || capacity <= 0 {
		return
	}
	addon := ""
	if v.Owner != controlPlaneOwner {
		addon = v.Owner
	}
	err := w.Forecasts.InsertVolumeUsage(ctx, db.VolumeUsage{
		Namespace: v.Namespace, PVC: v.PVC, Ts: w.clock(), Project: v.Project, Addon: addon,
		UsedBytes: used, CapacityBytes: capacity,
	})
	if err != nil && w.Logger != nil {
		w.Logger.Warn("health: record volume usage", "pvc", v.Namespace+"/"+v.PVC, "err", err)
	}
}

// checkForecasts alerts once when a database volume or a node's disk is
// on course to fill within forecast.AlertWithin, and re-arms when the
// forecast moves out past it.
func (w *Watcher) checkForecasts(ctx context.Context) {
	if w.Forecasts == nil {
		return
	}
	now := w.clock()
	since := now.Add(-forecast.Window)
	if vols, err := w.Forecasts.ListVolumeUsageSince(ctx, since); err == nil {
		for _, v := range forecast.Volumes(vols, now) {
			what, owner := "kuso's own database", controlPlaneOwner
			if v.Addon != "" {
				what, owner = "addon "+strings.TrimPrefix(v.Addon, v.Project+"-"), v.Addon
			}
			w.forecastAlert("forecast:pvc:"+v.Namespace+"/"+v.PVC, v.Result,
				fmt.Sprintf("Disk of %s %s", what, v.Text()),
				"A full disk stops the database accepting writes. "+dataVolumeAdvice(owner),
				map[string]string{"project": v.Project, "pvc": v.PVC, "namespace": v.Namespace, "kind": "capacity.forecast"})
		}
	}
	if nodes, err := w.Forecasts.ListNodeMetricsSince(ctx, since); err == nil {
		for _, n := range forecast.Nodes(nodes, now) {
			w.forecastAlert("forecast:node:"+n.Node+":disk", n.Disk,
				fmt.Sprintf("Node %s disk %s", n.Node, n.Disk.Text()),
				"Once it is full the node evicts pods and Postgres on it stops accepting writes. Check what grows (images, logs, volumes) and free space or add disk.",
				map[string]string{"node": n.Node, "kind": "capacity.forecast"})
		}
	}
}

func (w *Watcher) forecastAlert(key string, r forecast.Result, title, body string, extra map[string]string) {
	w.mu.Lock()
	fired := w.fired[key]
	fire := !fired && r.Soon()
	switch {
	case fire:
		w.fired[key] = true
	case fired && (r.FullAt == nil || r.Days > 2*int(forecast.AlertWithin/(24*time.Hour))):
		delete(w.fired, key)
	}
	w.mu.Unlock()
	if !fire {
		return
	}
	sev := "warn"
	if r.Days <= 1 {
		sev = "error"
	}
	w.send(notify.AlertFired(title, body, sev, extra))
}
