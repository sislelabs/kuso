package http

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	k8stesting "k8s.io/client-go/testing"

	"kuso/server/internal/db"
	"kuso/server/internal/kube"
)

func archiveFiles() map[string]string {
	const labels = `"labels":{"kuso.sislelabs.com/project":"beta"}`
	return map[string]string{
		"manifest.json":                  `{"schema":1,"project":"beta","services":1,"addons":2}`,
		"project.json":                   `{"metadata":{"name":"beta"},"spec":{}}`,
		"services/beta-web.json":         `{"metadata":{"name":"beta-web",` + labels + `},"spec":{"project":"beta"}}`,
		"addons/beta-db.json":            `{"metadata":{"name":"beta-db",` + labels + `},"spec":{"project":"beta","kind":"postgres"}}`,
		"addons/beta-db-stage.json":      `{"metadata":{"name":"beta-db-stage","labels":{"kuso.sislelabs.com/project":"beta","kuso.sislelabs.com/env":"stage"}},"spec":{"project":"beta","kind":"postgres"}}`,
		"secrets/services/beta-web.json": `{"NEW":"1"}`,
	}
}

func archiveOf(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var b bytes.Buffer
	gz := gzip.NewWriter(&b)
	tw := tar.NewWriter(gz)
	for _, name := range slices.Sorted(maps.Keys(files)) {
		body := files[name]
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		_, _ = io.WriteString(tw, body)
	}
	_ = tw.Close()
	_ = gz.Close()
	return b.Bytes()
}

func (g *envScopeRig) importArchive(t *testing.T, policy string, files map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/projects/import?policy="+policy, bytes.NewReader(archiveOf(t, files)))
	req.Header.Set("Authorization", "Bearer "+g.session(t, "owner", nil))
	req.Header.Set("Content-Type", "application/gzip")
	w := httptest.NewRecorder()
	g.r.ServeHTTP(w, req)
	return w
}

// importedRig is a cluster where "beta" was itself imported, and has the
// data and credentials a running project gains.
func importedRig(t *testing.T) (*envScopeRig, *db.DB) {
	t.Helper()
	g, d, _ := binRig(t)
	// The fake gives projects no UID, which an owner reference needs.
	g.dyn.PrependReactor("create", "kusoprojects", func(a k8stesting.Action) (bool, runtime.Object, error) {
		o := a.(k8stesting.CreateAction).GetObject()
		o.(metav1.Object).SetUID("uid-1")
		return false, nil, nil
	})
	if w := g.importArchive(t, "error", archiveFiles()); w.Code != http.StatusOK {
		t.Fatalf("first import: %d %s", w.Code, w.Body)
	}
	if _, err := g.cs.CoreV1().Secrets("kuso").Create(t.Context(), &corev1.Secret{ObjectMeta: metav1.ObjectMeta{
		Name: "beta-web-tls", Annotations: map[string]string{"cert-manager.io/certificate-name": "beta-web-tls"}}}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	keep := map[string]string{"helm.sh/resource-policy": "keep"}
	for name, ann := range map[string]map[string]string{"beta-db-conn": keep, "beta-db-stage-conn": keep, "beta-web-repo-token": nil} {
		if _, err := g.cs.CoreV1().Secrets("kuso").Create(t.Context(), &corev1.Secret{ObjectMeta: metav1.ObjectMeta{
			Name: name, Labels: map[string]string{kube.LabelProject: "beta"}, Annotations: ann}}, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	for _, addon := range []string{"beta-db", "beta-db-stage"} {
		if _, err := g.cs.CoreV1().PersistentVolumeClaims("kuso").Create(t.Context(), &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{
			Name: "data-" + addon + "-0", Labels: map[string]string{"app.kubernetes.io/instance": addon}}}, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	return g, d
}

func (g *envScopeRig) has(t *testing.T, gvr schema.GroupVersionResource, name string) bool {
	t.Helper()
	_, err := g.dyn.Resource(gvr).Namespace("kuso").Get(t.Context(), name, metav1.GetOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		t.Fatal(err)
	}
	return err == nil
}

func (g *envScopeRig) wantData(t *testing.T) {
	t.Helper()
	for _, name := range []string{"beta-db-conn", "beta-db-stage-conn", "beta-web-repo-token", "beta-web-tls"} {
		if _, err := g.cs.CoreV1().Secrets("kuso").Get(t.Context(), name, metav1.GetOptions{}); err != nil {
			t.Errorf("secret lost: %v", err)
		}
	}
	for _, name := range []string{"data-beta-db-0", "data-beta-db-stage-0"} {
		if _, err := g.cs.CoreV1().PersistentVolumeClaims("kuso").Get(t.Context(), name, metav1.GetOptions{}); err != nil {
			t.Errorf("addon data lost: %v", err)
		}
	}
}

func importAudit(t *testing.T, d *db.DB) string {
	t.Helper()
	rows, err := d.QueryContext(t.Context(), `SELECT action || ' ' || pipeline || ' ' || message FROM "Audit" WHERE action LIKE 'project.import%' ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	return strings.Join(out, "\n")
}

// A deploy hook of a service that is gone would work again for the next
// service of that name.
func TestImportOverwriteDropsCredentialsOfServicesNotInTheArchive(t *testing.T) {
	t.Parallel()
	g, _ := importedRig(t)
	f := archiveFiles()
	f["manifest.json"] = `{"schema":1,"project":"beta","services":0,"addons":2}`
	delete(f, "services/beta-web.json")
	delete(f, "secrets/services/beta-web.json")
	w := g.importArchive(t, "overwrite", f)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "service beta-web is not in the archive") {
		t.Fatalf("overwrite: %d %s", w.Code, w.Body)
	}
	if _, err := g.cs.CoreV1().Secrets("kuso").Get(t.Context(), "beta-web-repo-token", metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Errorf("the removed service kept its repo token: %v", err)
	}
}

func TestImportOnlyUsesANamespaceOfItsOwn(t *testing.T) {
	t.Parallel()
	g, _, _ := binRig(t)
	in := func(project, ns string) map[string]string {
		return map[string]string{
			"manifest.json": `{"schema":1,"project":"` + project + `"}`,
			"project.json":  `{"metadata":{"name":"` + project + `"},"spec":{"namespace":"` + ns + `"}}`,
		}
	}
	if _, err := g.cs.CoreV1().Namespaces().Create(t.Context(), &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "theirs"}}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	for _, ns := range []string{"kube-system", "theirs", "kuso-alpha"} {
		w := g.importArchive(t, "error", in("beta", ns))
		if (w.Code != http.StatusBadRequest && w.Code != http.StatusConflict) || g.has(t, kube.GVRProjects, "beta") {
			t.Errorf("import into %s: %d %s", ns, w.Code, w.Body)
		}
	}
	if w := g.importArchive(t, "error", in("beta", "kuso-beta")); w.Code != http.StatusOK {
		t.Fatalf("import into its own namespace: %d %s", w.Code, w.Body)
	}
	w := g.importArchive(t, "rename", in("beta", "kuso-beta"))
	var got struct{ Project string }
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != http.StatusOK {
		t.Fatalf("renamed copy: %d %s", w.Code, w.Body)
	}
	u, err := g.dyn.Resource(kube.GVRProjects).Namespace("kuso").Get(t.Context(), got.Project, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if ns, _, _ := unstructured.NestedString(u.Object, "spec", "namespace"); ns != "kuso-"+got.Project {
		t.Errorf("the copy %s runs in namespace %q, next to the original", got.Project, ns)
	}
}

// The old addon goes away seconds after the rest, as a helm uninstall does.
func TestImportOverAnImportedProjectReplacesIt(t *testing.T) {
	t.Parallel()
	g, d := importedRig(t)
	for _, gvr := range []schema.GroupVersionResource{kube.GVRServices, kube.GVRAddons} {
		name := map[string]string{"kusoservices": "beta-web", "kusoaddons": "beta-db"}[gvr.Resource]
		u, err := g.dyn.Resource(gvr).Namespace("kuso").Get(t.Context(), name, metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if refs := u.GetOwnerReferences(); len(refs) != 1 || refs[0].Name != "beta" || refs[0].UID != "uid-1" {
			t.Errorf("%s was imported with owners %v, want its project", name, refs)
		}
	}
	slow := true
	g.dyn.PrependReactor("delete", "kusoaddons", func(a k8stesting.Action) (bool, runtime.Object, error) {
		if !slow {
			return false, nil, nil
		}
		slow = false
		name := a.(k8stesting.DeleteAction).GetName()
		time.AfterFunc(1500*time.Millisecond, func() { _ = g.dyn.Tracker().Delete(kube.GVRAddons, "kuso", name) })
		u, err := g.dyn.Tracker().Get(kube.GVRAddons, "kuso", name)
		if err != nil {
			return true, nil, err
		}
		now := metav1.Now()
		u = u.DeepCopyObject()
		u.(metav1.Object).SetDeletionTimestamp(&now)
		return true, nil, g.dyn.Tracker().Update(kube.GVRAddons, u, "kuso")
	})
	w := g.importArchive(t, "overwrite", archiveFiles())
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"services":1,"environments":0,"addons":2`) {
		t.Fatalf("overwrite: %d %s", w.Code, w.Body)
	}
	time.Sleep(time.Second)
	for name, gvr := range map[string]schema.GroupVersionResource{"beta": kube.GVRProjects, "beta-web": kube.GVRServices, "beta-db": kube.GVRAddons, "beta-db-stage": kube.GVRAddons} {
		if !g.has(t, gvr, name) {
			t.Errorf("%s is missing after the overwrite", name)
		}
	}
	g.wantData(t)
	got := importAudit(t, d)
	for _, want := range []string{
		`project.import beta imported project "beta"`, "policy error",
		`project.import_overwrite beta deleting project "beta"`,
		"policy overwrite): 1 services, 0 environments, 2 addons, 1 secret values",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in the audit trail:\n%s", want, got)
		}
	}
}

func TestImportOverwriteChecksTheArchiveBeforeDeleting(t *testing.T) {
	t.Parallel()
	g, _ := importedRig(t)
	g.dyn.PrependReactor("create", "kusoservices", func(a k8stesting.Action) (bool, runtime.Object, error) {
		c := a.(k8stesting.CreateActionImpl)
		if len(c.CreateOptions.DryRun) > 0 && c.GetObject().(metav1.Object).GetLabels()["bad"] != "" {
			return true, nil, apierrors.NewInvalid(kube.GVRServices.GroupVersion().WithKind("KusoService").GroupKind(), "beta-web", nil)
		}
		return false, nil, nil
	})
	other := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": kube.GVRAddons.GroupVersion().String(), "kind": "KusoAddon",
		"metadata": map[string]any{"name": "other-db", "namespace": "kuso"}, "spec": map[string]any{"project": "other", "kind": "postgres"}}}
	if err := g.dyn.Tracker().Create(kube.GVRAddons, other, "kuso"); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(map[string]string){
		"a file that isn't JSON": func(f map[string]string) { f["secrets/services/beta-web.json"] = `{"NEW":` },
		"a cut short export":     func(f map[string]string) { delete(f, "addons/beta-db.json") },
		"another project's CR": func(f map[string]string) {
			f["services/beta-web.json"] = strings.ReplaceAll(f["services/beta-web.json"], `"project":"beta"`, `"project":"alpha"`)
		},
		"a taken name": func(f map[string]string) {
			f["addons/x.json"] = strings.ReplaceAll(f["addons/beta-db.json"], "beta-db", "other-db")
		},
		"another engine": func(f map[string]string) {
			f["addons/beta-db.json"] = strings.ReplaceAll(f["addons/beta-db.json"], "postgres", "redis")
		},
		"another namespace": func(f map[string]string) {
			f["project.json"] = `{"metadata":{"name":"beta"},"spec":{"namespace":"elsewhere"}}`
		},
		"a refused spec": func(f map[string]string) {
			f["services/beta-web.json"] = strings.Replace(f["services/beta-web.json"], `"labels":{`, `"labels":{"bad":"1",`, 1)
		},
	} {
		f := archiveFiles()
		change(f)
		g.writes()
		w := g.importArchive(t, "overwrite", f)
		if w.Code != http.StatusBadRequest && w.Code != http.StatusConflict {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
		for _, wr := range g.writes() {
			if strings.HasPrefix(wr, "delete") || strings.HasPrefix(wr, "update kusoprojects") {
				t.Errorf("%s: the refused import did %q", name, wr)
			}
		}
	}
	g.wantData(t)
}

func TestImportOverwriteFailsWhenSomethingDoesNotComeBack(t *testing.T) {
	t.Parallel()
	g, d := importedRig(t)
	g.dyn.PrependReactor("create", "kusoaddons", func(a k8stesting.Action) (bool, runtime.Object, error) {
		c := a.(k8stesting.CreateActionImpl)
		if len(c.CreateOptions.DryRun) == 0 && c.GetObject().(metav1.Object).GetName() == "beta-db" {
			return true, nil, apierrors.NewAlreadyExists(kube.GVRAddons.GroupResource(), "beta-db")
		}
		return false, nil, nil
	})
	w := g.importArchive(t, "overwrite", archiveFiles())
	if w.Code != http.StatusInternalServerError || !strings.Contains(w.Body.String(), "beta-db") {
		t.Errorf("overwrite without its database: %d %s", w.Code, w.Body)
	}
	if got := importAudit(t, d); !strings.Contains(got, "not created: addon beta-db") {
		t.Errorf("audit trail:\n%s", got)
	}
}

// An earlier project can be gone while its services and addons are not.
func TestImportOverLeftoversOfAProject(t *testing.T) {
	t.Parallel()
	g, _ := importedRig(t)
	if err := g.dyn.Tracker().Delete(kube.GVRProjects, "kuso", "beta"); err != nil {
		t.Fatal(err)
	}
	if w := g.importArchive(t, "error", archiveFiles()); w.Code != http.StatusConflict || g.has(t, kube.GVRProjects, "beta") {
		t.Errorf("import next to leftovers: %d %s", w.Code, w.Body)
	}
	if w := g.importArchive(t, "overwrite", archiveFiles()); w.Code != http.StatusOK || strings.Contains(w.Body.String(), "already exists") {
		t.Errorf("import over leftovers: %d %s", w.Code, w.Body)
	}
	g.wantData(t)
}
