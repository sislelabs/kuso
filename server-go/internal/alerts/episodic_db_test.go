package alerts

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"kuso/server/internal/db"
)

// mutableProm serves the 5xx queries from values the test can change
// between ticks.
type mutableProm struct {
	mu         sync.Mutex
	total, bad string
}

func (m *mutableProm) set(total, bad string) {
	m.mu.Lock()
	m.total, m.bad = total, bad
	m.mu.Unlock()
}

func (m *mutableProm) handler(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	v := m.total
	if strings.Contains(r.URL.Query().Get("query"), `code=~"5.."`) {
		v = m.bad
	}
	m.mu.Unlock()
	_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"vector","result":[` +
		`{"metric":{"service":"` + webProd + `"},"value":[1790000000,"` + v + `"]}]}}`))
}

func alertEvents(t *testing.T, d *db.DB) []string {
	t.Helper()
	rows, err := d.Query(`SELECT "title" FROM "NotificationEvent" WHERE "type" = 'alert.fired' ORDER BY "id"`)
	if err != nil {
		t.Fatalf("query events: %v", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	return out
}

// A long throttle must not hide the clear edge: episodic rules evaluate
// every tick, and the throttle only delays a re-fire.
func TestTickEpisodeResolvesInsideThrottle(t *testing.T) {
	t.Parallel()
	d := openAlertsTestDB(t)
	prom := &mutableProm{}
	srv := httptest.NewServer(http.HandlerFunc(prom.handler))
	t.Cleanup(srv.Close)
	mustCreateRule(t, d, db.AlertRule{
		ID: "r-5xx", Name: "5xx rate", Enabled: true, Kind: db.AlertKindHTTP5xxRate,
		Project: "shop", ThresholdFloat: f64(5), ThresholdInt: i64(20),
		WindowSeconds: 300, Severity: "warn", ThrottleSeconds: 3600,
	})
	e := newTestEngine(t, d, fakeKube(shopEnvs()...))
	e.PromURL = srv.URL
	ctx := context.Background()

	prom.set("400", "100")
	e.tick(ctx)
	prom.set("400", "0")
	e.tick(ctx)
	got := alertEvents(t, d)
	if len(got) != 2 || !strings.HasPrefix(got[1], "✓ Resolved") {
		t.Fatalf("events = %v, want fire + resolved inside the throttle window", got)
	}

	// Re-breach inside the throttle: held as a flap, not paged.
	prom.set("400", "100")
	e.tick(ctx)
	if got := alertEvents(t, d); len(got) != 2 {
		t.Errorf("flap inside throttle paged again: %v", got)
	}
}

// With the failed build's CR swept, the archive says whether a later build
// of the service went out.
func TestEvalDeployFailed_ReadsArchivedBuilds(t *testing.T) {
	t.Parallel()
	d := openAlertsTestDB(t)
	ctx := t.Context()
	if err := d.DeleteBuildRecordsForProject(ctx, "shop"); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	fired := now.Add(-time.Hour)
	r := &db.AlertRule{Kind: db.AlertKindDeployFailed, Project: "shop", FiringSince: &fired, FiringTargets: []string{"shop/api"}}
	e := newTestEngine(t, d, fakeKube(crObj("KusoService", "shop-api", map[string]any{"project": "shop"}),
		envObj(envFixture{ns: "kuso", project: "shop", service: "api", env: "production"})))
	save := func(name, status string, at time.Time) {
		t.Helper()
		if err := d.SaveBuildRecord(ctx, db.BuildRecord{BuildName: name, Project: "shop", Service: "api", Status: status, FinishedAt: at.UTC().Format(time.RFC3339)}); err != nil {
			t.Fatal(err)
		}
	}
	check := func(want string) {
		t.Helper()
		f, err := e.evalDeployFailed(ctx, r, now)
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Join(f.targets, ","); got != want {
			t.Errorf("targets = %q, want %q", got, want)
		}
	}
	save("b1", "succeeded", now.Add(-30*time.Minute))
	save("b2", "failed", now.Add(-20*time.Minute))
	check("shop/api")
	save("b3", "succeeded", now.Add(-10*time.Minute))
	check("")
}

// A log rule counts the lines of the service it names, in production
// unless it names another env.
func TestLogMatchScope(t *testing.T) {
	t.Parallel()
	d := openAlertsTestDB(t)
	ctx := t.Context()
	now := time.Now().UTC()
	line := func(service, env, text string) db.LogLine {
		return db.LogLine{Ts: now.Add(-time.Minute), Pod: service + "-x", Project: "shop", Service: service, Env: env, Line: text}
	}
	if err := d.AsLogDB().InsertLogLines(ctx, []db.LogLine{
		line("shop-web", "preview-pr-7", "payment failed: card declined"),
		line("shop-api", "production", "upstream timeout"),
		line("shop-shop-api", "production", "ledger mismatch"),
	}); err != nil {
		t.Fatal(err)
	}
	e := newTestEngine(t, d, fakeKube(crObj("KusoService", "shop-api", map[string]any{"project": "shop"}),
		crObj("KusoService", "shop-shop-api", map[string]any{"project": "shop"})))
	for name, tc := range map[string]struct {
		service, env, query string
		want                string
	}{
		"a preview's line does not count":         {"web", "", "payment failed", ""},
		"unless the rule names that env":          {"web", "preview-pr-7", "payment failed", "on shop/web (preview-pr-7)"},
		"shop-api is the service of that name":    {"shop-api", "", "ledger mismatch", "on shop/shop-api (production)"},
		"and not the service api":                 {"shop-api", "", "upstream timeout", ""},
		"api's lines count for a rule on api":     {"api", "", "upstream timeout", "on shop/api (production)"},
		"a rule on the whole project, production": {"", "", "payment failed", ""},
	} {
		fired, body, err := e.evaluate(ctx, &db.AlertRule{Kind: db.AlertKindLogMatch, Project: "shop",
			Service: tc.service, Env: tc.env, Query: tc.query, WindowSeconds: 300}, now)
		if err != nil {
			t.Fatal(err)
		}
		if fired != (tc.want != "") || !strings.HasSuffix(body, tc.want) {
			t.Errorf("%s: fired=%v body=%q, want suffix %q", name, fired, body, tc.want)
		}
	}
}

// A healthcheck rule whose scope has no uptime check says so instead of
// looking healthy; one that is open is left to close.
func TestEvalHealthcheck_NothingToWatch(t *testing.T) {
	t.Parallel()
	d := openAlertsTestDB(t)
	ctx := t.Context()
	now := time.Now().UTC()
	if err := d.SaveUptimeStates(ctx, []db.UptimeState{{Namespace: "kuso", Env: "shop-web-production", Project: "shop", Service: "web",
		DownSince: now.Add(-time.Hour), LastCheckedAt: now}}, nil); err != nil {
		t.Fatal(err)
	}
	e := newTestEngine(t, d, fakeKube(shopEnvs()...))
	rule := func(service, env string) *db.AlertRule {
		return &db.AlertRule{ID: "r", Kind: db.AlertKindHealthcheckFailing, Project: "shop", Service: service, Env: env}
	}
	if f, err := e.evaluateEpisodic(ctx, rule("web", "production"), now); err != nil || len(f.targets) != 1 {
		t.Errorf("production: targets %v err %v, want one target", f.targets, err)
	}
	for _, r := range []*db.AlertRule{rule("web", "staging"), rule("api", "")} {
		if _, err := e.evaluateEpisodic(ctx, r, now); err == nil || !strings.Contains(err.Error(), "no uptime check covers") {
			t.Errorf("%s/%s: err = %v, want it to say nothing is watched", r.Service, r.Env, err)
		}
	}
	open := rule("web", "staging")
	open.FiringTargets = []string{"kuso/shop-web-staging"}
	if f, err := e.evaluateEpisodic(ctx, open, now); err != nil || len(f.targets) != 0 {
		t.Errorf("open rule: targets %v err %v, want it to close", f.targets, err)
	}
}
