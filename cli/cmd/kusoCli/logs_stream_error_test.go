package kusoCli

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"kuso/pkg/kusoApi"
)

// A server that keeps going away without a line in between fails the
// command after a few reconnects.
func TestStreamLogs_ServerGoingAwayFails(t *testing.T) {
	up := websocket.Upgrader{Subprotocols: []string{"kuso.bearer"}}
	dials := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		dials++
		defer c.Close()
		_ = c.WriteMessage(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseGoingAway, ""))
		_, _, _ = c.ReadMessage()
	}))
	defer srv.Close()
	api = &kusoApi.KusoClient{}
	api.Init(srv.URL, "test-token")
	defer func() { api = nil }()
	if err := streamLogs("p", "s", "production", 10); err == nil || !strings.Contains(err.Error(), "restarting") || dials != logsMaxRestarts+1 {
		t.Fatalf("err = %v after %d dials", err, dials)
	}
}

// kuso-server restarting mid-follow: the stream reconnects, and the line
// the new stream replays (tail=1) isn't printed twice.
func TestStreamLogs_ReconnectsAfterServerRestart(t *testing.T) {
	up := websocket.Upgrader{Subprotocols: []string{"kuso.bearer"}}
	var tails []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer c.Close()
		tails = append(tails, r.URL.Query().Get("tail"))
		if len(tails) == 1 {
			_ = c.WriteJSON(map[string]string{"type": "log", "pod": "web-1", "line": "first"})
			_ = c.WriteMessage(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseGoingAway, ""))
		} else {
			_ = c.WriteJSON(map[string]string{"type": "log", "pod": "web-1", "line": "first"})
			_ = c.WriteJSON(map[string]string{"type": "log", "pod": "web-1", "line": "second"})
			_ = c.WriteMessage(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""))
		}
		_, _, _ = c.ReadMessage()
	}))
	defer srv.Close()
	api = &kusoApi.KusoClient{}
	api.Init(srv.URL, "test-token")
	defer func() { api = nil }()
	var err error
	out := captureStdout(t, func() { err = streamLogs("p", "s", "production", 10) })
	if err != nil || out != "[web-1] first\n[web-1] second\n" || strings.Join(tails, ",") != "10,1" {
		t.Fatalf("err = %v, tails %v, output %q", err, tails, out)
	}
}

// One failed poll says nothing about the restore.
func TestWaitForRestore_OutlivesServerErrors(t *testing.T) {
	defer func(d time.Duration) { restorePollEvery = d }(restorePollEvery)
	restorePollEvery = time.Millisecond
	n := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if n++; n < 4 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte(`{"phase":"Succeeded"}`))
	}))
	defer srv.Close()
	api = &kusoApi.KusoClient{}
	api.Init(srv.URL, "test-token")
	defer func() { api = nil }()
	if err := waitForRestore("/x", "j", time.Minute); err != nil || n < 4 {
		t.Fatalf("err = %v after %d polls", err, n)
	}
	if backupSize(float64(15065136)) != "14.4Mi" {
		t.Errorf("size = %s", backupSize(float64(15065136)))
	}
}

// The server reports a missing env as {"type":"error","message":…}
// then a Normal close; that used to print a blank error and exit 0.
func TestStreamLogs_ErrorFrameFailsCommand(t *testing.T) {
	up := websocket.Upgrader{Subprotocols: []string{"kuso.bearer"}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer c.Close()
		_ = c.WriteJSON(map[string]string{"type": "error", "message": "env staging not found"})
		_ = c.WriteMessage(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""))
		_, _, _ = c.ReadMessage()
	}))
	defer srv.Close()
	api = &kusoApi.KusoClient{}
	api.Init(srv.URL, "test-token")
	defer func() { api = nil }()

	err := streamLogs("p", "s", "staging", 10)
	if err == nil || !strings.Contains(err.Error(), "env staging not found") {
		t.Fatalf("want error carrying the server message, got %v", err)
	}
}

// gorilla's own error is only "bad handshake"; the answer says why.
func TestRefusedStreamsSayWhy(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/addons/") {
			http.Error(w, `{"error":"addon nope not found"}`, http.StatusNotFound)
			return
		}
		http.Error(w, `{"error":"session expired"}`, http.StatusUnauthorized)
	}))
	defer srv.Close()
	api = &kusoApi.KusoClient{}
	api.Init(srv.URL, "test-token")
	defer func() { api = nil }()

	if err := streamLogs("p", "s", "production", 10); err == nil || !strings.Contains(err.Error(), "session expired") || !strings.Contains(err.Error(), "kuso login") {
		t.Errorf("logs -f: %v", err)
	}
	if _, err := runRoot(t, "db", "pf", "p", "nope"); err == nil || !strings.Contains(err.Error(), "addon nope not found") {
		t.Errorf("db pf: %v", err)
	}
}
