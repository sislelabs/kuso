package kusoCli

import (
	"reflect"
	"strings"
	"testing"
)

func TestTokenCreateScope(t *testing.T) {
	p := newParityServer(t, map[string]string{
		"POST /api/tokens/my": `{"name":"ci","token":"jwt.x.y","expiresAt":"2027-01-01T00:00:00Z","access":"deploy","projects":["api","shop"]}`,
		"GET /api/tokens/my":  `[{"id":"t1","name":"ci","access":"deploy","projects":["shop"]},{"id":"t2","name":"old"}]`,
	})
	out, err := runParity(t, "token", "create", "--name", "ci", "--access", "deploy", "--project", "shop", "--project", "api")
	if err != nil || !strings.Contains(out, "jwt.x.y") || !strings.Contains(out, "deploy access to api, shop") {
		t.Fatalf("create: %v\n%s", err, out)
	}
	body := p.find(t, "POST", "/api/tokens/my").Body
	if body["access"] != "deploy" || !reflect.DeepEqual(body["projects"], []any{"shop", "api"}) {
		t.Errorf("body: %v", body)
	}
	out, err = runParity(t, "token", "list")
	if err != nil || !strings.Contains(out, "deploy access to shop") || !strings.Contains(out, "full access") {
		t.Errorf("list: %v\n%s", err, out)
	}
	if _, err := runParity(t, "token", "create", "--name", "x", "--access", "admin"); err == nil {
		t.Error("--access admin accepted")
	}
}

// An older server ignores the scope and issues a full token; the CLI must
// not hand that out as a scoped one.
func TestTokenCreateRefusesUnscopedAnswer(t *testing.T) {
	p := newParityServer(t, map[string]string{
		"POST /api/tokens/my": `{"name":"ci","token":"jwt.x.y","expiresAt":"2027-01-01T00:00:00Z"}`,
	})
	for _, extra := range [][]string{{"--access", "read"}, {"--project", "shop"}} {
		out, err := runParity(t, append([]string{"token", "create", "--name", "ci"}, extra...)...)
		if err == nil || strings.Contains(out, "jwt.x.y") || strings.Contains(err.Error(), "jwt.x.y") {
			t.Errorf("%v: err=%v out=%s", extra, err, out)
		}
	}
	n := len(p.got())
	if _, err := runParity(t, "token", "create", "--name", "ci"); err != nil {
		t.Fatal(err)
	}
	if body := p.got()[n].Body; len(body) != 2 {
		t.Errorf("plain create body changed: %v", body)
	}
}
