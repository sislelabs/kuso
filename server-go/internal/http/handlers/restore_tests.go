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
	"strings"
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
	"kuso/server/internal/cost"
	"kuso/server/internal/db"
	"kuso/server/internal/kube"
	"kuso/server/internal/placement"
	"kuso/server/internal/previewdb"
)

// RestoreTester restores one addon's newest backup a night into a throwaway
// addon of the same kind and deletes that again. A backup Job that ended well
// only proves a file was uploaded. It goes through the same restore a person
// starts, so every kind that has backups is covered. An admin has to turn it on.
type RestoreTester struct {
	Backups *BackupsHandler
	Logger  *slog.Logger
	// AnyHour doesn't wait for the night; still one test a day.
	AnyHour bool

	now       func() time.Time
	sizesRead time.Time
	// skipped is what SetRestoreTestSkips stored last.
	skipped []db.RestoreTestSkip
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
	// restoreTestMaxLoad: how full a node may get, of what its pods reserve
	// and of the memory in use. The same line as memReservedPct.
	restoreTestMaxLoad = 0.9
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
	if !night && !s.AnyHour || ranTonight(latest, now()) {
		return nil
	}
	if on, err := s.Backups.DB.RestoreTestsOn(ctx); err != nil || !on {
		return err
	}
	if err := s.sweep(ctx); err != nil {
		return err
	}
	rows, _ := backuphealth.ComputeAddons(ctx, s.Backups.Kube, s.Backups.Namespace)
	skipped := []db.RestoreTestSkip{}
	for _, r := range restoreTestOrder(rows, latest, now()) {
		started, skip, err := s.start(ctx, r)
		if err != nil {
			return err
		}
		if skip != "" {
			skipped = append(skipped, db.RestoreTestSkip{Project: r.Project, Addon: r.Addon, Reason: skip})
		}
		if started {
			break
		}
	}
	if s.skipped != nil && slices.Equal(skipped, s.skipped) {
		return nil
	}
	for _, k := range skipped {
		s.Logger.Info("restore test skipped", "addon", k.Addon, "reason", k.Reason)
	}
	s.skipped = skipped
	return s.Backups.DB.SetRestoreTestSkips(ctx, skipped)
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
// can't be tested now and the next may have its turn; skip says why when
// somebody can do something about it.
func (s *RestoreTester) start(ctx context.Context, r backuphealth.AddonBackupStatus) (started bool, skip string, err error) {
	h := s.Backups
	if _, err := h.Kube.GetKusoProject(ctx, h.Namespace, r.Project); apierrors.IsNotFound(err) {
		return false, "", nil // the shared Postgres server: its tenants are tested
	}
	src, ns, err := h.ownedAddon(ctx, r.Project, r.Addon)
	if errors.Is(err, addons.ErrNotFound) {
		return false, "", nil
	}
	if err != nil {
		return false, "", err
	}
	t := db.RestoreTest{Project: r.Project, Addon: src.Name, Namespace: ns}
	items, err := s.listBackups(ctx, r.Project, r.Addon)
	if err != nil {
		return false, "", err
	}
	if items = primaryBackups(items); len(items) == 0 {
		return false, "", nil
	}
	b := items[0]
	t.Key = b.Key
	need, storage := restoreTestSize(src, b.Size)
	sp := src.Spec
	node, skip, err := s.node(ctx, sp.Placement, copyLoad(sp.Kind, sp.Size, sp.Resources, need))
	if err != nil || node == "" {
		return false, skip, err
	}
	if t.ID, err = h.DB.StartRestoreTest(ctx, t); err != nil {
		return false, "", err
	}
	name := "rt" + strconv.FormatInt(t.ID, 10)
	_, err = h.Addons.Add(ctx, t.Project, addons.CreateAddonRequest{
		Name: name, Kind: sp.Kind, Version: restoreTestVersion(sp), Variant: sp.Variant, Database: sp.Database,
		Size: sp.Size, Resources: sp.Resources, StorageSize: storage,
		// A single-node addon from before app roles dumped as the superuser,
		// and its dump may need one to replay.
		CloneAppRole: sp.AppRole || sp.HA || sp.External != nil || sp.UseInstanceAddon != "",
		Placement:    &kube.KusoPlacement{Nodes: []string{node}},
		ExtraLabels:  map[string]string{kube.LabelEnv: kube.RehearsalScope, kube.LabelRestoreTest: strconv.FormatInt(t.ID, 10)},
	})
	if err != nil {
		return false, "", s.finish(ctx, &t, db.RestoreTestError, "couldn't create a copy to restore into: "+err.Error())
	}
	t.Copy, t.Status = name, db.RestoreTestRunning
	s.Logger.Info("restore test started", "addon", src.Name, "key", t.Key, "copy", name, "node", node)
	return true, "", h.DB.SaveRestoreTest(ctx, t)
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
var perBucketKeyRe = regexp.MustCompile(`/(?:\.snap-)?\d{8}T\d{6}Z\.bucket-[^/]*/$`)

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

// restoreTestVersion is the engine version of the copy. A database on a shared
// or external server runs that server's version, which the addon's own field
// doesn't have to match: left empty, the copy gets the newest default, which
// loads a dump of any older major. The other way round fails.
func restoreTestVersion(sp kube.KusoAddonSpec) string {
	if sp.External != nil || sp.UseInstanceAddon != "" {
		return ""
	}
	return sp.Version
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

// nodeLoad is what a copy adds to the node it runs on.
type nodeLoad struct {
	disk     int64
	cpuMilli int64 // reserved
	memory   int64 // reserved
	memLimit int64 // may use
}

// copyLoad is the load of a single-node addon of that size. One without
// limits of its own gets the chart's, where the memory limit is four times the
// request and at least 1Gi.
func copyLoad(kind, size string, resources map[string]any, disk int64) nodeLoad {
	u := cost.AddonShape(kind, size, false, "", resources)
	l := nodeLoad{disk: disk, cpuMilli: u.CPUMilli, memory: u.MemBytes, memLimit: max(4*u.MemBytes, 1<<30)}
	if resources != nil {
		_, limit := cost.Requests(map[string]any{"limits": resources["limits"]})
		l.memLimit = max(limit, u.MemBytes)
	}
	return l
}

func (s *RestoreTester) node(ctx context.Context, p *kube.KusoPlacement, load nodeLoad) (node, skip string, err error) {
	nodes, err := s.Backups.Kube.Clientset.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
	if err != nil {
		return "", "", fmt.Errorf("list nodes: %w", err)
	}
	metrics, err := s.Backups.DB.ListNodeMetricsSince(ctx, time.Now().Add(-30*time.Minute))
	if err != nil {
		return "", "", fmt.Errorf("read node metrics: %w", err)
	}
	reserved, ok := s.Backups.Kube.Cache.PodRequestsByNode()
	if !ok {
		return "", "", errors.New("the pod cache isn't ready, so what the nodes have free is unknown")
	}
	node, skip = restoreTestNode(nodes.Items, metrics, reserved, p, load)
	return node, skip, nil
}

// restoreTestNode picks the node the source may run on with the most free
// disk where the copy fits: its disk, what it reserves next to what is
// reserved, and what it may use of the memory that is free. "" and why when it
// fits on none.
func restoreTestNode(nodes []corev1.Node, metrics []db.NodeMetric, reserved map[string]kube.PodRequests, p *kube.KusoPlacement, load nodeLoad) (node, skip string) {
	newest := map[string]db.NodeMetric{}
	for _, m := range metrics {
		if m.Ts.After(newest[m.Node].Ts) {
			newest[m.Node] = m
		}
	}
	over := func(used, add, capacity int64, share float64) bool {
		return float64(used+add) > share*float64(capacity)
	}
	free, full := int64(-1), []string{}
	for i := range nodes {
		n := &nodes[i]
		if !placement.MatchesSchedulable(p, n) {
			continue
		}
		m, res := newest[n.Name], reserved[n.Name]
		cpu, mem := n.Status.Allocatable.Cpu().MilliValue(), n.Status.Allocatable.Memory().Value()
		why := ""
		switch {
		case m.DiskCapacityBytes == 0 || m.MemCapacityBytes == 0:
			why = "its disk and memory use isn't known"
		case over(m.DiskCapacityBytes-m.DiskAvailBytes, load.disk, m.DiskCapacityBytes, restoreTestMaxDisk):
			why = fmt.Sprintf("the copy may need %s of disk, %s is free", mbText(load.disk), mbText(m.DiskAvailBytes))
		case over(res.CPUMilli, load.cpuMilli, cpu, restoreTestMaxLoad):
			why = fmt.Sprintf("the copy reserves %dm CPU, %dm of %dm are taken", load.cpuMilli, res.CPUMilli, cpu)
		case over(res.MemBytes, load.memory, mem, restoreTestMaxLoad):
			why = fmt.Sprintf("the copy reserves %s of memory, %s of %s is taken", mbText(load.memory), mbText(res.MemBytes), mbText(mem))
		case over(m.MemUsedBytes, load.memLimit, m.MemCapacityBytes, restoreTestMaxLoad):
			why = fmt.Sprintf("the copy may use %s of memory, %s of %s is in use", mbText(load.memLimit), mbText(m.MemUsedBytes), mbText(m.MemCapacityBytes))
		}
		if why != "" {
			full = append(full, n.Name+": "+why)
		} else if m.DiskAvailBytes > free {
			node, free = n.Name, m.DiskAvailBytes
		}
	}
	switch {
	case node != "":
		return node, ""
	case len(full) == 0:
		return "", "no ready node matches its placement"
	}
	return "", strings.Join(full, "; ")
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
