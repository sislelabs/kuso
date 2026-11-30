// Package backuphealth inspects the control-plane Postgres backup
// CronJob (deploy/postgres-backup.yaml) and reports whether the kuso DB
// is actually being backed up off-cluster.
//
// The backup is opt-in: without the operator-supplied
// kuso-postgres-backup Secret the CronJob suspends itself silently, and
// a failing backup is invisible until restore time — when it's too
// late. This package turns that blind spot into (a) a status the
// settings UI renders as a banner and (b) a Watcher that fires a
// one-shot notify event on the healthy↔unhealthy edge so an operator
// who never opens the page still finds out.
//
// It also enumerates other silent-data-loss surfaces so the banner
// can't stay green while data is unprotected: per-addon backup CronJobs
// (ComputeAddons) and per-service app-data PVCs (ComputeServiceVolumes).
// Service volumes (spec.volumes → RWO PVCs rendered by the
// kusoenvironment chart) have NO scheduled-backup mechanism in any kuso
// chart today — ComputeServiceVolumes reports them as uncovered
// (covered=false, healthy=true) so the gap is VISIBLE. A backup
// mechanism is deliberately deferred: a VolumeSnapshot path needs a CSI
// snapshot class that may not exist on k3s+local-path, and an RWO
// tar-to-S3 Job can't co-attach a PVC the app pod already holds — either
// would be a half-working path that fails on some clusters, which is
// worse than an honest "not covered" row. Visibility is the important
// half of the fix and ships whole here.
package backuphealth

import (
	"context"
	"fmt"
	"log/slog"
	"net/url"
	"sort"
	"strings"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"kuso/server/internal/kube"
	"kuso/server/internal/notify"
	"kuso/server/internal/platformdrift"
	"kuso/server/internal/serverstate"
)

const (
	secretName  = "kuso-postgres-backup"
	cronJobName = "kuso-postgres-backup"
	jobLabel    = "app.kubernetes.io/name=kuso-postgres-backup"
	// StaleAfter: the CronJob runs daily (03:00 UTC); if the newest
	// success is older than this we flag stale. Sized to tolerate one
	// missed run plus a few hours of slack before crying wolf — a
	// tighter window would show a false "backups stale" banner for most
	// of every day, which trains operators to ignore the one signal
	// that matters. Was 3h when the CronJob ran hourly.
	StaleAfter = 50 * time.Hour
)

// Status is the verdict the UI banner + watcher consume.
type Status struct {
	Configured bool `json:"configured"`
	// MissingKeys: the kuso-postgres-backup Secret exists but lacks these
	// required keys, so every run fails without uploading anything.
	MissingKeys []string `json:"missingKeys,omitempty"`
	// EncryptionKeyMissing: the kuso-controlplane-backup-key Secret is
	// absent or empty, so the CronJob refuses to upload (it won't ship a
	// plaintext dump of SSH keys and OAuth tokens).
	EncryptionKeyMissing bool   `json:"encryptionKeyMissing,omitempty"`
	CronJobPresent       bool   `json:"cronJobPresent"`
	Suspended            bool   `json:"suspended"`
	Schedule             string `json:"schedule,omitempty"`
	LastSuccessAt        string `json:"lastSuccessAt,omitempty"`
	LastFailureAt        string `json:"lastFailureAt,omitempty"`
	Stale                bool   `json:"stale"`
	Healthy              bool   `json:"healthy"`
	Detail               string `json:"detail"`
	// ClusterState is the archive of CRs and Secrets uploaded next to the
	// dump; nil while the control-plane backup isn't configured.
	ClusterState *ClusterStateStatus `json:"clusterState,omitempty"`
	// Manifest compares the installed CronJob with the shipped one; nil
	// when it isn't installed.
	Manifest *ManifestStatus `json:"manifest,omitempty"`
	// Indeterminate: a transient (non-NotFound) kube read failed while
	// computing this status — Healthy may be wrong in either
	// direction. The watcher carries its previous verdict across
	// indeterminate ticks instead of flapping; the UI can badge it.
	Indeterminate bool `json:"indeterminate,omitempty"`
}

// Compute reads the Secret + CronJob + recent Jobs and derives the
// verdict. Three cheap kube reads; safe to call on a UI request or a
// watcher tick.
func Compute(ctx context.Context, kc *kube.Client, namespace string) Status {
	var s Status
	if kc == nil {
		s.Detail = detail(s)
		return s
	}

	// A success older than the Secret was a run that had nothing to upload
	// to, and proves nothing about it.
	var configuredAt time.Time
	if sec, err := kc.Clientset.CoreV1().Secrets(namespace).
		Get(ctx, secretName, metav1.GetOptions{}); err == nil {
		s.Configured = true
		configuredAt = sec.CreationTimestamp.Time
		for _, k := range requiredSecretKeys {
			if len(sec.Data[k]) == 0 && sec.StringData[k] == "" {
				s.MissingKeys = append(s.MissingKeys, k)
			}
		}
		key, kerr := kc.Clientset.CoreV1().Secrets(namespace).
			Get(ctx, kube.ControlPlaneBackupKeySecret, metav1.GetOptions{})
		switch {
		case kerr == nil:
			s.EncryptionKeyMissing = len(key.Data["key"]) == 0
		case apierrors.IsNotFound(kerr):
			s.EncryptionKeyMissing = true
		default:
			s.Indeterminate = true
		}
	} else if !apierrors.IsNotFound(err) {
		s.Indeterminate = true
	}

	// cronSuccess is the CronJob's own lastSuccessfulTime. Job objects are
	// deleted by ttlSecondsAfterFinished (1h) long before the next daily
	// run, so the Job-list scan below finds nothing and would report the
	// backup permanently stale. Kube maintains this field across that GC,
	// so it is the durable signal; the Job scan still runs because it also
	// yields the last FAILURE time, which the CronJob status doesn't carry.
	var cronSuccess time.Time
	if cj, err := kc.Clientset.BatchV1().CronJobs(namespace).
		Get(ctx, cronJobName, metav1.GetOptions{}); err == nil {
		s.CronJobPresent = true
		s.Schedule = cj.Spec.Schedule
		if cj.Spec.Suspend != nil && *cj.Spec.Suspend {
			s.Suspended = true
		}
		if cj.Status.LastSuccessfulTime != nil {
			cronSuccess = cj.Status.LastSuccessfulTime.Time
		}
		if cronSuccess.Before(configuredAt) {
			cronSuccess = time.Time{}
		}
	} else if !apierrors.IsNotFound(err) {
		s.Indeterminate = true
	}

	if jobs, err := kc.Clientset.BatchV1().Jobs(namespace).List(ctx, metav1.ListOptions{
		LabelSelector: jobLabel,
	}); err == nil {
		success, failure := newestTerminalTimes(jobs.Items)
		if success.Before(configuredAt) {
			success = time.Time{}
		}
		// Prefer whichever success is newer: a surviving Job (fresh, within
		// its TTL) or the CronJob's lastSuccessfulTime (survives Job GC).
		if cronSuccess.After(success) {
			success = cronSuccess
		}
		if !success.IsZero() {
			s.LastSuccessAt = success.UTC().Format(time.RFC3339)
		}
		if !failure.IsZero() {
			s.LastFailureAt = failure.UTC().Format(time.RFC3339)
		}
		s.Stale = success.IsZero() || time.Since(success) > StaleAfter
	} else if !cronSuccess.IsZero() {
		// Job list unreadable but the CronJob status is enough to judge.
		s.LastSuccessAt = cronSuccess.UTC().Format(time.RFC3339)
		s.Stale = time.Since(cronSuccess) > StaleAfter
	} else {
		s.Stale = true // fail-safe: can't read → don't claim healthy
		s.Indeterminate = true
	}

	stateOK := true
	if s.Configured {
		cst, err := computeClusterState(ctx, kc, namespace, time.Now())
		if err != nil {
			s.Indeterminate = true
		} else {
			s.ClusterState = &cst
			stateOK = cst.Healthy
		}
	}
	manifestOK := true
	if it, ok := platformdrift.BackupCronJob(ctx, kc, namespace); ok {
		m := judgeManifest(it, time.Since(processStart))
		s.Manifest = &m
		manifestOK = m.Healthy
		if it.State == platformdrift.StateUnverified {
			s.Indeterminate = true
		}
	}
	s.Healthy = s.Configured && len(s.MissingKeys) == 0 && !s.EncryptionKeyMissing &&
		s.CronJobPresent && !s.Suspended && !s.Stale && stateOK && manifestOK
	s.Detail = detail(s)
	return s
}

// requiredSecretKeys mirrors the dump container's gate in
// deploy/postgres-backup.yaml: all four must be set or the run fails.
var requiredSecretKeys = []string{"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "KUSO_BACKUP_BUCKET", "KUSO_BACKUP_ENDPOINT"}

func newestTerminalTimes(jobs []batchv1.Job) (success, failure time.Time) {
	for i := range jobs {
		j := &jobs[i]
		t := terminalTime(j)
		if t.IsZero() {
			continue
		}
		switch {
		case j.Status.Succeeded > 0:
			if t.After(success) {
				success = t
			}
		case j.Status.Failed > 0:
			if t.After(failure) {
				failure = t
			}
		}
	}
	return success, failure
}

func terminalTime(j *batchv1.Job) time.Time {
	if j.Status.CompletionTime != nil {
		return j.Status.CompletionTime.Time
	}
	conds := append([]batchv1.JobCondition(nil), j.Status.Conditions...)
	sort.Slice(conds, func(a, b int) bool {
		return conds[a].LastTransitionTime.After(conds[b].LastTransitionTime.Time)
	})
	for _, c := range conds {
		if c.Type == batchv1.JobComplete || c.Type == batchv1.JobFailed {
			return c.LastTransitionTime.Time
		}
	}
	if j.Status.StartTime != nil {
		return j.Status.StartTime.Time
	}
	return time.Time{}
}

// AddonBackupStatus is the per-addon verdict for chart-rendered addon
// backup CronJobs (<addon>-backup in the project's execution
// namespace). These were previously invisible to every kuso surface:
// `backup health` covered only the control-plane CronJob, so an addon
// with spec.backup whose runs all died on the missing kuso-backup-s3
// Secret (sportnopz, 2026-08-12: 2+ days of failures) reported nothing
// anywhere.
type AddonBackupStatus struct {
	Addon     string `json:"addon"`
	Project   string `json:"project,omitempty"`
	Namespace string `json:"namespace"`
	// Kind is the addon's datastore kind (postgres/redis/mysql/…).
	Kind string `json:"kind,omitempty"`
	// InstanceShared marks an instance-shared addon whose database IS
	// covered by the instance addon's scheduled backup. An instance-shared
	// addon with no backing backup is reported as a plain gap (false).
	InstanceShared bool   `json:"instanceShared,omitempty"`
	Schedule       string `json:"schedule"`
	// ScheduleConfigured: spec.backup.schedule is set on the addon CR.
	// False rows exist so "this addon has NO scheduled backups" is
	// visible — previously unscheduled addons were silently omitted
	// and the health surface implied full coverage.
	ScheduleConfigured bool `json:"scheduleConfigured"`
	// Covered: the chart renders a scheduled backup CronJob for this
	// addon (schedule set AND the addon's kind/shape is supported).
	// False = this addon is NOT covered by kuso's scheduled backups;
	// Detail says why. Coverage gaps are surfaced, not paged on —
	// Healthy stays true for them so alerting behavior is unchanged.
	Covered        bool `json:"covered"`
	CronJobPresent bool `json:"cronJobPresent"`
	// SecretPresent: the kuso-backup-s3 Secret exists in the CronJob's
	// namespace. False = every run fails CreateContainerConfigError.
	SecretPresent  bool   `json:"secretPresent"`
	LastSuccessAt  string `json:"lastSuccessAt,omitempty"`
	LastScheduleAt string `json:"lastScheduleAt,omitempty"`
	Healthy        bool   `json:"healthy"`
	// Unprotected: a database addon whose data has no backup yet — no
	// schedule on a postgres/mysql/mongodb addon kuso can dump, or an
	// instance tenant created after the instance's last good run. Healthy
	// stays true (nothing to page on), but surfaces must not call it ok.
	Unprotected bool `json:"unprotected,omitempty"`
	// Unsupported: a stateful addon whose kind kuso has no backup producer
	// for (clickhouse, redpanda, nats, …). Its data has no kuso backup at
	// all and can't be given one. Healthy stays true so the rollup doesn't
	// go red over something no setting can fix, but no surface may call it
	// ok either.
	Unsupported bool   `json:"unsupported,omitempty"`
	Detail      string `json:"detail,omitempty"`
	// PITR is set when point-in-time recovery is on (ApplyPITR). An
	// unhealthy archive makes the row unhealthy too.
	PITR *PITRStatus `json:"pitr,omitempty"`
}

// unprotectedKinds are the datastores whose unscheduled state is a data
// risk rather than a deliberate opt-out. s3 holds user uploads; it is not
// scheduled by default (a full-bucket copy per run), but unscheduled it is
// unprotected all the same.
var unprotectedKinds = map[string]bool{"postgres": true, "mysql": true, "mongodb": true, "s3": true}

// unsupportedStatefulKinds hold durable data but have no backup producer.
// redis/valkey (caches) and mailpit (dev inbox) are left out on purpose.
var unsupportedStatefulKinds = map[string]bool{
	"clickhouse": true, "redpanda": true, "nats": true, "rabbitmq": true, "meilisearch": true,
}

// addonBackupLateGrace: a scheduled run that hasn't succeeded within
// this window after its schedule time counts as failing. Generous (6h)
// because LastScheduleTime stamps at job CREATION: a long-running dump
// plus one Forbid-policy retry cycle must not page — a config-level
// failure (missing Secret) is caught separately and immediately.
const addonBackupLateGrace = 6 * time.Hour

// ComputeAddons lists ALL addon CRs and derives a per-addon backup
// verdict: for scheduled+rendered addons from the CronJob's status +
// the backup Secret's presence, and for everything else an honest
// "not covered by scheduled backups" row (Covered=false, Detail says
// why) — unscheduled addons, kinds with no dump path (clickhouse,
// meilisearch, rabbitmq, …) and external addons. Coverage gaps are Healthy=true
// so they surface without paging. Instance-shared addons take the verdict of
// the instance addon that dumps their database (resolveInstanceShared). Addon CRs live in their project's EXECUTION
// namespace (custom-namespace projects — the koreni pattern), so the
// listing fans out over home + every project spec.namespace; a
// home-only list silently missed exactly the projects the check
// exists for.
//
// The second return is false when the evaluation was INCOMPLETE — a
// list failed or a transient (non-NotFound) GET errored. Callers that
// ALERT on the result must not treat an incomplete evaluation as
// either healthy (spurious recovery) or unhealthy (false page); the
// Watcher carries its previous verdict across incomplete ticks.
func ComputeAddons(ctx context.Context, kc *kube.Client, namespace string) ([]AddonBackupStatus, bool) {
	if kc == nil || kc.Clientset == nil {
		return nil, true
	}
	complete := true
	execNS := map[string]string{}
	namespaces := []string{namespace}
	seenNS := map[string]bool{namespace: true}
	if projects, perr := kc.ListKusoProjects(ctx, namespace); perr == nil {
		for i := range projects {
			pns := projects[i].Spec.Namespace
			if pns == "" {
				continue
			}
			execNS[projects[i].Name] = pns
			if !seenNS[pns] {
				seenNS[pns] = true
				namespaces = append(namespaces, pns)
			}
		}
	} else {
		complete = false
	}

	var addons []kube.KusoAddon
	for _, ns := range namespaces {
		list, err := kc.ListKusoAddons(ctx, ns)
		if err != nil {
			complete = false
			continue
		}
		addons = append(addons, list...)
	}

	secretPresent := map[string]*bool{} // nil entry = lookup errored
	jobsByNS := map[string][]batchv1.Job{}
	var out []AddonBackupStatus
	// Instance-shared tenant rows are resolved after the loop against the
	// row of the instance addon that actually holds their database.
	var shared []instanceSharedRow
	skipped := map[string]bool{} // CR names whose row was dropped as incomplete
	for i := range addons {
		a := &addons[i]
		project := a.Labels["kuso.sislelabs.com/project"]
		ns := execNS[project]
		if ns == "" {
			ns = a.Namespace
		}
		st := AddonBackupStatus{
			Addon:     a.Name,
			Project:   project,
			Namespace: ns,
			Kind:      a.Spec.Kind,
		}
		if a.Spec.UseInstanceAddon != "" {
			if a.Spec.Backup != nil && a.Spec.Backup.Schedule != "" {
				st.Schedule = a.Spec.Backup.Schedule
				st.ScheduleConfigured = true
			}
			shared = append(shared, instanceSharedRow{st: st, backing: instanceAddonCRName(a.Spec.UseInstanceAddon), created: a.CreationTimestamp.Time})
			continue
		}
		if a.Spec.Backup == nil || a.Spec.Backup.Schedule == "" {
			// No schedule → not covered by scheduled backups. This row
			// used to be silently omitted, which made the health
			// surface imply coverage it didn't have. Healthy=true: a
			// coverage gap is a fact to surface, not an alert to page
			// on (paging every cluster that simply hasn't opted in
			// would train operators to ignore the real failures).
			st.Healthy = true
			st.Detail = uncoveredDetail(a)
			if unprotectedKinds[a.Spec.Kind] && a.Labels[kube.LabelEnv] == "" && dumpableShape(a) {
				st.Unprotected = true
				st.Detail = "UNPROTECTED: " + st.Detail
			}
			external := a.Spec.External != nil && (a.Spec.External.SecretName != "" || len(a.Spec.External.SecretKeys) > 0)
			if unsupportedStatefulKinds[a.Spec.Kind] && a.Labels[kube.LabelEnv] == "" && !external {
				st.Unsupported = true
				st.Detail = "UNSUPPORTED: kuso can't back up " + a.Spec.Kind + " addons, so this data has no backup; back it up outside kuso"
			}
			out = append(out, st)
			continue
		}
		st.Schedule = a.Spec.Backup.Schedule
		st.ScheduleConfigured = true
		if !kube.AddonBackupCronJobRendered(a) {
			if !kube.AddonKindHasBackupProducer(a.Spec.Kind) {
				// Someone asked for backups of a kind kuso can't dump:
				// the schedule never runs, which is a failure, not a gap.
				st.Healthy = false
				st.Detail = "no backup producer for kind " + a.Spec.Kind + "; this schedule never runs and the data has no backup"
			} else {
				// External shape: the provider's backups, not kuso's.
				st.Healthy = true
				st.Detail = "no backup CronJob for this addon shape (external) — schedule is inert"
			}
			out = append(out, st)
			continue
		}
		st.Covered = true
		// Keyed per project too: a scoped project reads its own Secret.
		secretKey := ns + "/" + project
		if p, seen := secretPresent[secretKey]; seen {
			if p == nil {
				complete = false
				skipped[a.Name] = true
				continue // lookup errored earlier — skip, don't guess
			}
			st.SecretPresent = *p
		} else {
			present, gerr := kc.BackupSecretPresent(ctx, ns, project)
			if gerr != nil {
				// Transient apiserver failure ≠ "Secret missing". A
				// false "backups broken" page teaches operators to
				// ignore the real one.
				secretPresent[secretKey] = nil
				complete = false
				skipped[a.Name] = true
				continue
			}
			secretPresent[secretKey] = &present
			st.SecretPresent = present
		}
		cronProblem := ""
		cj, cerr := kc.Clientset.BatchV1().CronJobs(ns).Get(ctx, a.Name+"-backup", metav1.GetOptions{})
		switch {
		case cerr == nil:
			st.CronJobPresent = true
			if cj.Status.LastScheduleTime != nil {
				st.LastScheduleAt = cj.Status.LastScheduleTime.UTC().Format(time.RFC3339)
			}
			jobs, ok := jobsByNS[ns]
			if !ok {
				list, jerr := kc.Clientset.BatchV1().Jobs(ns).List(ctx, metav1.ListOptions{})
				if jerr != nil {
					complete = false
					skipped[a.Name] = true
					continue // transient — skip, don't guess
				}
				jobs = list.Items
				jobsByNS[ns] = jobs
			}
			v := judgeCronJob(cj, jobs, time.Now())
			if !v.lastSuccess.IsZero() {
				st.LastSuccessAt = v.lastSuccess.UTC().Format(time.RFC3339)
			}
			st.Healthy = st.SecretPresent && v.problem == ""
			cronProblem = v.problem
		case apierrors.IsNotFound(cerr):
			// Eligible but not rendered → operator hasn't reconciled
			// (or is wedged). Unhealthy, distinct detail below.
		default:
			complete = false
			skipped[a.Name] = true
			continue // transient — skip, don't guess
		}
		switch {
		case !st.SecretPresent:
			st.Detail = "kuso-backup-s3 Secret missing in " + ns + " — every scheduled run no-ops; configure backup settings or remove the schedule"
		case !st.CronJobPresent:
			st.Detail = "backup CronJob not rendered yet (operator reconcile pending or wedged)"
		case cronProblem != "":
			st.Detail = cronProblem
		case !st.Healthy:
			st.Detail = "last scheduled run has not succeeded"
		}
		out = append(out, st)
	}
	for _, r := range shared {
		if skipped[r.backing] {
			continue // backing verdict unknown this tick — don't guess
		}
		out = append(out, resolveInstanceShared(r, out))
	}
	return out, complete
}

type instanceSharedRow struct {
	st      AddonBackupStatus
	backing string
	created time.Time
}

// instanceAddonCRName is the managed instance addon's CR name for a
// spec.useInstanceAddon value (instancepg: project "kuso-instance", addon
// "pg" → "kuso-instance-pg"). External instance DSNs have no CR.
func instanceAddonCRName(useInstanceAddon string) string {
	return "kuso-instance-" + useInstanceAddon
}

// resolveInstanceShared derives a tenant row from the instance addon's row.
// The tenant's own CR never renders a CronJob; its database is dumped only
// as a per-DB sibling by the instance addon's backup, so coverage and
// health are the instance addon's. With no scheduled backup there (or an
// external instance server) the tenant's data has no backup at all, and a
// tenant that set its own schedule was being told the schedule is merely
// "inert" while the UI showed "via instance".
func resolveInstanceShared(r instanceSharedRow, rows []AddonBackupStatus) AddonBackupStatus {
	st := r.st
	for _, b := range rows {
		if b.Addon != r.backing || !b.Covered {
			continue
		}
		st.InstanceShared = true
		st.Covered = true
		st.CronJobPresent = b.CronJobPresent
		st.SecretPresent = b.SecretPresent
		st.LastSuccessAt = b.LastSuccessAt
		st.LastScheduleAt = b.LastScheduleAt
		st.Healthy = b.Healthy
		st.Detail = "dumped as a per-database backup by instance addon " + r.backing
		if !b.Healthy && b.Detail != "" {
			st.Detail += " — " + b.Detail
		}
		// The instance's last success predates this tenant, so no dump of
		// its database exists yet. Not a failure (the next nightly run
		// covers it; a failing run turns the backing row unhealthy), but
		// not covered either.
		if last, err := time.Parse(time.RFC3339, b.LastSuccessAt); !r.created.IsZero() && (err != nil || last.Before(r.created)) {
			st.Unprotected = true
			st.LastSuccessAt = ""
			st.Detail = "pending first backup: created after instance addon " + r.backing + "'s last successful run"
			if !b.Healthy && b.Detail != "" {
				st.Detail += " — " + b.Detail
			}
		}
		return st
	}
	st.Covered = false
	// A managed instance addon exists but backs nothing up: the tenant has
	// no other way to get a backup, so this is a failure, not an opt-out.
	// No row for the backing addon means an external instance server,
	// whose backups are its provider's; keep the no-page policy there
	// unless the tenant asked for backups.
	managedBacking := false
	for _, b := range rows {
		if b.Addon == r.backing {
			managedBacking = true
			break
		}
	}
	st.Healthy = !managedBacking && !st.ScheduleConfigured
	st.Detail = "instance-shared database is NOT backed up: instance addon " + r.backing +
		" has no scheduled backup (or the instance server is external)"
	if st.ScheduleConfigured {
		st.Detail += "; this addon's own schedule never runs"
	}
	return st
}

// dumpableShape reports whether the chart would render a backup CronJob
// for a if it had a schedule (native, not instance-shared, not external).
func dumpableShape(a *kube.KusoAddon) bool {
	probe := *a
	probe.Spec.Backup = &kube.KusoBackup{Schedule: "@probe"}
	external := a.Spec.External != nil &&
		(a.Spec.External.SecretName != "" || len(a.Spec.External.SecretKeys) > 0)
	return !external && kube.AddonBackupCronJobRendered(&probe)
}

// uncoveredDetail explains WHY an addon with no backup schedule is not
// covered by scheduled backups. The classification reuses the chart's
// canonical render matrix (kube.AddonBackupCronJobRendered) via a probe copy with a synthetic schedule,
// so this can never drift from what the chart actually renders.
func uncoveredDetail(a *kube.KusoAddon) string {
	probe := *a
	b := kube.KusoBackup{Schedule: "@probe"}
	if a.Spec.Backup != nil {
		b = *a.Spec.Backup
		b.Schedule = "@probe"
	}
	probe.Spec.Backup = &b
	external := a.Spec.External != nil &&
		(a.Spec.External.SecretName != "" || len(a.Spec.External.SecretKeys) > 0)
	switch {
	case kube.AddonBackupCronJobRendered(&probe):
		return "no backup schedule — not covered by scheduled backups; set spec.backup.schedule to enable " + a.Spec.Kind + " dumps"
	case a.Spec.UseInstanceAddon != "":
		return "instance-shared addon — backups (if any) belong to the instance addon, not this CR"
	case external:
		return "external addon — backups are the external provider's responsibility"
	default:
		return "kind " + a.Spec.Kind + " has no scheduled-backup support — not covered by scheduled backups"
	}
}

// ServiceVolumeBackupStatus is the per-service verdict for services that
// declare spec.volumes — first-class app-data PVCs (kusoenvironment
// pvc.yaml) that, unlike addons, have NO scheduled-backup mechanism in
// any kuso chart today. Before this row existed the backup-health
// surface enumerated ONLY KusoAddon CRs, so a service writing user
// uploads to a PVC that was then lost had zero backup AND zero warning:
// the banner stayed green because it never knew the PVC existed.
//
// These rows mirror the addon "honesty" shape (Covered/ScheduleConfigured/
// Detail) but every row is Covered=false today — there is no mechanism to
// be covered BY. Healthy=true because an un-backed-up app PVC is a fact to
// SURFACE, not an alert to page on: paging every service with a volume
// would train operators to ignore the banner. When/if a volume-backup
// mechanism ships, Covered flips to true for opted-in services and this
// shape already carries the fields to report it.
type ServiceVolumeBackupStatus struct {
	Service   string `json:"service"`
	Project   string `json:"project,omitempty"`
	Namespace string `json:"namespace"`
	// Volumes are the declared spec.volumes names on the service — the
	// PVCs that are unprotected. Listed so the operator knows exactly
	// which disks carry the risk.
	Volumes []string `json:"volumes"`
	// VolumeCount is len(Volumes), surfaced separately so a UI can badge
	// "N unprotected volumes" without walking the slice.
	VolumeCount int `json:"volumeCount"`
	// ScheduleConfigured: a backup schedule is configured for this
	// service's volumes. Always false today (no mechanism, no opt-in
	// field) — present so the wire shape is stable when a mechanism lands.
	ScheduleConfigured bool `json:"scheduleConfigured"`
	// Covered: kuso renders a scheduled backup for these volumes. Always
	// false today. False = these PVCs are NOT covered by scheduled
	// backups; Detail says why.
	Covered bool `json:"covered"`
	// Healthy stays true (a coverage gap is surfaced, not paged on), so
	// this addition does NOT change alerting behavior.
	Healthy bool   `json:"healthy"`
	Detail  string `json:"detail,omitempty"`
}

// ComputeServiceVolumes lists ALL KusoService CRs (across home + every
// project execution namespace, the same fan-out ComputeAddons uses so
// custom-namespace projects aren't silently skipped) and emits one row
// per service that declares spec.volumes, reporting that its PVCs are
// NOT covered by scheduled backups (covered=false). Services with no
// volumes are omitted — nothing to protect, nothing to report.
//
// The second return is false when the evaluation was INCOMPLETE (a list
// failed): callers that alert must not treat an incomplete sweep as
// authoritative. Every returned row is Healthy=true, so this never
// pages; it exists purely to make the coverage gap VISIBLE. This closes
// the "green banner while service PVC data is silently unprotected" half
// of the finding even though no backup mechanism ships (see
// docs note in this file's package doc / the finding: a volume-snapshot
// path needs a CSI snapshot class that may not exist on k3s+local-path,
// and an RWO tar-to-S3 sidecar can't co-attach a PVC the app pod holds —
// so the mechanism is deferred, and visibility is the important half).
func ComputeServiceVolumes(ctx context.Context, kc *kube.Client, namespace string) ([]ServiceVolumeBackupStatus, bool) {
	// Only the Dynamic client is needed (KusoService / KusoProject LISTs);
	// unlike ComputeAddons this never reads a core Secret, so we don't gate
	// on Clientset — that let a Dynamic-only client (and the test fake)
	// still enumerate volumes.
	if kc == nil || kc.Dynamic == nil {
		return nil, true
	}
	complete := true
	execNS := map[string]string{}
	namespaces := []string{namespace}
	seenNS := map[string]bool{namespace: true}
	if projects, perr := kc.ListKusoProjects(ctx, namespace); perr == nil {
		for i := range projects {
			pns := projects[i].Spec.Namespace
			if pns == "" {
				continue
			}
			execNS[projects[i].Name] = pns
			if !seenNS[pns] {
				seenNS[pns] = true
				namespaces = append(namespaces, pns)
			}
		}
	} else {
		complete = false
	}

	var services []kube.KusoService
	for _, ns := range namespaces {
		list, err := kc.ListKusoServices(ctx, ns)
		if err != nil {
			complete = false
			continue
		}
		services = append(services, list...)
	}

	var out []ServiceVolumeBackupStatus
	for i := range services {
		s := &services[i]
		if len(s.Spec.Volumes) == 0 {
			continue
		}
		project := s.Spec.Project
		if project == "" {
			project = s.Labels["kuso.sislelabs.com/project"]
		}
		ns := execNS[project]
		if ns == "" {
			ns = s.Namespace
		}
		names := make([]string, 0, len(s.Spec.Volumes))
		for _, v := range s.Spec.Volumes {
			names = append(names, v.Name)
		}
		out = append(out, ServiceVolumeBackupStatus{
			Service:     s.Name,
			Project:     project,
			Namespace:   ns,
			Volumes:     names,
			VolumeCount: len(names),
			// No schedule field on KusoService, no mechanism in any chart.
			ScheduleConfigured: false,
			Covered:            false,
			// A coverage gap is surfaced, not paged on.
			Healthy: true,
			Detail:  serviceVolumesUncoveredDetail(names),
		})
	}
	return out, complete
}

// serviceVolumesUncoveredDetail states the honest coverage gap for a
// service's app-data PVCs: there is no scheduled-backup mechanism for
// service volumes today, so the data on these disks is not backed up by
// kuso and a node/PVC loss loses it.
func serviceVolumesUncoveredDetail(volumes []string) string {
	list := strings.Join(volumes, ", ")
	return "service volume(s) [" + list + "] have no scheduled backup — " +
		"kuso does not back up service PVCs (only addon datastores); this app-data " +
		"disk is NOT protected. Back it up out-of-band, or store durable data in a " +
		"backed-up addon (postgres/s3) instead of a raw volume."
}

// ServiceVolumesHealthy is true when every service-volume row is healthy
// — vacuously true today because every row is Healthy=true by design
// (coverage gaps surface, they don't page). Present so the endpoint's
// aggregate shape mirrors AddonsHealthy and a future mechanism that can
// go UNhealthy has a hook.
func ServiceVolumesHealthy(vols []ServiceVolumeBackupStatus) bool {
	for i := range vols {
		if !vols[i].Healthy {
			return false
		}
	}
	return true
}

// AddonsHealthy is true when every configured addon backup is healthy
// (vacuously true with none configured).
func AddonsHealthy(addons []AddonBackupStatus) bool {
	for i := range addons {
		if !addons[i].Healthy {
			return false
		}
	}
	return true
}

// AddonsWorstSeverity ranks how bad the unhealthy set is: a missing
// backup Secret is a config-level certainty ("you have no backups") →
// error; anything else (late run, unreconciled CronJob) may be
// transient → warn.
func AddonsWorstSeverity(addons []AddonBackupStatus) string {
	worst := "warn"
	for i := range addons {
		if !addons[i].Healthy && addons[i].Covered && !addons[i].SecretPresent {
			worst = "error"
		}
	}
	return worst
}

// Watcher periodically checks backup health and fires a one-shot notify
// event on the healthy↔unhealthy edge — so an operator who never opens
// the settings page still learns their control-plane DB stopped being
// backed up. Edge-triggered (not per-tick) so it doesn't spam. Leader-
// gated by the caller (lives in the kube-singletons block).
// DefaultInterval is the check cadence when Watcher.Interval is unset
// (backup is hourly; 15m is responsive enough without hammering the
// apiserver). Exported so main.go can register backuphealth in the
// serverstate liveness registry at the cadence it beats. main.go leaves
// Interval unset, so this is the effective interval.
const DefaultInterval = 15 * time.Minute

// maxIncompleteTicks bounds how long a failed read may hold the previous
// state. Past it a check that can't be read at all (a permanent RBAC
// error, say) raises its own state instead of muting alerting forever.
const maxIncompleteTicks = 3

type Watcher struct {
	Kube      *kube.Client
	Notify    *notify.Dispatcher
	Namespace string
	Logger    *slog.Logger
	// Interval between checks. Zero → DefaultInterval (backup is hourly;
	// 15m is responsive enough without hammering the apiserver).
	Interval time.Duration

	// lastState is the comma-joined SET of unhealthy subsystems last
	// emitted ("" = all healthy). Edge-triggering on the SET, not a
	// boolean, matters: with a plain healthy/unhealthy flag, an
	// install whose control-plane backup was never configured is
	// latched unhealthy forever, and an addon-backup failure arriving
	// later would never fire any event — the exact silent failure this
	// watcher exists to catch.
	lastState string
	evaluated bool
	// incompleteTicks counts consecutive ticks with a failed read.
	incompleteTicks int
	// persistWarned: a failed state write is logged at warn once, then
	// quietly; a restart may re-notify until it works again.
	persistWarned bool
	// pitrCheck overrides the archive check in tests.
	pitrCheck pitrChecker
	// pitrUnread counts consecutive failed archive reads per addon.
	pitrUnread map[string]int
}

func (w *Watcher) Run(ctx context.Context) {
	if w.Logger == nil {
		w.Logger = slog.Default()
	}
	interval := w.Interval
	if interval <= 0 {
		interval = DefaultInterval
	}
	// Recover the last-notified state from the previous process, so a
	// restart does not re-fire an unchanged condition. Without this,
	// every deploy re-pages about whatever was already broken.
	w.lastState = w.loadState(ctx)
	// Initial delay so a fresh boot doesn't alert before the first
	// backup CronJob has had a chance to run.
	t := time.NewTimer(2 * time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		w.tick(ctx)
		serverstate.LoopHeartbeat(serverstate.LoopBackupHealth)
		t.Reset(interval)
	}
}

func (w *Watcher) tick(ctx context.Context) {
	cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	s := Compute(cctx, w.Kube, w.Namespace)
	gc := RegistryGC(cctx, w.Kube, w.Namespace)
	addons, addonsComplete := ComputeAddons(cctx, w.Kube, w.Namespace)
	keys := ComputeBackupKeys(cctx, w.Kube, time.Now(), s.Configured)
	cancel()
	// Reads the bucket, so it gets its own, longer budget.
	pctx, pcancel := context.WithTimeout(ctx, time.Minute)
	check := w.pitrCheck
	if check == nil {
		check = clusterPITR(w.Kube, w.Namespace)
	}
	if w.Kube != nil && w.Kube.Clientset != nil && !applyPITR(pctx, w.Kube, check, addons) {
		addonsComplete = false
	}
	pcancel()
	pitrSettled := w.settlePITRReads(addons)

	// A failed read keeps the previous state: no transition, no event.
	// Carrying verdicts per subsystem was not enough, because severity
	// and (after a restart) the addon part still moved, so one flake sent
	// two spurious alerts. The next complete tick decides.
	incomplete := s.Indeterminate || gc.Indeterminate || !addonsComplete || !keys.Complete || !pitrSettled
	if !incomplete {
		w.incompleteTicks = 0
	} else if w.incompleteTicks++; w.incompleteTicks < maxIncompleteTicks {
		w.Logger.Warn("backup health: evaluation incomplete, keeping previous state",
			"backup", !s.Indeterminate, "registryGC", !gc.Indeterminate, "addons", addonsComplete, "keys", keys.Complete, "pitr", pitrSettled)
		return
	}
	backupOK, gcOK, addonsOK, keysOK := s.Healthy, gc.Healthy, AddonsHealthy(addons), keys.Healthy
	var unreadable []string
	if incomplete {
		// Past the bound: report which checks can't be read rather than a
		// guess about their health. What was read keeps its verdict (an
		// addon whose read failed has no row at all).
		if s.Indeterminate {
			backupOK = true
			unreadable = append(unreadable, "backup")
		}
		if gc.Indeterminate {
			gcOK = true
			unreadable = append(unreadable, "registry-gc")
		}
		if !addonsComplete {
			unreadable = append(unreadable, "addon-backups")
		}
		if !keys.Complete {
			keysOK = true
			unreadable = append(unreadable, "backup-keys")
		}
	}

	// Build the unhealthy-subsystem set + a combined detail naming
	// EVERY broken subsystem (a single-detail message hid the addon
	// failure behind the control-plane one). The addon part carries
	// the failing addon NAMES so a same-size swap (A recovers, B
	// breaks) still changes the state and fires.
	var parts, details []string
	if !backupOK {
		parts = append(parts, "backup")
		details = append(details, s.Detail)
	}
	if !gcOK {
		parts = append(parts, "registry-gc")
		details = append(details, gc.Detail)
	}
	if !addonsOK {
		var names []string
		for i := range addons {
			if !addons[i].Healthy {
				name := addons[i].Addon
				if p := addons[i].PITR; p != nil && !p.Healthy {
					name += ":pitr" // a new PITR failure on an already-failing addon still alerts
				}
				names = append(names, name)
				details = append(details, "addon "+addons[i].Addon+": "+addons[i].Detail)
			}
		}
		parts = append(parts, "addon-backups("+strings.Join(names, "+")+")")
	}
	if !keysOK {
		// The key names are part of the state, so a key that newly goes
		// overdue re-alerts even while older ones are still unexported.
		parts = append(parts, "backup-keys("+strings.Join(keys.Overdue, "+")+")")
		details = append(details, keys.Detail)
	}
	if len(unreadable) > 0 {
		parts = append(parts, "unreadable("+strings.Join(unreadable, "+")+")")
		details = append(details, fmt.Sprintf(
			"backup health can't read %s (%d consecutive failed checks); backup failures there are not being detected — check kuso-server logs and RBAC",
			strings.Join(unreadable, ", "), w.incompleteTicks))
	}
	judged, judgedGC := s, gc
	judged.Healthy, judgedGC.Healthy = backupOK, gcOK
	severity := alertSeverity(judged, judgedGC)
	if !keysOK && keys.ControlPlaneOverdue {
		// The control-plane key seals the dump a rebuilt cluster restores
		// from first; losing it makes the whole DR path dead on arrival.
		severity = "error"
	}
	if !addonsOK {
		// A missing backup Secret is a config-level "you have no
		// backups" → error outranks whatever the others said; a late
		// or unreconciled run may be transient → keep the higher of
		// the two verdicts.
		if AddonsWorstSeverity(addons) == "error" {
			severity = "error"
		}
	}
	// Severity is part of the edge state: an escalation within an
	// unchanged subsystem set (addon CronJob-late warn → Secret-gone
	// error) must fire, not be swallowed as "same set".
	state := strings.Join(parts, ",")
	if state != "" {
		state += "|" + severity
	}
	detailMsg := strings.Join(details, " · ")
	// Only emit when the SET of broken subsystems changes. evaluated
	// guards the very first tick so we don't double-fire; a cold start
	// that's already unhealthy still alerts (lastState zero value "").
	if !shouldEmit(w.evaluated, w.lastState, state) {
		return
	}
	prevState := w.lastState
	w.evaluated, w.lastState = true, state
	// Persist BEFORE notifying: a crash between the two costs one
	// duplicate notification, whereas persisting after would risk
	// losing the state and re-firing on every restart — the bug.
	w.saveState(ctx, state)

	if w.Notify == nil {
		return
	}
	switch {
	case state != "":
		var failing []AddonBackupStatus
		if !addonsOK {
			for i := range addons {
				if !addons[i].Healthy {
					failing = append(failing, addons[i])
				}
			}
		}
		w.Notify.Emit(failedEvent(unhealthyReport{
			backup: s, backupOK: backupOK,
			gc: gc, gcOK: gcOK,
			failingAddons:   failing,
			keys:            keysForReport(keys, keysOK),
			unreadable:      unreadable,
			incompleteTicks: w.incompleteTicks,
			severity:        severity,
			body:            detailMsg,
		}))
		w.Logger.Warn("backup health: unhealthy", "subsystems", state, "detail", detailMsg, "severity", severity)
	case prevState != "":
		w.Notify.Emit(recoveredEvent())
		w.Logger.Info("backup health: recovered")
	}
}

// keysForReport keeps the key verdict out of a card unless it failed.
func keysForReport(k BackupKeysStatus, ok bool) BackupKeysStatus {
	if ok {
		return BackupKeysStatus{}
	}
	return k
}

// backupsURL is the in-app backups settings page (web/src/app/(app)/settings/backups).
const backupsURL = "/settings/backups"

// maxAddonLines caps the per-addon bullets on a backup.failed card; a
// cluster-wide S3 misconfiguration can fail dozens at once.
const maxAddonLines = 10

// unhealthyReport is everything one backup.failed card describes.
type unhealthyReport struct {
	backup        Status
	backupOK      bool
	gc            RegistryGCStatus
	gcOK          bool
	failingAddons []AddonBackupStatus
	// keys is set only when unexported keys fail health (Overdue non-empty).
	keys            BackupKeysStatus
	unreadable      []string
	incompleteTicks int
	severity        string
	// body is the flat one-line detail kept for raw-webhook consumers.
	body string
}

// failedEvent renders the backup.failed card: one bullet per broken
// subsystem / addon, with the last successful run where known.
func failedEvent(r unhealthyReport) notify.Event {
	what := "Control-plane backup unhealthy"
	switch {
	case len(r.unreadable) > 0 && r.backupOK && r.gcOK && len(r.failingAddons) == 0 && len(r.keys.Overdue) == 0:
		what = "Backup health can't be checked"
	case !r.backupOK:
		// control-plane backup outranks the rest; keep the default
	case !r.gcOK:
		what = "Registry garbage-collection unhealthy"
	case len(r.failingAddons) == 0 && len(r.keys.Overdue) > 0:
		what = "Backup keys never exported off-cluster"
	default:
		what = "Addon backups failing"
	}
	glyph := "⚠"
	if r.severity == "error" {
		glyph = "✗"
	}

	var lines []string
	if !r.backupOK {
		lines = append(lines, "• **Control-plane DB** — "+r.backup.Detail+lastSuccess(r.backup.LastSuccessAt))
	}
	if !r.gcOK {
		lines = append(lines, "• **Registry GC** — "+r.gc.Detail+lastSuccess(r.gc.LastSuccessAt))
	}
	projects := map[string]struct{}{}
	for i, a := range r.failingAddons {
		projects[a.Project] = struct{}{}
		if i == maxAddonLines {
			lines = append(lines, fmt.Sprintf("• …and %d more", len(r.failingAddons)-maxAddonLines))
			continue
		}
		if i > maxAddonLines {
			continue
		}
		name := notify.Scope(a.Project, strings.TrimPrefix(a.Addon, a.Project+"-"), "")
		if a.Kind != "" {
			name += " (" + a.Kind + ")"
		}
		lines = append(lines, "• **"+name+"** — "+a.Detail+lastSuccess(a.LastSuccessAt))
	}
	if len(r.keys.Overdue) > 0 {
		lines = append(lines, "• **Backup keys** — "+r.keys.Detail)
	}
	if len(r.unreadable) > 0 {
		lines = append(lines, fmt.Sprintf(
			"• Can't read **%s** (%d failed checks in a row) — failures there aren't being detected. Check kuso-server logs and RBAC.",
			strings.Join(r.unreadable, ", "), r.incompleteTicks))
	}

	links := []notify.EventLink{{Label: "Backups", URL: backupsURL}}
	if len(projects) == 1 {
		for p := range projects {
			if p != "" {
				links = append(links, notify.EventLink{Label: "Project", URL: "/projects/" + url.PathEscape(p)})
			}
		}
	}
	return notify.Event{
		Type:        notify.EventBackupFailed,
		Timestamp:   time.Now().UTC(),
		Title:       glyph + " " + what,
		Description: strings.Join(lines, "\n"),
		Body:        r.body,
		URL:         backupsURL,
		Severity:    r.severity,
		Links:       links,
	}
}

// recoveredEvent is the backup.succeeded card closing a failed episode.
func recoveredEvent() notify.Event {
	msg := "Control-plane backups, registry GC and addon backups are all healthy, and every backup key is exported."
	return notify.Event{
		Type:        notify.EventBackupOK,
		Timestamp:   time.Now().UTC(),
		Title:       "✓ Backups healthy again",
		Description: msg,
		Body:        msg,
		URL:         backupsURL,
		Severity:    "info",
		Links:       []notify.EventLink{{Label: "Backups", URL: backupsURL}},
	}
}

// lastSuccess renders " · last success <time>" from an RFC3339 stamp,
// "" when there is none.
func lastSuccess(rfc3339 string) string {
	t, err := time.Parse(time.RFC3339, rfc3339)
	if err != nil {
		return ""
	}
	return " · last success " + notify.TimeToken(t)
}

// RegistryGCStatus reports the health of the weekly registry garbage-
// collection CronJob (deploy/registry.yaml). When the GC stops
// succeeding, the in-cluster registry PVC grows unbounded and builds
// eventually fail with an opaque "no space left on device" — this turns
// that into an early signal. Mirrors the backup status shape.
type RegistryGCStatus struct {
	CronJobPresent bool   `json:"cronJobPresent"`
	Suspended      bool   `json:"suspended"`
	Schedule       string `json:"schedule,omitempty"`
	LastSuccessAt  string `json:"lastSuccessAt,omitempty"`
	LastFailureAt  string `json:"lastFailureAt,omitempty"`
	// Stale: no success within ~9 days (the job is weekly; 9d tolerates
	// one missed run + slack before flagging).
	Stale   bool   `json:"stale"`
	Healthy bool   `json:"healthy"`
	Detail  string `json:"detail"`
	// Indeterminate mirrors Status.Indeterminate: a transient kube
	// read failed; Healthy may be wrong. Watcher carries the previous
	// verdict rather than flapping.
	Indeterminate bool `json:"indeterminate,omitempty"`
}

const (
	registryGCCronJobName = "kuso-registry-gc"
	registryGCJobLabel    = "app.kubernetes.io/name=kuso-registry-gc"
	// registryGCStaleAfter: the GC is weekly, so tolerate one missed
	// run (14d) plus a couple days of slack before flagging — a single
	// skipped Sunday isn't an emergency, two in a row is.
	registryGCStaleAfter = 16 * 24 * time.Hour
)

// RegistryGC computes the registry-GC verdict from the GC CronJob + its
// recent Jobs. Two cheap kube reads.
func RegistryGC(ctx context.Context, kc *kube.Client, namespace string) RegistryGCStatus {
	var s RegistryGCStatus
	if kc == nil {
		s.Detail = registryGCDetail(s)
		return s
	}
	// The CronJob status is the durable signal: GC Jobs are TTL-deleted
	// after 24h and (on installs before the jobTemplate label landed)
	// don't carry registryGCJobLabel at all, so the Job scan is usually
	// empty. Same pattern as the control-plane backup check.
	var cronSuccess, cronCreated time.Time
	if cj, err := kc.Clientset.BatchV1().CronJobs(namespace).
		Get(ctx, registryGCCronJobName, metav1.GetOptions{}); err == nil {
		s.CronJobPresent = true
		s.Schedule = cj.Spec.Schedule
		if cj.Spec.Suspend != nil && *cj.Spec.Suspend {
			s.Suspended = true
		}
		if cj.Status.LastSuccessfulTime != nil {
			cronSuccess = cj.Status.LastSuccessfulTime.Time
		}
		cronCreated = cj.CreationTimestamp.Time
	} else if !apierrors.IsNotFound(err) {
		s.Indeterminate = true
	}
	if jobs, err := kc.Clientset.BatchV1().Jobs(namespace).List(ctx, metav1.ListOptions{
		LabelSelector: registryGCJobLabel,
	}); err != nil {
		s.Indeterminate = true
	} else {
		success, failure := newestTerminalTimes(jobs.Items)
		if cronSuccess.After(success) {
			success = cronSuccess
		}
		if !success.IsZero() {
			s.LastSuccessAt = success.UTC().Format(time.RFC3339)
		}
		if !failure.IsZero() {
			s.LastFailureAt = failure.UTC().Format(time.RFC3339)
		}
		// A GC that has never run yet (fresh install, first Sunday not
		// reached) is NOT stale — only flag once it's had a chance and
		// then lapsed. So: stale iff there's a success that's now old,
		// OR there's a failure but no success, OR the CronJob has existed
		// past the stale window without ever succeeding.
		switch {
		case !success.IsZero():
			s.Stale = time.Since(success) > registryGCStaleAfter
		case !failure.IsZero():
			s.Stale = true // failing with no success ever
		case !cronCreated.IsZero() && time.Since(cronCreated) > registryGCStaleAfter:
			s.Stale = true // had its chances, never succeeded
		default:
			s.Stale = false // never run yet — warming up
		}
	}
	s.Healthy = s.CronJobPresent && !s.Suspended && !s.Stale
	s.Detail = registryGCDetail(s)
	return s
}

func registryGCDetail(s RegistryGCStatus) string {
	switch {
	case !s.CronJobPresent:
		return "Registry garbage-collection CronJob not found — the build-image registry will grow unbounded and eventually fill its disk."
	case s.Suspended:
		return "Registry garbage-collection is suspended — reclaimed image space will stop being freed."
	case s.Stale:
		return "Registry garbage-collection hasn't succeeded recently — the registry PVC may be filling. Check the kuso-registry-gc CronJob."
	default:
		return "Registry garbage-collection healthy."
	}
}

// alertSeverity decides the notify severity for an unhealthy verdict,
// which in turn gates the Discord @here mention (error pings, warn
// doesn't — see notify.mentionFor). The split: a subsystem that was
// never configured (no Secret / no CronJob) is a `warn` nudge — an
// operator who hasn't set up off-cluster backups shouldn't get @here-
// paged on every kuso-server restart. A subsystem that WAS configured
// and then suspended or went stale is a real regression → `error`
// (+ @here). Caller only invokes this when something is unhealthy.
func alertSeverity(s Status, gc RegistryGCStatus) string {
	backupConfigured := s.Configured && s.CronJobPresent
	gcConfigured := gc.CronJobPresent
	if !s.Healthy && backupConfigured {
		return "error" // backup was set up and broke
	}
	if s.Healthy && !gc.Healthy && gcConfigured {
		return "error" // GC was set up and broke
	}
	return "warn" // unconfigured / never-set-up — informational
}

func detail(s Status) string {
	switch {
	case !s.CronJobPresent:
		return "Control-plane backup CronJob not found — the kuso DB is not being backed up off-cluster."
	case !s.Configured:
		return "Control-plane backups are not configured. Create the kuso-postgres-backup Secret with S3 credentials so the kuso DB is backed up off-cluster — without it a node/PVC loss orphans every project."
	case len(s.MissingKeys) > 0:
		return "The kuso-postgres-backup Secret is missing " + strings.Join(s.MissingKeys, ", ") +
			" — every control-plane backup run fails and nothing reaches S3. Add the missing key(s) (for AWS S3, KUSO_BACKUP_ENDPOINT=https://s3.<region>.amazonaws.com)."
	case s.EncryptionKeyMissing:
		return "The " + kube.ControlPlaneBackupKeySecret + " Secret is missing, so control-plane backups refuse to upload an unencrypted dump. Restart kuso-server to recreate it, then export it with `kuso backup keys export`."
	case s.Suspended:
		return "Control-plane backup CronJob is suspended — no backups are being taken."
	case s.LastSuccessAt == "":
		return "Control-plane backups are configured but none have succeeded yet."
	case s.Stale:
		return "Control-plane backups are configured but the last successful backup is stale — backups may have silently stopped. Check the kuso-postgres-backup CronJob."
	case s.ClusterState != nil && !s.ClusterState.Healthy:
		return "The control-plane database is backed up, but the archive of CRs and Secrets is not: " + s.ClusterState.Detail
	case s.Manifest != nil && !s.Manifest.Healthy:
		return s.Manifest.Detail
	default:
		return "Control-plane backups healthy."
	}
}

// shouldEmit decides whether a health evaluation is worth notifying
// about. It edge-triggers on the SET of unhealthy subsystems (plus
// severity), so a steady failure is reported once rather than every
// tick.
//
// evaluated says whether THIS process has already evaluated once.
// lastState is the previously-recorded state — in a fresh process that
// is whatever was persisted by the one before it, which is the point:
// the state used to live only in memory, so every restart re-fired an
// unchanged condition as though it were new. Shipping three releases in
// an afternoon produced three identical pages about one unfixed thing.
//
// A cold start with nothing persisted still alerts if the system is
// already broken (lastState "" != an unhealthy state), which is the
// behaviour the in-memory version got right and must be preserved.
func shouldEmit(evaluated bool, lastState, current string) bool {
	if current == lastState {
		return false
	}
	_ = evaluated // state comparison alone decides; kept for call-site clarity
	return true
}

// StateAnnotation records the last-notified health state on the
// kuso-server Deployment, so edge-triggering survives a restart.
//
// Follows the nodewatch precedent (kuso.sislelabs.com/cordoned-by-
// nodewatch): small control-plane state that must outlive a process
// lives as an annotation on a resource we already read, rather than
// earning a DB migration.
const StateAnnotation = "kuso.sislelabs.com/backup-health-state"

// stateCarrier is the Deployment the annotation is written to. It is
// the server's own Deployment: always present, already watched, and
// its lifecycle matches the state's.
const stateCarrier = "kuso-server"

// loadState reads the persisted health state. A miss — no annotation,
// no Deployment, RBAC refusal — returns "" so the watcher behaves
// exactly as it did before: a cold start that is already unhealthy
// alerts once. Never fatal; a lost annotation costs one duplicate
// notification, not a missed one.
func (w *Watcher) loadState(ctx context.Context) string {
	if w.Kube == nil || w.Kube.Clientset == nil {
		return ""
	}
	d, err := w.Kube.Clientset.AppsV1().Deployments(w.ns()).Get(ctx, stateCarrier, metav1.GetOptions{})
	if err != nil {
		return ""
	}
	return d.Annotations[StateAnnotation]
}

// saveState persists the freshly-notified state. Best-effort for the
// same reason as loadState.
func (w *Watcher) saveState(ctx context.Context, state string) {
	if w.Kube == nil || w.Kube.Clientset == nil {
		return
	}
	patch := []byte(fmt.Sprintf(
		`{"metadata":{"annotations":{%q:%q}}}`, StateAnnotation, state))
	if _, err := w.Kube.Clientset.AppsV1().Deployments(w.ns()).
		Patch(ctx, stateCarrier, types.MergePatchType, patch, metav1.PatchOptions{}); err != nil {
		if !w.persistWarned {
			w.persistWarned = true
			w.Logger.Warn("backup health: persist state failed (a restart may re-notify)", "err", err)
		} else {
			w.Logger.Debug("backup health: persist state failed (a restart may re-notify)", "err", err)
		}
		return
	}
	w.persistWarned = false
}

func (w *Watcher) ns() string {
	if w.Namespace != "" {
		return w.Namespace
	}
	return "kuso"
}
