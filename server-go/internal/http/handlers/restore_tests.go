package handlers

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/addons"
	"kuso/server/internal/auth"
	"kuso/server/internal/backuphealth"
	"kuso/server/internal/backupjobs"
	"kuso/server/internal/db"
	"kuso/server/internal/kube"
	"kuso/server/internal/placement"
	"kuso/server/internal/previewdb"
)

// RestoreTester restores one addon's newest backup a night into a throwaway
// addon of the same kind and deletes that again. A backup Job that ended well
// only proves a file was uploaded. It goes through the same restore a person
// starts, so every kind that has backups is covered.
type RestoreTester struct {
	Backups *BackupsHandler
	Logger  *slog.Logger
	// Off starts no new tests; one under way is still finished.
	Off bool
	// AnyHour doesn't wait for the night; still one test a day.
	AnyHour bool

	now       func() time.Time
	sizesRead time.Time
	// list and restore replace the backup handlers in tests.
	list    func(ctx context.Context, project, addon string) ([]BackupObject, error)
	restore func(ctx context.Context, project, addon string, req RestoreRequest) (job string, err error)
}

const (
	restoreTestTick = time.Minute
	// New tests start in these UTC hours, after the usual 03:00 backups.
	restoreTestFromHour, restoreTestToHour = 4, 8
	// restoreTestEvery keeps it to one a night.
	restoreTestEvery = 20 * time.Hour
	// restoreTestCopyWait bounds how long the copy may take to start.
	restoreTestCopyWait = time.Hour
	restoreTestMaxDisk  = 0.8
)

// Run works until ctx ends. Leader-only.
func (s *RestoreTester) Run(ctx context.Context) {
	t := time.NewTicker(restoreTestTick)
	defer t.Stop()
	for {
		tctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
		if err := s.tick(tctx); err != nil && ctx.Err() == nil {
			s.Logger.Warn("restore test", "err", err)
		}
		cancel()
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (s *RestoreTester) tick(ctx context.Context) error {
	now := time.Now
	if s.now != nil {
		now = s.now
	}
	if now().Sub(s.sizesRead) >= backupSizeEvery {
		s.sizesRead = now()
		if err := s.checkSizes(ctx); err != nil {
			s.Logger.Warn("compare backup sizes", "err", err)
		}
	}
	latest, err := s.Backups.DB.LatestRestoreTests(ctx)
	if err != nil {
		return err
	}
	for _, t := range latest {
		if t.Status == db.RestoreTestRunning {
			return s.advance(ctx, &t, now())
		}
	}
	h := now().UTC().Hour()
	night := h >= restoreTestFromHour && h < restoreTestToHour
	if s.Off || !night && !s.AnyHour || ranTonight(latest, now()) {
		return nil
	}
	if err := s.sweep(ctx); err != nil {
		return err
	}
	rows, _ := backuphealth.ComputeAddons(ctx, s.Backups.Kube, s.Backups.Namespace)
	for _, r := range restoreTestOrder(rows, latest, now()) {
		if started, err := s.start(ctx, r); started || err != nil {
			return err
		}
	}
	return nil
}

// ranTonight reports a test that got as far as making a copy. One that
// failed earlier leaves the night to the next addon.
func ranTonight(latest []db.RestoreTest, now time.Time) bool {
	return slices.ContainsFunc(latest, func(t db.RestoreTest) bool {
		return t.Copy != "" && now.Sub(t.StartedAt) < restoreTestEvery
	})
}

// restoreTestOrder lists the addons with a backup to test, the one tested
// longest ago first.
func restoreTestOrder(rows []backuphealth.AddonBackupStatus, latest []db.RestoreTest, now time.Time) []backuphealth.AddonBackupStatus {
	last := map[string]time.Time{}
	for _, t := range latest {
		last[t.Project+"/"+t.Addon] = t.StartedAt
	}
	at := func(r backuphealth.AddonBackupStatus) time.Time { return last[r.Project+"/"+r.Addon] }
	out := slices.DeleteFunc(slices.Clone(rows), func(r backuphealth.AddonBackupStatus) bool {
		return !hasBackup(r) || now.Sub(at(r)) < restoreTestEvery
	})
	slices.SortFunc(out, func(a, b backuphealth.AddonBackupStatus) int {
		return cmp.Or(at(a).Compare(at(b)), cmp.Compare(a.Project, b.Project), cmp.Compare(a.Addon, b.Addon))
	})
	return out
}

func hasBackup(r backuphealth.AddonBackupStatus) bool {
	return (r.Covered || r.InstanceShared) && r.LastSuccessAt != "" && !r.InBin && r.Project != ""
}

// start begins testing r's newest backup. started is false when this addon
// can't be tested now and the next may have its turn.
func (s *RestoreTester) start(ctx context.Context, r backuphealth.AddonBackupStatus) (started bool, err error) {
	h := s.Backups
	if _, err := h.Kube.GetKusoProject(ctx, h.Namespace, r.Project); apierrors.IsNotFound(err) {
		return false, nil // the shared Postgres server: its tenants are tested
	}
	src, ns, err := h.ownedAddon(ctx, r.Project, r.Addon)
	if errors.Is(err, addons.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	t := db.RestoreTest{Project: r.Project, Addon: src.Name, Namespace: ns}
	items, err := s.listBackups(ctx, r.Project, r.Addon)
	if err != nil {
		return false, err
	}
	if items = primaryBackups(items); len(items) == 0 {
		return false, nil
	}
	b := items[0]
	t.Key = b.Key
	need, storage := restoreTestSize(src, b.Size)
	node, err := s.node(ctx, src.Spec.Placement, need)
	if err != nil {
		return false, err
	}
	if node == "" {
		s.Logger.Info("restore test: no node has room for a copy", "addon", src.Name, "needBytes", need)
		return false, nil
	}
	if t.ID, err = h.DB.StartRestoreTest(ctx, t); err != nil {
		return false, err
	}
	name := "rt" + strconv.FormatInt(t.ID, 10)
	sp := src.Spec
	_, err = h.Addons.Add(ctx, t.Project, addons.CreateAddonRequest{
		Name: name, Kind: sp.Kind, Version: sp.Version, Variant: sp.Variant, Database: sp.Database,
		Size: sp.Size, Resources: sp.Resources, StorageSize: storage,
		// A single-node addon from before app roles dumped as the superuser,
		// and its dump may need one to replay.
		CloneAppRole: sp.AppRole || sp.HA || sp.External != nil || sp.UseInstanceAddon != "",
		Placement:    &kube.KusoPlacement{Nodes: []string{node}},
		ExtraLabels:  map[string]string{kube.LabelEnv: kube.RehearsalScope, kube.LabelRestoreTest: strconv.FormatInt(t.ID, 10)},
	})
	if err != nil {
		return false, s.finish(ctx, &t, db.RestoreTestError, "couldn't create a copy to restore into: "+err.Error())
	}
	t.Copy, t.Status = name, db.RestoreTestRunning
	s.Logger.Info("restore test started", "addon", src.Name, "key", t.Key, "copy", name, "node", node)
	return true, h.DB.SaveRestoreTest(ctx, t)
}

// advance moves a running test one step.
func (s *RestoreTester) advance(ctx context.Context, t *db.RestoreTest, now time.Time) error {
	h := s.Backups
	if t.Copy == "" {
		return s.finish(ctx, t, db.RestoreTestError, "the server restarted while starting it")
	}
	if t.Job == "" {
		if !previewdb.CloneReady(ctx, h.Kube, t.Namespace, addons.CRName(t.Project, t.Copy), false) {
			if now.Sub(t.StartedAt) > restoreTestCopyWait {
				return s.finish(ctx, t, db.RestoreTestError, "the copy to restore into didn't start within an hour")
			}
			return nil
		}
		job, err := s.startRestore(ctx, t.Project, addons.ShortName(t.Project, t.Addon),
			RestoreRequest{Key: t.Key, Into: t.Copy, Confirm: t.Copy, SkipSnapshot: true})
		if err != nil {
			return s.finish(ctx, t, db.RestoreTestError, "the restore didn't start: "+err.Error())
		}
		t.Job = job
		return h.DB.SaveRestoreTest(ctx, *t)
	}
	job, err := h.Kube.Clientset.BatchV1().Jobs(t.Namespace).Get(ctx, t.Job, metav1.GetOptions{})
	switch {
	case apierrors.IsNotFound(err):
		return s.finish(ctx, t, db.RestoreTestError, "its restore job is gone")
	case err != nil:
		return err
	}
	for _, c := range job.Status.Conditions {
		if c.Status != corev1.ConditionTrue {
			continue
		}
		switch c.Type {
		case batchv1.JobComplete:
			return s.finish(ctx, t, db.RestoreTestPassed, "")
		case batchv1.JobFailed:
			return s.finish(ctx, t, db.RestoreTestFailed, backupjobs.Public(cmp.Or(backupjobs.Reason(ctx, h.Kube, job), c.Message)))
		}
	}
	return nil
}

func (s *RestoreTester) finish(ctx context.Context, t *db.RestoreTest, status, msg string) error {
	t.Status, t.Message = status, msg
	if err := s.Backups.DB.SaveRestoreTest(ctx, *t); err != nil {
		return err
	}
	s.Logger.Info("restore test ended", "addon", t.Addon, "key", t.Key, "status", status, "msg", msg)
	if t.Copy == "" {
		return nil
	}
	// sweep takes a second try at one that stays.
	if err := s.drop(ctx, t.Project, t.Copy); err != nil {
		return fmt.Errorf("delete the copy %s: %w", t.Copy, err)
	}
	return nil
}

func (s *RestoreTester) drop(ctx context.Context, project, name string) error {
	err := s.Backups.Addons.DeleteWith(ctx, project, name, addons.DeleteOptions{Force: true})
	if errors.Is(err, addons.ErrNotFound) || errors.Is(err, addons.ErrEnvRefresh) {
		return nil
	}
	return err
}

// sweep deletes the copies of tests that ended. Call it while none runs.
func (s *RestoreTester) sweep(ctx context.Context) error {
	list, err := s.Backups.Kube.ListKusoAddonsLive(ctx, metav1.NamespaceAll, nil)
	if err != nil {
		return fmt.Errorf("list addons: %w", err)
	}
	var errs []error
	for i := range list {
		if a := &list[i]; a.Labels[kube.LabelRestoreTest] != "" && a.DeletionTimestamp == nil {
			errs = append(errs, s.drop(ctx, a.Spec.Project, a.Name))
		}
	}
	return errors.Join(errs...)
}

func (s *RestoreTester) listBackups(ctx context.Context, project, addon string) ([]BackupObject, error) {
	if s.list != nil {
		return s.list(ctx, project, addon)
	}
	code, body := s.call(ctx, s.Backups.List, project, addon, nil)
	var items []BackupObject
	if code != http.StatusOK || json.Unmarshal(body, &items) != nil {
		return nil, fmt.Errorf("list backups of %s: %d %s", addon, code, body)
	}
	return items, nil
}

func (s *RestoreTester) startRestore(ctx context.Context, project, addon string, req RestoreRequest) (string, error) {
	if s.restore != nil {
		return s.restore(ctx, project, addon, req)
	}
	code, body := s.call(ctx, s.Backups.Restore, project, addon, req)
	var out struct {
		Job   string `json:"job"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(body, &out); err != nil || code != http.StatusCreated {
		return "", errors.New(cmp.Or(out.Error, http.StatusText(code)))
	}
	return out.Job, nil
}

// perBucketKeyRe is the snapshot of one of an s3 addon's further buckets.
var perBucketKeyRe = regexp.MustCompile(`/\d{8}T\d{6}Z\.bucket-[^/]*/$`)

// primaryBackups keeps the ones a schedule or a person made, of the whole
// addon where there are also some per database or bucket. A database on the
// shared server has only the latter.
func primaryBackups(items []BackupObject) []BackupObject {
	items = slices.DeleteFunc(slices.Clone(items), func(o BackupObject) bool { return o.Kind == preRestoreKind })
	whole := slices.DeleteFunc(slices.Clone(items), func(o BackupObject) bool {
		return siblingKeyRe.MatchString(o.Key) || perBucketKeyRe.MatchString(o.Key)
	})
	if len(whole) > 0 {
		return whole
	}
	return items
}

// restoreTestSize is the disk a copy may fill and the volume to ask for. A
// backup is compressed, ten to one at best; the source's volume is the most
// it can hold. An unknown size counts as a full volume.
func restoreTestSize(src *kube.KusoAddon, backupBytes int64) (need int64, storage string) {
	const gi = int64(1 << 30)
	need = max(gi, 10*backupBytes)
	if src.Spec.External != nil || src.Spec.UseInstanceAddon != "" {
		return need, fmt.Sprintf("%dGi", max(5, (need+gi-1)/gi))
	}
	if vol := addonVolumeBytes(src); vol > 0 && (backupBytes == 0 || need > vol) {
		need = vol
	}
	return need, src.Spec.StorageSize
}

func (s *RestoreTester) node(ctx context.Context, p *kube.KusoPlacement, need int64) (string, error) {
	nodes, err := s.Backups.Kube.Clientset.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
	if err != nil {
		return "", fmt.Errorf("list nodes: %w", err)
	}
	metrics, err := s.Backups.DB.ListNodeMetricsSince(ctx, time.Now().Add(-30*time.Minute))
	if err != nil {
		return "", fmt.Errorf("read node metrics: %w", err)
	}
	return restoreTestNode(nodes.Items, metrics, p, need), nil
}

// restoreTestNode picks the node the source may run on with the most free
// disk, "" when need would fill every one of them past restoreTestMaxDisk.
func restoreTestNode(nodes []corev1.Node, metrics []db.NodeMetric, p *kube.KusoPlacement, need int64) string {
	newest := map[string]db.NodeMetric{}
	for _, m := range metrics {
		if m.Ts.After(newest[m.Node].Ts) {
			newest[m.Node] = m
		}
	}
	best, free := "", int64(0)
	for i := range nodes {
		m := newest[nodes[i].Name]
		used := float64(m.DiskCapacityBytes - m.DiskAvailBytes + need)
		if m.DiskAvailBytes > free && used <= restoreTestMaxDisk*float64(m.DiskCapacityBytes) && placement.MatchesSchedulable(p, &nodes[i]) {
			best, free = nodes[i].Name, m.DiskAvailBytes
		}
	}
	return best
}

// call runs one of the backup handlers as the server itself.
func (s *RestoreTester) call(ctx context.Context, fn http.HandlerFunc, project, addon string, body any) (int, []byte) {
	raw, err := json.Marshal(body)
	if err != nil {
		return http.StatusInternalServerError, nil
	}
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("project", project)
	rctx.URLParams.Add("addon", addon)
	ctx = auth.ContextWithClaims(context.WithValue(ctx, chi.RouteCtxKey, rctx),
		&auth.Claims{Username: "kuso", Permissions: []string{string(auth.PermSettingsAdmin)}})
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, "/", bytes.NewReader(raw))
	if err != nil {
		return http.StatusInternalServerError, nil
	}
	w := httptest.NewRecorder()
	fn(w, r)
	return w.Code, w.Body.Bytes()
}

// RestoreTestStatus is an addon's newest finished restore test.
type RestoreTestStatus struct {
	At     time.Time `json:"at"`
	Status string    `json:"status"` // passed | failed | error
	Key    string    `json:"key"`
	Detail string    `json:"detail,omitempty"`
}

// restoreTests maps "<project>/<addon CR>" to its newest test.
func restoreTests(ctx context.Context, d *db.DB) (map[string]RestoreTestStatus, error) {
	out := map[string]RestoreTestStatus{}
	if d == nil {
		return out, nil
	}
	latest, err := d.LatestRestoreTests(ctx)
	for _, t := range latest {
		if t.Status != db.RestoreTestRunning {
			out[t.Project+"/"+t.Addon] = RestoreTestStatus{At: t.FinishedAt, Status: t.Status, Key: t.Key, Detail: t.Message}
		}
	}
	return out, err
}
