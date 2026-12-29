package alerts

import (
	"context"
	"errors"
	"testing"
	"time"

	"kuso/server/internal/db"
	"kuso/server/internal/notify"
)

// ruleEngine evaluates one 5xx rule whose breaching targets the test sets.
// While down is set no event can be recorded.
func ruleEngine(t *testing.T) (d *db.DB, e *Engine, targets *[]string, down *bool) {
	t.Helper()
	d = openAlertsTestDB(t)
	mustCreateRule(t, d, db.AlertRule{ID: "r-5xx", Name: "5xx rate", Enabled: true, Kind: db.AlertKindHTTP5xxRate, Project: "shop", Severity: "error"})
	e = newTestEngine(t, d, nil)
	targets, down = &[]string{}, new(bool)
	e.episodicFn = func(context.Context, *db.AlertRule, time.Time) (finding, error) {
		var f finding
		for _, x := range *targets {
			f.add(x, x)
		}
		return f, nil
	}
	e.emitDurableFn = func(ev notify.Event) error {
		if *down {
			return errors.New("database down")
		}
		return e.Notify.EmitDurable(ev)
	}
	return d, e, targets, down
}

func TestRuleFiresAndResolvesOnceEventsCanBeRecorded(t *testing.T) {
	t.Parallel()
	d, e, targets, down := ruleEngine(t)
	ctx := context.Background()
	ticks := func(n int) {
		for range n {
			e.tick(ctx)
		}
	}
	*targets, *down = []string{"shop-web-production"}, true
	ticks(2)
	if got := alertEvents(t, d); len(got) != 0 {
		t.Fatalf("events while the database is down: %v", got)
	}
	*down = false
	ticks(3)
	if got := alertEvents(t, d); len(got) != 1 {
		t.Fatalf("events = %v, want the alert once", got)
	}
	*targets, *down = nil, true
	ticks(1)
	*down = false
	ticks(1)
	if got := alertEvents(t, d); len(got) != 2 {
		t.Fatalf("events = %v, want the alert and its all-clear", got)
	}
	if got := attentionTitles(t, d); len(got) != 0 {
		t.Fatalf("still open: %v", got)
	}
}

func TestLogMatchIsNotThrottledByAnEventThatWasLost(t *testing.T) {
	t.Parallel()
	d, e, _, down := ruleEngine(t)
	mustCreateRule(t, d, db.AlertRule{ID: "r-log", Name: "panics", Enabled: true, Kind: db.AlertKindLogMatch, Project: "shop",
		Query: "panic", ThresholdInt: i64(1), Severity: "error", ThrottleSeconds: 3600})
	seedLogLines(t, d, "shop", "shop-web", "panic: boom", 2)
	*down = true
	e.tick(context.Background())
	*down = false
	e.tick(context.Background())
	e.tick(context.Background())
	if got := alertEvents(t, d); len(got) != 1 {
		t.Fatalf("events = %v, want the alert once", got)
	}
}

func TestFiringRuleThatIsRemovedOrChangedClosesItsAlert(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for how, change := range map[string]func(*db.DB) error{
		"delete":  func(d *db.DB) error { return d.DeleteAlertRule(ctx, "r-5xx") },
		"disable": func(d *db.DB) error { return d.SetAlertEnabled(ctx, "r-5xx", false) },
		"rescope": func(d *db.DB) error {
			r, err := d.GetAlertRule(ctx, "r-5xx")
			if err != nil {
				return err
			}
			r.Env = "staging"
			return d.UpdateAlertRule(ctx, r)
		},
	} {
		t.Run(how, func(t *testing.T) {
			d, e, targets, _ := ruleEngine(t)
			*targets = []string{"shop-web-production"}
			e.tick(ctx)
			e.tick(ctx)
			if got := attentionTitles(t, d); len(got) != 1 {
				t.Fatalf("firing: open = %v", got)
			}
			if err := change(d); err != nil {
				t.Fatal(err)
			}
			*targets = nil
			e.tick(ctx)
			if got := attentionTitles(t, d); len(got) != 0 {
				t.Fatalf("still open: %v", got)
			}
			var msgs int
			if err := d.QueryRow(`SELECT count(*) FROM "NotificationOutbox"`).Scan(&msgs); err != nil {
				t.Fatal(err)
			}
			if msgs > 1 {
				t.Fatalf("%d messages, want at most the alert", msgs)
			}
		})
	}
}

func TestRuleTurnedBackOnReportsWhatStillFires(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	d, e, targets, _ := ruleEngine(t)
	*targets = []string{"shop-web-production"}
	e.tick(ctx)
	for _, on := range []bool{false, true} {
		if err := d.SetAlertEnabled(ctx, "r-5xx", on); err != nil {
			t.Fatal(err)
		}
		e.tick(ctx)
	}
	if got := attentionTitles(t, d); len(got) != 1 {
		t.Fatalf("open = %v, want the alert again", got)
	}
}

func TestAlertsOfRulesThatOnlyFireCloseOnceQuiet(t *testing.T) {
	t.Parallel()
	now := time.Now()
	fired := now.Add(-2 * time.Hour)
	e := &Engine{evaluated: true}
	row := func(kind string) db.NotificationEvent {
		return db.NotificationEvent{Extra: map[string]string{"kind": kind}, CreatedAt: fired}
	}
	node := &db.AlertRule{ID: "n", Enabled: true, Kind: db.AlertKindNodeCPU, ThrottleSeconds: 3600, LastFiredAt: &fired}
	logs := &db.AlertRule{ID: "l", Enabled: true, Kind: db.AlertKindLogMatch, ThrottleSeconds: 3600, LastFiredAt: &fired}
	if e.staleReason(row(node.Kind), node, now) == "" {
		t.Error("a node rule that stopped firing keeps its alert open")
	}
	if why := e.staleReason(row(logs.Kind), logs, now); why != "" {
		t.Errorf("log alert closed after 2h: %s", why)
	}
	if e.staleReason(row(logs.Kind), logs, now.Add(25*time.Hour)) == "" {
		t.Error("log alert still open after a quiet day")
	}
	e.ruleFails = map[string]ruleFailure{"n": {count: 1}}
	if why := e.staleReason(row(node.Kind), node, now); why != "" {
		t.Errorf("closed while the rule can't be evaluated: %s", why)
	}
	e.ruleFails, e.evaluated = nil, false
	if why := e.staleReason(row(node.Kind), node, now); why != "" {
		t.Errorf("closed before the first evaluation: %s", why)
	}
}

func TestFiringHTTPRulesHoldWhilePrometheusHasNoHistory(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{db.AlertKindHTTP5xxRate, db.AlertKindHTTPP95Latency} {
		for history, want := range map[string]int{"": 1, "12": 0} {
			answers := map[string]map[string]string{reqKey: {}, "count(up offset": {}}
			if history != "" {
				answers["count(up offset"] = map[string]string{"": history}
			}
			e := testEngine(fakeKube(shopEnvs()...), fakeProm(t, answers, nil).URL)
			since := time.Now().Add(-time.Hour)
			f, err := e.evaluateEpisodic(context.Background(), &db.AlertRule{
				ID: "r", Kind: kind, Project: "shop", FiringSince: &since, FiringTargets: []string{"shop-web-production"},
			}, time.Now())
			if err != nil || len(f.targets) != want {
				t.Errorf("%s, history %q: targets %v err %v, want %d", kind, history, f.targets, err, want)
			}
		}
	}
}
