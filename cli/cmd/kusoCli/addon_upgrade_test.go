package kusoCli

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"kuso/pkg/kusoApi"
)

func TestRenderAddonUpgrade(t *testing.T) {
	n := func(i int64) *int64 { return &i }
	render := func(u addonUpgrade) string {
		var b bytes.Buffer
		u.SourceAddon, u.TargetAddon, u.SourceVersion, u.TargetVersion = "db", "db17", "16", "17"
		renderAddonUpgrade(&b, "p", u)
		return b.String()
	}
	if out := render(addonUpgrade{Phase: "copied", Tables: n(3), Rows: n(41)}); !strings.Contains(out, "every table") || !strings.Contains(out, "upgrade switch p db") {
		t.Error(out)
	}
	if out := render(addonUpgrade{Phase: "copied", Tables: n(3), Rows: n(41), Drift: true, Blockers: []string{"staging"}}); strings.Contains(out, "every table") || strings.Contains(out, "next:") || !strings.Contains(out, "blocked:   staging") {
		t.Error(out)
	}
	if out := render(addonUpgrade{Phase: "switch-failed", Message: "boom"}); !strings.Contains(out, "boom") || !strings.Contains(out, "db is writable") {
		t.Error(out)
	}
}

// --wait ends when the server is done, and a failed copy fails the command.
func TestFinishAddonUpgradeWait(t *testing.T) {
	phases := []string{"copying", "failed"}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/projects/p/addons/db17/upgrade" {
			t.Errorf("path = %s", r.URL.Path)
		}
		p := phases[0]
		if len(phases) > 1 {
			phases = phases[1:]
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(addonUpgrade{Phase: p, Busy: p == "copying", TargetAddon: "db17", Message: "no space"})
	}))
	defer srv.Close()
	oldAPI, oldSleep := api, pollSleep
	defer func() { api, pollSleep, addonUpgradeWait = oldAPI, oldSleep, false }()
	api, pollSleep, addonUpgradeWait, addonUpgradeTimeout = &kusoApi.KusoClient{}, func(time.Duration) {}, true, time.Minute
	api.Init(srv.URL, "t")
	err := finishAddonUpgrade("p", addonUpgrade{Phase: "starting", Busy: true, TargetAddon: "db17"}, "json")
	if err == nil || !strings.Contains(err.Error(), "no space") {
		t.Errorf("err = %v", err)
	}
}
