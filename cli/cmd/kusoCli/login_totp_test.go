package kusoCli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"kuso/pkg/kusoApi"
)

// A 401 that asks for a second factor is not a wrong password, and --code
// reaches the server.
func TestLoginSecondFactor(t *testing.T) {
	var got []map[string]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		got = append(got, body)
		w.WriteHeader(http.StatusUnauthorized)
		code := "totp_required"
		if body["code"] != "" {
			code = "totp_invalid"
		}
		_, _ = w.Write([]byte(`{"error":"two-factor code","code":"` + code + `"}`))
	}))
	defer srv.Close()
	origAPI, origTTY := api, stdinIsTTYFn
	t.Cleanup(func() {
		api, stdinIsTTYFn = origAPI, origTTY
		loginUsername, loginPassword, loginCode = "", "", ""
	})
	api = new(kusoApi.KusoClient)
	api.Init(srv.URL, "")
	stdinIsTTYFn = func() bool { return false }
	loginUsername, loginPassword = "ana", "pw"

	if err := runUsernamePasswordLogin(); err == nil || !strings.Contains(err.Error(), "--code") {
		t.Errorf("without a code: %v", err)
	}
	loginCode = "123456"
	if err := runUsernamePasswordLogin(); err == nil || !strings.Contains(err.Error(), "code incorrect") {
		t.Errorf("wrong code: %v", err)
	}
	if len(got) != 2 || got[1]["code"] != "123456" || got[1]["password"] != "pw" {
		t.Errorf("requests: %v", got)
	}
	if _, sent := got[0]["code"]; sent {
		t.Error("an empty code was sent")
	}
	if loginNeedsCode(401, []byte(`{"error":"unauthorized"}`)) {
		t.Error("a plain 401 asked for a code")
	}
}
