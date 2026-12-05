package tools

import (
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sislelabs/kuso/mcp/internal/kusoclient"
)

// While kuso's database is down the server answers DB-backed lists with
// 200 [] and X-Kuso-Db: unavailable. A tool result built from such an
// answer must say so, or an agent reads "no builds" as the truth.
func TestToolResultNotesDBOutage(t *testing.T) {
	var down atomic.Bool
	sess, _ := fullSession(t, false, func(w http.ResponseWriter, _ *http.Request) {
		if down.Load() {
			w.Header().Set("X-Kuso-Db", "unavailable")
		}
		_, _ = io.WriteString(w, `[]`)
	})
	args := map[string]any{}
	text, isErr, err := callText(t, sess, "list_projects", args)
	if err != nil || isErr || strings.Contains(text, kusoclient.DBUnavailableNote) {
		t.Fatalf("healthy: err=%v isErr=%v text=%q", err, isErr, text)
	}
	down.Store(true)
	text, isErr, err = callText(t, sess, "list_projects", args)
	if err != nil || isErr || !strings.HasPrefix(text, kusoclient.DBUnavailableNote) {
		t.Fatalf("outage: err=%v isErr=%v text=%q, want it to start with the note", err, isErr, text)
	}
}
