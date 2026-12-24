package compose

import (
	"context"
	"strings"
	"testing"
)

func notesOf(rep *Report, svc string, a Action) string {
	var out []string
	for _, n := range rep.Notes {
		if n.Service == svc && n.Action == a {
			out = append(out, n.Detail)
		}
	}
	return strings.Join(out, "\n")
}

func TestConvert_ServicesWithoutPorts(t *testing.T) {
	doc, rep := convertString(t, `
services:
  web: { build: { context: ., dockerfile: Dockerfile }, image: acme/web, ports: ["8000:8000"] }
  celery: { build: ., command: celery -A app worker }
  beat: { image: acme/web, command: celery -A app beat }
  queue: { image: "acme/queue:1" }
  lone: { build: ./lone }
  api: { image: "acme/api:1" }
  sidecar: { image: "acme/sidecar:1", depends_on: [quiet], environment: { API: "http://api:4000/v1", GRPC_HOST: rpc } }
  quiet: { image: "acme/quiet:1" }
  rpc: { image: "acme/rpc:1" }
  cache: { image: "memcached:1.6" }
  proxied: { image: "acme/proxied:1", labels: ["traefik.http.routers.p.rule=Host(`+"`p.example.com`"+`)"] }
`)
	for name, want := range map[string]Service{
		"web":     {Runtime: "dockerfile", Port: 8000},
		"celery":  {Runtime: "worker", FromService: "web"},
		"beat":    {Runtime: "worker", FromService: "web"},
		"queue":   {Runtime: "worker"},
		"lone":    {Runtime: "dockerfile", Internal: true},
		"api":     {Runtime: "image", Port: 4000, Internal: true},
		"sidecar": {Runtime: "worker"},
		"quiet":   {Runtime: "worker"},
		"rpc":     {Runtime: "image", Internal: true},
		"cache":   {Runtime: "image", Port: 11211, Internal: true},
		"proxied": {Runtime: "image", Internal: true},
	} {
		got := findService(doc, name)
		if got == nil || got.Runtime != want.Runtime || got.FromService != want.FromService || got.Port != want.Port || got.Internal != want.Internal {
			t.Errorf("%s = %+v, want %+v", name, got, want)
		}
	}
	for name, want := range map[string]string{
		"lone": "runtime: worker", "quiet": "sidecar depends on it", "rpc": "sidecar calls it", "proxied": "proxy labels",
	} {
		if got := notesOf(rep, name, ActionFlag); !strings.Contains(got, want) {
			t.Errorf("%s is not flagged with %q: %s", name, want, got)
		}
	}
	if got := notesOf(rep, "queue", ActionFlag); got != "" {
		t.Errorf("queue is flagged and needs nothing: %s", got)
	}
}

// A proxy's config is often the only place that says where an app listens.
func TestConvert_PortFromMountedConfig(t *testing.T) {
	proj, err := Parse(context.Background(), []byte(`
services:
  proxy:
    image: nginx:1.27
    ports: ["80:80"]
    volumes: ["./nginx.conf:/etc/nginx/nginx.conf:ro"]
  app:
    image: acme/app:1
`), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	doc, _ := ConvertWith(proj, "shop", Options{ReadFile: func(string) (string, error) {
		return "events {}\nhttp { server { location / { proxy_pass http://app:3000; } } }", nil
	}})
	if app := findService(doc, "app"); app.Runtime != "image" || app.Port != 3000 {
		t.Errorf("app = %+v, want an image service on 3000", app)
	}
}
