package http

import (
	"net/http"
	"strings"
	"testing"
)

func TestTakenUserNameIsAConflict(t *testing.T) {
	t.Parallel()
	g, _ := personRig(t)
	owner := g.session(t, "owner", nil)
	for body, want := range map[string]int{
		`{"username":"viewer","email":"new@example.com","password":"Long-enough-1"}`: http.StatusConflict,
		`{"username":"new","email":"viewer@example.com","password":"Long-enough-1"}`: http.StatusConflict,
	} {
		w := call(g.r, owner, http.MethodPost, "/api/users", body)
		if w.Code != want || !strings.Contains(w.Body.String(), "already exists") {
			t.Errorf("%s: %d %s", body, w.Code, w.Body)
		}
	}
	for path, tok := range map[string]string{"/api/users/id/editor": owner, "/api/users/profile": g.session(t, "editor", nil)} {
		if w := call(g.r, tok, http.MethodPut, path, `{"email":"viewer@example.com"}`); w.Code != http.StatusConflict {
			t.Errorf("PUT %s with another user's email: %d %s", path, w.Code, w.Body)
		}
	}
}
