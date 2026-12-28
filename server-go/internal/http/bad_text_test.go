package http

import (
	"net/http"
	"testing"
)

func TestNULInTextIsABadRequest(t *testing.T) {
	g, _, _ := binRig(t)
	admin := g.session(t, "owner", nil)
	for _, c := range []struct {
		method, path, body string
		bad                bool
	}{
		{http.MethodGet, "/api/audit?project=%00", "", true},
		{http.MethodGet, "/api/audit?project=%ff", "", true},
		{http.MethodGet, "/api/audit?project=%2500", "", false},
		{http.MethodGet, "/api/projects/alpha/services/a%00b", "", true},
		{http.MethodPost, "/api/auth/login", `{"username":"a\u0000b","password":"x"}`, true},
		{http.MethodPost, "/api/auth/login", `{"username":"a\\u0000b","password":"x"}`, false},
	} {
		if _, w := g.do(admin, c.method, c.path, c.body); (w.Code == http.StatusBadRequest) != c.bad || w.Code >= 500 {
			t.Errorf("%s %s %s: %d %s", c.method, c.path, c.body, w.Code, w.Body)
		}
	}
}
