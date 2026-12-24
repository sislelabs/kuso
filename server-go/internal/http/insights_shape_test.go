package http

import (
	"net/http"
	"strings"
	"testing"
)

// The page draws whatever lists it gets, and null is not one.
func TestInsightsWithoutPrometheusKeepsItsShape(t *testing.T) {
	t.Setenv("KUSO_PROMETHEUS_URL", "http://127.0.0.1:1")
	g, _ := personRig(t)
	w := call(g.r, g.session(t, "padmin", nil), http.MethodGet, "/api/insights?range=1h", "")
	body := w.Body.String()
	if w.Code != http.StatusOK || !strings.Contains(body, `"requestsAvailable":false`) || !strings.Contains(body, `"service":"web"`) || strings.Contains(body, "null") {
		t.Errorf("insights: %d %s", w.Code, body)
	}
}
