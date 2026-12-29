package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sfake "k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/addonop"
	"kuso/server/internal/auth"
	"kuso/server/internal/kube"
	"kuso/server/internal/pitr"
)

// Archive objects are not dumps: the dump list must not show them, they must
// not make a dump series look dropped, and they go with a deleted addon.
func TestPITRObjectsVersusDumps(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m := newMemS3()
	p := "alpha/alpha-db/"
	m.put(stampKey(p, day1), day1)
	m.put(p+day1.Format("20060102T150405Z")+".db-app.sql.gz", day1)
	for _, k := range []string{"pitr/current.json", "pitr/status.json", "pitr/20260901T000000Z-1/wal/000000010000000000000001", "pitr/20260901T000000Z-1/base/20260901T000000Z.tar.gz.enc"} {
		m.put(p+k, day9)
	}
	items, total, err := listNewestBackups(ctx, m, "b", p, 10)
	if err != nil || total != 2 || len(items) != 2 {
		t.Errorf("dump list = %d %+v %v, want the 2 dumps", total, items, err)
	}
	sc := orphanScanner{cli: m, bucket: "b", owner: func(context.Context, string, string) (backupOwnership, bool, bool, error) {
		return backupOwnership{}, false, false, nil
	}}
	tally := &dbSeriesTally{project: "alpha", addon: "alpha-db"}
	if err := sc.eachObject(ctx, "alpha/alpha-db/", tally.visit); err != nil || len(tally.series) == 0 || len(tally.dropped()) != 0 {
		t.Errorf("WAL uploads made a dump series look dropped: %+v %v", tally.series, err)
	}
	keys, _, err := sc.orphanKeys(ctx, "alpha", "alpha-db")
	if err != nil || len(keys) != 6 {
		t.Errorf("a deleted addon's purge covers %d objects (%v), want all 6", len(keys), err)
	}
	// A live addon's purge of its predecessor's leftovers keeps its own.
	sc.owner = func(context.Context, string, string) (backupOwnership, bool, bool, error) {
		return backupOwnership{since: day5}, true, false, nil
	}
	keys, _, _ = sc.orphanKeys(ctx, "alpha", "alpha-db")
	for _, k := range keys {
		if strings.Contains(k, "/pitr/") {
			t.Errorf("the live addon's %s was offered for purge", k)
		}
	}
}

func pitrRequest(t *testing.T, method, project, addon string, body any) *http.Request {
	t.Helper()
	raw, _ := json.Marshal(body)
	r := httptest.NewRequest(method, "/", bytes.NewReader(raw))
	rc := chi.NewRouteContext()
	rc.URLParams.Add("project", project)
	rc.URLParams.Add("addon", addon)
	ctx := context.WithValue(r.Context(), chi.RouteCtxKey, rc)
	return r.WithContext(auth.ContextWithClaims(ctx, &auth.Claims{UserID: "u", Permissions: []string{string(auth.PermSettingsAdmin)}}))
}

func TestPITREndpoints(t *testing.T) {
	t.Parallel()
	a := func(name string, spec kube.KusoAddonSpec) *kube.KusoAddon {
		return &kube.KusoAddon{ObjectMeta: metav1.ObjectMeta{Name: name, CreationTimestamp: metav1.NewTime(day1)}, Spec: spec}
	}
	h := backupsHandlerWithAddons(t,
		a("alpha-db", kube.KusoAddonSpec{Project: "alpha", Kind: "postgres", Version: "18"}),
		a("alpha-old", kube.KusoAddonSpec{Project: "alpha", Kind: "postgres", Version: "15"}),
		a("alpha-on", kube.KusoAddonSpec{Project: "alpha", Kind: "postgres", Backup: &kube.KusoBackup{PITR: &kube.KusoBackupPITR{Enabled: true}}}),
		a("alpha-src", kube.KusoAddonSpec{Project: "alpha", Kind: "postgres"}),
		a("alpha-copy", kube.KusoAddonSpec{Project: "alpha", Kind: "postgres", RestoreFrom: &kube.KusoAddonRestoreFrom{Prefix: "alpha/alpha-src/pitr"}}),
		a("alpha-bar-db", kube.KusoAddonSpec{Project: "alpha-bar", Kind: "postgres"}))
	h.Kube.Clientset = k8sfake.NewSimpleClientset()

	purge := func(addon, confirm string) *http.Request {
		r := pitrRequest(t, "DELETE", "alpha", addon, nil)
		r.URL.RawQuery = "confirm=" + confirm
		return r
	}
	do := func(f http.HandlerFunc, r *http.Request) (int, string) {
		rr := httptest.NewRecorder()
		f(rr, r)
		return rr.Code, rr.Body.String()
	}
	on := map[string]any{"enabled": true}
	restore := map[string]any{"targetTime": "2026-09-05T00:00:00Z", "into": "x"}
	for name, tc := range map[string]struct {
		f    http.HandlerFunc
		r    *http.Request
		code int
		want string
	}{
		"enable without storage":   {h.SetPITR, pitrRequest(t, "PUT", "alpha", "db", on), 412, "backup storage"},
		"enable on an old version": {h.SetPITR, pitrRequest(t, "PUT", "alpha", "old", on), 400, "16, 17 or 18"},
		"enable a sibling's addon": {h.SetPITR, pitrRequest(t, "PUT", "alpha", "alpha-bar-db", on), 404, ""},
		"enable with no body":      {h.SetPITR, pitrRequest(t, "PUT", "alpha", "db", map[string]any{}), 400, "enabled required"},
		"status of a sibling's":    {h.GetPITR, pitrRequest(t, "GET", "alpha", "alpha-bar-db", nil), 404, ""},
		"restore a sibling's":      {h.RestorePITR, pitrRequest(t, "POST", "alpha", "alpha-bar-db", restore), 404, ""},
		"restore without storage":  {h.RestorePITR, pitrRequest(t, "POST", "alpha", "db", restore), 412, "backup storage"},
		"restore with a bad time":  {h.RestorePITR, pitrRequest(t, "POST", "alpha", "db", map[string]any{"targetTime": "yesterday", "into": "x"}), 400, "RFC 3339"},
		"restore without a target": {h.RestorePITR, pitrRequest(t, "POST", "alpha", "db", map[string]any{"targetTime": "2026-09-05T00:00:00Z"}), 400, "required"},
		"status off":               {h.GetPITR, pitrRequest(t, "GET", "alpha", "db", nil), 200, `"state":"off"`},
		"status of an unsupported": {h.GetPITR, pitrRequest(t, "GET", "alpha", "old", nil), 200, `"supported":false`},
		"purge unconfirmed":        {h.PurgePITR, purge("db", "other"), 400, "acknowledge"},
		"purge while on":           {h.PurgePITR, purge("on", "on"), 409, "Turn it off"},
		"purge under a restore":    {h.PurgePITR, purge("src", "src"), 409, "alpha-copy"},
		"purge a sibling's":        {h.PurgePITR, purge("alpha-bar-db", "alpha-bar-db"), 404, ""},
		"purge without storage":    {h.PurgePITR, purge("db", "db"), 412, "no archive"},
		"anonymous purge":          {h.PurgePITR, httptest.NewRequest("DELETE", "/", nil), 401, ""},
		"anonymous":                {h.SetPITR, httptest.NewRequest("PUT", "/", strings.NewReader(`{"enabled":true}`)), 401, ""},
	} {
		if code, body := do(tc.f, tc.r); code != tc.code || !strings.Contains(body, tc.want) {
			t.Errorf("%s: %d %s, want %d %q", name, code, body, tc.code, tc.want)
		}
	}
	if cr, _ := h.Kube.GetKusoAddon(context.Background(), "kuso", "alpha-db"); cr.PITREnabled() {
		t.Errorf("a refused enable changed the addon")
	}

	// SetPITR or RestorePITR on another replica holds the addon's PITR lock:
	// the purge must not start under it.
	l, err := addonop.For(h.Kube).Begin(context.Background(), "kuso", "alpha-db", addonop.PITR, addonop.StartTTL)
	if err != nil {
		t.Fatal(err)
	}
	if code, body := do(h.PurgePITR, purge("db", "db")); code != http.StatusConflict || !strings.Contains(body, "busy") {
		t.Errorf("purge under a held PITR lock: %d %s, want 409 busy", code, body)
	}
	l.Release(context.Background())
	do(h.PurgePITR, purge("db", "db"))
	if l, err = addonop.For(h.Kube).Begin(context.Background(), "kuso", "alpha-db", addonop.PITR, addonop.StartTTL); err != nil {
		t.Errorf("a finished purge left the lock held: %v", err)
	}
	l.Release(context.Background())
}

func TestStripPITROnImport(t *testing.T) {
	t.Parallel()
	a := &kube.KusoAddon{
		ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{pitr.CleanupAnnotation: "pending", "keep": "1",
			kube.AnnotationPGUpgrade: `{"phase":"starting","source":"other-db"}`, kube.AnnotationFrozenFor: "x"}},
		Spec: kube.KusoAddonSpec{
			Backup:      &kube.KusoBackup{Schedule: "0 3 * * *", PITR: &kube.KusoBackupPITR{Enabled: true}},
			RestoreFrom: &kube.KusoAddonRestoreFrom{ID: "x"},
		},
	}
	stripPITR(a)
	if a.PITREnabled() || a.Spec.RestoreFrom != nil || a.Annotations[pitr.CleanupAnnotation] != "" || a.Annotations["keep"] != "1" || len(a.Annotations) != 1 || a.Spec.Backup.Schedule == "" {
		t.Errorf("imported addon = %+v %v", a.Spec, a.Annotations)
	}
}

func TestPITRKeysAreNotRestorableDumps(t *testing.T) {
	t.Parallel()
	if pitr.IsArchiveKey("alpha/alpha-db/", stampKey("alpha/alpha-db/", time.Now())) {
		t.Error("a dump reads as archive")
	}
	h := backupsHandlerWithAddons(t, &kube.KusoAddon{ObjectMeta: metav1.ObjectMeta{Name: "alpha-db"}, Spec: kube.KusoAddonSpec{Project: "alpha", Kind: "postgres"}})
	h.Kube.Clientset = k8sfake.NewSimpleClientset(&corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: backupSecretName, Namespace: "kuso"},
		Data:       map[string][]byte{"bucket": []byte("b"), "endpoint": []byte("https://s3.example.com"), "accessKeyId": []byte("a"), "secretAccessKey": []byte("s")},
	})
	code, msg := h.restoreKeyOwned(context.Background(), "alpha", "alpha/alpha-db/pitr/current.json", nil)
	if code != 400 || !strings.Contains(msg, "point-in-time") {
		t.Errorf("restoring an archive object = %d %s", code, msg)
	}
}
