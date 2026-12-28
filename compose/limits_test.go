package compose

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
)

func manyServices(apps, datastores, vars int) string {
	var b strings.Builder
	b.WriteString("services:\n")
	for i := range datastores {
		fmt.Fprintf(&b, "  db%d: {image: 'postgres:16', container_name: pg%d}\n", i, i)
	}
	for i := range apps {
		fmt.Fprintf(&b, "  app%d:\n    image: acme/app\n    links: ['db0:main%d']\n    environment:\n", i, i)
		for v := range vars {
			fmt.Fprintf(&b, "      V%d_URL: 'postgres://u:p@pg%d:5432/d%d'\n", v, v%max(datastores, 1), v)
		}
	}
	return b.String()
}

func TestConvert_ManyServicesAndDatastores(t *testing.T) {
	proj, err := Parse(context.Background(), []byte(manyServices(600, 600, 40)), "")
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	doc, _ := Convert(proj, "p")
	took := time.Since(start)
	// Under a second normally, up to 17s with -race on a CI machine. When each
	// service scans every datastore it is a minute, and several with -race.
	if took > 45*time.Second {
		t.Errorf("converting took %s", took)
	}
	if got := findService(doc, "app3").Env["V7_URL"]; got != "${{ db7.DATABASE_URL }}" {
		t.Errorf("V7_URL = %q", got)
	}
}

func TestParseUploaded_RefusesWhatExpandsTooFar(t *testing.T) {
	var env, services strings.Builder
	for i := range 5000 {
		fmt.Fprintf(&env, "      V%d: x\n", i)
	}
	for i := range 40 {
		fmt.Fprintf(&services, "  s%d: {extends: base}\n", i)
	}
	big := strings.Repeat("x", 100<<10)
	for name, raw := range map[string]string{
		"services":    manyServices(maxUploadServices+1, 0, 0),
		"extends":     "services:\n  base:\n    image: x\n    environment:\n" + env.String() + services.String(),
		"port ranges": "services:\n  a: {image: x, ports: ['1${N:-}-65535:1-65535']}\n",
		"aliases":     "x-e: &e '" + big + "'\nservices:\n  a:\n    image: x\n    command: [" + strings.Repeat("*e, ", 30) + "x]\n",
		"configs":     "configs: {c: {content: '" + big + "'}}\nservices:\n  a: {image: x, configs: [" + strings.Repeat("c, ", 30) + "c]}\n",
	} {
		if _, err := ParseUploaded(context.Background(), []byte(raw)); err == nil || !strings.Contains(err.Error(), "too large to import") {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	if _, err := ParseUploaded(context.Background(), []byte(manyServices(100, 10, 50))); err != nil {
		t.Errorf("a large but sane file: %v", err)
	}
}

func TestConvert_LinkNamedLikeTheServiceItself(t *testing.T) {
	doc, _ := convertString(t, "services:\n  db: {image: 'postgres:16'}\n  web: {image: x, ports: ['80:80'], links: ['db:web']}\n")
	if findService(doc, "web") == nil {
		t.Errorf("web is missing: %+v", doc.Services)
	}
}
