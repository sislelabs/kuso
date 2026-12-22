package addons

import (
	"context"
	"fmt"
	"slices"
	"strconv"

	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"kuso/server/internal/kube"
	"kuso/server/internal/pitr"
)

// UpgradeTarget describes the addon a Postgres is copied into.
type UpgradeTarget struct {
	Name    string
	Version string
	// Variant, Size and StorageSize: nil = the source's.
	Variant     *string
	Size        *string
	StorageSize *string
	// Annotations are stamped on the new CR.
	Annotations map[string]string
}

// UpgradeUnsupported says why an addon can't be copied into a new one by
// `addon upgrade`, "" when it can.
func UpgradeUnsupported(a *kube.KusoAddon) string {
	switch {
	case a.Spec.Kind != "postgres":
		return "addon upgrade supports postgres addons only (this is " + a.Spec.Kind + ")"
	case a.Spec.External != nil && a.Spec.External.SecretName != "":
		return "this is an external database; upgrade it with its provider"
	case a.Spec.UseInstanceAddon != "":
		return "this database lives on the shared instance server, which is not upgraded per addon"
	case a.Spec.Project == pitr.InstanceProject || a.Labels[kube.LabelProject] == pitr.InstanceProject:
		return "addon upgrade does not cover the shared instance server"
	case a.Spec.HA:
		return "addon upgrade does not cover HA (CloudNativePG) postgres"
	case a.Labels[kube.LabelEnv] != "":
		return "this addon belongs to the " + a.Labels[kube.LabelEnv] + " environment; upgrade its source and recreate the environment"
	}
	return ""
}

// AddUpgradeTarget creates the addon src is copied into: src's settings with
// another version, variant or size, its own password, and mounted nowhere.
func (s *Service) AddUpgradeTarget(ctx context.Context, project string, src *kube.KusoAddon, t UpgradeTarget) (*kube.KusoAddon, error) {
	if why := UpgradeUnsupported(src); why != "" {
		return nil, fmt.Errorf("%w: %s", ErrInvalid, why)
	}
	if t.Version == "" {
		t.Version = strconv.Itoa(pitr.Major(src))
	}
	major, err := strconv.Atoi(t.Version)
	if err != nil || major < 16 || major > 18 {
		return nil, fmt.Errorf("%w: version must be 16, 17 or 18 (got %q)", ErrInvalid, t.Version)
	}
	if major < pitr.Major(src) {
		return nil, fmt.Errorf("%w: %s runs Postgres %d; a copy can't go back to %d", ErrInvalid, ShortName(project, src.Name), pitr.Major(src), major)
	}
	req := CreateAddonRequest{
		Name: t.Name, Kind: "postgres", Version: t.Version, Size: src.Spec.Size, StorageSize: src.Spec.StorageSize,
		Database: src.Spec.Database, Variant: src.Spec.Variant, TLS: src.Spec.TLS, Placement: src.Spec.Placement,
		ExtraAnnotations: t.Annotations, upgradeFrom: src,
	}
	if p := src.Spec.Pooler; p != nil && p.Enabled {
		pooler := *p
		pooler.InstancePooler = false
		req.Pooler = &pooler
	}
	if t.Variant != nil {
		req.Variant = *t.Variant
	}
	if t.Size != nil {
		req.Size = *t.Size
	}
	if t.StorageSize != nil {
		req.StorageSize = *t.StorageSize
	}
	return s.Add(ctx, project, req)
}

// carryUpgrade copies the settings Add takes no request field for. PITR and
// public endpoints stay behind: both belong to the source's data.
func carryUpgrade(spec *kube.KusoAddonSpec, src *kube.KusoAddon) {
	spec.Resources = src.Spec.Resources
	if b := src.Spec.Backup; b != nil {
		spec.Backup = &kube.KusoBackup{Schedule: b.Schedule, RetentionDays: b.RetentionDays, Bucket: b.Bucket}
	}
}

// DiskBytes is the disk size the chart renders for spec, 0 when unparseable.
func DiskBytes(spec kube.KusoAddonSpec) int64 {
	q, err := effectiveStorage(spec.Size, spec.StorageSize)
	if err != nil {
		return 0
	}
	return q.Value()
}

// UpgradeBlockers lists what makes moving every service from src to another
// addon unsafe. An environment with its own copy of src pairs it with src by
// name; once services subscribe to the other addon, that environment would
// mount production's.
func (s *Service) UpgradeBlockers(ctx context.Context, project string, src *kube.KusoAddon) ([]string, error) {
	ns := s.nsFor(ctx, project)
	all, err := s.listLive(ctx, project)
	if err != nil {
		return nil, err
	}
	envs, err := s.Kube.ListKusoEnvironmentsByLabels(ctx, ns, map[string]string{kube.LabelProject: project})
	if err != nil {
		return nil, fmt.Errorf("list environments: %w", err)
	}
	conn := connSecretName(src.Name)
	var out []string
	for i := range all {
		a := &all[i]
		scope := a.Labels[kube.LabelEnv]
		if scope == "" || a.Spec.Kind != src.Spec.Kind || cloneSourceConnFor(a, project, scope) != conn {
			continue
		}
		out = append(out, fmt.Sprintf("environment %s has its own copy of it (%s); close or delete that environment, and recreate it after the switch", scope, ShortName(project, a.Name)))
	}
	for i := range envs {
		e := &envs[i]
		if slices.Contains(ExcludedAddonConns(e.Annotations), conn) {
			out = append(out, fmt.Sprintf("environment %s deliberately leaves it out; after a switch that choice would no longer apply", e.Name))
			continue
		}
		reads := envReadsConn(e.Spec.EnvFromSecrets, e.Spec.EnvVars, conn)
		for _, v := range e.Spec.EnvVars {
			if slices.Contains(e.Spec.EnvOverrides, v.Name) && envReadsConn(nil, []kube.KusoEnvVar{v}, conn) {
				out = append(out, fmt.Sprintf("environment %s pins %s to it; unset that variable first", e.Name, v.Name))
			}
		}
		if reads {
			if _, withheld := WithholdProductionConns([]string{conn}, nil, all, e.Labels[kube.LabelEnv], IsPreviewEnv(e), OwnsAddons(e.Annotations)); len(withheld) > 0 {
				out = append(out, fmt.Sprintf("environment %s shares it while using its own copies of other addons, so it would not get the new one; delete that environment, and recreate it after the switch", e.Name))
			}
		}
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}

// EnvsReading names the environments that read an addon's connection.
func (s *Service) EnvsReading(ctx context.Context, project, addonCR string) ([]string, error) {
	envs, err := s.Kube.ListKusoEnvironmentsByLabels(ctx, s.nsFor(ctx, project), map[string]string{kube.LabelProject: project})
	if err != nil {
		return nil, fmt.Errorf("list environments: %w", err)
	}
	var out []string
	for i := range envs {
		if envReadsConn(envs[i].Spec.EnvFromSecrets, envs[i].Spec.EnvVars, connSecretName(addonCR)) {
			out = append(out, envs[i].Name)
		}
	}
	slices.Sort(out)
	return out, nil
}

const readOnlyShell = `set -e
p() { PGOPTIONS="-c search_path=pg_catalog" psql -X -v ON_ERROR_STOP=1 -h /var/run/postgresql -U "$1" -d "$2" -tAq; }
if [ "$3" = on ]; then
p "$1" "$2" <<'SQL'
SET default_transaction_read_only = off;
SELECT format('ALTER DATABASE %I SET default_transaction_read_only = on', current_database()) \gexec
SELECT count(pg_terminate_backend(pid)) FROM pg_stat_activity WHERE datname = current_database() AND pid <> pg_backend_pid() AND backend_type = 'client backend';
SQL
else
p "$1" "$2" <<'SQL'
SET default_transaction_read_only = off;
SELECT format('ALTER DATABASE %I RESET default_transaction_read_only', current_database()) \gexec
SELECT count(pg_terminate_backend(pid)) FROM pg_stat_activity WHERE datname = current_database() AND pid <> pg_backend_pid() AND backend_type = 'client backend';
SQL
fi
`

// SetReadOnly makes new transactions in the addon's database read-only, or
// writable again, and disconnects its clients so it takes effect at once.
func (s *Service) SetReadOnly(ctx context.Context, ns, fqn string, on bool) error {
	sec := s.connSecretData(ctx, ns, connSecretName(fqn))
	db := string(sec["POSTGRES_DB"])
	if db == "" {
		return fmt.Errorf("%w: connection Secret of %s names no database", ErrConflict, fqn)
	}
	pod, user, err := s.postgresExecTarget(ctx, ns, fqn, "kuso")
	if err != nil {
		return err
	}
	mode := "off"
	if on {
		mode = "on"
	}
	if _, stderr, err := s.execInPod(ctx, ns, pod, "postgres", []string{"sh", "-c", readOnlyShell, "sh", user, db, mode}); err != nil {
		return fmt.Errorf("set %s read-only %s: %w: %s", fqn, mode, err, stderr)
	}
	return nil
}

// SetStandby marks an addon as one no service gets by default, or clears it.
func (s *Service) SetStandby(ctx context.Context, ns, fqn string, on bool) error {
	_, err := s.Kube.UpdateKusoAddonWithRetry(ctx, ns, fqn, func(a *kube.KusoAddon) error {
		if !on {
			delete(a.Annotations, kube.AnnotationStandby)
			return nil
		}
		if a.Annotations == nil {
			a.Annotations = map[string]string{}
		}
		a.Annotations[kube.AnnotationStandby] = "true"
		return nil
	})
	if apierrors.IsNotFound(err) {
		return fmt.Errorf("%w: addon %s", ErrNotFound, fqn)
	}
	return err
}
