package handlers

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"kuso/server/internal/audit"
	"kuso/server/internal/envisolation"
)

// GetNetwork returns the node-IP block toggle and what it covers.
func (h *SettingsHandler) GetNetwork(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	h.writeNetwork(ctx, w)
}

func (h *SettingsHandler) writeNetwork(ctx context.Context, w http.ResponseWriter) {
	if h.Network == nil {
		writeErr(w, http.StatusServiceUnavailable, "cluster unavailable")
		return
	}
	out, err := h.Network.NetworkSettings(ctx, h.DB)
	if err != nil {
		h.Logger.Error("settings: network", "err", err)
		writeErr(w, http.StatusInternalServerError, "internal")
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// PutNetwork switches the node-IP block. The leader's sync applies it to
// every project and the build daemon within its tick (2 minutes).
func (h *SettingsHandler) PutNetwork(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	var in struct {
		BlockNodeIPs *bool `json:"blockNodeIPs"`
		Force        bool  `json:"force"`
	}
	if err := decodeStrict(r.Body, &in); err != nil || in.BlockNodeIPs == nil {
		writeErr(w, http.StatusBadRequest, badBody(err, `body must be {"blockNodeIPs": true|false, "force"?: true}`))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	if h.Network == nil {
		writeErr(w, http.StatusServiceUnavailable, "cluster unavailable")
		return
	}
	if *in.BlockNodeIPs && !in.Force {
		cur, err := h.Network.NetworkSettings(ctx, h.DB)
		if err != nil {
			h.Logger.Error("settings: network", "err", err)
			writeErr(w, http.StatusInternalServerError, "internal")
			return
		}
		if !cur.HairpinSafe {
			writeErr(w, http.StatusConflict, "Traefik has no LoadBalancer Service publishing a node IP ("+strings.Join(cur.NodeCIDRs, ", ")+
				"), so an app calling its own public URL may reach the node directly and would be cut off; send \"force\": true to block anyway")
			return
		}
	}
	v := "off"
	if *in.BlockNodeIPs {
		v = "on"
	}
	user := auditUser(ctx)
	if err := h.DB.SetSetting(ctx, envisolation.NodeIPBlockSetting, v, user); err != nil {
		h.Logger.Error("settings: put network", "err", err)
		writeErr(w, http.StatusInternalServerError, "internal")
		return
	}
	h.Audit.Log(ctx, audit.Entry{
		User: user, Severity: "warn", Action: "settings.network", Resource: "setting/network",
		Message: fmt.Sprintf("blockNodeIPs=%s force=%v", v, in.Force),
	})
	h.writeNetwork(ctx, w)
}
