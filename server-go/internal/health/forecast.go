package health

import (
	"context"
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
	seen := map[string]bool{}
	vols, verr := w.Forecasts.ListVolumeUsageSince(ctx, since)
	if verr == nil {
		for _, v := range forecast.Volumes(vols, now) {
			what, owner := "kuso's own database", controlPlaneOwner
			if v.Addon != "" {
				what, owner = "addon "+strings.TrimPrefix(v.Addon, v.Project+"-"), v.Addon
			}
			key := "forecast:pvc:" + v.Namespace + "/" + v.PVC
			seen[key] = true
			w.forecastAlert(ctx, key, v.Result, "Disk of "+what,
				"A full disk stops the database accepting writes. "+dataVolumeAdvice(owner),
				map[string]string{"project": v.Project, "pvc": v.PVC, "namespace": v.Namespace, "kind": "capacity.forecast"})
		}
	}
	nodes, nerr := w.Forecasts.ListNodeMetricsSince(ctx, since)
	if nerr == nil {
		for _, n := range forecast.Nodes(nodes, now) {
			key := "forecast:node:" + n.Node + ":disk"
			seen[key] = true
			w.forecastAlert(ctx, key, n.Disk, "Node "+n.Node+" disk",
				"Once it is full the node evicts pods and Postgres on it stops accepting writes. Check what grows (images, logs, volumes) and free space or add disk.",
				map[string]string{"node": n.Node, "kind": "capacity.forecast"})
		}
	}
	// Nothing measured it for the whole window: it is gone or out of use.
	var gone []string
	w.mu.Lock()
	for k := range w.fired {
		if (verr == nil && strings.HasPrefix(k, "forecast:pvc:") || nerr == nil && strings.HasPrefix(k, "forecast:node:")) && !seen[k] {
			gone = append(gone, k)
		}
	}
	w.mu.Unlock()
	for _, k := range gone {
		w.takeFired(k)
		name := strings.TrimSuffix(strings.TrimPrefix(strings.TrimPrefix(k, "forecast:pvc:"), "forecast:node:"), ":disk")
		w.clearAlert(ctx, k, k, "Disk of "+name, "It is no longer in use.", map[string]string{"kind": "capacity.forecast"})
	}
}

func (w *Watcher) forecastAlert(ctx context.Context, key string, r forecast.Result, name, body string, extra map[string]string) {
	w.mu.Lock()
	fired := w.fired[key]
	fire := !fired && r.Soon()
	clear := fired && (r.FullAt == nil || r.Days > 2*int(forecast.AlertWithin/(24*time.Hour)))
	setFired(w.fired, key, fire || fired && !clear)
	w.mu.Unlock()
	if clear {
		w.clearAlert(ctx, key, key, name, "It is no longer on course to fill up soon.", extra)
	}
	if !fire {
		return
	}
	sev := "warn"
	if r.Days <= 1 {
		sev = "error"
	}
	w.fireAlert(notify.AlertFired(name+" "+r.Text(), body, sev, extra), key, key)
}
