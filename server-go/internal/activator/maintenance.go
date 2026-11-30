package activator

import (
	"encoding/json"
	"html"
	"net/http"
	"strconv"
	"strings"

	"kuso/server/internal/kube"
)

// defaultMaintenanceRetryAfter is the Retry-After sent when the env sets none.
const defaultMaintenanceRetryAfter = 300

const defaultMaintenanceMessage = "We're making some changes and will be back shortly."

// writeMaintenance answers a request for an env in maintenance: 503 with
// Retry-After, as a page, JSON or text depending on Accept.
func writeMaintenance(w http.ResponseWriter, r *http.Request, m *kube.KusoMaintenance) {
	retry := m.RetryAfterSeconds
	if retry <= 0 {
		retry = defaultMaintenanceRetryAfter
	}
	msg := strings.TrimSpace(m.Message)
	if msg == "" {
		msg = defaultMaintenanceMessage
	}
	w.Header().Set("Retry-After", strconv.Itoa(retry))
	accept := r.Header.Get("Accept")
	if strings.Contains(accept, "application/json") && !strings.Contains(accept, "text/html") {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusServiceUnavailable)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"error": "maintenance", "message": msg, "retryAfterSeconds": retry,
		})
		return
	}
	page := activatorPage("Maintenance", "maintenance", "⚙", "Down for maintenance", html.EscapeString(msg))
	writeActivatorPage(w, r, http.StatusServiceUnavailable, page, "Down for maintenance: "+msg+"\n")
}
