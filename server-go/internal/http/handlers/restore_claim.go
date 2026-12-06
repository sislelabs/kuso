package handlers

import (
	"context"
	"errors"
	"net/http"

	"kuso/server/internal/addonop"
)

// claimRestore makes the caller the only one, on any replica, between asking
// whether a backup or restore of the environment dest runs and creating its
// Job. Call release once the Job exists. ok is false, with the response
// written, otherwise.
func (h *BackupsHandler) claimRestore(ctx context.Context, w http.ResponseWriter, ns, dest string) (release func(), ok bool) {
	return h.holdOp(ctx, w, func(g addonop.Guard) (*addonop.Lock, error) {
		return g.Lock(ctx, ns, dest, "volume backup or restore", addonop.StartTTL)
	})
}

// beginAddonOp is claimRestore for op on an addon; it also refuses op while
// something runs on the addon that it may not run next to.
func (h *BackupsHandler) beginAddonOp(ctx context.Context, w http.ResponseWriter, ns, addonCR string, op addonop.Op) (release func(), ok bool) {
	return h.holdOp(ctx, w, func(g addonop.Guard) (*addonop.Lock, error) {
		return g.Begin(ctx, ns, addonCR, op, addonop.StartTTL)
	})
}

// keepAddonOp is beginAddonOp for work that can outlast StartTTL: the lock
// is renewed until release, and the returned context ends if it is lost.
func (h *BackupsHandler) keepAddonOp(ctx context.Context, w http.ResponseWriter, ns, addonCR string, op addonop.Op) (context.Context, func(), bool) {
	var l *addonop.Lock
	if _, ok := h.holdOp(ctx, w, func(g addonop.Guard) (*addonop.Lock, error) {
		var err error
		l, err = g.Begin(ctx, ns, addonCR, op, addonop.KeepTTL)
		return l, err
	}); !ok {
		return ctx, nil, false
	}
	held, stop := l.Keep(ctx)
	return held, func() { stop(); l.Release(ctx) }, true
}

func (h *BackupsHandler) holdOp(ctx context.Context, w http.ResponseWriter, take func(addonop.Guard) (*addonop.Lock, error)) (func(), bool) {
	l, err := take(addonop.For(h.Kube))
	if errors.Is(err, addonop.ErrBusy) {
		writeErr(w, http.StatusConflict, err.Error())
		return nil, false
	}
	if err != nil {
		h.Logger.Error("backup: start operation", "err", err)
		writeErr(w, http.StatusBadGateway, err.Error())
		return nil, false
	}
	return func() { l.Release(ctx) }, true
}
