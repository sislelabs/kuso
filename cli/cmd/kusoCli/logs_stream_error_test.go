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

// A server that stops ends the stream with "going away": the command failed.
func TestStreamLogs_ServerGoingAwayFails(t *testing.T) {
	up := websocket.Upgrader{Subprotocols: []string{"kuso.bearer"}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer c.Close()
		_ = c.WriteMessage(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseGoingAway, ""))
		_, _, _ = c.ReadMessage()
	}))
	defer srv.Close()
	api = &kusoApi.KusoClient{}
	api.Init(srv.URL, "test-token")
	defer func() { api = nil }()
	if err := streamLogs("p", "s", "production", 10); err == nil || !strings.Contains(err.Error(), "restarting") {
		t.Fatalf("err = %v", err)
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
