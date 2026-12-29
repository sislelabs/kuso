package addons

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"kuso/server/internal/addonop"
	"kuso/server/internal/kube"
	"kuso/server/internal/pitr"
)

// SetPITR turns continuous WAL archiving of a postgres addon on
// or off. The caller has checked that backup storage is configured. Turning
// it off leaves the archived objects to retention and marks the database
// for cleanup (pitr.Watcher).
func (s *Service) SetPITR(ctx context.Context, project, name string, enabled bool) (*kube.KusoAddon, error) {
	ns := s.nsFor(ctx, project)
	_, done, err := s.beginOp(ctx, ns, addonCRName(project, name), addonop.PITR, addonop.StartTTL)
	if err != nil {
		return nil, err
	}
	defer done()
	updated, err := s.Kube.UpdateKusoAddonWithRetry(ctx, ns, addonCRName(project, name), func(a *kube.KusoAddon) error {
		if !addonOwnedByProject(a, project) {
			return fmt.Errorf("%w: addon %s/%s", ErrNotFound, project, name)
		}
		if enabled {
			if why := pitr.Unsupported(a); why != "" {
				return fmt.Errorf("%w: %s", ErrInvalid, why)
			}
		}
		was := a.PITREnabled()
		if !enabled && (a.Spec.Backup == nil || a.Spec.Backup.PITR == nil) {
			return nil
		}
		if a.Spec.Backup == nil {
			a.Spec.Backup = &kube.KusoBackup{RetentionDays: DefaultBackupRetentionDays}
		}
		a.Spec.Backup.PITR = &kube.KusoBackupPITR{Enabled: enabled}
		if a.Annotations == nil {
			a.Annotations = map[string]string{}
		}
		switch {
		case enabled:
			delete(a.Annotations, pitr.CleanupAnnotation)
			if !was {
				a.Annotations[pitr.EnabledAtAnnotation] = time.Now().UTC().Format(time.RFC3339)
			}
		case was:
			a.Annotations[pitr.CleanupAnnotation] = "pending"
			delete(a.Annotations, pitr.EnabledAtAnnotation)
		}
		return nil
	})
	if apierrors.IsNotFound(err) {
		return nil, fmt.Errorf("%w: addon %s/%s", ErrNotFound, project, name)
	}
	if err != nil {
		return nil, fmt.Errorf("set point-in-time recovery: %w", err)
	}
	return updated, nil
}

// restoreSource is what a restored copy must share with its source: the
// data directory decides the database name and which roles exist.
type restoreSource struct {
	from    kube.KusoAddonRestoreFrom
	appRole bool
	spec    kube.KusoAddonSpec
}

func (r *restoreSource) apply(spec *kube.KusoAddonSpec) {
	from := r.from
	spec.RestoreFrom = &from
	spec.AppRole = r.appRole
	spec.Resources = r.spec.Resources
	spec.Backup = nil
	if b := r.spec.Backup; b != nil && (b.Schedule != "" || b.Bucket != "") {
		spec.Backup = &kube.KusoBackup{Schedule: b.Schedule, RetentionDays: b.RetentionDays, Bucket: b.Bucket}
	}
}

// AddRestored creates the addon a point-in-time restore fills: same engine
// version, size, placement and database as src (one server, also for an HA
// src), nothing subscribed to it,
// its own password, and WAL archiving off. Its disk is src's plus room for
// the stageBytes of archived WAL the restore unpacks next to the data.
func (s *Service) AddRestored(ctx context.Context, project, into string, src *kube.KusoAddon, from kube.KusoAddonRestoreFrom, stageBytes int64) (*kube.KusoAddon, error) {
	return s.addRestored(ctx, project, into, src, from, stageBytes, nil)
}

// AddRestoredCopy is AddRestored for a throwaway copy that belongs to the
// env scope in labels: it gets no backup schedule, and deleting it drops
// its data.
func (s *Service) AddRestoredCopy(ctx context.Context, project, into string, src *kube.KusoAddon, from kube.KusoAddonRestoreFrom, stageBytes int64, labels map[string]string) (*kube.KusoAddon, error) {
	if labels[kube.LabelEnv] == "" || labels[kube.LabelEnv] == "production" {
		return nil, fmt.Errorf("%w: a restored copy needs a non-production env label", ErrInvalid)
	}
	return s.addRestored(ctx, project, into, src, from, stageBytes, labels)
}

func (s *Service) addRestored(ctx context.Context, project, into string, src *kube.KusoAddon, from kube.KusoAddonRestoreFrom, stageBytes int64, labels map[string]string) (*kube.KusoAddon, error) {
	version := src.Spec.Version
	if version == "" {
		version = fmt.Sprint(pitr.Major(src)) // what the chart runs for an empty version
	}
	storage, err := restoreStorage(src, stageBytes)
	if err != nil {
		return nil, err
	}
	// An HA cluster's app role is no superuser either.
	rs := &restoreSource{from: from, appRole: restoredAppRole(src, from.TargetTime) || src.Spec.HA, spec: src.Spec}
	variant := src.Spec.Variant
	if src.Spec.HA {
		// The copy runs the official image, which has tags for a major only
		// where CloudNativePG's tags may say more.
		version = fmt.Sprint(pitr.Major(src))
		if s.haHasVector(ctx, s.nsFor(ctx, project), src.Name) {
			variant = "pgvector"
		}
	}
	if labels != nil {
		rs.spec.Backup = nil
	}
	return s.Add(ctx, project, CreateAddonRequest{
		Name: into, Kind: "postgres", Version: version, Size: src.Spec.Size, StorageSize: storage,
		Database: src.Spec.Database, TLS: src.Spec.TLS, Placement: src.Spec.Placement,
		Variant: variant, ImagePin: clonePin(src),
		Restore: rs, ExtraLabels: labels,
	})
}

// restoreStorage is src's storage size, grown by a quarter more than the
// staged WAL and rounded up to whole GiB; src's own value when nothing is
// staged.
func restoreStorage(src *kube.KusoAddon, stageBytes int64) (string, error) {
	if stageBytes <= 0 {
		return src.Spec.StorageSize, nil
	}
	q, err := effectiveStorage(src.Spec.Size, src.Spec.StorageSize)
	if err != nil {
		return "", err
	}
	const gi = int64(1) << 30
	total := q.Value() + stageBytes + stageBytes/4
	return fmt.Sprintf("%dGi", (total+gi-1)/gi), nil
}

// clonePin is the source's image pin for a copy of its data directory, whose
// extension objects need a library at least as new as the source's.
func clonePin(src *kube.KusoAddon) *kube.KusoAddonImagePin {
	if src.Spec.Variant == "" || src.Spec.ImagePin == nil {
		return nil
	}
	pin := *src.Spec.ImagePin
	return &pin
}

// restoredConns names the conn secrets of addons no service gets unasked.
func restoredConns(list []kube.KusoAddon) map[string]bool {
	out := map[string]bool{}
	for i := range list {
		if !list[i].AutoMounts() {
			out[connSecretName(list[i].Name)] = true
		}
	}
	return out
}

// AutoMountConnSecrets is ConnSecretsForProject without the addons a
// service must ask for (AutoMounts).
func (s *Service) AutoMountConnSecrets(ctx context.Context, project string) ([]string, error) {
	list, err := s.listProjectScoped(ctx, project)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(list))
	for i := range list {
		if list[i].AutoMounts() {
			out = append(out, connSecretName(list[i].Name))
		}
	}
	slices.Sort(out)
	return out, nil
}

// pitrCleanupShell resets max_slot_wal_keep_size only while it still holds
// the value the archiver recorded writing. It runs in the postgres container as its superuser. Both
// steps tolerate having been done already. On an HA addon the setting and the
// pg_hba line are the chart's, and nothing here matches them.
const pitrCleanupShell = `set -e
p() { PGOPTIONS="-c search_path=pg_catalog" psql -X -v ON_ERROR_STOP=1 -h "${PGHOST:-/var/run/postgresql}" -U "$1" -d postgres -tAq; }
p "$1" <<'SQL'
SELECT pg_terminate_backend(active_pid) FROM pg_replication_slots WHERE slot_name = 'kuso_pitr' AND active;
SELECT pg_sleep(1);
SELECT pg_drop_replication_slot(slot_name) FROM pg_replication_slots WHERE slot_name = 'kuso_pitr';
SELECT 'ALTER SYSTEM RESET max_slot_wal_keep_size' FROM pg_roles WHERE rolname = 'kuso_pitr' AND pg_size_bytes(current_setting('max_slot_wal_keep_size')) = pg_size_bytes(substring(shobj_description(oid, 'pg_authid') FROM '^kuso max_slot_wal_keep_size=([0-9]+MB)$')) \gexec
SELECT 'DROP OWNED BY kuso_pitr' WHERE EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'kuso_pitr') \gexec
SELECT 'DROP ROLE kuso_pitr' WHERE EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'kuso_pitr') \gexec
SQL
f="$PGDATA/pg_hba.conf"
if grep -q '# kuso-pitr$' "$f"; then cp -p "$f" "$f.kuso" && grep -v '# kuso-pitr$' "$f" > "$f.kuso" && sync && mv -f "$f.kuso" "$f"; fi
echo 'SELECT pg_reload_conf();' | p "$1"
`

// CleanupPITR undoes what the archiver set up in the database.
func (s *Service) CleanupPITR(ctx context.Context, ns, fqn string) error {
	pod, user, err := s.postgresExecTarget(ctx, ns, fqn, "kuso")
	if err != nil {
		return err
	}
	if _, stderr, err := s.execInPod(ctx, ns, pod, "postgres", []string{"sh", "-c", pitrCleanupShell, "sh", user}); err != nil {
		return fmt.Errorf("drop replication role and slot: %w: %s", err, stderr)
	}
	return nil
}

// haHasVector reports whether the addon's database uses pgvector, which
// CloudNativePG's image has and the official one lacks. False when the
// cluster can't be asked; the restore's log then names the missing library.
func (s *Service) haHasVector(ctx context.Context, ns, fqn string) bool {
	db := string(s.connSecretData(ctx, ns, connSecretName(fqn))["POSTGRES_DB"])
	pod, _, err := s.postgresExecTarget(ctx, ns, fqn, "kuso")
	if err != nil || db == "" {
		return false
	}
	out, _, err := s.execInPod(ctx, ns, pod, "postgres", []string{"sh", "-c",
		`PGDATABASE="$1" PGOPTIONS="-c search_path=pg_catalog" psql -X -v ON_ERROR_STOP=1 -h "${PGHOST:-/var/run/postgresql}" -U postgres -tAqc "SELECT 1 FROM pg_extension WHERE extname = 'vector'"`, "sh", db})
	return err == nil && strings.TrimSpace(out) == "1"
}
