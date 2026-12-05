// Package rehearsal runs a service's release hook (its migrations) against
// a throwaway copy of production's Postgres before the real deploy, and
// records how it went: exit code, duration, output, and the table locks and
// long transactions it caused. A service opts in with release.rehearse; its
// production deploys then wait for a passing rehearsal of the exact image
// (releaserun.Rehearsals). Production's data is only ever read: the copy is
// made from a point-in-time restore when the database archives its WAL,
// otherwise from a pg_dump, and the hook's pod mounts the copy's
// credentials instead of production's, with no internet egress.
//
// A rehearsal is a row in "ReleaseRehearsal" moved forward by Tick on the
// leader, one idempotent step at a time, so a restart or a new leader picks
// it up where it stopped.
package rehearsal

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/addons"
	"kuso/server/internal/backup"
	"kuso/server/internal/db"
	"kuso/server/internal/kube"
	"kuso/server/internal/pitr"
	"kuso/server/internal/previewdb"
	"kuso/server/internal/releaserun"
)

// Store is the rehearsal table (db.DB).
type Store interface {
	StartRehearsal(ctx context.Context, in db.Rehearsal) (db.Rehearsal, bool, error)
	LatestRehearsal(ctx context.Context, env, image string) (db.Rehearsal, error)
	GetRehearsal(ctx context.Context, project, service string, id int64) (db.Rehearsal, error)
	ListRehearsals(ctx context.Context, project, service string, limit int) ([]db.Rehearsal, error)
	UnfinishedRehearsals(ctx context.Context) ([]db.Rehearsal, error)
	SaveRehearsal(ctx context.Context, r db.Rehearsal) error
	SupersedeFailedRehearsals(ctx context.Context, project, service, image string) error
}

// Steps of a running rehearsal.
const (
	stepCopying   = "copying"
	stepRunning   = "running the hook"
	stepCleanup   = "removing the copy"
	methodPITR    = "point-in-time"
	methodDump    = "dump"
	copyBudget    = 2 * time.Hour
	pitrMaxLag    = 6 * time.Hour
	awaitInterval = 2 * time.Second
	// Interval is how often Run moves rehearsals forward.
	Interval = 5 * time.Second
)

// Service runs rehearsals.
type Service struct {
	Store  Store
	Kube   *kube.Client
	Addons *addons.Service
	Runner *releaserun.Runner
	// HomeNS holds the instance's backup settings.
	HomeNS string
	Logger *slog.Logger
	// Now and AwaitEvery are for tests.
	Now        func() time.Time
	AwaitEvery time.Duration
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Service) log() *slog.Logger {
	if s.Logger != nil {
		return s.Logger
	}
	return slog.Default()
}

// serviceShort is env's service without the project prefix.
func serviceShort(env *kube.KusoEnvironment) string {
	return strings.TrimPrefix(env.Spec.Service, env.Spec.Project+"-")
}

// Start queues a rehearsal of image for env, or returns the one already
// running for it.
func (s *Service) Start(ctx context.Context, env *kube.KusoEnvironment, image *kube.KusoImage, build, requestedBy string) (db.Rehearsal, error) {
	if image == nil || image.Repository == "" {
		return db.Rehearsal{}, fmt.Errorf("%w: no image to rehearse", errRefused)
	}
	if env.Spec.Release == nil || len(env.Spec.Release.Command) == 0 {
		return db.Rehearsal{}, fmt.Errorf("%w: %s has no release hook to rehearse; set one with: kuso service set %s %s --release-cmd '...'",
			errRefused, serviceShort(env), env.Spec.Project, serviceShort(env))
	}
	spec, err := json.Marshal(image)
	if err != nil {
		return db.Rehearsal{}, err
	}
	ns := env.Namespace
	r, _, err := s.Store.StartRehearsal(ctx, db.Rehearsal{
		Project: env.Spec.Project, Service: serviceShort(env), Env: env.Name, Namespace: ns,
		Image: image.Ref(), ImageSpec: spec, Build: build, RequestedBy: requestedBy,
	})
	return r, err
}

// IsRefused reports whether err is a rehearsal that can't be run, with a
// message for the user.
func IsRefused(err error) bool { return errors.Is(err, errRefused) }

// Await is releaserun.Rehearsals: the newest rehearsal of image decides,
// and one is started when there is none.
func (s *Service) Await(ctx context.Context, env *kube.KusoEnvironment, image *kube.KusoImage) (releaserun.RehearsalVerdict, error) {
	r, err := s.Store.LatestRehearsal(ctx, env.Name, image.Ref())
	if errors.Is(err, db.ErrRehearsalNotFound) {
		r, err = s.Start(ctx, env, image, "", "deploy")
	}
	if err != nil {
		if IsRefused(err) {
			return releaserun.RehearsalVerdict{Message: err.Error()}, nil
		}
		return releaserun.RehearsalVerdict{}, fmt.Errorf("rehearsal: %w", err)
	}
	every := s.AwaitEvery
	if every <= 0 {
		every = awaitInterval
	}
	for r.Live() {
		select {
		case <-ctx.Done():
			return releaserun.RehearsalVerdict{}, ctx.Err()
		case <-time.After(every):
		}
		if r, err = s.Store.GetRehearsal(ctx, r.Project, r.Service, r.ID); err != nil {
			return releaserun.RehearsalVerdict{}, fmt.Errorf("rehearsal: %w", err)
		}
	}
	return Verdict(r), nil
}

// Verdict is how a finished rehearsal gates the deploy.
func Verdict(r db.Rehearsal) releaserun.RehearsalVerdict {
	if r.Status == db.RehearsalPassed {
		return releaserun.RehearsalVerdict{Passed: true}
	}
	v := releaserun.RehearsalVerdict{
		Message:  fmt.Sprintf("the rehearsal on a copy of production's database %s: %s (details: kuso release get %s %s %d)", verb(r), r.Message, r.Project, r.Service, r.ID),
		Output:   lastLines(r.Result.Output, 10),
		Evidence: Report(r),
	}
	if r.Result.ExitCode != nil {
		v.ExitCode = *r.Result.ExitCode
	}
	return v
}

func verb(r db.Rehearsal) string {
	if r.Status == db.RehearsalError {
		return "could not run"
	}
	return "failed"
}

// Report is a rehearsal's evidence as plain text.
func Report(r db.Rehearsal) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Rehearsal %d of %s: %s", r.ID, r.Image, r.Status)
	if r.Message != "" {
		fmt.Fprintf(&b, " (%s)", r.Message)
	}
	b.WriteString("\n")
	for _, c := range r.Result.Copies {
		fmt.Fprintf(&b, "Copy of %s: %s", c.Source, c.Copy)
		if c.Method != "" {
			fmt.Fprintf(&b, ", by %s", c.Method)
		}
		if c.DataAsOf != nil {
			fmt.Fprintf(&b, ", data as of %s", c.DataAsOf.UTC().Format(time.RFC3339))
		}
		b.WriteString("\n")
	}
	if len(r.Result.NotMounted) > 0 {
		fmt.Fprintf(&b, "Ran without: %s\n", strings.Join(r.Result.NotMounted, ", "))
	}
	if r.Result.ExitCode != nil {
		fmt.Fprintf(&b, "Exit code %d after %s\n", *r.Result.ExitCode, (time.Duration(r.Result.DurationMs) * time.Millisecond).Round(time.Second))
	}
	if r.Result.Samples > 0 {
		fmt.Fprintf(&b, "Longest transaction: %ds\n", r.Result.LongestTransactionSeconds)
		for _, l := range r.Result.Locks {
			fmt.Fprintf(&b, "Held %s on %s for about %ds\n", l.Mode, l.Table, l.HeldSeconds)
		}
		if len(r.Result.Locks) == 0 {
			b.WriteString("No write-blocking table locks seen\n")
		}
	}
	if r.Result.Output != "" {
		b.WriteString("Output:\n")
		b.WriteString(r.Result.Output)
		b.WriteString("\n")
	}
	return b.String()
}

func lastLines(s string, n int) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

// Run moves rehearsals forward until ctx is done. Leader-only.
func (s *Service) Run(ctx context.Context) {
	t := time.NewTicker(Interval)
	defer t.Stop()
	for {
		s.Tick(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Tick takes every unfinished rehearsal one step further.
func (s *Service) Tick(ctx context.Context) {
	list, err := s.Store.UnfinishedRehearsals(ctx)
	if err != nil {
		s.log().Warn("rehearsal: list", "err", err)
		return
	}
	for i := range list {
		sctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		if err := s.step(sctx, &list[i]); err != nil {
			s.log().Warn("rehearsal: step", "id", list[i].ID, "status", list[i].Status, "step", list[i].Step, "err", err)
		}
		cancel()
	}
}

func (s *Service) step(ctx context.Context, r *db.Rehearsal) error {
	switch {
	case r.Status == db.RehearsalPending:
		return s.prepare(ctx, r)
	case r.Live() && s.now().Sub(r.CreatedAt) > copyBudget+s.hookBudget(ctx, r):
		return s.finish(ctx, r, db.RehearsalError, "it did not finish in time")
	case r.Status == db.RehearsalRunning && r.Step == stepCopying:
		return s.copyData(ctx, r)
	case r.Status == db.RehearsalRunning && r.Step == stepRunning:
		return s.runHook(ctx, r)
	case !r.Live() && !r.Cleaned:
		return s.cleanup(ctx, r)
	}
	return nil
}

// hookBudget is the env's release timeout plus slack, or 15 minutes.
func (s *Service) hookBudget(ctx context.Context, r *db.Rehearsal) time.Duration {
	if env, err := s.Kube.GetKusoEnvironment(ctx, r.Namespace, r.Env); err == nil && env.Spec.Release != nil && env.Spec.Release.TimeoutSeconds > 0 {
		return time.Duration(env.Spec.Release.TimeoutSeconds)*time.Second + 5*time.Minute
	}
	return 20 * time.Minute
}

// finish ends r with status and message; cleanup follows on the next tick.
func (s *Service) finish(ctx context.Context, r *db.Rehearsal, status, msg string) error {
	r.Status, r.Message, r.Step = status, msg, stepCleanup
	if status == db.RehearsalError && len(r.Result.Copies) == 0 {
		r.Cleaned, r.Step = true, ""
	}
	s.log().Info("rehearsal finished", "id", r.ID, "project", r.Project, "service", r.Service, "status", status, "message", msg)
	return s.Store.SaveRehearsal(ctx, *r)
}

// prepared re-reads what a rehearsal acts on.
type prepared struct {
	env   *kube.KusoEnvironment
	image *kube.KusoImage
	plan  *plan
}

func (s *Service) load(ctx context.Context, r *db.Rehearsal) (*prepared, error) {
	env, err := s.Kube.GetKusoEnvironment(ctx, r.Namespace, r.Env)
	if apierrors.IsNotFound(err) {
		return nil, fmt.Errorf("%w: the environment %s is gone", errRefused, r.Env)
	}
	if err != nil {
		return nil, fmt.Errorf("get env: %w", err)
	}
	if env.Spec.Release == nil || len(env.Spec.Release.Command) == 0 {
		return nil, fmt.Errorf("%w: the service no longer has a release hook", errRefused)
	}
	var image kube.KusoImage
	if err := json.Unmarshal(r.ImageSpec, &image); err != nil {
		return nil, fmt.Errorf("%w: the image record is unreadable: %v", errRefused, err)
	}
	all, err := s.Kube.ListKusoAddonsLive(ctx, r.Namespace, map[string]string{kube.LabelProject: r.Project})
	if err != nil {
		return nil, fmt.Errorf("list addons: %w", err)
	}
	p, err := planFor(env, all, r.ID)
	if err != nil {
		return nil, err
	}
	return &prepared{env: env, image: &image, plan: p}, nil
}

// prepare decides what gets copied and refuses an env that can't be
// isolated, before anything is created.
func (s *Service) prepare(ctx context.Context, r *db.Rehearsal) error {
	p, err := s.load(ctx, r)
	if err == nil {
		err = s.checkIsolated(ctx, p)
	}
	if IsRefused(err) {
		return s.finish(ctx, r, db.RehearsalError, strings.TrimPrefix(err.Error(), errRefused.Error()+": "))
	}
	if err != nil {
		return err
	}
	r.Result.Copies = nil
	for _, c := range p.plan.Copies {
		r.Result.Copies = append(r.Result.Copies, db.RehearsalCopy{Source: addons.ShortName(r.Project, c.Source.Name), Copy: c.Short})
	}
	r.Result.NotMounted = p.plan.NotMounted
	r.Status, r.Step = db.RehearsalRunning, stepCopying
	return s.Store.SaveRehearsal(ctx, *r)
}

// secretValues reads the Secrets the rehearsal pod would mount other than
// the copies', as "VAR (secret S)" → value.
func (s *Service) secretValues(ctx context.Context, p *prepared) (map[string]string, error) {
	out := map[string]string{}
	copies := map[string]bool{}
	for _, c := range p.plan.Copies {
		copies[c.Conn()] = true
	}
	cache := map[string]*corev1.Secret{}
	get := func(name string) (*corev1.Secret, error) {
		if sec, ok := cache[name]; ok {
			return sec, nil
		}
		sec, err := s.Kube.Clientset.CoreV1().Secrets(p.env.Namespace).Get(ctx, name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			sec, err = nil, nil
		}
		if err != nil {
			return nil, fmt.Errorf("read secret %s: %w", name, err)
		}
		cache[name] = sec
		return sec, nil
	}
	for _, name := range p.plan.Env.Spec.EnvFromSecrets {
		if copies[name] {
			continue
		}
		sec, err := get(name)
		if err != nil || sec == nil {
			if err != nil {
				return nil, err
			}
			continue
		}
		for k, v := range sec.Data {
			out[fmt.Sprintf("%s (secret %s)", k, name)] = string(v)
		}
	}
	for _, v := range p.plan.Env.Spec.EnvVars {
		if v.Value != "" {
			out[v.Name] = v.Value
		}
		skr, ok := v.ValueFrom["secretKeyRef"].(map[string]any)
		if !ok {
			continue
		}
		name, _ := skr["name"].(string)
		key, _ := skr["key"].(string)
		if copies[name] {
			continue
		}
		sec, err := get(name)
		if err != nil {
			return nil, err
		}
		if sec != nil {
			out[fmt.Sprintf("%s (secret %s)", v.Name, name)] = string(sec.Data[key])
		}
	}
	for _, f := range p.plan.Env.Spec.Files {
		if f.Content != "" {
			out["file "+f.Path] = f.Content
			continue
		}
		if f.Secret == "" || copies[f.Secret] {
			continue
		}
		sec, err := get(f.Secret)
		if err != nil {
			return nil, err
		}
		if sec != nil {
			out[fmt.Sprintf("file %s (secret %s)", f.Path, f.Secret)] = string(sec.Data[f.SecretKey])
		}
	}
	return out, nil
}

// credentials are the copied production databases' passwords and hosts.
func (s *Service) credentials(ctx context.Context, p *prepared) ([]credential, error) {
	var out []credential
	for _, c := range p.plan.Copies {
		for _, name := range []string{addons.ConnSecretName(c.Source.Name), c.Source.Name + "-admin"} {
			sec, err := s.Kube.Clientset.CoreV1().Secrets(p.env.Namespace).Get(ctx, name, metav1.GetOptions{})
			if apierrors.IsNotFound(err) {
				continue
			}
			if err != nil {
				return nil, fmt.Errorf("read secret %s: %w", name, err)
			}
			short := addons.ShortName(p.env.Spec.Project, c.Source.Name)
			out = append(out, credential{addon: short, password: string(sec.Data["POSTGRES_PASSWORD"]), host: string(sec.Data["POSTGRES_HOST"])})
			if pw := string(sec.Data["ADMIN_PASSWORD"]); pw != "" {
				out = append(out, credential{addon: short, password: pw})
			}
		}
	}
	return out, nil
}

// checkIsolated refuses an env whose remaining variables would still reach
// a production database the hook is meant to see only a copy of.
func (s *Service) checkIsolated(ctx context.Context, p *prepared) error {
	values, err := s.secretValues(ctx, p)
	if err != nil {
		return err
	}
	creds, err := s.credentials(ctx, p)
	if err != nil {
		return err
	}
	if l := leaks(values, creds); len(l) > 0 {
		return fmt.Errorf("%w: these variables would still reach the production database, so the hook could write to it: %s", errRefused, strings.Join(l, "; "))
	}
	return nil
}

// copyData makes each copy and fills it, one step per tick.
func (s *Service) copyData(ctx context.Context, r *db.Rehearsal) error {
	p, err := s.load(ctx, r)
	if IsRefused(err) {
		return s.finish(ctx, r, db.RehearsalError, strings.TrimPrefix(err.Error(), errRefused.Error()+": "))
	}
	if err != nil {
		return err
	}
	if !samePlan(r, p.plan) {
		return s.finish(ctx, r, db.RehearsalError, "the service's databases changed while it was being copied; start the rehearsal again")
	}
	ready := 0
	for i, c := range p.plan.Copies {
		done, msg, err := s.copyOne(ctx, r, &r.Result.Copies[i], c)
		if err != nil {
			return err
		}
		if msg != "" {
			return s.finish(ctx, r, db.RehearsalError, msg)
		}
		if done {
			ready++
		}
	}
	if ready == len(p.plan.Copies) {
		r.Step = stepRunning
	}
	return s.Store.SaveRehearsal(ctx, *r)
}

func samePlan(r *db.Rehearsal, p *plan) bool {
	if len(r.Result.Copies) != len(p.Copies) {
		return false
	}
	for i, c := range p.Copies {
		if r.Result.Copies[i].Copy != c.Short {
			return false
		}
	}
	return true
}

// copyOne creates c's copy if it isn't there and reports whether its data
// is in. A non-empty msg ends the rehearsal with that error.
func (s *Service) copyOne(ctx context.Context, r *db.Rehearsal, rec *db.RehearsalCopy, c copyPlan) (done bool, msg string, err error) {
	cur, err := s.Kube.GetKusoAddon(ctx, r.Namespace, c.FQN)
	if err != nil && !apierrors.IsNotFound(err) {
		return false, "", fmt.Errorf("get copy: %w", err)
	}
	if cur == nil || apierrors.IsNotFound(err) {
		return false, s.createCopy(ctx, r, rec, c), nil
	}
	if cur.Labels[kube.LabelRehearsal] != strconv.FormatInt(r.ID, 10) {
		return false, fmt.Sprintf("an addon named %s already exists and is not this rehearsal's copy", c.Short), nil
	}
	if cur.Spec.RestoreFrom != nil {
		if rec.Method == "" {
			// Created by a tick that stopped before saving.
			rec.Method = methodPITR
			if at, err := time.Parse(pitr.TimeFormat, cur.Spec.RestoreFrom.TargetTime); err == nil {
				rec.DataAsOf = &at
			}
		}
		res, err := pitr.RestoreStatus(ctx, s.Kube, r.Namespace, cur)
		if err != nil {
			return false, "", err
		}
		switch res.Phase {
		case pitr.RestoreDone:
			return true, "", nil
		case pitr.RestoreFailed:
			return false, "restoring the point-in-time copy failed: " + res.Message, nil
		}
		return false, "", nil
	}
	rec.Method = methodDump
	if !previewdb.CloneReady(ctx, s.Kube, r.Namespace, c.FQN, cur.Spec.UseInstanceAddon != "") {
		return false, "", nil
	}
	seed := previewdb.SeedJob(r.Namespace, r.Project, c.Source.Name, c.FQN, cur.UID, r.ID)
	jobs := s.Kube.Clientset.BatchV1().Jobs(r.Namespace)
	job, err := jobs.Get(ctx, seed.Name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		if cur.Spec.UseInstanceAddon == "" {
			if err := s.Addons.RepairPassword(ctx, r.Project, c.Short); err != nil {
				s.log().Warn("rehearsal: align the copy's password", "copy", c.Short, "err", err)
			}
		}
		seed.Labels[kube.LabelRehearsal] = strconv.FormatInt(r.ID, 10)
		seed.Spec.Template.Labels[kube.LabelRehearsal] = strconv.FormatInt(r.ID, 10)
		if _, err := jobs.Create(ctx, seed, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
			return false, "", fmt.Errorf("create copy job: %w", err)
		}
		at := s.now().UTC()
		rec.DataAsOf = &at
		return false, "", nil
	}
	if err != nil {
		return false, "", fmt.Errorf("get copy job: %w", err)
	}
	for _, cond := range job.Status.Conditions {
		if cond.Status != corev1.ConditionTrue {
			continue
		}
		switch cond.Type {
		case batchv1.JobComplete:
			return true, "", nil
		case batchv1.JobFailed:
			return false, "copying production's data failed: " + cond.Message, nil
		}
	}
	return false, "", nil
}

// createCopy adds c's copy: a point-in-time restore of the latest moment
// the source's archive reaches when it archives its WAL and that moment is
// recent, otherwise an empty database a dump is loaded into. A non-empty
// return ends the rehearsal with that error.
func (s *Service) createCopy(ctx context.Context, r *db.Rehearsal, rec *db.RehearsalCopy, c copyPlan) string {
	labels := map[string]string{
		kube.LabelEnv:       kube.RehearsalScope,
		kube.LabelRehearsal: strconv.FormatInt(r.ID, 10),
	}
	if from, stage, asOf, ok := s.pointInTime(ctx, r, c.Source); ok {
		if _, err := s.Addons.AddRestoredCopy(ctx, r.Project, c.Short, c.Source, from, stage, labels); err != nil {
			return "creating the point-in-time copy failed: " + err.Error()
		}
		rec.Method, rec.DataAsOf = methodPITR, &asOf
		return ""
	}
	src := c.Source.Spec
	tls := src.TLS
	if src.UseInstanceAddon != "" {
		tls = "" // refused on a shared-server database, as for env clones
	}
	if _, err := s.Addons.Add(ctx, r.Project, addons.CreateAddonRequest{
		Name: c.Short, Kind: "postgres", Version: src.Version, Size: src.Size, StorageSize: src.StorageSize,
		Database: src.Database, Variant: src.Variant, UseInstanceAddon: src.UseInstanceAddon, TLS: tls,
		CloneAppRole: src.AppRole || src.HA,
		Placement:    src.Placement,
		ExtraLabels:  labels,
	}); err != nil {
		return "creating the copy failed: " + err.Error()
	}
	rec.Method = methodDump
	return ""
}

// pointInTime is the restore of src at the newest moment its archive
// reaches, when src archives its WAL, that moment is less than pitrMaxLag
// old and everything the restore reads is in place. Anything else falls
// back to a dump.
func (s *Service) pointInTime(ctx context.Context, r *db.Rehearsal, src *kube.KusoAddon) (kube.KusoAddonRestoreFrom, int64, time.Time, bool) {
	var none kube.KusoAddonRestoreFrom
	if !src.PITREnabled() || pitr.Unsupported(src) != "" {
		return none, 0, time.Time{}, false
	}
	fallBack := func(why string, err error) (kube.KusoAddonRestoreFrom, int64, time.Time, bool) {
		s.log().Info("rehearsal: copying by dump instead of a point-in-time restore", "id", r.ID, "addon", src.Name, "why", why, "err", err)
		return none, 0, time.Time{}, false
	}
	store, err := pitr.OpenStore(ctx, s.Kube, s.HomeNS, src)
	if err != nil {
		return fallBack("backup storage", err)
	}
	arch, err := store.LoadAddon(ctx, r.Project, src)
	if err != nil {
		return fallBack("read archive", err)
	}
	ws := arch.Windows()
	if len(ws) == 0 {
		return fallBack("nothing restorable yet", nil)
	}
	target := ws[len(ws)-1].End
	if s.now().Sub(target) > pitrMaxLag {
		return fallBack("archive is behind", nil)
	}
	gen, base, err := arch.Pick(target)
	if err != nil || base.PGMajor != pitr.Major(src) {
		return fallBack("no base for the newest moment", err)
	}
	prefix := pitr.Prefix(r.Project, src.Name)
	if err := store.CheckChain(ctx, prefix, gen, base, target); err != nil {
		return fallBack("archive chain", err)
	}
	stage, err := store.StagingBytes(ctx, prefix, gen, base, target)
	if err != nil {
		return fallBack("staging size", err)
	}
	secrets := s.Kube.Clientset.CoreV1().Secrets(r.Namespace)
	keySecret := backup.KeySecretName(src.Name)
	if key, err := secrets.Get(ctx, keySecret, metav1.GetOptions{}); err != nil || len(key.Data[backup.KeySecretKey]) == 0 {
		return fallBack("backup key", err)
	}
	s3Secret := ""
	for _, name := range []string{kube.ProjectBackupSecretName(r.Project), kube.BackupSecretName} {
		if _, err := secrets.Get(ctx, name, metav1.GetOptions{}); err == nil {
			s3Secret = name
			break
		}
	}
	if s3Secret == "" {
		return fallBack("no backup credential in the project namespace", nil)
	}
	return kube.KusoAddonRestoreFrom{
		ID:          fmt.Sprintf("%s-rehearsal-%d", src.Name, r.ID),
		SourceAddon: src.Name,
		Prefix:      prefix,
		Generation:  gen.ID,
		Base:        base.Stamp,
		TargetTime:  target.UTC().Format(pitr.TimeFormat),
		Bucket:      src.BackupBucket(""),
		Image:       backup.Image(),
		KeySecret:   keySecret,
		S3Secret:    s3Secret,
	}, stage, target, true
}

// runHook starts the rehearsal Job and, once it has ended, records the
// evidence.
func (s *Service) runHook(ctx context.Context, r *db.Rehearsal) error {
	p, err := s.load(ctx, r)
	if err == nil && !samePlan(r, p.plan) {
		err = fmt.Errorf("%w: the service's databases changed during the rehearsal; start it again", errRefused)
	}
	if err == nil {
		err = s.checkIsolated(ctx, p)
	}
	if IsRefused(err) {
		return s.finish(ctx, r, db.RehearsalError, strings.TrimPrefix(err.Error(), errRefused.Error()+": "))
	}
	if err != nil {
		return err
	}
	name := jobName(r.Env, r.ID)
	r.Result.Job = name
	jobs := s.Kube.Clientset.BatchV1().Jobs(r.Namespace)
	job, err := jobs.Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		var samplers []string
		for _, c := range p.plan.Copies {
			samplers = append(samplers, c.Conn())
		}
		job = s.Runner.RehearsalJob(p.plan.Env, p.image, name, samplers, map[string]string{kube.LabelRehearsal: strconv.FormatInt(r.ID, 10)})
		if _, err := jobs.Create(ctx, job, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
			return fmt.Errorf("create rehearsal job: %w", err)
		}
		return s.Store.SaveRehearsal(ctx, *r)
	}
	if err != nil {
		return fmt.Errorf("get rehearsal job: %w", err)
	}
	outcome := ""
	for _, c := range job.Status.Conditions {
		if c.Status != corev1.ConditionTrue {
			continue
		}
		switch {
		case c.Type == batchv1.JobComplete:
			outcome = db.RehearsalPassed
		case c.Type == batchv1.JobFailed, c.Type == batchv1.JobFailureTarget && c.Reason == batchv1.JobReasonDeadlineExceeded:
			outcome = db.RehearsalFailed
			if c.Reason == batchv1.JobReasonDeadlineExceeded {
				outcome = "timeout"
			}
		}
	}
	if outcome == "" {
		return nil
	}
	ev, err := s.Runner.Evidence(ctx, r.Namespace, name)
	if err != nil {
		return err
	}
	values, err := s.secretValues(ctx, p)
	if err != nil {
		return err
	}
	redactions := make([]string, 0, len(values))
	for _, v := range values {
		redactions = append(redactions, v)
	}
	for _, c := range p.plan.Copies {
		if sec, err := s.Kube.Clientset.CoreV1().Secrets(r.Namespace).Get(ctx, c.Conn(), metav1.GetOptions{}); err == nil {
			for _, v := range sec.Data {
				redactions = append(redactions, string(v))
			}
		}
	}
	r.Result.Output = redact(ev.Output, redactions)
	if ev.Finished {
		code := ev.ExitCode
		r.Result.ExitCode = &code
		r.Result.DurationMs = ev.Duration.Milliseconds()
	}
	locks := summarizeLocks(ev.Samples)
	r.Result.Locks, r.Result.LongestTransactionSeconds, r.Result.Samples = locks.Locks, locks.LongestTxS, locks.Samples
	switch outcome {
	case db.RehearsalPassed:
		return s.finish(ctx, r, db.RehearsalPassed, fmt.Sprintf("the hook passed in %s", ev.Duration.Round(time.Second)))
	case "timeout":
		return s.finish(ctx, r, db.RehearsalFailed, fmt.Sprintf("the hook did not finish within its timeout of %ds", p.env.Spec.Release.TimeoutSeconds))
	}
	return s.finish(ctx, r, db.RehearsalFailed, fmt.Sprintf("the hook exited with code %d after %s", ev.ExitCode, ev.Duration.Round(time.Second)))
}

// cleanup deletes the rehearsal Job and the copies, with their data.
func (s *Service) cleanup(ctx context.Context, r *db.Rehearsal) error {
	bg := metav1.DeletePropagationBackground
	if r.Result.Job != "" {
		err := s.Kube.Clientset.BatchV1().Jobs(r.Namespace).Delete(ctx, r.Result.Job, metav1.DeleteOptions{PropagationPolicy: &bg})
		if err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("delete rehearsal job: %w", err)
		}
	}
	left := 0
	for _, c := range r.Result.Copies {
		fqn := addons.CRName(r.Project, c.Copy)
		cur, err := s.Kube.GetKusoAddon(ctx, r.Namespace, fqn)
		if apierrors.IsNotFound(err) || (err == nil && cur == nil) {
			continue
		}
		if err != nil {
			return fmt.Errorf("get copy: %w", err)
		}
		if cur.Labels[kube.LabelRehearsal] != strconv.FormatInt(r.ID, 10) {
			continue
		}
		left++
		if cur.DeletionTimestamp != nil {
			continue
		}
		if err := s.Addons.Delete(ctx, r.Project, c.Copy); err != nil && !errors.Is(err, addons.ErrNotFound) {
			return fmt.Errorf("delete copy %s: %w", c.Copy, err)
		}
	}
	if left > 0 {
		return nil
	}
	r.Cleaned, r.Step = true, ""
	return s.Store.SaveRehearsal(ctx, *r)
}
