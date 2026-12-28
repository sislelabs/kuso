package compose

import (
	"strings"
	"testing"
)

func flagsFor(rep *Report, svc string) string {
	var out []string
	for _, n := range rep.Notes {
		if n.Action == ActionFlag && n.Service == svc {
			out = append(out, n.Detail)
		}
	}
	return strings.Join(out, "\n")
}

func TestConvert_AlternativeNamesResolve(t *testing.T) {
	doc, rep := convertString(t, `
services:
  app:
    image: acme/app:1
    container_name: shop-app
    ports: ["3000:3000"]
    links: ["db2:database"]
    environment:
      A_URL: postgres://u:p@shop-db:5432/shop
      B_URL: postgres://u:p@pgalias:5432/shop
      C_URL: postgres://u:p@pghost:5432/shop
      L_URL: postgres://u:p@database:5432/two
      API: http://apialias:4000
      REDIS_HOST: shop-redis
      REDIS_PORT: "6379"
      ME: shop-app
  other:
    image: acme/other:1
    ports: ["3001:3001"]
    environment: { L_URL: "postgres://u:p@database:5432/two" }
  api:
    image: acme/api:1
    expose: [4000]
    networks: {default: {aliases: [apialias]}}
  db:
    image: postgres:17
    container_name: shop-db
    hostname: pghost
    environment: {POSTGRES_USER: u, POSTGRES_PASSWORD: p, POSTGRES_DB: shop}
    networks: {default: {aliases: [pgalias]}}
  db2:
    image: postgres:17
    environment: {POSTGRES_USER: u, POSTGRES_PASSWORD: p, POSTGRES_DB: two}
  redis: {image: "redis:7", container_name: shop-redis}
  proxy:
    image: nginx:1
    ports: ["80:80"]
    configs: [{source: n, target: /etc/nginx/nginx.conf}]
configs: {n: {content: "http{server{location / {proxy_pass http://apialias:4000;} location /db {proxy_pass http://shop-db:5432;}}}"}}
`)
	app := findService(doc, "app")
	for k, want := range map[string]string{
		"A_URL": "${{ db.DATABASE_URL }}", "B_URL": "${{ db.DATABASE_URL }}", "C_URL": "${{ db.DATABASE_URL }}", "L_URL": "${{ db2.DATABASE_URL }}",
		"API": "${{ api.URL }}", "REDIS_HOST": "${{ redis.REDIS_HOST }}", "ME": "shop-app",
	} {
		if app.Env[k] != want {
			t.Errorf("%s = %q, want %q", k, app.Env[k], want)
		}
	}
	if got := findService(doc, "other").Env["L_URL"]; strings.Contains(got, "${{") {
		t.Errorf("another service's link was used: %s", got)
	}
	if got := flagsFor(rep, "proxy"); !strings.Contains(got, "`apialias`") || !strings.Contains(got, "`shop-db`") {
		t.Errorf("addresses in the mounted file are not flagged:\n%s", got)
	}
}

func TestConvert_WhatTheServerRefusesIsFlaggedNotEmitted(t *testing.T) {
	doc, rep := convertString(t, `
name: ignored
services:
  es:
    image: acme/es:1
    environment: ["discovery.type=single-node", "HOSTNAME=0.0.0.0", "OK=1"]
  shop-api:
    build: {context: ., dockerfile: apps/api/Dockerfile, args: {"a.b": "1"}}
    ports: ["4000:4000"]
    environment: {PORT: "4000", AUTH_URL: "http://logs"}
    volumes: ["data:/data"]
    deploy: {replicas: 3}
  logs:
    image: acme/logs:1
    ports: ["80:80"]
    environment: {PORT: "81"}
volumes: {data: {}}
`, "shop")
	es := findService(doc, "es")
	if len(es.Env) != 1 || es.Env["OK"] != "1" {
		t.Errorf("es env = %v, want only OK", es.Env)
	}
	if got := flagsFor(rep, "es"); !strings.Contains(got, "discovery.type") || !strings.Contains(got, "HOSTNAME") {
		t.Errorf("es flags:\n%s", got)
	}
	api := findService(doc, "api")
	if api == nil {
		t.Fatalf("shop-api should be imported as api: %+v", doc.Services)
	}
	if api.Dockerfile != "apps/api/Dockerfile" || api.Scale != nil || len(api.Volumes) != 1 || api.BuildArgs != nil || api.Env["PORT"] != "" || api.Env["AUTH_URL"] != "${{ logs-app.URL }}" {
		t.Errorf("api = %+v", api)
	}
	got := flagsFor(rep, "shop-api")
	for _, want := range []string{"replicas=3", "a.b"} {
		if !strings.Contains(got, want) {
			t.Errorf("no flag about %s:\n%s", want, got)
		}
	}
	if !strings.Contains(flagsFor(rep, "logs"), "PORT=81") {
		t.Error("a PORT that differs from the service port is not flagged")
	}
}

func TestConvert_LongProjectNameLeavesRoom(t *testing.T) {
	doc, _ := convertString(t, "services: {a-rather-long-service-name-here: {image: \"x:1\", ports: [\"80:80\"]}}", "a-project-name-of-25-chars")
	if n := len(doc.Project + "-" + doc.Services[0].Name + "-production"); n > maxReleaseName {
		t.Errorf("release name is %d characters", n)
	}
}

func TestConvert_OneShotIsFlagged(t *testing.T) {
	_, rep := convertString(t, `
services:
  web: { image: "acme/web:1", ports: ["80:80"], depends_on: { seed: { condition: service_completed_successfully } } }
  migrate: { image: "acme/web:1", command: ["migrate"], restart: "no" }
  seed: { image: "acme/web:1", command: ["seed"] }
  worker: { image: "acme/web:1", command: ["work"], restart: always }
`)
	for svc, want := range map[string]bool{"migrate": true, "seed": true, "worker": false, "web": false} {
		if got := strings.Contains(flagsFor(rep, svc), "runs it once"); got != want {
			t.Errorf("%s flagged as a one-shot: %v, want %v", svc, got, want)
		}
	}
}
