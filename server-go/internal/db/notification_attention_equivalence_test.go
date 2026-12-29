package db

import (
	"context"
	"encoding/json"
	"math/rand/v2"
	"os"
	"testing"
	"time"
)

// attention_v058.sql is attentionPredicate as v0.58.0 shipped it, which looked
// each problem's closing row up on its own. The two must agree on everything
// but the rows v0.58.0 could not close: a push event without a project, an
// outage that lists its services, "closes", and previews and runs older than
// two weeks. The generator leaves those out; the tests below cover them.
func TestNotificationAttention_AgreesWithV058(t *testing.T) {
	t.Parallel()
	d := openTestDB(t)
	ctx := context.Background()
	old, err := os.ReadFile("testdata/attention_v058.sql")
	if err != nil {
		t.Fatal(err)
	}
	open, closed := map[string]int{}, map[string]int{}
	for seed := range uint64(4) {
		rng := rand.New(rand.NewPCG(seed, 58))
		if _, err := d.ExecContext(ctx, `TRUNCATE "NotificationEvent" RESTART IDENTITY`); err != nil {
			t.Fatal(err)
		}
		// Few rows leave most problems open, many leave most closed.
		var batch []map[string]any
		for range 300 + 400*int(seed%4) {
			e, age := randomEvent(rng)
			extra := ""
			if len(e.Extra) > 0 {
				b, _ := json.Marshal(e.Extra)
				extra = string(b)
			}
			batch = append(batch, map[string]any{"type": e.Type, "title": e.Title, "body": e.Body, "severity": e.Severity,
				"project": e.Project, "service": e.Service, "extra": extra, "createdAt": time.Now().Add(-age)})
		}
		raw, _ := json.Marshal(batch)
		if _, err := d.ExecContext(ctx, `INSERT INTO "NotificationEvent" ("type","title","body","severity","project","service","extra","createdAt")
			SELECT "type","title","body","severity","project","service","extra","createdAt"
			FROM json_to_recordset($1::json) AS x("type" text,"title" text,"body" text,"severity" text,"project" text,"service" text,"extra" text,"createdAt" timestamptz)`, string(raw)); err != nil {
			t.Fatal(err)
		}
		rows, err := d.QueryContext(ctx, `SELECT "id", "type", "project", "service", "extra", o, n FROM (
			SELECT *, `+string(old)+` AS o, `+attentionPredicate+` AS n FROM "NotificationEvent") x WHERE `+problemClass)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var id int64
			var typ, project, service, extra string
			var o, n bool
			if err := rows.Scan(&id, &typ, &project, &service, &extra, &o, &n); err != nil {
				t.Fatal(err)
			}
			if o != n {
				t.Errorf("seed %d: #%d %s %s/%s %s: open was %v, is %v", seed, id, typ, project, service, extra, o, n)
			}
			if n {
				open[typ]++
			} else {
				closed[typ]++
			}
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
	}
	for _, typ := range randomProblems {
		if open[typ] == 0 || closed[typ] == 0 {
			t.Errorf("%s: %d open, %d closed; the comparison needs both", typ, open[typ], closed[typ])
		}
	}
}

var randomProblems = []string{
	"pod.crashed", "uptime.down", "node.unreachable", "platform.unhealthy", "ingress.down", "alert.engine_degraded",
	"build.failed", "build.cancelled", "security.deploy_blocked", "deploy.regressed", "deps.failing", "run.failed",
	"cron.failed", "backup.failed", "security.vulnerabilities_found", "node.updates-available", "node.updates-applied", "alert.fired",
}

var randomClosers = []string{
	"pod.recovered", "uptime.recovered", "node.recovered", "platform.recovered", "build.succeeded", "build.succeeded", "build.succeeded",
	"deploy.rolledback", "deps.failing", "run.succeeded", "cron.failed", "backup.succeeded", "security.vulnerabilities_found",
	"node.updates-applied", "alert.fired", "alert.fired",
}

func randomEvent(rng *rand.Rand) (e NotificationEvent, age time.Duration) {
	pick := func(s ...string) string { return s[rng.IntN(len(s))] }
	x := map[string]string{}
	// put sets a key most of the time: old rows lack most of them.
	put := func(k string, v ...string) {
		if rng.IntN(5) > 0 {
			x[k] = pick(v...)
		}
	}
	good := rng.IntN(2) == 0
	if good {
		e.Type, e.Severity = pick(randomClosers...), "info"
	} else {
		e.Type, e.Severity = pick(randomProblems...), pick("warn", "error")
	}
	e.Project, e.Service, e.Title = pick("shop", "blog"), pick("web", "api", ""), "t"
	age = time.Duration(rng.IntN(13*24)) * time.Hour
	switch e.Type {
	case "pod.crashed", "pod.recovered", "uptime.down", "uptime.recovered", "deploy.rolledback":
		put("env", "production", "staging", "preview-pr-1")
	case "node.unreachable", "node.recovered", "node.updates-applied":
		e.Project, e.Service = "", ""
		put("node", "n1", "n2", "n3")
	case "platform.unhealthy", "platform.recovered", "ingress.down", "alert.engine_degraded":
		e.Project, e.Service = "", ""
		put("source", "rules", "traffic stopped", "5xx on every host", "probe through Traefik", "external path")
		put("component", "traefik", "registry", "ingress traffic", "ingress (Traefik)", "ingress (external path)", "ingress (5xx on every host)",
			"alert engine (rules)", "alert engine (Prometheus)")
	case "build.failed", "build.cancelled", "security.deploy_blocked", "deploy.regressed":
		put("env", "production", "staging", "preview-pr-1")
		if rng.IntN(3) == 0 {
			x["envs"] = pick("production,staging", "staging,preview-pr-1", "production,staging,preview-pr-1")
		}
	case "build.succeeded":
		switch rng.IntN(4) {
		case 0:
			x["deployed"] = pick("web/production", "web/production,web/staging", "api/staging,web/preview-pr-1", "api/production,web/staging")
		case 1:
			x["notDeployed"] = "true"
		}
		put("env", "production", "staging", "preview-pr-1")
	case "deps.failing":
		put("branch", "renovate/a", "renovate/b")
		put("env", "production", "staging")
		e.Body = pick("", "renovate/a doesn't build: x.", "PR #3 merged")
		age = time.Duration(rng.IntN(20*24)) * time.Hour
	case "run.failed", "run.succeeded":
		put("env", "production", "staging")
		put("command", "migrate", "npm run seed", `sh -c "a|b"`)
		if e.Type == "run.failed" && rng.IntN(4) == 0 {
			x["kind"] = "release"
		}
	case "cron.failed":
		put("cron", "sync", "mail")
		e.Title = pick("✗ Cron failed · shop/sync", "✗ Cron failed · shop/mail")
	case "backup.failed", "backup.succeeded":
		x["job"] = pick("j1", "j2", "j3")
		switch rng.IntN(5) {
		case 0:
			x["kind"], x["addon"] = "pitr-restore", pick("db", "cache")
		case 1:
			delete(x, "job")
		default:
			x["kind"], x["addon"], x["environment"], x["volume"] = pick("backup", "drill"), pick("db", "cache"), pick("", "web-production"), pick("", "data")
		}
	case "security.vulnerabilities_found":
		if rng.IntN(20) == 0 {
			e.Project, e.Service, x["digest"] = "", "", "true"
		}
	case "alert.fired":
		put("rule_id", "r1", "r2", "r3", "r4", "dbpvc:ns/data", "pvc:data:full", "builds:backlog", "node:n1:disk-pressure", "forecast:pvc:ns/data", "missing-objects:shop/web")
		put("targets", "web", "api", "web,api", "web,api,db", "")
		if x["rule_id"] == "" {
			delete(x, "rule_id")
			put("pvc", "data")
			put("namespace", "ns")
			put("node", "n1")
			put("kind", "capacity.forecast", "k")
			put("queued", "7")
			e.Title, e.Body = pick("t", "✗ Alert · Missing objects · shop"), "shop/web was deployed with x"
		}
		if good {
			put("partial", "true", "")
		}
		age = time.Duration(rng.IntN(20*24)) * time.Hour
	}
	if good && (e.Type == "alert.fired" || e.Type == "cron.failed" || e.Type == "deps.failing" && rng.IntN(2) == 0) {
		x["state"] = "resolved"
	}
	e.Extra = x
	return e, age
}
