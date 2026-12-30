package kusoCli

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"kuso/pkg/kusoApi"
)

// TestClassifyUpgradePhase guards the regression where `kuso upgrade` reported
// a false "timed out after 15m" on a fully successful upgrade: the in-cluster
// updater writes phase="done" (lowercase), but the CLI only matched
// "Succeeded"/"Done", so the success case never fired and the poll ran the
// full 15-minute deadline.
func TestClassifyUpgradePhase(t *testing.T) {
	cases := []struct {
		phase        string
		wantTerminal bool
		wantErr      bool
	}{
		// The strings the updater actually emits.
		{"pending", false, false},
		{"applying-crds", false, false},
		{"rolling-server", false, false},
		{"rolling-operator", false, false},
		{"done", true, false},  // the regression: must be terminal-success
		{"failed", true, true}, // terminal-failure, not a 15m timeout
		{"rolled-back", true, true},
		{"rollback-failed", true, true},
		// Defensive capitalized aliases.
		{"Done", true, false},
		{"Succeeded", true, false},
		{"Failed", true, true},
		{"Error", true, true},
		// Empty / unknown → keep polling.
		{"", false, false},
		{"some-future-phase", false, false},
	}
	for _, c := range cases {
		gotTerminal, gotErr := classifyUpgradePhase(c.phase, "msg")
		if gotTerminal != c.wantTerminal {
			t.Errorf("phase %q: terminal = %v, want %v", c.phase, gotTerminal, c.wantTerminal)
		}
		if (gotErr != nil) != c.wantErr {
			t.Errorf("phase %q: err = %v, wantErr = %v", c.phase, gotErr, c.wantErr)
		}
	}
}

// The API pod is replaced mid-upgrade, so a connection reset or a 5xx must
// not abort the poll (CI saw a successful upgrade as failed), while a 4xx
// must fail fast instead of polling an empty phase for 15 minutes.
func TestUpgradePollVerdict(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/502":
			w.WriteHeader(http.StatusBadGateway)
		case "/404":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"error":"not found"}`)
		case "/html":
			w.Header().Set("Content-Type", "text/html")
			_, _ = io.WriteString(w, "<html></html>")
		default:
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"phase":"rolling-server"}`)
		}
	}))
	t.Cleanup(srv.Close)
	api = &kusoApi.KusoClient{}
	api.Init(srv.URL, "test-token")
	t.Cleanup(func() { api = nil })

	for _, c := range []struct {
		path               string
		wantRetry, wantErr bool
	}{
		{"/ok", false, false},
		{"/502", true, true},
		{"/404", false, true},
		{"/html", false, true},
	} {
		resp, rerr := api.RawGet(c.path)
		retry, err := pollVerdict("update status", resp, rerr)
		if retry != c.wantRetry || (err != nil) != c.wantErr {
			t.Errorf("%s: retry=%v err=%v, want retry=%v err=%v", c.path, retry, err, c.wantRetry, c.wantErr)
		}
	}

	srv.Close()
	resp, rerr := api.RawGet("/ok")
	if retry, err := pollVerdict("update status", resp, rerr); !retry || err == nil {
		t.Errorf("transport error: retry=%v err=%v, want a retryable error", retry, err)
	}
}

// `kuso upgrade` with no flags used to POST /api/system/update straight
// away, so someone expecting a CLI self-update rolled the server.
func TestUpgrade_RefusesWithoutConfirmOffTTY(t *testing.T) {
	var posted bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/api/system/update" {
			posted = true
		}
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/system/update/status" {
			_, _ = io.WriteString(w, `{"phase":"done"}`)
			return
		}
		_, _ = io.WriteString(w, `{"current":"v0.27.6","latest":"v0.27.7","needsUpdate":true}`)
	}))
	t.Cleanup(srv.Close)
	api = &kusoApi.KusoClient{}
	api.Init(srv.URL, "test-token")
	orig := stdinIsTTYFn
	stdinIsTTYFn = func() bool { return false }
	t.Cleanup(func() { api = nil; stdinIsTTYFn = orig; upgradeYes = false })

	captureStdout(t, func() {
		_, err := runRoot(t, "upgrade")
		if err == nil || !strings.Contains(err.Error(), "--yes") {
			t.Errorf("want refusal naming --yes, got %v", err)
		}
	})
	if posted {
		t.Fatal("upgrade started the update job without confirmation")
	}
}

// The update Job may run 45min; a 20min wait reported a healthy update
// as timed out.
func TestUpgradeWaitDefaultsToJobDeadline(t *testing.T) {
	for _, c := range []*cobra.Command{upgradeCmd, upgradeStatusCmd} {
		if got := c.Flags().Lookup("timeout").DefValue; got != "45m0s" {
			t.Errorf("%s --timeout default = %s, want 45m0s", c.Name(), got)
		}
	}
}

// The server sends the release's flags inside manifest; read from the top
// level, the breaking warning never printed.
func TestUpgradeCheck_SaysWhatIsInTheWay(t *testing.T) {
	const breaking = `{"current":"v0.57.2","latest":"v0.58.0","needsUpdate":true,"canAutoUpgrade":false,"blockedReason":"release marked as breaking","manifest":{"breaking":true,"crds":{"minServer":"v0.4.0"}}}`
	// What a v0.57.2 server answers: it doesn't report minServer itself.
	const skipped = `{"current":"v0.57.2","latest":"v0.58.1","needsUpdate":true,"canAutoUpgrade":true,"manifest":{"breaking":false,"crds":{"minServer":"v0.58.0"}}}`
	const canary = `{"current":"v0.58.0","latest":"v0.58.1","needsUpdate":true,"canAutoUpgrade":false,"blockedReason":"canary window","manifest":{"crds":{"minServer":"v0.58.0"}}}`
	const current = `{"current":"v0.58.0","latest":"v0.58.0","needsUpdate":false,"canAutoUpgrade":false,"blockedReason":"release marked as breaking","manifest":{"breaking":true}}`
	for _, c := range []struct {
		name, state string
		args        []string
		want, not   string
		posts       bool
	}{
		{"breaking", breaking, []string{"--check"}, "WARNING: v0.58.0 has breaking changes", "", false},
		{"breaking reason", breaking, []string{"--check"}, "Blocked: release marked as breaking", "", false},
		{"breaking not started", breaking, []string{"--yes"}, "release marked as breaking", "Starting", false},
		{"breaking pinned", breaking, []string{"--yes", "--version", "v0.58.0"}, "WARNING: v0.58.0 has breaking", "Blocked", true},
		{"skipped", skipped, []string{"--check"}, "kuso upgrade --version v0.58.0", "WARNING", false},
		{"skipped not started", skipped, []string{"--yes"}, "kuso upgrade --version v0.58.0", "Starting", false},
		{"skipped, pinned", skipped, []string{"--yes", "--version", "v0.58.1"}, "kuso upgrade --version v0.58.0", "Starting", false},
		{"skipped, the one in between", skipped, []string{"--yes", "--version", "v0.58.0"}, "Upgrade finished", "Blocked", true},
		{"canary", canary, []string{"--check"}, "Blocked: canary window", "WARNING", false},
		{"up to date", current, []string{"--check"}, "Current: v0.58.0", "breaking", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			posted := false
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/api/system/update":
					posted = true
					_, _ = io.WriteString(w, `{"job":"j"}`)
				case "/api/system/update/status":
					_, _ = io.WriteString(w, `{"phase":"done"}`)
				default:
					_, _ = io.WriteString(w, c.state)
				}
			}))
			defer srv.Close()
			api = &kusoApi.KusoClient{}
			api.Init(srv.URL, "test-token")
			t.Cleanup(func() { api, upgradeYes, upgradeCheck, upgradeVersion = nil, false, false, "" })
			var err error
			out := captureStdout(t, func() { _, err = runRoot(t, append([]string{"upgrade"}, c.args...)...) })
			if err != nil {
				out += err.Error()
			}
			if !strings.Contains(out, c.want) || c.not != "" && strings.Contains(out, c.not) {
				t.Errorf("want %q and not %q, got:\n%s", c.want, c.not, out)
			}
			if posted != c.posts {
				t.Errorf("update started: %v, want %v", posted, c.posts)
			}
		})
	}
}

// The server rolls first, so an update that stopped later left a server that
// says it needs none; --force was refused by the server on top.
func TestUpgrade_OnLatestVersion(t *testing.T) {
	const newer = `{"current":"v0.58.1","latest":"v0.59.0","needsUpdate":true,"canAutoUpgrade":true}`
	const current = `{"current":"v0.58.1","latest":"v0.58.1","needsUpdate":false,"canAutoUpgrade":false,"blockedReason":"breaking"}`
	for _, c := range []struct {
		name, state, status string
		args                []string
		want, sent          string
	}{
		{"finished", current, `{"phase":"done"}`, nil, "Already up to date.", ""},
		{"finished, pinned", current, `{"phase":"done"}`, []string{"--version", "v0.58.1"}, "Already on v0.58.1.", ""},
		{"finished, forced", current, `{"phase":"done"}`, []string{"--force"}, "Starting", "v0.58.1"},
		{"never updated", current, `{"phase":""}`, nil, "Already up to date.", ""},
		{"rolled back", current, `{"phase":"rolled-back","message":"operator reverted"}`, nil, "operator reverted", "v0.58.1"},
		{"failed, pinned", current, `{"phase":"failed","message":"job died"}`, []string{"--version", "v0.58.1"}, "job died", "v0.58.1"},
		{"failed, check only", current, `{"phase":"failed","message":"job died"}`, []string{"--check"}, "did not finish", ""},
		{"server reverted, pinned to it", newer, `{"phase":"failed","message":"job died"}`, []string{"--version", "v0.58.1"}, "Already on v0.58.1.", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			sent := ""
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch {
				case r.URL.Path == "/api/system/update":
					var req struct{ Version string }
					_ = json.NewDecoder(r.Body).Decode(&req)
					sent = req.Version
					_, _ = io.WriteString(w, `{"job":"j"}`)
				case r.URL.Path == "/api/system/update/status" && sent != "":
					_, _ = io.WriteString(w, `{"phase":"done"}`)
				case r.URL.Path == "/api/system/update/status":
					_, _ = io.WriteString(w, c.status)
				default:
					_, _ = io.WriteString(w, c.state)
				}
			}))
			defer srv.Close()
			api = &kusoApi.KusoClient{}
			api.Init(srv.URL, "test-token")
			t.Cleanup(func() {
				api, upgradeYes, upgradeCheck, upgradeForce, upgradeVersion = nil, false, false, false, ""
			})
			var err error
			out := captureStdout(t, func() { _, err = runRoot(t, append([]string{"upgrade", "--yes"}, c.args...)...) })
			if err != nil || !strings.Contains(out, c.want) || sent != c.sent {
				t.Errorf("err=%v sent=%q want %q; output should contain %q:\n%s", err, sent, c.sent, c.want, out)
			}
		})
	}
}

// `kuso upgrade status` printed only "update status: HTTP 503" and dropped
// what the server said was wrong.
func TestPollVerdictKeepsTheServersMessage(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, `{"error":"updater unavailable","code":"unavailable"}`)
	}))
	t.Cleanup(srv.Close)
	api = &kusoApi.KusoClient{}
	api.Init(srv.URL, "test-token")
	t.Cleanup(func() { api = nil })
	resp, rerr := api.RawGet("/api/system/update/status")
	retry, err := pollVerdict("update status", resp, rerr)
	if !retry || err == nil || !strings.Contains(err.Error(), "updater unavailable") || !strings.Contains(err.Error(), "503") {
		t.Errorf("retry=%v err=%v, want a retryable error with the server's message and the status", retry, err)
	}
}
