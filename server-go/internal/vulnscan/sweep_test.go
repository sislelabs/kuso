package vulnscan

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/db"
	"kuso/server/internal/db/dbtest"
	"kuso/server/internal/kube"
	"kuso/server/internal/notify"
)

// openDB returns the KUSO_TEST_PG_DSN database with the vulnscan
// tables and settings wiped, or skips.
func openDB(t *testing.T) *db.DB {
	t.Helper()
	d := dbtest.Open(t)
	wipe := func() {
		_, _ = d.Exec(`TRUNCATE TABLE "VulnFinding", "VulnScan", "VulnImage", "VulnPolicy", "VulnIgnore", "VulnNotified" RESTART IDENTITY CASCADE`)
		_, _ = d.Exec(`DELETE FROM "Setting" WHERE key LIKE 'vulnscan.%'`)
	}
	wipe()
	t.Cleanup(func() { wipe(); _ = d.Close() })
	return d
}

type fakeCluster struct {
	pods []corev1.Pod
	envs []kube.KusoEnvironment
}

func (f fakeCluster) Pods(context.Context) ([]corev1.Pod, error) { return f.pods, nil }
func (f fakeCluster) Environments(context.Context) ([]kube.KusoEnvironment, error) {
	return f.envs, nil
}

type captureEmitter struct {
	mu     sync.Mutex
	events []notify.Event
	open   []db.NotificationEvent
	closed []int64
}

func (c *captureEmitter) OpenEvents(context.Context, ...notify.EventType) ([]db.NotificationEvent, error) {
	return c.open, nil
}

func (c *captureEmitter) CloseRows(_ notify.Event, rows []db.NotificationEvent) error {
	c.closed = nil
	for _, r := range rows {
		c.closed = append(c.closed, r.ID)
	}
	return nil
}

func (c *captureEmitter) Emit(e notify.Event) { _ = c.EmitDurable(e) }

func (c *captureEmitter) EmitDurable(e notify.Event) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.events = append(c.events, e)
	return nil
}

// sent is what an unscoped channel gets.
func (c *captureEmitter) sent() []notify.Event { return c.with(notify.AudienceUnscoped) }

func (c *captureEmitter) with(a notify.Audience) []notify.Event {
	var out []notify.Event
	for _, e := range c.events {
		if e.Audience == a {
			out = append(out, e)
		}
	}
	return out
}

func TestSweepDue(t *testing.T) {
	t.Parallel()
	at := func(h int) time.Time { return time.Date(2026, 11, 4, h, 5, 0, 0, time.UTC) }
	cases := []struct {
		now  time.Time
		last time.Time
		want bool
	}{
		{at(2), time.Time{}, false},                 // before the hour
		{at(3), time.Time{}, true},                  // first tick at/after the hour
		{at(15), time.Time{}, true},                 // server came up late: still today's sweep
		{at(3), at(3).Add(-2 * time.Minute), false}, // already swept since 03:00
		{at(15), at(3), false},                      // today's sweep done
		{at(3), at(3).Add(-21 * time.Hour), true},
		{at(15), at(3).Add(-24 * time.Hour), true}, // down at 03:00: catch up
		{at(2), at(15).Add(-48 * time.Hour), true}, // missed yesterday's entirely
	}
	for i, c := range cases {
		if got := sweepDue(c.now, 3, c.last); got != c.want {
			t.Errorf("case %d: sweepDue(%v, 3, %v) = %v", i, c.now, c.last, got)
		}
	}
}

// BLD-3: after a late first sweep the schedule must settle on the
// configured hour the next day and stay there, for early hours too.
func TestSweepDue_SettlesOnTheHour(t *testing.T) {
	t.Parallel()
	for _, hour := range []int{0, 2, 3, 4, 22} {
		start := time.Date(2026, 11, 1, 22, 0, 0, 0, time.UTC)
		last := start
		var hours []int
		for now := start; now.Before(start.Add(7 * 24 * time.Hour)); now = now.Add(SweepInterval) {
			if sweepDue(now, hour, last) {
				last = now
				hours = append(hours, now.Hour())
			}
		}
		if len(hours) < 6 {
			t.Fatalf("hour=%d: only %d sweeps in 7 days: %v", hour, len(hours), hours)
		}
		for _, h := range hours[1:] {
			if h != hour {
				t.Fatalf("hour=%d: sweeps ran at %v, want every one after the first at %02d:00", hour, hours, hour)
			}
		}
	}
}

func sweepCluster() fakeCluster {
	return fakeCluster{
		envs: []kube.KusoEnvironment{
			{ObjectMeta: metav1.ObjectMeta{Namespace: "kuso", Name: "shop-web-production", Labels: map[string]string{kube.LabelEnv: "production"}},
				Spec: kube.KusoEnvironmentSpec{Project: "shop", Service: "shop-web"}},
			{ObjectMeta: metav1.ObjectMeta{Namespace: "kuso", Name: "shop-off-production", Labels: map[string]string{kube.LabelEnv: "production"}},
				Spec: kube.KusoEnvironmentSpec{Project: "shop", Service: "shop-off"}},
		},
		pods: []corev1.Pod{
			pod("kuso", "web-1", map[string]string{"app.kubernetes.io/name": "kusoenvironment", "app.kubernetes.io/instance": "shop-web-production"}, ctrl("ReplicaSet", "web"), "r/web:1", "r/web@"+dA),
			pod("kuso", "off-1", map[string]string{"app.kubernetes.io/name": "kusoenvironment", "app.kubernetes.io/instance": "shop-off-production"}, ctrl("ReplicaSet", "off"), "r/off:1", "r/off@"+dB),
			pod("kuso", "shop-db-0", map[string]string{"kuso.sislelabs.com/addon": "shop-db", kube.LabelProject: "shop"}, ctrl("StatefulSet", "shop-db"), "postgres:16", "postgres@"+dC),
			pod("kuso", "kuso-server-1", map[string]string{"app": "kuso-server"}, ctrl("ReplicaSet", "kuso-server"), "ghcr.io/x/kuso:1", "ghcr.io/x/kuso@"+dC),
		},
	}
}

func TestSweep_QueuesStaleDigestsOfEnabledOwners(t *testing.T) {
	t.Parallel()
	d := openDB(t)
	ctx := context.Background()
	if err := d.SetVulnPolicy(ctx, "shop", "off", ModeOff); err != nil {
		t.Fatal(err)
	}
	st := db.DefaultVulnScanSettings()
	st.ScanAddons = false // dC still queued: the platform workload runs it too
	if err := d.SetVulnScanSettings(ctx, st, "t"); err != nil {
		t.Fatal(err)
	}
	s := &Sweeper{DB: d, Cluster: sweepCluster()}
	n, err := s.Sweep(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("queued %d, want 2 (web dA + platform dC; off-policy dB skipped)", n)
	}
	latest, _ := d.LatestVulnScans(ctx, []string{dA, dB, dC})
	if _, ok := latest[dB]; ok {
		t.Error("a service with policy off must not be scanned")
	}
	if latest[dA].Reason != db.VulnReasonNightly {
		t.Errorf("reason = %q", latest[dA].Reason)
	}
	if last, _ := s.lastSweep(ctx); last.IsZero() {
		t.Error("sweep must record its run")
	}
	inv, _ := d.ListVulnImages(ctx, db.VulnImageFilter{})
	if len(inv) != 4 {
		t.Errorf("inventory = %d rows, want 4 (disabled owners are still inventoried)", len(inv))
	}

	// A digest scanned successfully within 20h is not rescanned.
	for {
		sc, err := d.ClaimNextVulnScan(ctx)
		if err != nil || sc == nil {
			break
		}
		if err := d.CompleteVulnScan(ctx, sc.ID, db.VulnScanResult{}); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := s.Sweep(ctx); err != nil || n != 0 {
		t.Errorf("second sweep queued %d (%v), want 0", n, err)
	}
	s.Now = func() time.Time { return time.Now().Add(21 * time.Hour) }
	if n, err := s.Sweep(ctx); err != nil || n != 2 {
		t.Errorf("sweep after 21h queued %d (%v), want 2", n, err)
	}
}

func finishScan(t *testing.T, d *db.DB, digest string, fs []db.VulnFinding) {
	t.Helper()
	ctx := context.Background()
	if _, _, err := d.EnqueueVulnScan(ctx, db.VulnScanRequest{Digest: digest, ImageRef: "r@" + digest, Reason: db.VulnReasonNightly}); err != nil {
		t.Fatal(err)
	}
	sc, err := d.ClaimNextVulnScan(ctx)
	if err != nil || sc == nil {
		t.Fatalf("claim: %v %v", sc, err)
	}
	if err := d.CompleteVulnScan(ctx, sc.ID, db.VulnScanResult{Findings: fs}); err != nil {
		t.Fatal(err)
	}
}

func TestAlertNew_OncePerOwnerAndVuln(t *testing.T) {
	t.Parallel()
	d := openDB(t)
	ctx := context.Background()
	now := time.Now()
	if err := d.UpsertVulnImages(ctx, []db.VulnImage{
		{Digest: dA, ImageRef: "r@" + dA, OwnerKind: db.VulnOwnerService, Project: "shop", Service: "web", Env: "production", Namespace: "kuso", Workload: "w"},
		{Digest: dA, ImageRef: "r@" + dA, OwnerKind: db.VulnOwnerService, Project: "shop", Service: "web", Env: "staging", Namespace: "kuso", Workload: "w2"},
		{Digest: dB, ImageRef: "p@" + dB, OwnerKind: db.VulnOwnerAddon, Project: "shop", Addon: "db", Namespace: "kuso", Workload: "shop-db"},
	}, now); err != nil {
		t.Fatal(err)
	}
	finishScan(t, d, dA, []db.VulnFinding{
		{VulnID: "CVE-C", PkgName: "openssl", Severity: "CRITICAL", FixedVersion: "3"},
		{VulnID: "CVE-H", PkgName: "curl", Severity: "HIGH", FixedVersion: "8"},
		{VulnID: "CVE-I", PkgName: "zlib", Severity: "HIGH", FixedVersion: "2"},
		{VulnID: "CVE-NF", PkgName: "glibc", Severity: "CRITICAL"},
		{VulnID: "CVE-M", PkgName: "x", Severity: "MEDIUM", FixedVersion: "1"},
	})
	finishScan(t, d, dB, []db.VulnFinding{{VulnID: "CVE-PG", PkgName: "libpq", Severity: "HIGH", FixedVersion: "16.2"}})
	if _, err := d.CreateVulnIgnore(ctx, db.VulnIgnore{Scope: db.VulnOwnerService, Project: "shop", Service: "web", VulnID: "CVE-I", Reason: "test"}); err != nil {
		t.Fatal(err)
	}

	em := &captureEmitter{}
	s := &Sweeper{DB: d, Notify: em}
	st := db.DefaultVulnScanSettings()
	if err := s.AlertNew(ctx, st); err != nil {
		t.Fatal(err)
	}
	if len(em.sent()) != 1 || len(em.with(notify.AudienceFeedOnly)) != 1 {
		t.Fatalf("want one digest and its feed row: %+v", em.events)
	}
	scoped := em.with(notify.AudienceScoped)
	if len(scoped) != 1 || scoped[0].Project != "shop" || !scoped[0].NoFeed {
		t.Fatalf("want one digest for channels of the project: %+v", scoped)
	}
	web := em.sent()[0]
	if web.Type != notify.EventVulnsFound || web.Severity != "warn" || !strings.Contains(web.Description, "CVE-PG") ||
		!strings.Contains(web.Description, "**shop/web**: 1 critical, 1 high. CVE-C (openssl), fixed in 3, and 1 more") ||
		strings.Contains(web.Description, "CVE-I") || strings.Contains(web.Description, "CVE-NF") || strings.Contains(web.Description, "CVE-M") {
		t.Errorf("web event = %+v", web)
	}
	// Same findings again (fresh process, rescanned image): no repeat.
	em.events = nil
	s2 := &Sweeper{DB: d, Notify: em}
	finishScan(t, d, dA, []db.VulnFinding{
		{VulnID: "CVE-C", PkgName: "openssl", Severity: "CRITICAL", FixedVersion: "3"},
		{VulnID: "CVE-NEW", PkgName: "libxml2", Severity: "HIGH", FixedVersion: "2.12"},
	})
	if err := s2.AlertNew(ctx, st); err != nil {
		t.Fatal(err)
	}
	if got := em.sent(); len(got) != 1 || !strings.Contains(got[0].Description, "CVE-NEW") || strings.Contains(got[0].Description, "CVE-C") ||
		!strings.Contains(got[0].URL, "tab=vulnerabilities") {
		t.Fatalf("only the new CVE should alert: %+v", got)
	}
}

// Seventeen addons on one image were seventeen cards.
func TestAlertNew_SharedImageIsOneCard(t *testing.T) {
	t.Parallel()
	d := openDB(t)
	ctx := context.Background()
	var imgs []db.VulnImage
	for i := range 17 {
		p := fmt.Sprintf("p%02d", i)
		imgs = append(imgs, db.VulnImage{Digest: dA, ImageRef: "docker.io/pgsty/minio:1@" + dA, OwnerKind: db.VulnOwnerAddon, Project: p, Addon: "s3", Namespace: "kuso", Workload: p + "-s3"})
	}
	if err := d.UpsertVulnImages(ctx, imgs, time.Now()); err != nil {
		t.Fatal(err)
	}
	finishScan(t, d, dA, []db.VulnFinding{
		{VulnID: "CVE-H", PkgName: "curl", Severity: "HIGH", FixedVersion: "8"},
		{VulnID: "CVE-C", PkgName: "openssl", Severity: "CRITICAL", FixedVersion: "3"},
	})
	// The per-addon rows of the version before are closed by the digest.
	old := db.NotificationEvent{Type: string(notify.EventVulnsFound), Title: "old", Severity: "error", Project: "p00"}
	if err := d.InsertNotificationEvent(ctx, old); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM "NotificationEvent"`) })
	em := &captureEmitter{}
	s := &Sweeper{DB: d, Notify: em}
	if err := s.AlertNew(ctx, db.DefaultVulnScanSettings()); err != nil {
		t.Fatal(err)
	}
	got := em.sent()
	if len(got) != 1 || got[0].Title != "⚠ 1 critical, 1 high in the minio image · used by 17 addons" ||
		got[0].Description != "• CVE-C (openssl), fixed in 3\n• CVE-H (curl), fixed in 8" {
		t.Fatalf("digest = %+v", got)
	}

	// Fixed everywhere: the still open row gets its all-clear, in the feed.
	em.events = nil
	finishScan(t, d, dA, nil)
	if err := s.AlertNew(ctx, db.DefaultVulnScanSettings()); err != nil {
		t.Fatal(err)
	}
	if len(em.events) != 1 || em.events[0].Audience != notify.AudienceFeedOnly || em.events[0].Extra["state"] != "resolved" {
		t.Fatalf("all-clear = %+v", em.events)
	}
}

func TestAlertNew_WaitsForOwnersActiveScans(t *testing.T) {
	t.Parallel()
	d := openDB(t)
	ctx := context.Background()
	if err := d.UpsertVulnImages(ctx, []db.VulnImage{
		{Digest: dA, ImageRef: "r@" + dA, OwnerKind: db.VulnOwnerService, Project: "shop", Service: "web", Namespace: "kuso", Workload: "w"},
		{Digest: dB, ImageRef: "r@" + dB, OwnerKind: db.VulnOwnerService, Project: "shop", Service: "web", Namespace: "kuso", Workload: "w-init"},
	}, time.Now()); err != nil {
		t.Fatal(err)
	}
	finishScan(t, d, dA, []db.VulnFinding{{VulnID: "CVE-C", Severity: "CRITICAL", FixedVersion: "1"}})
	if _, _, err := d.EnqueueVulnScan(ctx, db.VulnScanRequest{Digest: dB, ImageRef: "r@" + dB, Reason: db.VulnReasonNightly}); err != nil {
		t.Fatal(err)
	}
	em := &captureEmitter{}
	s := &Sweeper{DB: d, Notify: em}
	if err := s.AlertNew(ctx, db.DefaultVulnScanSettings()); err != nil {
		t.Fatal(err)
	}
	if len(em.events) != 0 {
		t.Fatalf("owner with a scan still queued must wait: %+v", em.events)
	}
	sc, _ := d.ClaimNextVulnScan(ctx)
	_ = d.CompleteVulnScan(ctx, sc.ID, db.VulnScanResult{})
	if err := s.AlertNew(ctx, db.DefaultVulnScanSettings()); err != nil {
		t.Fatal(err)
	}
	if len(em.sent()) != 1 {
		t.Fatalf("after the owner's scans finish it alerts once: %+v", em.events)
	}
}

func TestOnScanFailed_FirstFailureInARowOnly(t *testing.T) {
	t.Parallel()
	d := openDB(t)
	ctx := context.Background()
	em := &captureEmitter{}
	s := &Sweeper{DB: d, Notify: em}
	fail := func(reason string) db.VulnScan {
		id, _, err := d.EnqueueVulnScan(ctx, db.VulnScanRequest{Digest: dA, ImageRef: "r@" + dA, Reason: reason})
		if err != nil {
			t.Fatal(err)
		}
		_ = d.FailVulnScan(ctx, id, "boom")
		sc, _ := d.GetVulnScan(ctx, id)
		return sc
	}
	s.OnScanFailed(ctx, fail(db.VulnReasonNightly), "boom")
	s.OnScanFailed(ctx, fail(db.VulnReasonNightly), "boom")
	if len(em.events) != 1 || em.events[0].Type != notify.EventScanFailed {
		t.Fatalf("events = %+v, want exactly one scan_failed", em.events)
	}
	finishScan(t, d, dA, nil)
	s.OnScanFailed(ctx, fail(db.VulnReasonGate), "boom")
	if len(em.events) != 1 {
		t.Fatal("gate scan failures are reported by the build, not here")
	}
	s.OnScanFailed(ctx, fail(db.VulnReasonManual), "boom")
	if len(em.events) != 1 {
		t.Fatal("a failure right after a (gate) failure is the same outage")
	}
}

func TestPruneVulnInventory_DropsGoneImagesAndTheirNotified(t *testing.T) {
	t.Parallel()
	d := openDB(t)
	ctx := context.Background()
	now := time.Now()
	live := []db.VulnImage{
		{Digest: dA, ImageRef: "r@" + dA, OwnerKind: db.VulnOwnerService, Project: "shop", Service: "web", Env: "production", Namespace: "kuso", Workload: "w"},
		{Digest: dB, ImageRef: "r@" + dB, OwnerKind: db.VulnOwnerAddon, Project: "shop", Addon: "db", Namespace: "kuso", Workload: "shop-db"},
		{Digest: dC, ImageRef: "r@" + dC, OwnerKind: db.VulnOwnerPlatform, Namespace: "kuso", Workload: "kuso-server"},
	}
	gone := db.VulnImage{Digest: dA, ImageRef: "r@" + dA, OwnerKind: db.VulnOwnerService, Project: "old", Service: "api", Env: "production", Namespace: "kuso", Workload: "o"}
	if err := d.UpsertVulnImages(ctx, live, now); err != nil {
		t.Fatal(err)
	}
	if err := d.UpsertVulnImages(ctx, []db.VulnImage{gone}, now.Add(-31*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	for _, im := range append(live, gone) {
		if err := d.MarkVulnsNotified(ctx, OwnerKey(im), []string{"CVE-1"}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := d.Exec(`UPDATE "VulnNotified" SET "notifiedAt" = now() - interval '40 days'`); err != nil {
		t.Fatal(err)
	}
	// Notified recently for an owner with no inventory (yet): kept.
	if err := d.MarkVulnsNotified(ctx, "service:new/x", []string{"CVE-2"}); err != nil {
		t.Fatal(err)
	}

	imgs, notified, err := d.PruneVulnInventory(ctx, now, 30*24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if imgs != 1 || notified != 1 {
		t.Fatalf("pruned images=%d notified=%d, want 1 and 1", imgs, notified)
	}
	all, _ := d.ListVulnImages(ctx, db.VulnImageFilter{})
	if len(all) != 3 {
		t.Errorf("inventory = %d rows, want the 3 live ones", len(all))
	}
	for _, im := range live {
		if ids, _ := d.UnnotifiedVulnIDs(ctx, OwnerKey(im), []string{"CVE-1"}); len(ids) != 0 {
			t.Errorf("live owner %s lost its notified record", OwnerKey(im))
		}
	}
	if ids, _ := d.UnnotifiedVulnIDs(ctx, OwnerKey(gone), []string{"CVE-1"}); len(ids) != 1 {
		t.Error("a gone owner's notified record must be pruned")
	}
	if ids, _ := d.UnnotifiedVulnIDs(ctx, "service:new/x", []string{"CVE-2"}); len(ids) != 0 {
		t.Error("a fresh notified record is kept")
	}
}

// drainQueue finishes every queued scan: failing those whose digest is
// in fail (reporting them like the worker does), completing the rest
// with fs.
func drainQueue(t *testing.T, s *Sweeper, fail map[string]bool, fs []db.VulnFinding) {
	t.Helper()
	ctx := context.Background()
	for {
		sc, err := s.DB.ClaimNextVulnScan(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if sc == nil {
			return
		}
		if fail[sc.Digest] {
			_ = s.DB.FailVulnScan(ctx, sc.ID, "pull failed")
			got, _ := s.DB.GetVulnScan(ctx, sc.ID)
			s.OnScanFailed(ctx, got, "pull failed")
			continue
		}
		if err := s.DB.CompleteVulnScan(ctx, sc.ID, db.VulnScanResult{Findings: fs}); err != nil {
			t.Fatal(err)
		}
	}
}

var critFinding = []db.VulnFinding{{VulnID: "CVE-OLD", PkgName: "openssl", Severity: "CRITICAL", FixedVersion: "3"}}

func TestFirstSweep_BaselinesSilently(t *testing.T) {
	t.Parallel()
	d := openDB(t)
	ctx := context.Background()
	em := &captureEmitter{}
	s := &Sweeper{DB: d, Cluster: sweepCluster(), Notify: em}
	st := db.DefaultVulnScanSettings()
	if _, err := s.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.AlertNew(ctx, st); err != nil {
		t.Fatal(err)
	}
	drainQueue(t, s, map[string]bool{dB: true}, critFinding)
	if len(em.events) != 0 {
		t.Fatalf("first-sweep scan failures must not page: %+v", em.events)
	}
	if err := s.AlertNew(ctx, st); err != nil {
		t.Fatal(err)
	}
	if len(em.events) != 1 || !strings.Contains(em.events[0].Title, "Baseline") ||
		!strings.Contains(em.events[0].Description, "2 images") || !strings.Contains(em.events[0].Description, "2 with fixable criticals") {
		t.Fatalf("want exactly one baseline summary, got %+v", em.events)
	}
	if err := s.AlertNew(ctx, st); err != nil || len(em.events) != 1 {
		t.Fatalf("baseline summary is one-shot: %+v %v", em.events, err)
	}

	// The next night is business as usual: only new CVEs alert, in one digest,
	// and a nightly failure pages.
	em.events = nil
	s.Now = func() time.Time { return time.Now().Add(21 * time.Hour) }
	if _, err := s.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	drainQueue(t, s, map[string]bool{dB: true}, append([]db.VulnFinding{{VulnID: "CVE-NEW", PkgName: "curl", Severity: "HIGH", FixedVersion: "8"}}, critFinding...))
	if len(em.events) != 0 {
		t.Fatalf("dB failed last night too: a repeat failure stays quiet: %+v", em.events)
	}
	if err := s.AlertNew(ctx, st); err != nil {
		t.Fatal(err)
	}
	for _, e := range em.events {
		if e.Type != notify.EventVulnsFound || !strings.Contains(e.Description, "CVE-NEW") || strings.Contains(e.Description, "CVE-OLD") {
			t.Errorf("post-baseline alert = %+v", e)
		}
	}
	// web, the shop-db addon and kuso-server.
	if got := em.sent(); len(got) != 1 || strings.Count(got[0].Description, "\n") != 2 {
		t.Errorf("post-baseline alerts = %+v, want one digest of 3 images", got)
	}
}

// The alert pass and the database don't share a clock.
func TestFirstSweep_AlertsWithTheServerClockAhead(t *testing.T) {
	t.Parallel()
	d := openDB(t)
	ctx := context.Background()
	em := &captureEmitter{}
	ahead := 2 * time.Second
	s := &Sweeper{DB: d, Cluster: sweepCluster(), Notify: em, Now: func() time.Time { return time.Now().Add(ahead) }}
	st := db.DefaultVulnScanSettings()
	for _, night := range []time.Duration{0, 21 * time.Hour} {
		ahead = night + 2*time.Second
		if _, err := s.Sweep(ctx); err != nil {
			t.Fatal(err)
		}
		ahead = 2 * time.Second
		findings := critFinding
		if night > 0 {
			findings = append([]db.VulnFinding{{VulnID: "CVE-NEW", PkgName: "curl", Severity: "HIGH", FixedVersion: "8"}}, critFinding...)
		}
		drainQueue(t, s, nil, findings)
		em.events = nil
		if err := s.AlertNew(ctx, st); err != nil {
			t.Fatal(err)
		}
	}
	if len(em.sent()) != 1 {
		t.Errorf("alerts = %+v, want one digest", em.events)
	}
}

func TestFirstSweep_BaselineSurvivesRestart(t *testing.T) {
	t.Parallel()
	d := openDB(t)
	ctx := context.Background()
	st := db.DefaultVulnScanSettings()
	em := &captureEmitter{}
	if _, err := (&Sweeper{DB: d, Cluster: sweepCluster(), Notify: em}).Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	// New process: one scan finishes, the rest are still queued.
	s := &Sweeper{DB: d, Cluster: sweepCluster(), Notify: em}
	sc, _ := d.ClaimNextVulnScan(ctx)
	if err := d.CompleteVulnScan(ctx, sc.ID, db.VulnScanResult{Findings: critFinding}); err != nil {
		t.Fatal(err)
	}
	if err := s.AlertNew(ctx, st); err != nil {
		t.Fatal(err)
	}
	drainQueue(t, s, map[string]bool{dC: true}, critFinding)
	if len(em.events) != 0 {
		t.Fatalf("scans queued by the first sweep stay silent across a restart: %+v", em.events)
	}
	if err := s.AlertNew(ctx, st); err != nil {
		t.Fatal(err)
	}
	if len(em.events) != 1 || !strings.Contains(em.events[0].Title, "Baseline") {
		t.Fatalf("want one baseline summary, got %+v", em.events)
	}
}

func TestFirstSweep_CrashBeforeRecordingStaysBaseline(t *testing.T) {
	t.Parallel()
	d := openDB(t)
	ctx := context.Background()
	em := &captureEmitter{}
	s := &Sweeper{DB: d, Cluster: sweepCluster(), Notify: em}
	// A first sweep that died after queueing but before recording itself.
	if err := d.SetSetting(ctx, baselineKey, baselinePending, "t"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := d.EnqueueVulnScan(ctx, db.VulnScanRequest{Digest: dA, ImageRef: "r/web@" + dA, Reason: db.VulnReasonNightly}); err != nil {
		t.Fatal(err)
	}
	drainQueue(t, s, map[string]bool{dA: true}, nil)
	if err := s.AlertNew(ctx, db.DefaultVulnScanSettings()); err != nil {
		t.Fatal(err)
	}
	if len(em.events) != 0 {
		t.Fatalf("an unfinished first sweep stays silent: %+v", em.events)
	}
	if last, _ := s.lastSweep(ctx); !last.IsZero() {
		t.Fatal("precondition: no sweep recorded")
	}
	if _, err := s.Sweep(ctx); err != nil { // the retried first sweep
		t.Fatal(err)
	}
	drainQueue(t, s, nil, critFinding)
	if err := s.AlertNew(ctx, db.DefaultVulnScanSettings()); err != nil {
		t.Fatal(err)
	}
	if len(em.events) != 1 || !strings.Contains(em.events[0].Title, "Baseline") {
		t.Fatalf("want one baseline summary, got %+v", em.events)
	}
}
