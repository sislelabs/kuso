package verdict

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"time"

	"kuso/server/internal/audit"
	"kuso/server/internal/db"
	"kuso/server/internal/kube"
	"kuso/server/internal/notify"
	"kuso/server/internal/serverstate"
)

// Interval is how often the watcher looks for finished rollouts and ended
// windows. A verdict lands at most this late.
const Interval = 15 * time.Second

const (
	// baselineLookback is the traffic before a deploy it is compared with.
	baselineLookback = time.Hour
	// errorLookback is how far back an error must not have been seen to
	// count as new.
	errorLookback = 7 * 24 * time.Hour
	// sampleLimit bounds the requests one window reads.
	sampleLimit = 50000
	retention   = 90 * 24 * time.Hour
	tickBudget  = 12 * time.Second
	// staleRollout: a first-seen rollout older than its window plus this
	// is a baseline, not a deploy to judge.
	staleRollout = 5 * time.Minute
)

// Guard outcomes stored on a verdict. Wire strings: add, never rename.
const (
	GuardReverted     = "reverted"
	GuardRevertFailed = "revert_failed"
	GuardHeld         = "held"
	// GuardIsRevert marks a rollout that is the guard's own revert, which
	// the guard never reverts again.
	GuardIsRevert = "is_revert"
)

// Disabled reports the KUSO_DEPLOY_CHECK_DISABLED kill switch. main.go
// gates the heartbeat registration and the loop on it together.
func Disabled() bool { return os.Getenv("KUSO_DEPLOY_CHECK_DISABLED") == "true" }

// Env is one environment as the watcher sees it.
type Env struct {
	Namespace  string
	Name       string
	Project    string
	Service    string // short name
	ServiceFQN string
	Group      string
	Preview    bool
	PRNumber   int
	HeadRef    string
	// Host is the public host, "" for none.
	Host       string
	Worker     bool
	Build      string
	Image      string
	PromotedAt time.Time
	// ServingSince is when the Deployment's current ReplicaSet became
	// available; zero while a rollout is in flight.
	ServingSince time.Time
	Desired      int32
	ReleaseHook  bool
	Verify       *kube.KusoServiceVerify
}

func (e Env) key() string { return e.Namespace + "/" + e.Name }

// Cluster is what the watcher reads from kube.
type Cluster interface {
	Envs(ctx context.Context) ([]Env, error)
	// PodHealth counts the env's containers that restarted after since and
	// the pods that started before since and aren't ready now.
	PodHealth(ctx context.Context, namespace, env string, since time.Time) (restarts, notReady int, ok bool)
}

// Store is the persistence the watcher needs (*db.DB).
type Store interface {
	LatestDeployVerdicts(ctx context.Context) (map[string]db.DeployVerdict, error)
	InsertDeployVerdict(ctx context.Context, v *db.DeployVerdict) (bool, error)
	DecideDeployVerdict(ctx context.Context, v db.DeployVerdict) (bool, error)
	SetDeployVerdictGuard(ctx context.Context, id int64, guard, detail string) error
	PruneDeployVerdicts(ctx context.Context, before time.Time) (int64, error)
	NewErrorFingerprints(ctx context.Context, project, serviceFQN, env string, from, to time.Time, lookback time.Duration, limit int) ([]db.NewErrorGroup, error)
}

// Requests reads the request log (*db.LogDB).
type Requests interface {
	RequestSamples(ctx context.Context, project, serviceFQN, env string, from, to time.Time, limit int) ([]db.RequestSample, error)
}

// Actions changes what serves. Implemented in cmd/kuso-server over the
// projects and builds services.
type Actions interface {
	// Revert takes the env back to the version that served before v and
	// says what changed.
	Revert(ctx context.Context, v db.DeployVerdict) (string, error)
	// MarkCheckFailed records on the build that its checks failed, so it
	// reads as release-failed: the version before keeps serving.
	MarkCheckFailed(ctx context.Context, namespace, build, msg string) error
}

// Reporter tells the git host about a verdict (PR comment, commit status).
type Reporter interface {
	Report(ctx context.Context, env Env, v db.DeployVerdict)
}

// BumpPR is a merged dependency bump pull request.
type BumpPR struct {
	Owner, Repo    string
	InstallationID int64
	Number         int
	Title, URL     string
	HeadRef        string
	// NodeID is the GraphQL id a revert is opened against.
	NodeID string
}

// Bumps knows which production deploys are the merge of a dependency bump
// PR. Implemented in cmd/kuso-server over GitHub.
type Bumps interface {
	// Origin reports the merged bump PR the build behind v came from.
	Origin(ctx context.Context, e Env, v db.DeployVerdict) (BumpPR, bool, error)
	// Regressed is told once the guard has acted on a regressed deploy
	// of pr; v carries the guard's outcome.
	Regressed(ctx context.Context, e Env, v db.DeployVerdict, pr BumpPR)
}

// Emitter is notify.Dispatcher.
type Emitter interface{ Emit(notify.Event) }

// Auditor is audit.Service.
type Auditor interface {
	Log(ctx context.Context, e audit.Entry)
}

// Watcher runs the deploy check. Its state is all in Postgres, so a new
// leader picks up the open windows.
type Watcher struct {
	Cluster  Cluster
	DB       Store
	Requests Requests
	Actions  Actions
	Reporter Reporter
	Notify   Emitter
	Audit    Auditor
	Logger   *slog.Logger
	// SampleEvery is the request log's success sampling (reqlog.Config).
	SampleEvery int
	// RequestLog reports whether requests are being collected at all.
	RequestLog func(ctx context.Context) bool
	// Bumps is nil without a GitHub App: no deploy counts as a bump.
	Bumps Bumps

	Checker Checker
	Now     func() time.Time

	lastPrune time.Time
}

func (w *Watcher) defaults() {
	if w.Logger == nil {
		w.Logger = slog.Default()
	}
	if w.Now == nil {
		w.Now = time.Now
	}
	if w.RequestLog == nil {
		w.RequestLog = func(context.Context) bool { return true }
	}
}

func (w *Watcher) Run(ctx context.Context) {
	w.defaults()
	w.Logger.Info("deploy checks started", "interval", Interval.String())
	t := time.NewTicker(Interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			w.Tick(ctx)
			serverstate.LoopHeartbeat(serverstate.LoopDeployCheck)
		}
	}
}

// Tick records rollouts that finished since the last tick and decides
// the windows that ended.
func (w *Watcher) Tick(ctx context.Context) {
	w.defaults()
	ctx, cancel := context.WithTimeout(ctx, tickBudget)
	defer cancel()
	envs, err := w.Cluster.Envs(ctx)
	if err != nil {
		w.Logger.Warn("deploy check: list environments", "err", err)
		return
	}
	latest, err := w.DB.LatestDeployVerdicts(ctx)
	if err != nil {
		w.Logger.Warn("deploy check: read verdicts", "err", err)
		return
	}
	now := w.Now()
	for _, e := range envs {
		if ctx.Err() != nil {
			return
		}
		if e.ServingSince.IsZero() || e.Image == "" {
			continue
		}
		since := e.ServingSince.UTC().Truncate(time.Microsecond)
		prev, seen := latest[e.key()]
		switch {
		case seen && prev.ServingSince.Equal(since):
			if prev.State == StateWatching && !now.Before(prev.WindowEndsAt) {
				w.decide(ctx, e, prev, nil)
			}
			continue
		case seen && prev.ServingSince.After(since):
			continue // a stale read of the Deployment
		}
		if e.Desired > 0 {
			w.start(ctx, e, prev, seen, now)
		}
	}
	if now.Sub(w.lastPrune) > time.Hour {
		w.lastPrune = now
		if _, err := w.DB.PruneDeployVerdicts(ctx, now.Add(-retention)); err != nil {
			w.Logger.Warn("deploy check: prune", "err", err)
		}
	}
}

// start records a rollout that just finished and runs the checks against
// it; a failed check decides it at once.
func (w *Watcher) start(ctx context.Context, e Env, prev db.DeployVerdict, seen bool, now time.Time) {
	since := e.ServingSince.UTC().Truncate(time.Microsecond)
	bump := e.Preview && kube.IsBumpBranch(e.HeadRef)
	deployed := since
	if !e.PromotedAt.IsZero() && e.PromotedAt.Before(since) && since.Sub(e.PromotedAt) < baselineLookback {
		deployed = e.PromotedAt.UTC().Truncate(time.Microsecond)
	}
	v := db.DeployVerdict{
		Namespace: e.Namespace, EnvName: e.Name, Project: e.Project, Service: e.Service, Env: e.Group,
		Build: e.Build, Image: e.Image, DeployedAt: deployed, ServingSince: since,
		WindowEndsAt: since.Add(e.Verify.WatchWindow()), State: StateWatching,
	}
	if seen {
		v.PreviousBuild, v.PreviousImage = prev.Build, prev.Image
		if prev.Guard == GuardReverted && e.Image == prev.PreviousImage {
			v.Guard, v.GuardDetail = GuardIsRevert, "the guard went back to this version after "+label(prev.Build, prev.Image)+" regressed"
		}
	} else if now.Sub(since) > e.Verify.WatchWindow()+staleRollout {
		// A rollout that finished long before kuso first saw the env (the
		// upgrade that brought deploy checks): recorded, not judged.
		v.State = StateBaseline
		if bump {
			v.Summary = MissedRolloutSummary
		}
	}
	if v.State == StateWatching {
		v.Signals = w.watchingSignals(ctx, e, v)
	}
	inserted, err := w.DB.InsertDeployVerdict(ctx, &v)
	if err != nil {
		w.Logger.Warn("deploy check: record rollout", "env", e.key(), "err", err)
		return
	}
	if !inserted {
		return
	}
	if v.State == StateBaseline && bump && w.Reporter != nil {
		// Its pending deploy check gates automerge: fail it, don't leave it.
		w.Reporter.Report(ctx, e, v)
	}
	if v.State != StateWatching {
		return
	}
	w.Logger.Info("deploy check: watching", "env", e.key(), "build", e.Build, "until", v.WindowEndsAt)
	if checks := w.runChecks(ctx, e); len(checks) > 0 && !allOK(checks) {
		w.decide(ctx, e, v, checks)
		return
	}
	// Only after the checks pass: the reporter posts asynchronously, so a
	// watching report sent next to an immediate verdict could land last.
	// Only bump previews get it, so normal PRs and deploys don't change.
	if w.Reporter != nil && bump {
		w.Reporter.Report(ctx, e, v)
	}
}

// watchingSignals is the signals of a check that just started: whether it
// can expect enough traffic to judge by. nil when that can't be read.
func (w *Watcher) watchingSignals(ctx context.Context, e Env, v db.DeployVerdict) json.RawMessage {
	hasChecks := e.Verify != nil && len(e.Verify.Checks) > 0 && !e.Worker
	requestLog := w.Requests != nil && w.RequestLog(ctx)
	var base Traffic
	if requestLog && !hasChecks {
		rows, err := w.Requests.RequestSamples(ctx, e.Project, e.ServiceFQN, e.Group, v.DeployedAt.Add(-baselineLookback), v.DeployedAt, sampleLimit)
		if err != nil {
			return nil
		}
		base = Estimate(rows, w.SampleEvery)
	}
	if !expectLowTraffic(requestLog, base, v.WindowEndsAt.Sub(v.ServingSince), hasChecks) {
		return nil
	}
	out, _ := json.Marshal(Signals{RequestLog: requestLog, Baseline: base, ExpectLowTraffic: true})
	return out
}

func (w *Watcher) runChecks(ctx context.Context, e Env) []CheckResult {
	if e.Verify == nil || len(e.Verify.Checks) == 0 || e.Worker || e.Desired == 0 {
		return nil
	}
	return w.Checker.Run(ctx, e.Namespace, e.Name, e.Verify.Checks)
}

func allOK(checks []CheckResult) bool {
	for _, c := range checks {
		if !c.OK {
			return false
		}
	}
	return true
}

// decide gives v its verdict. checks are the results that decided it
// early; nil runs them again now.
func (w *Watcher) decide(ctx context.Context, e Env, v db.DeployVerdict, checks []CheckResult) {
	now := w.Now()
	end := v.WindowEndsAt
	if checks != nil || now.Before(end) {
		end = now
	}
	if checks == nil {
		checks = w.runChecks(ctx, e)
	}
	sig, err := w.signals(ctx, e, v, end)
	if err != nil {
		// Decided next tick instead; a verdict without its signals would
		// read as healthy.
		w.Logger.Warn("deploy check: read signals", "env", e.key(), "err", err)
		return
	}
	state, summary, evidence := Decide(sig, checks)
	v.State, v.Summary, v.DecidedAt = state, summary, now
	v.Evidence, _ = json.Marshal(evidence)
	v.Signals, _ = json.Marshal(sig)
	if checks == nil {
		checks = []CheckResult{}
	}
	v.Checks, _ = json.Marshal(checks)
	ok, err := w.DB.DecideDeployVerdict(ctx, v)
	if err != nil {
		w.Logger.Warn("deploy check: save verdict", "env", e.key(), "err", err)
		return
	}
	if !ok {
		return // another replica decided it
	}
	w.Logger.Info("deploy check: verdict", "env", e.key(), "build", v.Build, "state", state, "summary", summary)
	if state == StateRegressed {
		pr, bump := w.bumpOrigin(ctx, e, v)
		v.Guard, v.GuardDetail = w.guard(ctx, e, v, evidence, bump)
		if bump {
			w.Bumps.Regressed(ctx, e, v, pr)
		}
	}
	if !e.Preview {
		w.notify(e, v)
	}
	if w.Reporter != nil {
		w.Reporter.Report(ctx, e, v)
	}
}

func (w *Watcher) signals(ctx context.Context, e Env, v db.DeployVerdict, end time.Time) (Signals, error) {
	s := Signals{Window: end.Sub(v.ServingSince), RequestLog: w.RequestLog(ctx)}
	newErrs, err := w.DB.NewErrorFingerprints(ctx, e.Project, e.ServiceFQN, e.Group, v.DeployedAt, end, errorLookback, 10)
	if err != nil {
		return s, err
	}
	s.NewErrors = newErrs
	if w.Requests != nil {
		cur, err := w.Requests.RequestSamples(ctx, e.Project, e.ServiceFQN, e.Group, v.ServingSince, end, sampleLimit)
		if err != nil {
			return s, err
		}
		base, err := w.Requests.RequestSamples(ctx, e.Project, e.ServiceFQN, e.Group, v.DeployedAt.Add(-baselineLookback), v.DeployedAt, sampleLimit)
		if err != nil {
			return s, err
		}
		s.Current, s.Baseline = Estimate(cur, w.SampleEvery), Estimate(base, w.SampleEvery)
	} else {
		s.RequestLog = false
	}
	if restarts, notReady, ok := w.Cluster.PodHealth(ctx, e.Namespace, e.Name, v.ServingSince); ok {
		s.Restarts, s.NotReady = restarts, notReady
	}
	return s, nil
}

// bumpLookupBudget bounds the GitHub lookup inside the tick.
const bumpLookupBudget = 5 * time.Second

// bumpOrigin reports whether a production deploy is the merge of a bump
// PR. A failed lookup counts as not a bump: the service's own guard
// setting decides, and the verdict stands either way.
func (w *Watcher) bumpOrigin(ctx context.Context, e Env, v db.DeployVerdict) (BumpPR, bool) {
	if w.Bumps == nil || e.Preview || e.Group != "production" || v.Build == "" {
		return BumpPR{}, false
	}
	ctx, cancel := context.WithTimeout(ctx, bumpLookupBudget)
	defer cancel()
	pr, ok, err := w.Bumps.Origin(ctx, e, v)
	if err != nil {
		w.Logger.Warn("deploy check: bump lookup", "env", e.key(), "build", v.Build, "err", err)
		return BumpPR{}, false
	}
	return pr, ok
}

// guard acts on a regressed verdict and says what it did. A failed check
// always goes back (it gates the release); anything else only with the
// guard on, which a merged dependency bump turns on by itself.
func (w *Watcher) guard(ctx context.Context, e Env, v db.DeployVerdict, evidence []Evidence, bump bool) (string, string) {
	checkFailed := false
	for _, ev := range evidence {
		checkFailed = checkFailed || ev.Kind == KindCheckFailed
	}
	guardOn := (e.Verify != nil && e.Verify.Guard) || bump
	if !checkFailed && !guardOn {
		return v.Guard, v.GuardDetail
	}
	if hold := holdReason(e, v); hold != "" {
		detail := hold + "; go back by hand: " + RollbackCommand(e.Project, e.Service, e.Group, v.Image != v.PreviousImage)
		w.setGuard(ctx, v, GuardHeld, detail)
		return GuardHeld, detail
	}
	what, err := w.Actions.Revert(ctx, v)
	if err != nil {
		detail := "going back failed: " + err.Error() + "; go back by hand: " + RollbackCommand(e.Project, e.Service, e.Group, v.Image != v.PreviousImage)
		w.Logger.Warn("deploy check: guard revert failed", "env", e.key(), "err", err)
		w.setGuard(ctx, v, GuardRevertFailed, detail)
		return GuardRevertFailed, detail
	}
	detail := "went back to " + label(v.PreviousBuild, v.PreviousImage)
	if what != "" {
		detail += " (" + what + ")"
	}
	w.setGuard(ctx, v, GuardReverted, detail)
	if w.Audit != nil {
		w.Audit.Log(ctx, audit.Entry{
			Severity: "warn", Action: "environment.guard_revert", Pipeline: e.Project, App: e.Service, Phase: e.Group,
			Resource: "kusoenvironment", Message: fmt.Sprintf("deploy check regressed (%s); %s", v.Summary, detail),
		})
	}
	if checkFailed && v.Build != "" && v.Build != v.PreviousBuild {
		if err := w.Actions.MarkCheckFailed(ctx, e.Namespace, v.Build, "deploy check failed: "+v.Summary); err != nil {
			w.Logger.Warn("deploy check: mark build", "build", v.Build, "err", err)
		}
	}
	return GuardReverted, detail
}

func (w *Watcher) setGuard(ctx context.Context, v db.DeployVerdict, guard, detail string) {
	if err := w.DB.SetDeployVerdictGuard(ctx, v.ID, guard, detail); err != nil {
		w.Logger.Warn("deploy check: save guard outcome", "id", v.ID, "err", err)
	}
}

// holdReason says why the guard must not go back, "" when it may.
func holdReason(e Env, v db.DeployVerdict) string {
	switch {
	case e.Preview:
		return "a preview runs what its pull request has"
	case v.Guard == GuardIsRevert:
		return v.GuardDetail + ", so it isn't reverted again"
	case v.PreviousImage == "":
		return "kuso doesn't know what served before"
	case v.Image != v.PreviousImage && e.ReleaseHook:
		return "the release hook ran on the new image and may have changed the database"
	}
	return ""
}

// RollbackCommand is the command that goes back by hand: a build rollback
// when the image changed, else an undo of the config change.
func RollbackCommand(project, service, group string, imageChanged bool) string {
	env := ""
	if group != "" && group != "production" {
		env = " --env " + group
	}
	if imageChanged {
		return fmt.Sprintf("kuso build rollback %s %s --previous%s", project, service, env)
	}
	return fmt.Sprintf("kuso revision undo %s %s%s", project, service, env)
}

func label(build, image string) string {
	if build != "" {
		return "build " + build
	}
	if image != "" {
		return image
	}
	return "the previous version"
}
