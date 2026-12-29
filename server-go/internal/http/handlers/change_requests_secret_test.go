package handlers

import "testing"

// A plain variable value can be proposed; a secret one, or any value on a
// route that doesn't set variables, can't.
func TestSecretInLetsPlainVariablesThrough(t *testing.T) {
	t.Parallel()
	const (
		svcVar   = "PUT /api/projects/{project}/services/{service}/env-vars/{name}"
		changes  = "POST /api/projects/{project}/services/{service}/changes"
		settings = "PATCH /api/projects/{project}/services/{service}"
		patch    = "PATCH /api/projects/{project}/addons/{addon}"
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
		{settings, "", `{"command":["sh","-c","PGPASSWORD=hunter2 psql"]}`, true},
		{settings, "", `{"release":{"command":["migrate","--password","hunter2"]}}`, true},
		{settings, "", `{"release":{"command":["migrate","--password","$DB_PASSWORD"]}}`, false},
		{settings, "", `{"static":{"buildCmd":"NPM_TOKEN=hunter2 npm ci"}}`, true},
		{settings, "", `{"displayName":"password reset","command":["npm","start"]}`, false},
		{settings, "", `{"repo":{"url":"https://hunter2@github.com/a/b"}}`, true},
		{settings, "", "{\"pa\u017f\u017fword\":\"hunter2\"}", true},
		{"PUT /api/projects/{project}/services/{service}/shared-env-keys", "", `{"keys":["API_TOKEN","OTHER"]}`, false},
	} {
		got := secretIn([]byte(c.body), plainVarRoutes[c.route], c.name)
		if (got != "") != c.secret {
			t.Errorf("%s %s %s: secretIn = %q, want secret=%v", c.route, c.name, c.body, got, c.secret)
		}
	}
}

func TestRepeatedKey(t *testing.T) {
	t.Parallel()
	for body, want := range map[string]string{
		`{"release":{"command":["x"]},"release":{"timeoutSeconds":90}}`: "release",
		`{"release":{"a":1,"A":2}}`:                                     "A",
		`{"list":[{"a":1},{"a":1,"b":[{"c":1,"c":2}]}]}`:                "c",
		"{\"release\":1,\"relea\u017fe\":2}":                            "relea\u017fe",
		`{"a":{"x":1},"b":{"x":1},"c":[{"x":1},{"x":2}]}`:               "",
		`[1,"a","a",null]`:                                              "",
		`"a"`:                                                           "",
		``:                                                              "",
	} {
		if got := repeatedKey([]byte(body)); got != want {
			t.Errorf("%s: %q, want %q", body, got, want)
		}
	}
}

// The web's per-environment "Request for production" dialog sends a plain
// value on the env-scoped route; it must be proposable there too.
func TestEnvScopedPlainValueIsProposable(t *testing.T) {
	t.Parallel()
	const route = "PUT /api/projects/{project}/services/{service}/envs/{env}/env-vars/{name}"
	if why := whyNotProposable(route, nil, []byte(`{"value":"bonjour"}`), "GREETING"); why != "" {
		t.Errorf("plain value refused: %s", why)
	}
	if why := whyNotProposable(route, nil, []byte(`{"value":"bonjour"}`), "API_KEY"); why == "" {
		t.Error("a secret-named value was proposable")
	}
}
