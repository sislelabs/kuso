package handlers

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"kuso/server/internal/audit"
	"kuso/server/internal/db"
)

// productionSettings is GET /api/admin/settings/production-access.
type productionSettings struct {
	EditorsMayEditProduction bool `json:"editorsMayEditProduction"`
	// Editors are the people the production rule holds while that is off.
	Editors []db.ProductionEditor `json:"editors"`
}

func (h *SettingsHandler) GetProductionAccess(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	h.writeProductionAccess(ctx, w)
}

func (h *SettingsHandler) writeProductionAccess(ctx context.Context, w http.ResponseWriter) {
	var out productionSettings
	var err error
	if out.EditorsMayEditProduction, err = h.DB.EditorsMayEditProduction(ctx); err == nil {
		out.Editors, err = h.DB.ProductionEditors(ctx)
	}
	if err != nil {
		h.Logger.Error("settings: production access", "err", err)
		writeErr(w, http.StatusInternalServerError, "internal")
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// PutProductionAccess takes effect with the next request.
func (h *SettingsHandler) PutProductionAccess(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	var in struct {
		EditorsMayEditProduction *bool `json:"editorsMayEditProduction"`
	}
	if err := decodeStrict(r.Body, &in); err != nil || in.EditorsMayEditProduction == nil {
		writeErr(w, http.StatusBadRequest, badBody(err, `body must be {"editorsMayEditProduction": true|false}`))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	user := auditUser(ctx)
	if err := h.DB.SetSetting(ctx, db.EditorsMayEditProductionSetting, strconv.FormatBool(*in.EditorsMayEditProduction), user); err != nil {
		h.Logger.Error("settings: put production access", "err", err)
		writeErr(w, http.StatusInternalServerError, "internal")
		return
	}
	h.Audit.Log(ctx, audit.Entry{
		User: user, Severity: "warn", Action: "settings.production_access", Resource: "setting/production-access",
		Message: fmt.Sprintf("editorsMayEditProduction=%t", *in.EditorsMayEditProduction),
	})
	h.writeProductionAccess(ctx, w)
}
