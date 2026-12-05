package kusoCli

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"kuso/pkg/kusoApi"
)

// An undo that took nothing back exited 0 with "0 change(s) undone".
func TestSessionUndoOfNothingFails(t *testing.T) {
	body := `{"session":"s1","steps":[{"status":"refused","kind":"env","project":"p","name":"web","reason":"gone\u0000\u001b[2J"}],"undone":0}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()
	old := api
	defer func() { api = old }()
	api = &kusoApi.KusoClient{}
	api.Init(srv.URL, "t")
	var err error
	out := captureStdout(t, func() { _, err = runRoot(t, "session", "undo", "s1", "--yes") })
	if err == nil || !strings.Contains(err.Error(), "nothing was undone") {
		t.Errorf("err = %v", err)
	}
	if strings.ContainsAny(out, "\x00\x1b") || !strings.Contains(out, "(gone[2J)") {
		t.Errorf("reason not cleaned:\n%q", out)
	}
}
