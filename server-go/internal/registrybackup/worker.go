package registrybackup

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"time"

	"kuso/server/internal/cronsched"
	"kuso/server/internal/kube"
)

const (
	settingKey = "registry.backup"

	DefaultSchedule      = "30 2 * * *"
	DefaultRetentionDays = 14

	tick = 10 * time.Second
	// stalled: a run whose server is gone stops reporting.
	stalled = 2 * time.Minute
	// lateGrace is how overdue a scheduled run may be before it is a
	// problem.
	lateGrace = 6 * time.Hour
	// retryAfter a failed run.
	retryAfter = time.Hour
)

// State is the one row this feature keeps: its settings, how the last runs
// went and what was asked for.
type State struct {
	Enabled bool `json:"enabled"`
	// Schedule is a five-field cron expression in UTC.
	Schedule string `json:"schedule,omitempty"`
	// RetentionDays 0 keeps every snapshot.
	RetentionDays int       `json:"retentionDays"`
	EnabledAt     time.Time `json:"enabledAt,omitzero"`

	Backup  *Run `json:"backup,omitempty"`
	Restore *Run `json:"restore,omitempty"`
	// LastSuccess is the newest snapshot.
	LastSuccess time.Time `json:"lastSuccess,omitzero"`
	// FailingSince is the first failed backup after the last good one, and
	// LastError the newest one's reason.
	FailingSince time.Time `json:"failingSince,omitzero"`
	LastError    string    `json:"lastError,omitempty"`

	Request *Request `json:"request,omitempty"`
}

// Request is a run someone asked for, taken up by the leader.
type Request struct {
	Kind     string    `json:"kind"` // backup | restore
	Snapshot string    `json:"snapshot,omitempty"`
	Project  string    `json:"project,omitempty"`
	By       string    `json:"by,omitempty"`
	At       time.Time `json:"at"`
}

const (
	KindBackup  = "backup"
	KindRestore = "restore"

	RunRunning   = "running"
	RunSucceeded = "succeeded"
	RunFailed    = "failed"
)

// Run is one backup or restore.
type Run struct {
	State      string    `json:"state"`
	StartedAt  time.Time `json:"startedAt"`
	UpdatedAt  time.Time `json:"updatedAt"`
	FinishedAt time.Time `json:"finishedAt,omitzero"`
	Snapshot   string    `json:"snapshot,omitempty"`
	Error      string    `json:"error,omitempty"`
	// Warning: it succeeded, with something to know.
	Warning string `json:"warning,omitempty"`
	Progress
}

// Active: the run is going, on a server that is still there.
func (r *Run) Active(now time.Time) bool {
	return r != nil && r.State == RunRunning && now.Sub(r.UpdatedAt) < stalled
}

// Settings stores the row (db.DB).
type Settings interface {
	GetSetting(ctx context.Context, key string) (string, error)
	UpdateSettingLocked(ctx context.Context, key, updatedBy string, fn func(old string) (string, error)) error
}

func decodeState(raw string) (State, error) {
	s := State{Schedule: DefaultSchedule, RetentionDays: DefaultRetentionDays}
	if raw == "" {
		return s, nil
	}
	if err := json.Unmarshal([]byte(raw), &s); err != nil {
		return s, fmt.Errorf("decode registry backup state: %w", err)
	}
	return s, nil
}

func ReadState(ctx context.Context, db Settings) (State, error) {
	raw, err := db.GetSetting(ctx, settingKey)
	if err != nil {
		return State{}, fmt.Errorf("read registry backup state: %w", err)
	}
	return decodeState(raw)
}

// UpdateState changes the row under its lock.
func UpdateState(ctx context.Context, db Settings, by string, change func(*State) error) (State, error) {
	var out State
	err := db.UpdateSettingLocked(ctx, settingKey, by, func(raw string) (string, error) {
		s, err := decodeState(raw)
		if err != nil {
			return "", err
		}
		if err := change(&s); err != nil {
			return "", err
		}
		out = s
		b, err := json.Marshal(s)
		return string(b), err
	})
	return out, err
}

// Worker does the runs. Leader-only.
type Worker struct {
	DB        Settings
	Kube      *kube.Client
	Namespace string
	Registry  Registry
	// RegistryHost prefixes the images that are in it.
	RegistryHost string
	Logger       *slog.Logger

	// bucket and now are replaced in tests.
	bucket func(ctx context.Context) (Bucket, error)
	now    func() time.Time
}

func (w *Worker) clock() time.Time {
	if w.now != nil {
		return w.now().UTC()
	}
	return time.Now().UTC()
}

// Vault opens the bucket with the instance's key.
func (w *Worker) Vault(ctx context.Context) (*Vault, error) {
	var b Bucket
	var err error
	if w.bucket != nil {
		b, err = w.bucket(ctx)
	} else {
		b, err = OpenBucket(ctx, w.Kube, w.Namespace)
	}
	if err != nil {
		return nil, err
	}
	key, err := Key(ctx, w.Kube.Clientset, w.Namespace)
	if err != nil {
		return nil, err
	}
	if key == "" {
		return nil, ErrNoKey
	}
	return NewVault(b, key), nil
}

func (w *Worker) Run(ctx context.Context) {
	t := time.NewTicker(tick)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if err := w.step(ctx); err != nil && ctx.Err() == nil {
			w.Logger.Warn("registry backup", "err", err)
		}
	}
}

// Due is when the next scheduled run should start, zero when there is none.
func (s *State) Due() time.Time {
	if !s.Enabled {
		return time.Time{}
	}
	sched, err := cronsched.Parse(s.Schedule)
	if err != nil {
		return time.Time{}
	}
	from := s.EnabledAt
	if s.Backup != nil && s.Backup.StartedAt.After(from) {
		from = s.Backup.StartedAt
	}
	return sched.Next(from.UTC())
}

// next picks what to do now, a request before the schedule.
func (s *State) next(now time.Time) *Request {
	if s.Backup.Active(now) || s.Restore.Active(now) {
		return nil
	}
	if s.Request != nil {
		return s.Request
	}
	if s.Backup != nil && s.Backup.State == RunRunning {
		return &Request{Kind: KindBackup} // its server went away
	}
	if due := s.Due(); !due.IsZero() && !now.Before(due) {
		return &Request{Kind: KindBackup}
	}
	if s.Enabled && !s.FailingSince.IsZero() && s.Backup != nil && now.Sub(s.Backup.FinishedAt) >= retryAfter {
		return &Request{Kind: KindBackup}
	}
	return nil
}

func (w *Worker) step(ctx context.Context) error {
	s, err := ReadState(ctx, w.DB)
	if err != nil {
		return err
	}
	req := s.next(w.clock())
	if req == nil {
		return nil
	}
	run := Run{State: RunRunning, StartedAt: w.clock(), UpdatedAt: w.clock()}
	save := func(ctx context.Context, done bool) error {
		_, err := UpdateState(ctx, w.DB, "registry-backup", func(s *State) error {
			r := run
			if req.Kind == KindRestore {
				s.Restore = &r
			} else {
				s.Backup = &r
			}
			if !done {
				return nil
			}
			// A request made meanwhile stays.
			if s.Request != nil && s.Request.At.Equal(req.At) {
				s.Request = nil
			}
			switch {
			case req.Kind == KindRestore:
			case r.State == RunSucceeded:
				s.LastSuccess, s.FailingSince, s.LastError = r.StartedAt, time.Time{}, ""
			default:
				s.LastError = r.Error
				if s.FailingSince.IsZero() {
					s.FailingSince = r.FinishedAt
				}
			}
			return nil
		})
		return err
	}
	if err := save(ctx, false); err != nil {
		return err
	}
	// A beat, so a long layer doesn't read as a server that is gone.
	rctx, cancel := context.WithTimeout(ctx, maxRun)
	defer cancel()
	progress := make(chan Progress, 1)
	result := make(chan error, 1)
	go func() {
		result <- w.do(rctx, *req, &run, func(p Progress) {
			select {
			case <-progress:
			default:
			}
			progress <- p
		})
	}()
	beat := time.NewTicker(stalled / 4)
	defer beat.Stop()
	live := run
	for {
		select {
		case p := <-progress:
			live.Progress = p
		case <-beat.C:
			live.UpdatedAt = w.clock()
			snapshot := live
			if _, err := UpdateState(ctx, w.DB, "registry-backup", func(s *State) error {
				if req.Kind == KindRestore {
					s.Restore = &snapshot
				} else {
					s.Backup = &snapshot
				}
				return nil
			}); err != nil {
				w.Logger.Warn("registry backup: save progress", "err", err)
			}
		case err := <-result:
			run.FinishedAt, run.UpdatedAt, run.State = w.clock(), w.clock(), RunSucceeded
			if err != nil {
				run.State, run.Error = RunFailed, err.Error()
			}
			if ctx.Err() != nil {
				// The next leader starts it again; what is uploaded stays.
				return ctx.Err()
			}
			w.Logger.Info("registry backup: run finished", "kind", req.Kind, "state", run.State, "images", run.Images, "uploaded", run.Uploaded,
				"bytes", run.UploadedBytes, "reused", run.Reused, "snapshot", run.Snapshot, "err", err)
			return save(ctx, true)
		}
	}
}

func (w *Worker) do(ctx context.Context, req Request, run *Run, report func(Progress)) error {
	v, err := w.Vault(ctx)
	if err != nil {
		return err
	}
	if req.Kind == KindRestore {
		plan, snap, err := v.Plan(ctx, w.Registry, req.Snapshot, req.Project)
		if err != nil {
			return err
		}
		run.Snapshot = snap.Name
		run.Progress, err = v.Restore(ctx, w.Registry, snap, plan.Push, report)
		return err
	}
	images, err := Running(ctx, w.Kube, w.RegistryHost)
	if err != nil {
		return err
	}
	snap, p, err := v.Backup(ctx, w.Registry, images, run.StartedAt, report)
	run.Progress = p
	if err != nil {
		return err
	}
	run.Snapshot = snap.Name
	if n := len(snap.Carried); n > 0 {
		run.Warning = fmt.Sprintf("%d images that run are gone from the registry and only in the backup: %s. Bring them back with kuso registry backup restore", n, joinSome(snap.Carried, 5))
	}
	if n := len(snap.Missing); n > 0 {
		run.Warning = sentences(run.Warning, fmt.Sprintf("%d images that run are neither in the registry nor in a backup: %s. Rebuild them with kuso registry rebuild --all --only-missing", n, joinSome(snap.Missing, 5)))
	}
	// The backup stands even when tidying up doesn't work.
	s, err := ReadState(ctx, w.DB)
	if err != nil {
		return err
	}
	var cutoff time.Time
	if s.RetentionDays > 0 {
		cutoff = w.clock().AddDate(0, 0, -s.RetentionDays)
	}
	if _, _, err := v.Prune(ctx, w.clock(), cutoff); err != nil {
		run.Warning = sentences(run.Warning, "Old backups were not cleaned up: "+err.Error())
	}
	run.Warning = sentences(run.Warning, v.leftBehind(ctx))
	if n := len(snap.Failed); n > 0 {
		return fmt.Errorf("%d of %d images could not be backed up: %s. The others were", n, len(images), joinSome(snap.Failed, 3))
	}
	return nil
}

func sentences(a, b string) string {
	if a == "" {
		return b
	}
	return a + ". " + b
}

func joinSome(list []string, n int) string {
	out := ""
	for i, s := range list {
		if i == n {
			return out + fmt.Sprintf(" and %d more", len(list)-n)
		}
		if i > 0 {
			out += ", "
		}
		out += s
	}
	return out
}

// Health is the verdict backup health shows.
type Health struct {
	Enabled       bool   `json:"enabled"`
	Healthy       bool   `json:"healthy"`
	Schedule      string `json:"schedule,omitempty"`
	LastSuccessAt string `json:"lastSuccessAt,omitempty"`
	Detail        string `json:"detail"`
}

// Judge derives it. Not being enabled is a choice, not a fault.
func (s *State) Judge(now time.Time) Health {
	h := Health{Enabled: s.Enabled, Healthy: true, Schedule: s.Schedule}
	if !s.LastSuccess.IsZero() {
		h.LastSuccessAt = s.LastSuccess.UTC().Format(time.RFC3339)
	}
	if !s.Enabled {
		h.Schedule = ""
		h.Detail = "Not enabled. A lost registry volume means rebuilding every image: kuso registry backup enable"
		return h
	}
	last := s.LastSuccess
	if last.Before(s.EnabledAt) {
		last = s.EnabledAt
	}
	sched, err := cronsched.Parse(s.Schedule)
	switch {
	case err != nil:
		h.Healthy, h.Detail = false, "The schedule can't be read: "+err.Error()
	case !s.FailingSince.IsZero():
		h.Healthy, h.Detail = false, "The last run failed: "+s.LastError
	case s.Backup.Active(now):
		h.Detail = fmt.Sprintf("Running: %d of %d images", s.Backup.Images, s.Backup.ImagesTotal)
	case now.After(sched.Next(last.UTC()).Add(lateGrace)):
		h.Healthy, h.Detail = false, "No run has succeeded since "+last.UTC().Format(time.RFC3339)
	case s.LastSuccess.IsZero() || s.Backup == nil:
		h.Detail = "The first run is due " + s.Due().Format(time.RFC3339)
	default:
		h.Detail = fmt.Sprintf("%d images backed up", s.Backup.Images)
		if s.Backup.Warning != "" {
			h.Detail += ". " + s.Backup.Warning
		}
	}
	return h
}
