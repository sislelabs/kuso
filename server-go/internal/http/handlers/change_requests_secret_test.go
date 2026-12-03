package handlers

import "testing"

// A plain variable value can be proposed; a secret one, or any value on a
// route that doesn't set variables, can't.
func TestSecretInLetsPlainVariablesThrough(t *testing.T) {
	const (
		svcVar  = "PUT /api/projects/{project}/services/{service}/env-vars/{name}"
		changes = "POST /api/projects/{project}/services/{service}/changes"
		patch   = "PATCH /api/projects/{project}/addons/{addon}"
	)
	for _, c := range []struct {
		route, name, body string
		secret            bool
	}{
		{svcVar, "LOG_LEVEL", `{"value":"debug","auto":true}`, false},
		{svcVar, "API_KEY", `{"value":"debug","auto":true}`, true},
		{svcVar, "UPSTREAM", `{"value":"https://u:p@up.example","auto":true}`, true},
		{svcVar, "PG", `{"value":"host=db user=app password=hunter2","auto":true}`, true},
		{svcVar, "NOTIFY_URL", `{"value":"https://hooks.slack.com/services/T0/B0/x","auto":true}`, true},
		{svcVar, "LOG_LEVEL", `{"secretValue":"debug"}`, true},
		{changes, "", `{"envSet":[{"name":"LOG_LEVEL","value":"debug"}]}`, false},
		{changes, "", `{"envSet":[{"name":"LOG_LEVEL","value":"debug"},{"name":"STRIPE_SECRET","value":"sk"}]}`, true},
		{changes, "", `{"envSet":[{"value":"debug"}]}`, true},
		{patch, "LOG_LEVEL", `{"value":"debug"}`, true},
	} {
		got := secretIn([]byte(c.body), plainVarRoutes[c.route], c.name)
		if (got != "") != c.secret {
			t.Errorf("%s %s %s: secretIn = %q, want secret=%v", c.route, c.name, c.body, got, c.secret)
		}
	}
}
