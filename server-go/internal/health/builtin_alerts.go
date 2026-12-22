package health

import (
	"context"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/db"
	"kuso/server/internal/notify"
)

// The disk, forecast, backlog and node alerts. Each has a rule id, which
// is what pairs the all-clear with the alert in "Needs attention"; it is
// the alert's key in fired unless noted. db.alertRuleID works the same ids
// out for alerts sent before they carried one, so keep the two in step.

// OpenAlertStore reads the alerts still open in the feed (*db.DB).
type OpenAlertStore interface {
	OpenAlerts(ctx context.Context) ([]db.OpenAlert, error)
}

// dbVolumeRuleID covers both levels of a database volume's alert.
func dbVolumeRuleID(ns, pvc string) string { return "dbpvc:" + ns + "/" + pvc }

// fireAlert sends an alert whose keys are already set in fired, and unsets
// them when it reached nobody so the next check tries again.
func (w *Watcher) fireAlert(e notify.Event, ruleID string, keys ...string) {
	e.Extra["rule_id"] = ruleID
	if w.sendDurable(e) == nil {
		return
	}
	w.mu.Lock()
	for _, k := range keys {
		delete(w.fired, k)
	}
	w.mu.Unlock()
}

// clearAlert sends the all-clear of ruleID, whose key is already unset. It
// takes the project and severity the alert went out with, so the
// all-clear reaches the same channels.
func (w *Watcher) clearAlert(ctx context.Context, key, ruleID, name, body string, extra map[string]string) {
	extra["rule_id"] = ruleID
	if w.OpenAlerts != nil {
		if open, err := w.OpenAlerts.OpenAlerts(ctx); err == nil {
			for _, a := range open {
				if a.RuleID != ruleID {
					continue
				}
				if a.Project != "" {
					extra["project"] = a.Project
				}
				if extra["severity"] != "error" {
					extra["severity"] = a.Severity
				}
			}
		}
	}
	if w.sendDurable(notify.AlertResolved(name, body, extra)) != nil {
		w.mu.Lock()
		w.fired[key] = true
		w.mu.Unlock()
	}
}

// takeFired unsets key and reports whether it was set.
func (w *Watcher) takeFired(key string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	was := w.fired[key]
	delete(w.fired, key)
	return was
}

// seedFired marks the alerts still open in the feed as fired. An older
// server dropped the mark without an all-clear; the next check that finds
// the condition gone now sends it.
func (w *Watcher) seedFired(ctx context.Context) {
	if w.seeded || w.OpenAlerts == nil {
		return
	}
	rctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	open, err := w.OpenAlerts.OpenAlerts(rctx)
	if err != nil {
		w.Logger.Warn("health: read open alerts; retrying next tick", "err", err)
		return
	}
	w.seeded = true
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, a := range open {
		switch id := a.RuleID; {
		case strings.HasPrefix(id, "dbpvc:"):
			w.fired[id+":warn"] = true
		case strings.HasPrefix(id, "node-disk-fill:"):
			w.fired["node:"+strings.TrimPrefix(id, "node-disk-fill:")+":disk-fill"] = true
		case id == backlogKey, strings.HasPrefix(id, "pvc:"), strings.HasPrefix(id, "forecast:"), strings.HasPrefix(id, "node:"):
			w.fired[id] = true
		}
	}
}

// clearGone sends the all-clear for alerts about a volume or node that no
// longer exists: no check visits it again.
func (w *Watcher) clearGone(ctx context.Context, nodes map[string]bool) {
	var keys []string
	w.mu.Lock()
	for k := range w.fired {
		keys = append(keys, k)
	}
	w.mu.Unlock()
	for _, key := range keys {
		what, rule := "", key
		switch {
		case strings.HasPrefix(key, "dbpvc:") || strings.HasPrefix(key, "pvc:"):
			ns, pvc := w.Namespace, strings.TrimSuffix(strings.TrimPrefix(key, "pvc:"), ":full")
			if strings.HasPrefix(key, "dbpvc:") {
				rule = strings.TrimSuffix(strings.TrimSuffix(key, ":crit"), ":warn")
				ns, pvc, _ = strings.Cut(strings.TrimPrefix(rule, "dbpvc:"), "/")
			}
			_, err := w.Kube.Clientset.CoreV1().PersistentVolumeClaims(ns).Get(ctx, pvc, metav1.GetOptions{})
			if !apierrors.IsNotFound(err) {
				continue
			}
			what = "Volume " + ns + "/" + pvc
		case strings.HasPrefix(key, "node:"):
			node, kind, _ := strings.Cut(strings.TrimPrefix(key, "node:"), ":")
			if len(nodes) == 0 || nodes[node] {
				continue
			}
			if kind == "disk-fill" {
				rule = nodeDiskRuleID(node)
			}
			what = "Node " + node
		default:
			continue
		}
		if !w.takeFired(key) {
			continue
		}
		w.takeFired(rule + ":warn")
		w.takeFired(rule + ":crit")
		w.clearAlert(ctx, key, rule, what, what+" no longer exists.", map[string]string{})
	}
}
