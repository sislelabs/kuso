package vulnscan

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"kuso/server/internal/db"
	"kuso/server/internal/notify"
	"kuso/server/internal/safego"
	"kuso/server/internal/serverstate"
)

const (
	// SweepInterval is the nightly loop's tick (and liveness interval).
	// The sweep itself runs once a day; the tick only checks whether
	// it's due and alerts on finished scans.
	SweepInterval = 10 * time.Minute
	// ReuseWindow: a digest with a successful scan younger than this is
	// not rescanned (gate reuse and nightly skip alike).
	ReuseWindow = 20 * time.Hour
	// GoneAfter: inventory rows unseen this long no longer count as live.
	GoneAfter = 7 * 24 * time.Hour

	retainPerImage = 5
	pruneGoneAfter = 30 * 24 * time.Hour
	tickBudget     = 5 * time.Minute

	lastSweepKey = "vulnscan.lastSweepAt"
	// baselineKey marks the first-ever sweep, whose results are a
	// baseline (one summary event, nothing per owner) rather than news.
	// "pending" while that sweep is queueing, then the highest scan id
	// it covers, then "done" once those scans have finished.
	baselineKey     = "vulnscan.baseline"
	baselinePending = "pending"
	baselineDone    = "done"

	// overdueAfter: one missed nightly sweep plus slack. overdueKey holds
	// what the last overdue alert was about, so it goes out once.
	overdueAfter = 50 * time.Hour
	overdueKey   = "vulnscan.overdueAlerted"
)

// Disabled is the KUSO_VULNSCAN_DISABLED kill switch. main.go gates
// both the loops and the heartbeat registration on it.
func Disabled() bool { return os.Getenv("KUSO_VULNSCAN_DISABLED") == "true" }

// Emitter is the slice of notify.Dispatcher the scanner uses. Emit is for
// events nothing retries.
type Emitter interface {
	Emit(notify.Event)
	EmitDurable(notify.Event) error
	OpenEvents(ctx context.Context, types ...notify.EventType) ([]db.NotificationEvent, error)
	CloseRows(e notify.Event, rows []db.NotificationEvent) error
}

// Sweeper runs the nightly inventory + rescan and turns finished scans
// into vulnerabilities_found alerts.
type Sweeper struct {
	DB      *db.DB
	Cluster Cluster
	Notify  Emitter
	Logger  *slog.Logger
	Now     func() time.Time
	// Updater, when set, rolls addons onto newer images of their tag
	// every tick (rolls only inside the nightly window).
	Updater *AddonUpdater

	// alertedScans is the scan of each digest the alert pass already looked
	// at in this process. By id: finishedAt is the database's clock, and any
	// time of ours to compare it with may be ahead of it. Empty after a
	// restart, which costs one full pass; VulnNotified keeps it from
	// re-alerting.
	alertedScans map[string]int64
}

func (s *Sweeper) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Sweeper) log() *slog.Logger {
	if s.Logger != nil {
		return s.Logger
	}
	return slog.Default()
}

// Run ticks until ctx ends, beating the liveness heartbeat every tick.
func (s *Sweeper) Run(ctx context.Context) {
	if s.Updater != nil {
		safego.Go(s.log(), "addon-pooler-resume", func() { s.Updater.resumeLoop(ctx) })
	}
	t := time.NewTicker(SweepInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.Tick(ctx)
			serverstate.LoopHeartbeat(serverstate.LoopVulnScan)
		}
	}
}

// Tick runs the sweep when it's due, then the alert pass.
func (s *Sweeper) Tick(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, tickBudget)
	defer cancel()
	settings, err := s.DB.GetVulnScanSettings(ctx)
	if err != nil {
		s.log().Warn("vulnscan: read settings", "err", err)
		return
	}
	if settings.Mode == ModeOff {
		if err := s.closeScanFailures(ctx, false, true); err != nil {
			s.log().Warn("vulnscan: close scan failures", "err", err)
		}
		return
	}
	last, err := s.lastSweep(ctx)
	if err != nil {
		s.log().Warn("vulnscan: read last sweep", "err", err)
		return
	}
	if sweepDue(s.now(), settings.NightlyHourUTC, last) {
		if n, err := s.Sweep(ctx); err != nil {
			s.log().Warn("vulnscan: nightly sweep", "err", err)
		} else {
			s.log().Info("vulnscan: nightly sweep queued scans", "queued", n)
		}
	}
	overdue, err := s.alertOverdue(ctx)
	if err != nil {
		s.log().Warn("vulnscan: overdue check", "err", err)
	} else if err := s.closeScanFailures(ctx, overdue, false); err != nil {
		s.log().Warn("vulnscan: close scan failures", "err", err)
	}
	if err := s.AlertNew(ctx, settings); err != nil {
		s.log().Warn("vulnscan: alert pass", "err", err)
	}
	if s.Updater != nil {
		if err := s.Updater.Tick(ctx, settings); err != nil {
			s.log().Warn("vulnscan: addon image updates", "err", err)
		}
	}
}

// alertOverdue says once that scanning has stopped: a sweep that fails every
// night or a queue nothing works through leaves the last results standing,
// and those still read like today's.
func (s *Sweeper) alertOverdue(ctx context.Context) (bool, error) {
	if s.Notify == nil {
		return false, nil
	}
	last, err := s.lastSweep(ctx)
	if err != nil || last.IsZero() {
		return false, err
	}
	queued, err := s.DB.OldestQueuedVulnScan(ctx)
	if err != nil {
		return false, err
	}
	msg, mark := "", ""
	switch now := s.now(); {
	case now.Sub(last) > overdueAfter:
		mark = "sweep " + last.UTC().Format(time.RFC3339)
		msg = "The nightly image scan has not run since " + last.UTC().Format(time.RFC3339) + ", so the scan results are from then. See the kuso-server log for the error."
	case !queued.IsZero() && now.Sub(queued) > overdueAfter:
		mark = "queue " + queued.UTC().Format(time.RFC3339)
		msg = "Image scans have been waiting since " + queued.UTC().Format(time.RFC3339) + " and none has started, so the scan results are older than that. See the scan Jobs and the kuso-server log."
	}
	alerted, err := s.DB.GetSetting(ctx, overdueKey)
	if err != nil || alerted == mark {
		return msg != "", err
	}
	if msg != "" {
		if err := s.Notify.EmitDurable(notify.VulnScanOverdue(msg)); err != nil {
			return true, err
		}
	}
	return msg != "", s.DB.SetSetting(ctx, overdueKey, mark, "vulnscan")
}

// sweepDue: no sweep since the latest hourUTC boundary. Anchoring on the
// boundary, not on the gap since the last sweep, keeps the sweep at its
// hour: a late catch-up sweep is followed by one at hourUTC the next day
// instead of drifting by the spacing every cycle.
func sweepDue(now time.Time, hourUTC int, last time.Time) bool {
	now = now.UTC()
	if last.IsZero() {
		return now.Hour() >= hourUTC
	}
	boundary := time.Date(now.Year(), now.Month(), now.Day(), hourUTC, 0, 0, 0, time.UTC)
	if boundary.After(now) {
		boundary = boundary.AddDate(0, 0, -1)
	}
	return last.Before(boundary)
}

func (s *Sweeper) lastSweep(ctx context.Context) (time.Time, error) {
	raw, err := s.DB.GetSetting(ctx, lastSweepKey)
	if err != nil || raw == "" {
		return time.Time{}, err
	}
	t, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return time.Time{}, nil // a garbled marker just means "sweep now"
	}
	return t, nil
}

// Sweep refreshes the inventory and queues a nightly scan for every
// live digest an enabled owner runs and no scan in the last 20h covers.
// Returns how many scans it queued. Also applies retention.
func (s *Sweeper) Sweep(ctx context.Context) (int, error) {
	settings, err := s.DB.GetVulnScanSettings(ctx)
	if err != nil {
		return 0, err
	}
	if settings.Mode == ModeOff {
		return 0, nil
	}
	now := s.now()
	last, err := s.lastSweep(ctx)
	if err != nil {
		return 0, err
	}
	// The first sweep ever (or a retry of one that died before recording
	// itself) baselines. Marked before anything is queued so a scan that
	// fails right away is already covered.
	first := last.IsZero()
	if first {
		if err := s.DB.SetSetting(ctx, baselineKey, baselinePending, "vulnscan"); err != nil {
			return 0, err
		}
	}
	inv, err := Inventory(ctx, s.Cluster)
	if err != nil {
		return 0, err
	}
	if err := s.DB.UpsertVulnImages(ctx, inv, now); err != nil {
		return 0, err
	}
	policies, err := s.DB.ListVulnPolicies(ctx)
	if err != nil {
		return 0, err
	}
	want := map[string]db.VulnImage{}
	var digests []string
	for _, im := range inv {
		if !ownerEnabled(settings, policies, im) {
			continue
		}
		if _, dup := want[im.Digest]; !dup {
			want[im.Digest] = im
			digests = append(digests, im.Digest)
		}
	}
	latest, err := s.DB.LatestSucceededVulnScans(ctx, digests)
	if err != nil {
		return 0, err
	}
	sort.Strings(digests)
	queued := 0
	var maxID int64
	for _, d := range digests {
		if sc, ok := latest[d]; ok && now.Sub(sc.FinishedAt) < ReuseWindow {
			continue
		}
		im := want[d]
		id, created, err := s.DB.EnqueueVulnScan(ctx, db.VulnScanRequest{
			Digest: d, ImageRef: im.ImageRef, Reason: db.VulnReasonNightly, PullSecret: im.PullSecret,
		})
		if err != nil {
			return queued, err
		}
		maxID = max(maxID, id)
		if created {
			queued++
		}
	}
	if first {
		if err := s.DB.SetSetting(ctx, baselineKey, strconv.FormatInt(maxID, 10), "vulnscan"); err != nil {
			return queued, err
		}
	}
	if err := s.DB.SetSetting(ctx, lastSweepKey, now.UTC().Format(time.RFC3339), "vulnscan"); err != nil {
		return queued, err
	}
	if n, err := s.DB.PruneVulnScans(ctx, now, retainPerImage, pruneGoneAfter); err != nil {
		s.log().Warn("vulnscan: prune", "err", err)
	} else if n > 0 {
		s.log().Info("vulnscan: pruned old scans", "deleted", n)
	}
	if imgs, notified, err := s.DB.PruneVulnInventory(ctx, now, pruneGoneAfter); err != nil {
		s.log().Warn("vulnscan: prune inventory", "err", err)
	} else if imgs+notified > 0 {
		s.log().Info("vulnscan: pruned gone inventory", "images", imgs, "notified", notified)
	}
	return queued, nil
}

func ownerEnabled(st db.VulnScanSettings, policies map[string]string, im db.VulnImage) bool {
	switch im.OwnerKind {
	case db.VulnOwnerService:
		return EffectiveMode(st.Mode, policies[im.Project+"/"+im.Service]) != ModeOff
	case db.VulnOwnerAddon:
		return st.Mode != ModeOff && st.ScanAddons
	case db.VulnOwnerPlatform:
		return st.Mode != ModeOff && st.ScanPlatform
	}
	return false
}

// OwnerKey identifies an owner in VulnNotified. db.PruneVulnInventory
// rebuilds it in SQL; keep the two in step.
func OwnerKey(im db.VulnImage) string {
	switch im.OwnerKind {
	case db.VulnOwnerService:
		return "service:" + im.Project + "/" + im.Service
	case db.VulnOwnerAddon:
		return "addon:" + im.Project + "/" + im.Addon
	}
	return "platform:" + im.Namespace + "/" + im.Workload
}

// IgnoreScope returns the VulnIgnore (scope, project, service) an
// owner's ignores are stored under.
func IgnoreScope(im db.VulnImage) (scope, project, name string) {
	switch im.OwnerKind {
	case db.VulnOwnerService:
		return db.VulnOwnerService, im.Project, im.Service
	case db.VulnOwnerAddon:
		return db.VulnOwnerAddon, im.Project, im.Addon
	}
	return db.VulnOwnerPlatform, "", ""
}

func notifyOwner(im db.VulnImage) notify.VulnOwner {
	return notify.VulnOwner{Kind: im.OwnerKind, Project: im.Project, Service: im.Service, Addon: im.Addon,
		Namespace: im.Namespace, Workload: im.Workload}
}

// baseline reads the first-sweep marker: active while the first sweep
// is queueing or its scans run; through is the highest scan id it
// covers (0 while still queueing: every scan is covered).
func (s *Sweeper) baseline(ctx context.Context) (active bool, through int64, err error) {
	raw, err := s.DB.GetSetting(ctx, baselineKey)
	if err != nil {
		return false, 0, err
	}
	switch raw {
	case "", baselineDone:
		return false, 0, nil
	case baselinePending:
		return true, 0, nil
	}
	n, perr := strconv.ParseInt(raw, 10, 64)
	if perr != nil {
		return false, 0, nil // garbled: alert normally rather than go silent forever
	}
	return true, n, nil
}

// AlertNew sends one digest of the fixable critical/high findings that the
// owners of the running images have not been told about, grouped by image. It
// waits until no scan of a running image is queued or running, so a sweep is
// one message. While the first-ever sweep runs nothing alerts; when it's done
// finishBaseline records every finding as notified and sends one summary.
func (s *Sweeper) AlertNew(ctx context.Context, st db.VulnScanSettings) error {
	if st.Mode == ModeOff {
		return nil
	}
	active, through, err := s.baseline(ctx)
	if err != nil {
		return err
	}
	if active {
		if through == 0 {
			return nil // first sweep still queueing (or died doing so)
		}
		n, err := s.DB.CountActiveVulnScansThrough(ctx, through)
		if err != nil || n > 0 {
			return err
		}
		return s.finishBaseline(ctx, st)
	}
	if s.Notify == nil || st.NotifyMinSeverity == "none" {
		return nil
	}
	now := s.now()
	inv, err := s.DB.ListVulnImages(ctx, db.VulnImageFilter{SeenSince: now.Add(-GoneAfter)})
	if err != nil {
		return err
	}
	policies, err := s.DB.ListVulnPolicies(ctx)
	if err != nil {
		return err
	}
	type owner struct {
		img     db.VulnImage
		digests []string
	}
	owners := map[string]*owner{}
	var keys, all []string
	for _, im := range inv {
		if !ownerEnabled(st, policies, im) {
			continue
		}
		k := OwnerKey(im)
		o, ok := owners[k]
		if !ok {
			o = &owner{img: im}
			owners[k] = o
			keys = append(keys, k)
		}
		o.digests = append(o.digests, im.Digest)
		all = append(all, im.Digest)
	}
	latest, err := s.DB.LatestSucceededVulnScans(ctx, all)
	if err != nil {
		return err
	}
	fresh := false
	for d, sc := range latest {
		fresh = fresh || sc.ID != s.alertedScans[d]
	}
	if !fresh {
		return nil
	}
	if n, err := s.DB.CountActiveVulnScans(ctx, all); err != nil || n > 0 {
		return err
	}
	sort.Strings(keys)
	findingsByScan := map[int64][]db.VulnFinding{}
	newIDs := map[string][]string{}
	var news, open []ownerFindings
	for _, k := range keys {
		o := owners[k]
		var findings []db.VulnFinding
		for _, d := range o.digests {
			sc, ok := latest[d]
			if !ok {
				continue
			}
			fs, cached := findingsByScan[sc.ID]
			if !cached {
				if fs, err = s.DB.ListVulnFindings(ctx, sc.ID); err != nil {
					return err
				}
				findingsByScan[sc.ID] = fs
			}
			findings = append(findings, fs...)
		}
		scope, project, name := IgnoreScope(o.img)
		ignores, err := s.DB.ListVulnIgnores(ctx, scope, project, name)
		if err != nil {
			return err
		}
		candidates := AlertCandidates(findings, ignores, st.NotifyMinSeverity, now)
		if len(candidates) > 0 {
			open = append(open, ownerFindings{o.img, alertItems(findings, candidates)})
		}
		ids, err := s.DB.UnnotifiedVulnIDs(ctx, k, candidates)
		if err != nil {
			return err
		}
		if len(ids) > 0 {
			newIDs[k] = ids
			news = append(news, ownerFindings{o.img, alertItems(findings, ids)})
		}
	}
	if err := s.announce(ctx, news, open); err != nil {
		s.log().Warn("vulnscan: emit vulnerabilities_found", "err", err)
		return nil // retried next tick; nothing was recorded
	}
	for k, ids := range newIDs {
		if err := s.DB.MarkVulnsNotified(ctx, k, ids); err != nil {
			return err
		}
	}
	s.setAlerted(latest)
	return nil
}

type ownerFindings struct {
	img   db.VulnImage
	items []notify.VulnItem
}

// announce sends the digest of what is new. open is everything still
// unfixed: when that is empty, or only covered by the one-row-per-owner
// alerts of older servers, the feed gets a row that closes the earlier ones.
func (s *Sweeper) announce(ctx context.Context, news, open []ownerFindings) error {
	if len(news) > 0 {
		e := notify.VulnDigest(groupByImage(news))
		e.Audience = notify.AudienceUnscoped
		if err := s.Notify.EmitDurable(e); err != nil {
			return err
		}
		e.Audience = notify.AudienceFeedOnly
		s.Notify.Emit(e)
		// A channel limited to some projects gets theirs alone.
		byProject := map[string][]ownerFindings{}
		for _, o := range news {
			if o.img.Project != "" {
				byProject[o.img.Project] = append(byProject[o.img.Project], o)
			}
		}
		for _, project := range slices.Sorted(maps.Keys(byProject)) {
			e := notify.VulnDigest(groupByImage(byProject[project]))
			e.Project, e.Audience, e.NoFeed = project, notify.AudienceScoped, true
			s.Notify.Emit(e)
		}
		return nil
	}
	rows, err := s.DB.ListOpenNotificationEvents(ctx, []string{string(notify.EventVulnsFound)})
	if err != nil {
		return err
	}
	legacy := slices.ContainsFunc(rows, func(r db.NotificationEvent) bool { return r.Extra["digest"] == "" })
	switch {
	case len(rows) > 0 && len(open) == 0:
		return s.Notify.EmitDurable(notify.VulnsCleared())
	case legacy:
		e := notify.VulnDigest(groupByImage(open))
		e.Audience = notify.AudienceFeedOnly
		return s.Notify.EmitDurable(e)
	}
	return nil
}

// groupByImage folds owners that run the same image into one group, the
// worst image first.
func groupByImage(owners []ownerFindings) []notify.VulnGroup {
	groups := map[string]*notify.VulnGroup{}
	var keys []string
	for _, o := range owners {
		repo := ImageRepo(o.img.ImageRef)
		key, name := repo, repo[strings.LastIndexByte(repo, '/')+1:]
		if o.img.OwnerKind == db.VulnOwnerService {
			name = o.img.Project + "/" + o.img.Service
			key = name
		}
		g := groups[key]
		if g == nil {
			g = &notify.VulnGroup{Image: name}
			groups[key] = g
			keys = append(keys, key)
		}
		g.Owners = append(g.Owners, notifyOwner(o.img))
		for _, it := range o.items {
			if !slices.ContainsFunc(g.Items, func(have notify.VulnItem) bool { return have.VulnID == it.VulnID }) {
				g.Items = append(g.Items, it)
			}
		}
	}
	out := make([]notify.VulnGroup, 0, len(keys))
	for _, k := range keys {
		sortItems(groups[k].Items)
		out = append(out, *groups[k])
	}
	crit := func(g notify.VulnGroup) (n int) {
		for _, it := range g.Items {
			if it.Severity == "CRITICAL" {
				n++
			}
		}
		return n
	}
	slices.SortStableFunc(out, func(a, b notify.VulnGroup) int {
		return cmp.Or(cmp.Compare(crit(b), crit(a)), cmp.Compare(len(b.Items), len(a.Items)))
	})
	return out
}

func (s *Sweeper) setAlerted(latest map[string]db.VulnScan) {
	s.alertedScans = make(map[string]int64, len(latest))
	for d, sc := range latest {
		s.alertedScans[d] = sc.ID
	}
}

// finishBaseline marks every current alert candidate of every enabled
// owner notified, emits one summary, and ends the baseline.
func (s *Sweeper) finishBaseline(ctx context.Context, st db.VulnScanSettings) error {
	now := s.now()
	inv, err := s.DB.ListVulnImages(ctx, db.VulnImageFilter{SeenSince: now.Add(-GoneAfter)})
	if err != nil {
		return err
	}
	policies, err := s.DB.ListVulnPolicies(ctx)
	if err != nil {
		return err
	}
	byOwner := map[string][]string{}
	imgOf := map[string]db.VulnImage{}
	var all []string
	for _, im := range inv {
		if !ownerEnabled(st, policies, im) {
			continue
		}
		k := OwnerKey(im)
		byOwner[k] = append(byOwner[k], im.Digest)
		imgOf[k] = im
		all = append(all, im.Digest)
	}
	latest, err := s.DB.LatestSucceededVulnScans(ctx, all)
	if err != nil {
		return err
	}
	findingsByScan := map[int64][]db.VulnFinding{}
	for k, digests := range byOwner {
		var findings []db.VulnFinding
		for _, d := range digests {
			sc, ok := latest[d]
			if !ok {
				continue
			}
			fs, cached := findingsByScan[sc.ID]
			if !cached {
				if fs, err = s.DB.ListVulnFindings(ctx, sc.ID); err != nil {
					return err
				}
				findingsByScan[sc.ID] = fs
			}
			findings = append(findings, fs...)
		}
		scope, project, name := IgnoreScope(imgOf[k])
		ignores, err := s.DB.ListVulnIgnores(ctx, scope, project, name)
		if err != nil {
			return err
		}
		// "high" covers everything any notifyMinSeverity would alert on,
		// so lowering the threshold later doesn't replay the backlog.
		if err := s.DB.MarkVulnsNotified(ctx, k, AlertCandidates(findings, ignores, "high", now)); err != nil {
			return err
		}
	}
	withCrit := 0
	for _, sc := range latest {
		if sc.Counts.FixableCritical > 0 {
			withCrit++
		}
	}
	if s.Notify != nil && st.NotifyMinSeverity != "none" && len(latest) > 0 {
		s.Notify.Emit(notify.VulnBaselineComplete(len(latest), withCrit))
	}
	if err := s.DB.SetSetting(ctx, baselineKey, baselineDone, "vulnscan"); err != nil {
		return fmt.Errorf("record baseline done: %w", err)
	}
	s.setAlerted(latest)
	s.log().Info("vulnscan: baseline scan complete", "images", len(latest), "withFixableCritical", withCrit)
	return nil
}

// alertItems lists ids (criticals first) with one finding's details each.
func alertItems(findings []db.VulnFinding, ids []string) []notify.VulnItem {
	want := map[string]bool{}
	for _, id := range ids {
		want[id] = true
	}
	var out []notify.VulnItem
	for _, f := range findings {
		if want[f.VulnID] {
			delete(want, f.VulnID)
			out = append(out, notify.VulnItem{VulnID: f.VulnID, Severity: f.Severity, PkgName: f.PkgName,
				InstalledVersion: f.InstalledVersion, FixedVersion: f.FixedVersion})
		}
	}
	sortItems(out)
	return out
}

func sortItems(items []notify.VulnItem) {
	sort.SliceStable(items, func(i, j int) bool {
		return items[i].Severity == "CRITICAL" && items[j].Severity != "CRITICAL"
	})
}

// OnScanFailed alerts on a failed nightly/manual scan (gate failures are
// reported by the build). Only the first failure in a row alerts, so an
// image that can't be pulled doesn't page every night.
func (s *Sweeper) OnScanFailed(ctx context.Context, scan db.VulnScan, msg string) {
	if s.Notify == nil || scan.Reason == db.VulnReasonGate {
		return
	}
	if scan.Reason == db.VulnReasonNightly {
		if active, through, err := s.baseline(ctx); err == nil && active && (through == 0 || scan.ID <= through) {
			s.log().Info("vulnscan: baseline scan failed (not alerted)", "scan", scan.ID, "image", scan.ImageRef, "err", msg)
			return
		}
	}
	owner := db.VulnImage{OwnerKind: db.VulnOwnerPlatform, Workload: scan.ImageRef}
	if scan.Digest != "" {
		if prev, err := s.DB.PreviousFinishedVulnScan(ctx, scan.Digest, scan.ID); err == nil && prev != nil && prev.Status == db.VulnStatusFailed {
			return
		}
		if inv, err := s.DB.ListVulnImages(ctx, db.VulnImageFilter{Digest: scan.Digest}); err == nil && len(inv) > 0 {
			owner = inv[0]
		}
	}
	s.Notify.Emit(notify.VulnScanFailed(notifyOwner(owner), scan.ImageRef, msg))
}
