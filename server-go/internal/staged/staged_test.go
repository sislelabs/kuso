package staged

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestSanitize_NeverKeepsSecretValues(t *testing.T) {
	t.Parallel()
	in := `{
	  "env": {
	    "set": [
	      {"name": "LOG_LEVEL", "value": "debug", "before": "info", "sensitive": false},
	      {"name": "STRIPE_SECRET_KEY", "value": "sk_live_abc", "before": "sk_live_old", "sensitive": false},
	      {"name": "DATABASE_URL", "value": "postgres://u:hunter2@db/app", "before": null, "sensitive": false},
	      {"name": "FEATURE", "value": "x", "before": null, "sensitive": true}
	    ],
	    "unset": [{"name": "API_TOKEN", "before": "tok_123", "sensitive": false}]
	  },
	  "settings": {"fields": {"port": "8080", "repoToken": "glpat-xyz"}, "base": {"port": "3000", "repoToken": ""}}
	}`
	d, err := Sanitize([]byte(in))
	if err != nil {
		t.Fatalf("Sanitize: %v", err)
	}
	out, _ := json.Marshal(d)
	for _, secret := range []string{"sk_live_abc", "sk_live_old", "hunter2", "tok_123", "glpat-xyz", `"x"`} {
		if strings.Contains(string(out), secret) {
			t.Errorf("stored form keeps %s: %s", secret, out)
		}
	}
	if !strings.Contains(string(out), `"debug"`) || !strings.Contains(string(out), `"info"`) {
		t.Errorf("a plain value was dropped: %s", out)
	}
	set := d.Env.Set
	if !set[1].Lost || !set[2].Lost || !set[3].Lost || set[0].Lost {
		t.Errorf("lost flags = %v %v %v %v, want the three secrets lost", set[0].Lost, set[1].Lost, set[2].Lost, set[3].Lost)
	}
	if string(set[2].Before) != "null" {
		t.Errorf("a new secret must stay marked new (before null), got %q", set[2].Before)
	}
	if len(d.Settings.Lost) != 1 || d.Settings.Lost[0] != "repoToken" {
		t.Errorf("settings lost = %v, want [repoToken]", d.Settings.Lost)
	}
}

func TestSanitize_RefusesJunk(t *testing.T) {
	t.Parallel()
	for name, body := range map[string]string{
		"unknown field": `{"env":{"set":[],"unset":[]},"secrets":{"a":"b"}}`,
		"nameless var":  `{"env":{"set":[{"name":"","value":"v"}],"unset":[]}}`,
		"too big":       `{"settings":{"fields":{"a":"` + strings.Repeat("x", MaxBytes) + `"},"base":{}}}`,
	} {
		if _, err := Sanitize([]byte(body)); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: err=%v, want invalid", name, err)
		}
	}
}

func TestRedact_KeepsNamesOnly(t *testing.T) {
	t.Parallel()
	d, err := Sanitize([]byte(`{"env":{"set":[{"name":"LOG_LEVEL","value":"debug","before":"info","sensitive":false}],
		"unset":[{"name":"OLD","before":"x","sensitive":false}]},"settings":{"fields":{"port":"8080","buildArgs":"NPM_TOKEN=npm_new","startCommand":"npm start","releaseCommand":"migrate --password npm_x"},
		"base":{"buildArgs":"NPM_TOKEN=npm_old","startCommand":"","releaseCommand":""}}}`))
	if err != nil {
		t.Fatal(err)
	}
	red := Redact(d)
	if strings.Join(red.Settings.Lost, " ") != "buildArgs releaseCommand" {
		t.Errorf("settings lost = %v, want the build args and the command asked for again", red.Settings.Lost)
	}
	out, _ := json.Marshal(red)
	for _, v := range []string{"debug", "info", `"x"`, "npm_"} {
		if strings.Contains(string(out), v) {
			t.Errorf("redacted view keeps %s: %s", v, out)
		}
	}
	if !strings.Contains(string(out), "npm start") || !strings.Contains(string(out), "LOG_LEVEL") || !strings.Contains(string(out), "8080") {
		t.Errorf("redacted view lost the names or settings: %s", out)
	}
}
