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
	e := newTestEngine(t, d, fakeKube(crObj("KusoService", "shop-api", map[string]any{"project": "shop"})))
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
