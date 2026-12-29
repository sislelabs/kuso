package handlers

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"kuso/server/internal/audit"
	"kuso/server/internal/db"
)

const restoreTestsPath = "/api/admin/settings/restore-tests"

// restoreTestSettings is GET /api/admin/settings/restore-tests.
type restoreTestSettings struct {
	Enabled bool `json:"enabled"`
	// Skipped are the addons the last night passed over.
	Skipped []db.RestoreTestSkip `json:"skipped"`
}

func (h *SettingsHandler) GetRestoreTests(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	h.writeRestoreTests(ctx, w)
}

func (h *SettingsHandler) writeRestoreTests(ctx context.Context, w http.ResponseWriter) {
	var out restoreTestSettings
	var err error
	out.Skipped = []db.RestoreTestSkip{}
	if out.Enabled, err = h.DB.RestoreTestsOn(ctx); err == nil && out.Enabled {
		out.Skipped, err = h.DB.RestoreTestSkips(ctx)
	}
	if err != nil {
		h.Logger.Error("settings: restore tests", "err", err)
		writeErr(w, http.StatusInternalServerError, "internal")
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// PutRestoreTests applies from the next night. A test under way is finished.
func (h *SettingsHandler) PutRestoreTests(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	var in struct {
		Enabled *bool `json:"enabled"`
	}
	if err := decodeStrict(r.Body, &in); err != nil || in.Enabled == nil {
		writeErr(w, http.StatusBadRequest, badBody(err, `body must be {"enabled": true|false}`))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	user := auditUser(ctx)
	if err := h.DB.SetRestoreTests(ctx, *in.Enabled, user); err != nil {
		h.Logger.Error("settings: put restore tests", "err", err)
		writeErr(w, http.StatusInternalServerError, "internal")
		return
	}
	h.Audit.Log(ctx, audit.Entry{
		User: user, Severity: "info", Action: "settings.restore_tests", Resource: "setting/restore-tests",
		Message: fmt.Sprintf("enabled=%t", *in.Enabled),
	})
	h.writeRestoreTests(ctx, w)
}
