package handlers

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
	"golang.org/x/sync/errgroup"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"kuso/server/internal/addons"
	"kuso/server/internal/audit"
	"kuso/server/internal/backup"
	"kuso/server/internal/kube"
	"kuso/server/internal/pitr"
	"kuso/server/internal/volbackup"
)

// Backups of a deleted project or addon, and a live addon's same-name
// predecessor's dumps, stay in the bucket (nothing deletes them on purge,
// on purpose: the bucket is the only off-cluster copy). These two admin
// endpoints make them visible and removable explicitly, with an audit
// entry, instead of retained forever unseen.
//
//	GET  /api/admin/backups/orphans
//	POST /api/admin/backups/orphans/purge {project, addon, confirm}

// BackupOrphan is one prefix holding objects no live addon owns.
type BackupOrphan struct {
	Project string `json:"project"`
	// Addon is ".volumes/<environment>" for service volume backups.
	Addon string `json:"addon"`
	// Reason: "addon-deleted" or "environment-deleted" (no live owner of
	// that name in that project), or "predecessor" (objects older than the
	// live owner that its marker doesn't claim).
	Reason  string    `json:"reason"`
	Objects int       `json:"objects"`
	Bytes   int64     `json:"bytes"`
	Newest  time.Time `json:"newest"`
}

type orphanS3 interface {
	s3.ListObjectsV2APIClient
	s3ObjectReader
	DeleteObjects(ctx context.Context, in *s3.DeleteObjectsInput, opts ...func(*s3.Options)) (*s3.DeleteObjectsOutput, error)
}

// orphanScanner resolves whether a project/addon prefix has a live owner.
// Split out so the decision is testable without a cluster.
type orphanScanner struct {
	cli    orphanS3
	bucket string
	// owner returns the ownership rule of the live addon, ok=false when
	// no live addon owns the prefix, skip=true when the prefix must not
	// be touched (the addon writes to its own bucket).
	owner func(ctx context.Context, project, addon string) (own backupOwnership, ok, skip bool, err error)
}

func (s orphanScanner) childPrefixes(ctx context.Context, prefix string) ([]string, error) {
	var out []string
	p := s3.NewListObjectsV2Paginator(s.cli, &s3.ListObjectsV2Input{Bucket: aws.String(s.bucket), Prefix: aws.String(prefix), Delimiter: aws.String("/")})
	for p.HasMorePages() {
		page, err := p.NextPage(ctx)
		if err != nil {
			return nil, err
		}
		for _, cp := range page.CommonPrefixes {
			name := strings.TrimSuffix(strings.TrimPrefix(aws.ToString(cp.Prefix), prefix), "/")
			if name != "" {
				out = append(out, name)
			}
		}
	}
	return out, nil
}

// eachObject calls every visitor with each object under prefix.
func (s orphanScanner) eachObject(ctx context.Context, prefix string, visit ...func(s3types.Object)) error {
	p := s3.NewListObjectsV2Paginator(s.cli, &s3.ListObjectsV2Input{Bucket: aws.String(s.bucket), Prefix: aws.String(prefix)})
	for p.HasMorePages() {
		page, err := p.NextPage(ctx)
		if err != nil {
			return err
		}
		for _, o := range page.Contents {
			for _, v := range visit {
				v(o)
			}
		}
	}
	return nil
}

// orphanKeys lists the keys under project/addon/ no live addon owns. The
// visitors in also see every object of the same listing.
func (s orphanScanner) orphanKeys(ctx context.Context, project, addon string, also ...func(s3types.Object)) (keys []string, orphan BackupOrphan, err error) {
	orphan = BackupOrphan{Project: project, Addon: addon}
	prefix := project + "/" + addon + "/"
	own, live, skip, err := s.owner(ctx, project, addon)
	if err != nil {
		return nil, orphan, err
	}
	if skip {
		if len(also) > 0 {
			err = s.eachObject(ctx, prefix, also...)
		}
		return nil, orphan, err
	}
	orphan.Reason = "predecessor"
	_, isVolumes := volumeOrphanEnv(addon)
	if !live {
		orphan.Reason = "addon-deleted"
		if isVolumes {
			orphan.Reason = "environment-deleted"
		}
	}
	err = s.eachObject(ctx, prefix, append(also, func(o s3types.Object) {
		key := aws.ToString(o.Key)
		stampPrefix := prefix
		if isVolumes {
			stampPrefix = key[:strings.LastIndex(key, "/")+1]
		}
		if !isAddonBackupKey(stampPrefix, key) {
			return
		}
		taken := backupObjectTime(stampPrefix, key, aws.ToTime(o.LastModified))
		if live && (isOwnerMarkerKey(key) || own.owns(taken)) {
			return
		}
		keys = append(keys, key)
		orphan.Objects++
		orphan.Bytes += aws.ToInt64(o.Size)
		if taken.After(orphan.Newest) {
			orphan.Newest = taken
		}
	})...)
	if err != nil {
		return nil, orphan, err
	}
	return keys, orphan, nil
}

// isAddonBackupKey reports whether the addon CronJobs, the volume backups, the
// WAL archiver or kuso-server wrote key under prefix. Anything else in the
// bucket is somebody else's: a control-plane dump under a custom prefix
// (<prefix>/daily/01.sql.gz) looked like a deleted project's addon.
func isAddonBackupKey(prefix, key string) bool {
	rest := strings.TrimPrefix(key, prefix)
	return backupStampRe.MatchString(rest) || strings.HasPrefix(rest, ".") || pitr.IsArchiveKey(prefix, key)
}

// reservedBackupProject: instance-addon, control-plane and kuso-meta
// prefixes are never offered for purge (the kuso- project prefix is
// reserved, so no tenant project can live there).
func reservedBackupProject(p string) bool { return strings.HasPrefix(p, "kuso-") }

// droppedDBSeriesLag: a per-database series whose newest dump trails the
// prefix's newest dump by more than this is no longer being dumped. The
// backup runs nightly, so two missed runs.
const droppedDBSeriesLag = 48 * time.Hour

var dbSeriesRe = regexp.MustCompile(`^\d{8}T\d{6}Z\.db-(.+?)\.sql\.gz(\.manifest\.json)?$`)

// dbSeriesTally finds the per-database series (<ts>.db-<db>.sql.gz)
// under one addon prefix that stopped while the addon kept being dumped:
// the database was dropped (a preview or env clone, seeded from
// production) or its dump keeps failing. Instance prefixes are included,
// since that is where tenant series live. The backup Job's prune ages a
// dropped series out after retention; this makes it visible until then.
// Report-only: purge acts on whole orphaned addon prefixes.
type dbSeriesTally struct {
	project, addon string
	series         map[string]*BackupOrphan
	newest         time.Time
}

func (t *dbSeriesTally) visit(o s3types.Object) {
	key, prefix := aws.ToString(o.Key), t.project+"/"+t.addon+"/"
	if pitr.IsArchiveKey(prefix, key) {
		return // written every minute; says nothing about dumps
	}
	taken := backupObjectTime(prefix, key, aws.ToTime(o.LastModified))
	if taken.After(t.newest) {
		t.newest = taken
	}
	m := dbSeriesRe.FindStringSubmatch(strings.TrimPrefix(key, prefix))
	if m == nil {
		return
	}
	name := dbKeyUnescape.Replace(m[1])
	b := t.series[name]
	if b == nil {
		b = &BackupOrphan{Project: t.project, Addon: t.addon, Reason: "database-not-dumped:" + name}
		if t.series == nil {
			t.series = map[string]*BackupOrphan{}
		}
		t.series[name] = b
	}
	b.Objects++
	b.Bytes += aws.ToInt64(o.Size)
	if taken.After(b.Newest) {
		b.Newest = taken
	}
}

func (t *dbSeriesTally) dropped() []BackupOrphan {
	var out []BackupOrphan
	for _, b := range t.series {
		if t.newest.Sub(b.Newest) > droppedDBSeriesLag {
			out = append(out, *b)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Reason < out[j].Reason })
	return out
}

// orphanScanParallel is how many prefixes a scan lists at once. One after
// the other took 50 s on a 32-project bucket, and a client waits 60 s.
const orphanScanParallel = 16

func (s orphanScanner) scan(ctx context.Context) ([]BackupOrphan, error) {
	projects, err := s.childPrefixes(ctx, "")
	if err != nil {
		return nil, err
	}
	// The addons of each project, a volume prefix as ".volumes/<env>".
	owners, err := eachParallel(ctx, projects, func(ctx context.Context, p string) ([][2]string, error) {
		names, err := s.childPrefixes(ctx, p+"/")
		if err != nil {
			return nil, err
		}
		var out [][2]string
		for _, a := range names {
			if a != backup.VolumeSegment() {
				out = append(out, [2]string{p, a})
				continue
			}
			if reservedBackupProject(p) {
				continue
			}
			envs, err := s.childPrefixes(ctx, p+"/"+a+"/")
			if err != nil {
				return nil, err
			}
			for _, e := range envs {
				out = append(out, [2]string{p, a + "/" + e})
			}
		}
		return out, nil
	})
	if err != nil {
		return nil, err
	}
	found, err := eachParallel(ctx, slices.Concat(owners...), func(ctx context.Context, o [2]string) ([]BackupOrphan, error) {
		out, err := s.scanPrefix(ctx, o[0], o[1])
		if err != nil {
			return nil, fmt.Errorf("%s/%s: %w", o[0], o[1], err)
		}
		return out, nil
	})
	if err != nil {
		return nil, err
	}
	return append([]BackupOrphan{}, slices.Concat(found...)...), nil
}

// scanPrefix reports what one addon or volume prefix holds that nothing live
// owns, in one listing.
func (s orphanScanner) scanPrefix(ctx context.Context, project, addon string) ([]BackupOrphan, error) {
	t := &dbSeriesTally{project: project, addon: addon}
	if reservedBackupProject(project) {
		err := s.eachObject(ctx, project+"/"+addon+"/", t.visit)
		return t.dropped(), err
	}
	var also []func(s3types.Object)
	if _, isVolumes := volumeOrphanEnv(addon); !isVolumes {
		also = append(also, t.visit)
	}
	_, o, err := s.orphanKeys(ctx, project, addon, also...)
	if err != nil {
		return nil, err
	}
	out := t.dropped()
	if o.Objects > 0 {
		out = append(out, o)
	}
	return out, nil
}

// eachParallel runs fn over in, orphanScanParallel at a time, and returns the
// results in in's order. The first error stops the rest.
func eachParallel[T, R any](ctx context.Context, in []T, fn func(context.Context, T) (R, error)) ([]R, error) {
	out := make([]R, len(in))
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(orphanScanParallel)
	for i, v := range in {
		g.Go(func() (err error) {
			out[i], err = fn(gctx, v)
			return err
		})
	}
	return out, g.Wait()
}

func (s orphanScanner) purge(ctx context.Context, keys []string) (int, error) {
	deleted := 0
	for start := 0; start < len(keys); start += 1000 {
		end := min(start+1000, len(keys))
		ids := make([]s3types.ObjectIdentifier, 0, end-start)
		for _, k := range keys[start:end] {
			ids = append(ids, s3types.ObjectIdentifier{Key: aws.String(k)})
		}
		out, err := s.cli.DeleteObjects(ctx, &s3.DeleteObjectsInput{
			Bucket: aws.String(s.bucket),
			Delete: &s3types.Delete{Objects: ids, Quiet: aws.Bool(true)},
		})
		if err != nil {
			return deleted, err
		}
		if len(out.Errors) > 0 {
			return deleted + (end - start - len(out.Errors)), fmt.Errorf("%d objects failed to delete, first: %s", len(out.Errors), aws.ToString(out.Errors[0].Message))
		}
		deleted += end - start
	}
	return deleted, nil
}

func (h *BackupsHandler) orphanScanner(ctx context.Context) (orphanScanner, error) {
	cli, bucket, err := h.s3Client(ctx)
	if err != nil {
		return orphanScanner{}, err
	}
	return orphanScanner{cli: cli, bucket: bucket, owner: func(ctx context.Context, project, addon string) (backupOwnership, bool, bool, error) {
		if env, ok := volumeOrphanEnv(addon); ok {
			t, err := h.volumeEnvTarget(ctx, project, env)
			if apierrors.IsNotFound(err) {
				return backupOwnership{}, false, false, nil
			}
			if err != nil {
				return backupOwnership{}, false, false, err
			}
			return h.volumeOwnership(ctx, cli, bucket, t), true, false, nil
		}
		cr, _, err := h.ownedAddon(ctx, project, addon)
		if errors.Is(err, addons.ErrNotFound) {
			return backupOwnership{}, false, false, nil
		}
		if err != nil {
			return backupOwnership{}, false, false, err
		}
		if cr.Name != addon || cr.BackupBucket("") != "" {
			// A short-name alias of a live CR, or an addon that backs up
			// elsewhere: leave its objects alone.
			return backupOwnership{}, true, true, nil
		}
		return h.addonBackupOwnership(ctx, cli, bucket, project+"/"+addon+"/", cr), true, false, nil
	}}, nil
}

// RetainedBackups lists the addon prefixes holding backups under a
// project name. Called for a project that doesn't exist (create), so
// every hit is a deleted predecessor's.
func (h *BackupsHandler) RetainedBackups(ctx context.Context, project string) ([]string, error) {
	if reservedBackupProject(project) {
		return nil, nil
	}
	cli, bucket, err := h.s3Client(ctx)
	if errors.Is(err, errBackupNotConfigured) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	names, err := orphanScanner{cli: cli, bucket: bucket}.childPrefixes(ctx, project+"/")
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(names))
	for _, n := range names {
		out = append(out, "backups s3://"+bucket+"/"+project+"/"+n+"/")
	}
	return out, nil
}

func (h *BackupsHandler) ListOrphanBackups(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	sc, err := h.orphanScanner(ctx)
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	out, err := sc.scan(ctx)
	if err != nil {
		h.Logger.Error("backup: scan orphans", "err", err)
		writeErr(w, http.StatusBadGateway, "scan failed: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// volumeOrphanEnv returns the env CR of a volume backup prefix, which orphans
// name as the addon ".volumes/<env>".
func volumeOrphanEnv(addon string) (string, bool) {
	env, ok := strings.CutPrefix(addon, backup.VolumeSegment()+"/")
	return env, ok && env != ""
}

// volumeEnvTarget reads the live env CR of a volume prefix.
func (h *BackupsHandler) volumeEnvTarget(ctx context.Context, project, env string) (volbackup.Target, error) {
	e, err := h.Kube.GetKusoEnvironment(ctx, h.projectNamespace(ctx, project), env)
	if err != nil {
		return volbackup.Target{}, err
	}
	if e.Spec.Project != project {
		return volbackup.Target{}, apierrors.NewNotFound(kube.GVREnvironments.GroupResource(), env)
	}
	return volbackup.Target{Project: project, Env: e}, nil
}

// PurgeOrphanRequest names one prefix to purge. Confirm must echo
// "<project>/<addon>".
type PurgeOrphanRequest struct {
	Project string `json:"project"`
	Addon   string `json:"addon"`
	Confirm string `json:"confirm"`
}

func (h *BackupsHandler) PurgeOrphanBackups(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	var req PurgeOrphanRequest
	if err := decodeStrict(r.Body, &req); err != nil || req.Project == "" || req.Addon == "" {
		writeErr(w, http.StatusBadRequest, badBody(err, "project and addon required"))
		return
	}
	name := req.Addon
	if env, ok := volumeOrphanEnv(req.Addon); ok {
		name = env
	}
	if strings.ContainsAny(req.Project+name, "/\x00") || strings.Contains(req.Project+req.Addon, "..") || reservedBackupProject(req.Project) {
		writeErr(w, http.StatusBadRequest, "invalid project or addon")
		return
	}
	if req.Confirm != req.Project+"/"+req.Addon {
		writeErr(w, http.StatusBadRequest, fmt.Sprintf("purge permanently deletes backups — set \"confirm\":%q to acknowledge", req.Project+"/"+req.Addon))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Minute)
	defer cancel()
	sc, err := h.orphanScanner(ctx)
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	keys, o, err := sc.orphanKeys(ctx, req.Project, req.Addon)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "scan failed: "+err.Error())
		return
	}
	deleted, perr := sc.purge(ctx, keys)
	// The deleted addon's backup key sealed only the dumps just removed; left
	// behind it fails backup health as an unexported key forever.
	var droppedKeys []string
	var kerr error
	if perr == nil && o.Reason == "addon-deleted" {
		droppedKeys, kerr = dropOrphanBackupKeys(ctx, h.Kube.Clientset, req.Project, req.Addon)
		if kerr != nil {
			h.Logger.Warn("backup: drop the purged addon's backup keys", "project", req.Project, "addon", req.Addon, "err", kerr)
		}
	}
	if h.Audit != nil {
		msg := fmt.Sprintf("purged %d of %d orphaned backup objects (%s, %d bytes) under %s/%s/", deleted, len(keys), o.Reason, o.Bytes, req.Project, req.Addon)
		if perr != nil {
			msg += ": " + perr.Error()
		}
		if len(droppedKeys) > 0 {
			msg += "; deleted backup keys " + strings.Join(droppedKeys, ", ")
		}
		if kerr != nil {
			msg += "; backup keys not deleted: " + kerr.Error()
		}
		h.Audit.Log(ctx, audit.Entry{
			User: auditUser(ctx), Severity: "critical", Action: "backup.purge",
			Pipeline: req.Project, App: req.Addon, Resource: "backup", Message: msg,
		})
	}
	if perr != nil {
		writeErr(w, http.StatusBadGateway, fmt.Sprintf("deleted %d of %d objects: %v", deleted, len(keys), perr))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": deleted, "reason": o.Reason, "bytes": o.Bytes, "keysDeleted": droppedKeys})
}

// dropOrphanBackupKeys deletes the backup-key Secrets of a deleted addon:
// the one its chart left in the project namespace and the home-namespace
// copy a project purge archived. Returns "<namespace>/<name>" of each.
func dropOrphanBackupKeys(ctx context.Context, cs kubernetes.Interface, project, addon string) ([]string, error) {
	if cs == nil {
		return nil, nil
	}
	sel := kube.LabelSelector(map[string]string{backup.KeyRoleLabel: backup.KeyRoleValue, kube.LabelProject: project, "kuso.sislelabs.com/addon": addon})
	list, err := cs.CoreV1().Secrets(metav1.NamespaceAll).List(ctx, metav1.ListOptions{LabelSelector: sel})
	if err != nil {
		return nil, err
	}
	var dropped []string
	var errs []error
	for _, sec := range list.Items {
		err := cs.CoreV1().Secrets(sec.Namespace).Delete(ctx, sec.Name, metav1.DeleteOptions{})
		if err != nil && !apierrors.IsNotFound(err) {
			errs = append(errs, fmt.Errorf("%s/%s: %w", sec.Namespace, sec.Name, err))
			continue
		}
		dropped = append(dropped, sec.Namespace+"/"+sec.Name)
	}
	sort.Strings(dropped)
	return dropped, errors.Join(errs...)
}
