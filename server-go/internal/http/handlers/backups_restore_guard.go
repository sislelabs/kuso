package handlers

import (
	"context"
	"fmt"
	"strings"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/auth"
	"kuso/server/internal/backup"
	"kuso/server/internal/db"
	"kuso/server/internal/kube"
)

// labelRestoreDest carries the destination addon's CR name on a restore
// Job. The older kuso.sislelabs.com/addon label holds whatever alias the
// caller typed (short or FQN), so it cannot be matched reliably.
const labelRestoreDest = "kuso.sislelabs.com/restore-dest"

// restoreLockTimeout bounds how long a postgres restore waits on a lock an
// app session holds. Without it --single-transaction queued behind the app
// for the Job's whole 6h deadline; with it the restore fails and rolls back.
const restoreLockTimeout = "60s"

// snapshotWait is how long a restore waits for its pre-restore snapshot to
// land in the bucket before giving up without touching the database.
const snapshotWait = 2 * time.Hour

// jobFinished reports whether a Job reached a terminal condition.
func jobFinished(j *batchv1.Job) bool {
	for _, c := range j.Status.Conditions {
		if (c.Type == batchv1.JobComplete || c.Type == batchv1.JobFailed) && c.Status == corev1.ConditionTrue {
			return true
		}
	}
	return j.Status.CompletionTime != nil
}

// restoreBackupSecret picks the backup-storage Secret a restore Job in ns
// reads: the project's own kuso-backup-s3-<project> (a project-scoped key
// when one is set, BLOB-4) when kuso-server has rendered it there, else the
// shared kuso-backup-s3. An instance tenant's dumps live under the instance
// addon's prefix, outside what a project-scoped key may read, so those keep
// the shared Secret.
func (h *BackupsHandler) restoreBackupSecret(ctx context.Context, ns, project string, instanceTenant bool) (string, error) {
	if instanceTenant {
		return backupSecretName, nil
	}
	name := kube.ProjectBackupSecretName(project)
	_, err := h.Kube.Clientset.CoreV1().Secrets(ns).Get(ctx, name, metav1.GetOptions{})
	if err == nil {
		return name, nil
	}
	if apierrors.IsNotFound(err) {
		return backupSecretName, nil
	}
	return "", fmt.Errorf("read %s/%s: %w", ns, name, err)
}

// snapshotKinds are the kinds whose backup CronJob writes a single dump per
// run, so a restore can wait for that run's manifest.
var snapshotKinds = map[string]bool{"postgres": true, "mysql": true, "mongodb": true, "redis": true, "valkey": true,
	"clickhouse": true, "redpanda": true, "nats": true, "rabbitmq": true, "meilisearch": true}

// startPreRestoreSnapshot runs the destination's scheduled backup now, so
// an in-place restore that turns out wrong can be undone. It returns the
// snapshot Job and the time its dump is stamped after, or a warning when
// there is nothing to snapshot with (no schedule, an instance tenant,
// another kind); the restore then proceeds as it always did.
func (h *BackupsHandler) startPreRestoreSnapshot(ctx context.Context, ns string, dest *kube.KusoAddon) (*batchv1.Job, time.Time, string, error) {
	if !snapshotKinds[dest.Spec.Kind] {
		return nil, time.Time{}, fmt.Sprintf("no pre-restore snapshot: %s addons are not snapshotted", dest.Spec.Kind), nil
	}
	if dest.Spec.UseInstanceAddon != "" {
		return nil, time.Time{}, "no pre-restore snapshot: instance-shared databases are backed up by the instance addon's schedule", nil
	}
	cj, err := h.Kube.Clientset.BatchV1().CronJobs(ns).Get(ctx, dest.Name+"-backup", metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil, time.Time{}, "no pre-restore snapshot: this addon has no backup schedule, so the current data is not saved before the restore", nil
	}
	if err != nil {
		return nil, time.Time{}, "", fmt.Errorf("get backup cronjob: %w", err)
	}
	// The backup script reads its stamp off the Job name's suffix below, so
	// the snapshot's dumps carry exactly this second.
	since := time.Now().UTC().Truncate(time.Second)
	job := manualJobFromCronJob(cj, since)
	keepFailedPods(job)
	// No retention prune: the snapshot is the series' newest dump, so its
	// prune could push the very dump being restored past KEEP_MIN and delete
	// it mid-restore. The prune skips at RETENTION_DAYS=0; the next
	// scheduled run prunes as usual.
	pod := &job.Spec.Template.Spec
	for _, cs := range [][]corev1.Container{pod.InitContainers, pod.Containers} {
		for i := range cs {
			for j := range cs[i].Env {
				if cs[i].Env[j].Name == "RETENTION_DAYS" {
					cs[i].Env[j] = corev1.EnvVar{Name: "RETENTION_DAYS", Value: "0"}
				}
			}
		}
	}
	suffix := fmt.Sprintf("-pre-%d", since.Unix())
	base := cj.Name
	if len(base)+len(suffix) > 63 {
		base = strings.TrimRight(base[:63-len(suffix)], "-.")
	}
	job.Name = base + suffix
	created, err := h.Kube.Clientset.BatchV1().Jobs(ns).Create(ctx, job, metav1.CreateOptions{})
	if err != nil {
		return nil, time.Time{}, "", fmt.Errorf("start pre-restore snapshot: %w", err)
	}
	return created, since, "", nil
}

// preRestoreKind is BackupObject.Kind for a dump a pre-restore snapshot wrote.
const preRestoreKind = "pre-restore"

func auditUsername(ctx context.Context) string {
	if c, ok := auth.ClaimsFromContext(ctx); ok && c != nil {
		if c.Username != "" {
			return c.Username
		}
		return c.UserID
	}
	return ""
}

// markPreRestoreDumps sets Kind on the items the addon's recorded
// pre-restore snapshots wrote. Best effort: without the records the dumps
// read as scheduled ones, as they did before.
func (h *BackupsHandler) markPreRestoreDumps(ctx context.Context, project, crName string, items []BackupObject) {
	if h.DB == nil || len(items) == 0 {
		return
	}
	snaps, err := h.DB.ListPreRestoreSnapshots(ctx, project, crName)
	if err != nil {
		h.Logger.Warn("backup: list pre-restore snapshots", "addon", crName, "err", err)
		return
	}
	applyPreRestoreMarks(items, snaps)
}

// applyPreRestoreMarks marks, for each snapshot, every item carrying the
// first stamp at or after its start: the snapshot's run stamps all its
// dumps (primary and per-database) alike. A stamp later than snapshotWait
// is a later run; that snapshot never landed.
func applyPreRestoreMarks(items []BackupObject, snaps []db.PreRestoreSnapshot) {
	stamps := make([]time.Time, len(items))
	for i, it := range items {
		m := backupStampRe.FindString(it.Key[strings.LastIndex(it.Key, "/")+1:])
		if m == "" {
			continue
		}
		if t, err := time.Parse(backupStampLayout, m); err == nil {
			stamps[i] = t
		}
	}
	for _, sn := range snaps {
		since := sn.Since.UTC().Truncate(time.Second)
		var first time.Time
		for _, t := range stamps {
			if !t.IsZero() && !t.Before(since) && !t.After(since.Add(snapshotWait)) && (first.IsZero() || t.Before(first)) {
				first = t
			}
		}
		if first.IsZero() {
			continue
		}
		for i := range items {
			if stamps[i].Equal(first) {
				items[i].Kind, items[i].RestoredKey, items[i].RestoredBy = preRestoreKind, sn.RestoredKey, sn.RestoredBy
			}
		}
	}
}

// SnapshotAddon runs an addon's scheduled backup now. It returns the Job, or
// why there can't be one.
func (h *BackupsHandler) SnapshotAddon(ctx context.Context, ns string, a *kube.KusoAddon) (string, string, error) {
	job, _, why, err := h.startPreRestoreSnapshot(ctx, ns, a)
	if err != nil || job == nil {
		return "", strings.TrimPrefix(why, "no pre-restore snapshot: "), err
	}
	return job.Name, "", nil
}

// snapshotWaitShell blocks until the pre-restore snapshot's manifest for
// SNAP_SERIES (the name after the stamp, e.g. ".db-orders.sql.gz.manifest.json")
// stamped at or after SNAP_SINCE appears under SNAP_PREFIX. A postgres run
// uploads the primary dump first and each other database after it, so
// waiting for any manifest let a per-database restore start before that
// database's undo copy existed (BLOB-4). Empty SNAP_SERIES (a key with no
// stamp) waits for any manifest. When SNAP_DB names a database the server
// doesn't have yet there is nothing to save, so the primary series is
// enough; if that can't be checked, the gate keeps waiting for SNAP_DB's
// own dump. If the manifest never appears, the init container fails and
// the restore never touches the database.
const snapshotWaitShell = `
set -eu
if [ -n "${SNAP_DB:-}" ]; then
  # Prints a line when SNAP_DB exists, nothing when it doesn't; fails when
  # the server can't be asked. mysql is asked as the account the backup dumps
  # with: the app user is not shown a database it was never granted.
  have_db() {
    if [ -n "${MYSQL_HOST:-}" ]; then
      _u="${MYSQL_USER}"; _p="${MYSQL_PASSWORD}"
      if [ -n "${MYSQL_ADMIN_USER:-}" ]; then _u="${MYSQL_ADMIN_USER}"; _p="${MYSQL_ADMIN_PASSWORD}"; fi
      _dbs=$(MYSQL_PWD="${_p}" mysql --skip-ssl-verify-server-cert -N -B -h "${MYSQL_HOST}" -u "${_u}" -e "SHOW DATABASES" 2>/dev/null) || return 1
      printf '%s\n' "${_dbs}" | grep -xF -e "${SNAP_DB}" || true
      return 0
    fi
    printf '%s\n' "SELECT 1 FROM pg_database WHERE datname = :'db'" \
      | PGPASSWORD="${POSTGRES_PASSWORD}" PGOPTIONS="-c search_path=pg_catalog" psql -h "${POSTGRES_HOST}" -U "${POSTGRES_USER}" -d "${POSTGRES_DB}" -v db="${SNAP_DB}" -tA 2>/dev/null
  }
  _i=0
  until _have=$(have_db); do
    _i=$((_i+1))
    if [ "${_i}" -ge 30 ]; then _have=unknown; break; fi
    sleep 2
  done
  if [ -z "${_have}" ]; then
    echo "==> database ${SNAP_DB} does not exist yet: nothing to save beyond the primary dump"
    SNAP_SERIES="${SNAP_PRIMARY_SERIES}"
  fi
fi
_end=$(( $(date +%s) + SNAP_WAIT_SECONDS ))
echo "==> waiting for the pre-restore snapshot under s3://${BUCKET}/${SNAP_PREFIX} (stamped >= ${SNAP_SINCE}, series ${SNAP_SERIES:-any})"
while :; do
  _hit=$(aws s3 ls --endpoint-url "${S3_ENDPOINT}" "s3://${BUCKET}/${SNAP_PREFIX}" 2>/dev/null \
    | awk -v s="${SNAP_SINCE}" -v series="${SNAP_SERIES:-}" '{ sub(/^[^ ]+ +[^ ]+ +[0-9]+ /, "") } /\.manifest\.json$/ && substr($0, 1, 16) >= s && (series == "" || substr($0, 17) == series) { print; exit }' || true)
  if [ -n "${_hit}" ]; then echo "==> pre-restore snapshot saved: ${SNAP_PREFIX}${_hit}"; exit 0; fi
  if [ "$(date +%s)" -ge "${_end}" ]; then
    echo "==> pre-restore snapshot did not complete in time; the database was NOT touched. Check the snapshot Job, or retry with skipSnapshot (CLI --skip-snapshot)." >&2
    exit 1
  fi
  sleep 10
done
`

// snapshotSeries returns the manifest name, minus its stamp, that the
// pre-restore snapshot writes for the data a restore of key overwrites:
// the same series as key ("" when key carries no stamp). siblingDB is the
// database of a per-database dump.
func snapshotSeries(key, siblingDB string) string {
	if siblingDB != "" {
		return ".db-" + dbKeyEscape.Replace(siblingDB) + ".sql.gz.manifest.json"
	}
	base := key[strings.LastIndex(key, "/")+1:]
	if m := backupStampRe.FindString(base); m == "" || m == base {
		return ""
	}
	return base[len(backupStampLayout):] + ".manifest.json"
}

// snapshotWaitContainer is the restore Job's init container gating the
// restore on its snapshot. series is snapshotSeries of the restored key;
// siblingDB, when set, is the database a per-database dump restores into,
// and connEnv the destination's connection, used to check whether that
// database exists yet.
func snapshotWaitContainer(s3Secret, bucketOverride, prefix string, since time.Time, series, siblingDB string, connEnv []corev1.EnvVar) corev1.Container {
	env := append([]corev1.EnvVar{
		{Name: "SNAP_PREFIX", Value: prefix},
		{Name: "SNAP_SINCE", Value: since.UTC().Format(backupStampLayout)},
		literalEnv("SNAP_SERIES", series),
		{Name: "SNAP_WAIT_SECONDS", Value: fmt.Sprintf("%d", int(snapshotWait.Seconds()))},
	}, restoreS3EnvFrom(s3Secret, bucketOverride)...)
	if siblingDB != "" {
		env = append(env,
			literalEnv("SNAP_DB", siblingDB),
			corev1.EnvVar{Name: "SNAP_PRIMARY_SERIES", Value: ".sql.gz.manifest.json"},
		)
		env = append(env, connEnv...)
	}
	return corev1.Container{
		Name:            "wait-snapshot",
		Image:           backup.Image(),
		ImagePullPolicy: backup.ImagePullPolicy(backup.Image()),
		Command:         []string{"sh", "-c"},
		Args:            []string{snapshotWaitShell},
		Env:             env,
	}
}

// backupStampLayout is the YYYYMMDDTHHMMSSZ stamp every backup key starts with.
const backupStampLayout = "20060102T150405Z"

// createRestoreKeyCopy writes the copied backup key Secret owned by the
// restore Job from the start, so it is garbage-collected with the Job even
// if kuso-server dies right after (DB-9). The Job's env refers to it
// non-optionally, so the pod waits for it rather than starting keyless.
func (h *BackupsHandler) createRestoreKeyCopy(ctx context.Context, job *batchv1.Job, project, val string) error {
	sec := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name: job.Name + "-key", Namespace: job.Namespace,
			Labels: map[string]string{kube.LabelProject: project},
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "batch/v1", Kind: "Job", Name: job.Name, UID: job.UID,
			}},
		},
		Data: map[string][]byte{backup.KeySecretKey: []byte(val)},
	}
	_, err := h.Kube.Clientset.CoreV1().Secrets(job.Namespace).Create(ctx, sec, metav1.CreateOptions{})
	return err
}
