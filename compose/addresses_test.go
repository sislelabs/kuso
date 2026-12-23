package compose

import (
	"context"
	"strings"
	"testing"
)

// A service name inside `command:` or a gRPC target doesn't resolve in kuso
// any more than one in a plain URL variable.
func TestConvert_FlagsServiceNamesInCommands(t *testing.T) {
	const others = `
  api: {image: ghcr.io/me/api, expose: ["4000"]}
  db: {image: "postgres:16"}
  jobs: {image: ghcr.io/me/jobs, profiles: [jobs]}
`
	for name, c := range map[string]struct {
		web  string
		want string // in a flag; "" = no flag about an address
	}{
		"url in an option":    {`command: ["proxy", "--upstream", "http://api:4000"]`, "`api`"},
		"option=url":          {`command: proxy --upstream=http://api:4000/v1`, "`api`"},
		"host:port":           {`command: ["envoy", "--backend=api:4000"]`, "`api`"},
		"grpc target":         {`command: ["client", "dns:///api:4000"]`, "`api`"},
		"grpc with a server":  {`command: ["client", "dns://1.1.1.1/api:4000"]`, "`api`"},
		"shell line":          {`command: sh -c "wait-for db:5432,x:1 && run"`, "`db`"},
		"database url":        {`command: ["migrate", "postgres://app:pw@db/app"]`, "`db`"},
		"host option":         {`command: ["psql", "--db-host", "db"]`, "`db`"},
		"short host option":   {`command: pg_isready -h db`, "`db`"},
		"entrypoint":          {`entrypoint: ["proxy", "http://api:4000"]`, "`api`"},
		"not imported":        {`command: ["proxy", "http://jobs"]`, "`jobs`, which was not imported"},
		"env grpc target":     {`environment: {TARGET: "dns:///api:4000"}`, "`api`"},
		"env inside text":     {`environment: {OPTS: "-Dup=http://api:4000 -x"}`, "`api`"},
		"env datastore":       {`environment: {TARGET: "dns:///db:5432"}`, "`db`"},
		"a word":              {`command: ["node", "api"]`, ""},
		"a path":              {`command: ["cat", "file:///api/db"]`, ""},
		"part of a name":      {`command: ["proxy", "http://my-api:4000", "http://api.example.com", "xapi:1"]`, ""},
		"a url's user":        {`command: ["migrate", "postgres://db:pw@pg.example.com/app"]`, ""},
		"env that names none": {`environment: {TARGET: "dns:///example.com:443", ROLE: api-worker}`, ""},
	} {
		proj, err := Parse(context.Background(), []byte("services:\n  web:\n    image: ghcr.io/me/web\n    "+c.web+others), t.TempDir())
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		_, rep := Convert(proj, "shop")
		var got []string
		for _, n := range rep.Notes {
			if n.Service == "web" && n.Action == ActionFlag && (strings.Contains(n.Detail, "resolve in kuso") || strings.Contains(n.Detail, "which was not imported")) {
				got = append(got, n.Detail)
			}
		}
		if c.want == "" && len(got) > 0 || c.want != "" && (len(got) != 1 || !strings.Contains(got[0], c.want)) {
			t.Errorf("%s: flags = %q, want %q", name, got, c.want)
		}
	}
}

func TestConvert_LeavesOutEmptyEnv(t *testing.T) {
	proj, err := Parse(context.Background(), []byte("services:\n  web:\n    image: x/web\n    environment:\n      DEBUG: \"\"\n      TOKEN:\n      A: b\n"), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	doc, rep := Convert(proj, "shop")
	if env := doc.Services[0].Env; len(env) != 1 || env["A"] != "b" {
		t.Errorf("env = %v, want only A: apply refuses an empty value", env)
	}
	md := rep.Markdown()
	if !strings.Contains(md, "env DEBUG is empty") || !strings.Contains(md, "env TOKEN has no value") {
		t.Errorf("a left out variable is not reported:\n%s", md)
	}
}
