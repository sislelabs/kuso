package nodewatch

import (
	"context"
	"time"

	corev1 "k8s.io/api/core/v1"

	"kuso/server/internal/db"
	"kuso/server/internal/notify"
)

const (
	// reconcileEvery bounds how long an event can stay open that no
	// condition on a node points at, such as one about a deleted node.
	reconcileEvery = 10 * time.Minute
	// newsFor: the end of an older outage closes its event without a message.
	newsFor = 24 * time.Hour
)

// openKey is an open event about a node.
type openKey struct {
	typ  notify.EventType
	node string
}

func unreachable(node string) openKey { return openKey{notify.EventNodeUnreachable, node} }

// openRows reads the open events about nodes, nil when it can't or when
// nothing calls for a look.
func (w *Watcher) openRows(ctx context.Context, nodes []*corev1.Node, now time.Time) map[openKey][]db.NotificationEvent {
	due := now.Sub(w.reconciled) >= reconcileEvery
	for _, n := range nodes {
		due = due || !isReady(n) || n.Annotations[CordonAnnotation] == "true"
	}
	if !due {
		return nil
	}
	rctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	rows, err := w.Notify.OpenEvents(rctx, notify.EventNodeUnreachable, notify.EventNodeUpdatesApplied)
	if err != nil {
		w.Logger.Warn("nodewatch list open events", "err", err)
		return nil
	}
	if rows == nil {
		return nil
	}
	w.reconciled = now
	out := map[openKey][]db.NotificationEvent{}
	for _, r := range rows {
		k := openKey{notify.EventType(r.Type), r.Extra["node"]}
		out[k] = append(out[k], r)
	}
	return out
}

// closeOver ends the open events of nodes that are gone, or that came back
// while nobody watched. told are the nodes whose outage this process is
// tracking or just announced the end of.
func (w *Watcher) closeOver(nodes []*corev1.Node, open map[openKey][]db.NotificationEvent, told map[string]bool, now time.Time) {
	if len(nodes) == 0 {
		return
	}
	have := map[string]*corev1.Node{}
	for _, n := range nodes {
		have[n.Name] = n
	}
	for k, rows := range open {
		n := have[k.node]
		if k.node == "" || told[k.node] && n != nil {
			continue
		}
		var e notify.Event
		switch {
		case n == nil:
			e = notify.NodeRemoved(k.node)
		case k.typ == notify.EventNodeUnreachable && isReady(n) && n.Annotations[CordonAnnotation] != "true":
			e = notify.NodeRecovered(k.node, 0)
		default:
			continue
		}
		var err error
		if k.typ == notify.EventNodeUnreachable && now.Sub(rows[0].CreatedAt) < newsFor {
			err = w.Notify.EmitDurable(e)
		} else {
			err = w.Notify.CloseRows(e, rows)
		}
		if err != nil {
			w.Logger.Warn("nodewatch close event", "node", k.node, "err", err)
			w.reconciled = time.Time{}
		}
	}
}
