package handlers

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/auth"
	"kuso/server/internal/backup"
	"kuso/server/internal/kube"
	"kuso/server/internal/volbackup"
)

const volPrefix = "alpha/.volumes/alpha-web-production/data/"

func volEnvCR(project, name string) *kube.KusoEnvironment {
	return &kube.KusoEnvironment{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "kuso", UID: "env-uid", CreationTimestamp: metav1.NewTime(day5),
			Labels: map[string]string{kube.LabelProject: project, kube.LabelEnv: "production"}},
		Spec: kube.KusoEnvironmentSpec{Project: project, Service: strings.TrimSuffix(name, "-production"), Kind: "production",
			Volumes: []kube.KusoVolume{{Name: "data", MountPath: "/data"}}},
	}
}

type volRig struct {
	t   *testing.T
	h   *BackupsHandler
	cs  *fake.Clientset
	mem *memS3
}

func newVolRig(t *testing.T, objs ...runtime.Object) *volRig {
	t.Helper()
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		kube.GVREnvironments: "KusoEnvironmentList", kube.GVRProjects: "KusoProjectList", kube.GVRAddons: "KusoAddonList",
	})
	for _, e := range []*kube.KusoEnvironment{volEnvCR("alpha", "alpha-web-production"), volEnvCR("beta", "beta-web-production")} {
		raw, err := runtime.DefaultUnstructuredConverter.ToUnstructured(e)
		if err != nil {
			t.Fatal(err)
		}
		u := &unstructured.Unstructured{Object: raw}
		u.SetGroupVersionKind(kube.GVREnvironments.GroupVersion().WithKind("KusoEnvironment"))
		if err := dyn.Tracker().Create(kube.GVREnvironments, u, "kuso"); err != nil {
			t.Fatal(err)
		}
	}
	sc := "fast"
	cs := fake.NewSimpleClientset(append(objs,
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "kuso-backup-s3", Namespace: "kuso"}},
		&corev1.PersistentVolumeClaim{
			ObjectMeta: metav1.ObjectMeta{Name: "alpha-web-production-data", Namespace: "kuso", Annotations: map[string]string{"volume.kubernetes.io/selected-node": "node-2"}},
			Spec: corev1.PersistentVolumeClaimSpec{StorageClassName: &sc, AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
				Resources: corev1.VolumeResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("7Gi")}}},
			Status: corev1.PersistentVolumeClaimStatus{Phase: corev1.ClaimBound},
		},
		&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "node-2"}},
	)...)
	mem := newMemS3()
	for _, k := range []string{"20260909T040000Z.tar.gz", "20260909T050000Z.manual.tar.gz", "20260901T040000Z.tar.gz"} {
		mem.put(volPrefix+k, day9)
		mem.objs[volPrefix+k+".manifest.json"] = []byte(`{"consistency":"changed","stopped":false}`)
	}
	mem.put(volPrefix+"20260909T060000Z.tar.gz", day9) // no manifest: unfinished
	mem.put("beta/.volumes/beta-web-production/data/20260909T040000Z.tar.gz", day9)
	h := &BackupsHandler{Kube: &kube.Client{Dynamic: dyn, Clientset: cs}, Namespace: "kuso", Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), testStore: mem}
	return &volRig{t: t, h: h, cs: cs, mem: mem}
}

func (r *volRig) do(method, path, body string) *httptest.ResponseRecorder {
	r.t.Helper()
	router := chi.NewRouter()
	r.h.Mount(router)
	req := httptest.NewRequest(method, "/api/projects/"+path, strings.NewReader(body))
	admin := &auth.Claims{UserID: "root", Permissions: []string{string(auth.PermSettingsAdmin)}}
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req.WithContext(auth.WithClaimsForTest(context.Background(), admin)))
	return rec
}

func (r *volRig) jobs() []batchv1.Job {
	l, _ := r.cs.BatchV1().Jobs("kuso").List(context.Background(), metav1.ListOptions{})
	return l.Items
}

// Only finished backups of this environment are listed, newest first.
func TestListVolumeBackups_OwnFinishedOnly(t *testing.T) {
	t.Parallel()
	r := newVolRig(t)
	rec := r.do("GET", "alpha/services/web/volumes/data/backups", "")
	var got []VolumeBackupObject
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &got) != nil {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if len(got) != 2 || got[0].Kind != "manual" || got[1].Kind != "scheduled" || got[1].Consistency != "changed" {
		t.Fatalf("rows = %+v; want the manual then the scheduled one, not the unfinished or the predecessor's", got)
	}
	// An admin who adopts the prefix sees the predecessor's too.
	if rec := r.do("GET", "alpha/services/web/volumes/../backups", ""); rec.Code == 200 && strings.Contains(rec.Body.String(), "beta") {
		t.Error("path traversal reached another prefix")
	}
	if rec := r.do("GET", "alpha/services/web/volumes/data/backups?env=beta-web-production", ""); rec.Code != http.StatusNotFound {
		t.Errorf("another project's environment: %d", rec.Code)
	}
}

func TestAdoptVolumeBackups(t *testing.T) {
	t.Parallel()
	r := newVolRig(t)
	adopt := func(body string) (int, string) {
		// adopt and the orphan scan talk to the bucket through the full client.
		var req AdoptBackupsRequest
		_ = json.Unmarshal([]byte(body), &req)
		tgt, err := r.h.volumeEnvTarget(context.Background(), req.Project, req.Environment)
		if err != nil {
			return 404, err.Error()
		}
		_, err = claimBackupPrefix(context.Background(), r.mem, "b", backup.VolumeEnvPrefix(req.Project, tgt.Env.Name), backupOwnerRecord{AddonUID: string(tgt.Env.UID)})
		if err != nil {
			return 500, err.Error()
		}
		return 200, ""
	}
	if code, _ := adopt(`{"project":"alpha","environment":"beta-web-production"}`); code != 404 {
		t.Errorf("adopting another project's environment: %d", code)
	}
	if code, msg := adopt(`{"project":"alpha","environment":"alpha-web-production"}`); code != 200 {
		t.Fatal(msg)
	}
	var got []VolumeBackupObject
	_ = json.Unmarshal(r.do("GET", "alpha/services/web/volumes/data/backups", "").Body.Bytes(), &got)
	if len(got) != 3 {
		t.Errorf("after adopting: %d rows, want 3", len(got))
	}
	if rec := r.do("POST", "", ""); rec.Code == 200 {
		t.Error("unexpected route")
	}
}

// Volume prefixes are scanned per environment and never mistaken for an
// addon called ".volumes".
func TestOrphanScan_Volumes(t *testing.T) {
	t.Parallel()
	r := newVolRig(t)
	r.mem.put("gone/.volumes/gone-web-production/data/20260901T040000Z.tar.gz", day1)
	sc := orphanScanner{cli: r.mem, bucket: "b", owner: func(ctx context.Context, project, addon string) (backupOwnership, bool, bool, error) {
		env, ok := volumeOrphanEnv(addon)
		if !ok {
			t.Errorf("scanned %q as an addon", addon)
			return backupOwnership{}, false, false, nil
		}
		tgt, err := r.h.volumeEnvTarget(ctx, project, env)
		if err != nil {
			return backupOwnership{}, false, false, nil
		}
		return r.h.volumeOwnership(ctx, r.mem, "b", tgt), true, false, nil
	}}
	out, err := sc.scan(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]BackupOrphan{}
	for _, o := range out {
		got[o.Project+"/"+o.Addon] = o
	}
	if o := got["gone/.volumes/gone-web-production"]; o.Reason != "environment-deleted" || o.Objects != 1 {
		t.Errorf("deleted env: %+v", o)
	}
	// day1's archive and its manifest; the stamp decides, not LastModified.
	if o := got["alpha/.volumes/alpha-web-production"]; o.Reason != "predecessor" || o.Objects != 2 {
		t.Errorf("predecessor: %+v", o)
	}
	if _, ok := got["beta/.volumes/beta-web-production"]; ok || len(got) != 2 {
		t.Errorf("orphans = %+v", got)
	}
}

func TestRunVolumeBackup(t *testing.T) {
	t.Parallel()
	r := newVolRig(t)
	rec := r.do("POST", "alpha/services/web/volumes/data/backups/run", "")
	if rec.Code != http.StatusAccepted || len(r.jobs()) != 1 {
		t.Fatalf("%d %s jobs=%d", rec.Code, rec.Body, len(r.jobs()))
	}
	j := r.jobs()[0]
	if j.Labels[volbackup.LabelHold] != "" || j.Spec.Suspend != nil {
		t.Error("a plain backup must not stop the service")
	}
	if _, err := r.cs.CoreV1().Secrets("kuso").Get(context.Background(), "alpha-web-production-volumes-backup-key", metav1.GetOptions{}); err != nil {
		t.Errorf("key: %v", err)
	}
	if rec := r.do("POST", "alpha/services/web/volumes/data/backups/run", ""); rec.Code != http.StatusConflict {
		t.Errorf("second run while one is active: %d %s", rec.Code, rec.Body)
	}
	if rec := r.do("POST", "alpha/services/web/volumes/nope/backups/run", ""); rec.Code != http.StatusNotFound {
		t.Errorf("unknown volume: %d", rec.Code)
	}

	r = newVolRig(t)
	if rec := r.do("POST", "alpha/services/web/volumes/data/backups/run", `{"stop":true}`); rec.Code != http.StatusAccepted || r.jobs()[0].Labels[volbackup.LabelHold] != "true" {
		t.Errorf("stop: %d %s", rec.Code, rec.Body)
	}
	r = newVolRig(t)
	_ = r.cs.CoreV1().Secrets("kuso").Delete(context.Background(), "kuso-backup-s3", metav1.DeleteOptions{})
	if rec := r.do("POST", "alpha/services/web/volumes/data/backups/run", ""); rec.Code != http.StatusPreconditionFailed || len(r.jobs()) != 0 {
		t.Errorf("no storage: %d %s", rec.Code, rec.Body)
	}
}

func TestRestoreVolume_Gates(t *testing.T) {
	t.Parallel()
	const good = volPrefix + "20260909T040000Z.tar.gz"
	for name, c := range map[string]struct {
		body string
		code int
		want string
	}{
		"no confirm":          {`{"key":"` + good + `"}`, 400, "confirm"},
		"wrong confirm":       {`{"key":"` + good + `","confirm":"web"}`, 400, "confirm"},
		"another project key": {`{"key":"beta/.volumes/beta-web-production/data/20260909T040000Z.tar.gz","confirm":"data"}`, 400, "not a backup of this volume"},
		"addon key":           {`{"key":"alpha/alpha-pg/20260909T040000Z.tar.gz","confirm":"data"}`, 400, "not a backup of this volume"},
		"traversal":           {`{"key":"` + volPrefix + `../../x.tar.gz","confirm":"data"}`, 400, "not a backup of this volume"},
		"nested key":          {`{"key":"` + volPrefix + `x/20260909T040000Z.tar.gz","confirm":"data"}`, 400, "not a backup of this volume"},
		"manifest key":        {`{"key":"` + good + `.manifest.json","confirm":"data"}`, 400, "not a backup of this volume"},
		"predecessor's":       {`{"key":"` + volPrefix + `20260901T040000Z.tar.gz","confirm":"data"}`, 400, "previous environment"},
		"missing":             {`{"key":"` + volPrefix + `20260910T040000Z.tar.gz","confirm":"data"}`, 404, "not found"},
		"into an used name":   {`{"key":"` + good + `","into":"data"}`, 409, "in use"},
		"into a bad name":     {`{"key":"` + good + `","into":"../x"}`, 400, "lowercase"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newVolRig(t)
			rec := r.do("POST", "alpha/services/web/volumes/data/backups/restore", c.body)
			if rec.Code != c.code || !strings.Contains(rec.Body.String(), c.want) {
				t.Errorf("%d %s, want %d %q", rec.Code, rec.Body, c.code, c.want)
			}
			if len(r.jobs()) != 0 {
				t.Error("a refused restore started a Job")
			}
		})
	}
}

func TestRestoreVolume_InPlaceAndInto(t *testing.T) {
	t.Parallel()
	const good = volPrefix + "20260909T040000Z.tar.gz"
	r := newVolRig(t)
	if rec := r.do("POST", "alpha/services/web/volumes/data/backups/restore", `{"key":"`+good+`","confirm":"data"}`); rec.Code != http.StatusCreated {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	j := r.jobs()[0]
	if j.Labels[volbackup.LabelHold] != "true" || !*j.Spec.Suspend || len(j.Spec.Template.Spec.InitContainers) != 1 {
		t.Errorf("an in-place restore must wait for a stopped service and save a copy first: %+v", j.Labels)
	}
	rec := r.do("GET", "alpha/services/web/volumes/data/backups/jobs/"+j.Name, "")
	if !strings.Contains(rec.Body.String(), `"phase":"Stopping"`) {
		t.Errorf("status = %s", rec.Body)
	}
	if rec := r.do("GET", "beta/services/web/volumes/data/backups/jobs/"+j.Name, ""); rec.Code != http.StatusNotFound {
		t.Errorf("another project's job: %d", rec.Code)
	}
	if rec := r.do("POST", "alpha/services/web/volumes/data/backups/restore", `{"key":"`+good+`","into":"copy"}`); rec.Code != http.StatusConflict {
		t.Errorf("second restore while one runs: %d", rec.Code)
	}

	r = newVolRig(t)
	if rec := r.do("POST", "alpha/services/web/volumes/data/backups/restore", `{"key":"`+good+`","into":"copy"}`); rec.Code != http.StatusCreated {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	j = r.jobs()[0]
	if j.Labels[volbackup.LabelHold] != "" || j.Spec.Suspend != nil {
		t.Error("a restore into a new volume must not stop the service")
	}
	if terms := j.Spec.Template.Spec.Affinity.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution.NodeSelectorTerms; terms[0].MatchFields[0].Values[0] != "node-2" {
		t.Errorf("the new disk must be made beside the old one: %+v", terms)
	}
	pvc, err := r.cs.CoreV1().PersistentVolumeClaims("kuso").Get(context.Background(), "alpha-web-production-copy", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if pvc.Annotations["meta.helm.sh/release-name"] != "alpha-web-production" || pvc.Labels["app.kubernetes.io/managed-by"] != "Helm" || pvc.Labels[volbackup.LabelVolume] != "copy" {
		t.Errorf("the env's release must be able to adopt it: %v %v", pvc.Labels, pvc.Annotations)
	}
	if q := pvc.Spec.Resources.Requests[corev1.ResourceStorage]; q.String() != "7Gi" || *pvc.Spec.StorageClassName != "fast" {
		t.Errorf("size %s class %v", q.String(), pvc.Spec.StorageClassName)
	}

	// A disk kept from a removed volume is never overwritten.
	r = newVolRig(t, &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: "alpha-web-production-old", Namespace: "kuso"}})
	if rec := r.do("POST", "alpha/services/web/volumes/data/backups/restore", `{"key":"`+good+`","into":"old"}`); rec.Code != http.StatusConflict || len(r.jobs()) != 0 {
		t.Errorf("kept disk: %d %s", rec.Code, rec.Body)
	}
	// ISO-07: nor one restored for an env whose name runs into this one's
	// volume name, nor one a pod has mounted. A failed restore is retried.
	restored := func(instance, volume string) *corev1.PersistentVolumeClaim {
		return &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: "alpha-web-production-x-y", Namespace: "kuso",
			Annotations: map[string]string{annRestoredVolume: good},
			Labels:      map[string]string{"app.kubernetes.io/instance": instance, kube.LabelProject: "alpha", volbackup.LabelVolume: volume}}}
	}
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "app", Namespace: "kuso"}, Spec: corev1.PodSpec{Volumes: []corev1.Volume{{
		VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: "alpha-web-production-x-y"}}}}}}
	for name, tc := range map[string]struct {
		objs []runtime.Object
		want int
	}{
		"other env": {[]runtime.Object{restored("alpha-web-production-x", "y")}, http.StatusConflict},
		"mounted":   {[]runtime.Object{restored("alpha-web-production", "x-y"), pod}, http.StatusConflict},
		"retry":     {[]runtime.Object{restored("alpha-web-production", "x-y")}, http.StatusCreated},
	} {
		r = newVolRig(t, tc.objs...)
		if rec := r.do("POST", "alpha/services/web/volumes/data/backups/restore", `{"key":"`+good+`","into":"x-y"}`); rec.Code != tc.want {
			t.Errorf("%s: %d %s, want %d", name, rec.Code, rec.Body, tc.want)
		}
	}
}

func TestDownloadVolumeBackup(t *testing.T) {
	t.Parallel()
	const key = volPrefix + "20260909T040000Z.tar.gz"
	r := newVolRig(t, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "alpha-web-production-volumes-backup-key", Namespace: "kuso"}, Data: map[string][]byte{"key": []byte("pass")}})
	sealed, err := backup.SealBytes([]byte("the archive"), "pass")
	if err != nil {
		t.Fatal(err)
	}
	r.mem.objs[key] = sealed
	if rec := r.do("GET", "alpha/services/web/volumes/data/backups/object?key="+key, ""); rec.Code != 200 || rec.Body.String() != "the archive" {
		t.Errorf("%d %q", rec.Code, rec.Body)
	}
	if rec := r.do("GET", "alpha/services/web/volumes/data/backups/object?key=beta/.volumes/beta-web-production/data/20260909T040000Z.tar.gz", ""); rec.Code != 400 {
		t.Errorf("foreign key: %d", rec.Code)
	}
}

func TestVolumeBackupStatus(t *testing.T) {
	t.Parallel()
	r := newVolRig(t)
	rec := r.do("GET", "alpha/services/web/volumes/backups", "")
	for _, want := range []string{`"storageConfigured":true`, `"production":true`, `"volume":"data"`, `"unprotected":true`, `"healthy":false`} {
		if !strings.Contains(rec.Body.String(), want) {
			t.Errorf("status lacks %s: %s", want, rec.Body)
		}
	}
}
