package http

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/auth"
	"kuso/server/internal/db"
	httphandlers "kuso/server/internal/http/handlers"
	"kuso/server/internal/kube"
)

// readPostRig is the env-scope rig with three callers on project alpha: a
// viewer's login, a read+data token of the instance admin (what
// `kuso setup agent --env production --access read` mints), and a read
// token of a project admin.
func readPostRig(t *testing.T) (*envScopeRig, *db.DB, map[string]string) {
	t.Helper()
	dsn := os.Getenv("KUSO_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("KUSO_TEST_PG_DSN not set")
	}
	d, err := db.Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	for _, q := range []string{`TRUNCATE "User" CASCADE`, `TRUNCATE "ProjectGrant" CASCADE`} {
		if _, err := d.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	for _, who := range []string{"viewer", "boss", "padmin", "outsider"} {
		if _, err := d.Exec(`INSERT INTO "User" (id, username, email, password, "twoFaEnabled", "isActive", provider, "createdAt", "updatedAt")
			VALUES ($1, $1, $1, 'h', false, true, 'local', NOW(), NOW())`, who); err != nil {
			t.Fatal(err)
		}
	}
	if err := d.SetUserInstanceRole(t.Context(), "boss", db.InstanceRoleAdmin); err != nil {
		t.Fatal(err)
	}
	for who, role := range map[string]db.ProjectRole{"viewer": db.ProjectRoleViewer, "padmin": db.ProjectRoleAdmin} {
		if _, err := d.AddProjectGrant(t.Context(), "alpha", who, "", role); err != nil {
			t.Fatal(err)
		}
	}
	g := newEnvScopeRigDB(t, d)
	g.iss.SetProductionPolicy(func(context.Context) (bool, error) { return false, nil })
	sign := func(user string, s *auth.TokenScope) string {
		c := auth.Claims{UserID: user, Username: user, Scope: s}
		if s != nil {
			c.Strategy = "token"
		}
		tok, err := g.iss.Sign(c)
		if err != nil {
			t.Fatal(err)
		}
		return tok
	}
	return g, d, map[string]string{
		"viewer":               sign("viewer", nil),
		"admin's agent token":  sign("boss", &auth.TokenScope{Access: auth.AccessRead, Projects: []string{"alpha"}, Data: true}),
		"project admin's read": sign("padmin", &auth.TokenScope{Access: auth.AccessRead, Projects: []string{"alpha"}}),
	}
}

// Every project route the scope table calls a read, whatever its method,
// gets past RefuseNonWriters for a viewer and for read tokens: the route
// decides by its own rule. Real writes are still refused before the body,
// with the reason.
func TestReadPostRoutesPassRefuseNonWriters(t *testing.T) {
	g, _, toks := readPostRig(t)
	vars := map[string]string{"project": "alpha", "service": "web", "env": "production", "addon": "db", "playbook": "restart"}
	var covered []string
	for _, rt := range allRoutes(t, g.r) {
		if rt.method == http.MethodGet || !strings.HasPrefix(rt.pattern, "/api/projects/{project}") || !auth.ReadRoute(rt.method, rt.pattern) {
			continue
		}
		covered = append(covered, rt.String())
		for who, tok := range toks {
			w := call(g.r, tok, rt.method, fill(rt.pattern, vars), `{"query":"select 1"}`)
			if w.Code == http.StatusForbidden && strings.Contains(w.Body.String(), httphandlers.WriterRoleCode) {
				t.Errorf("%s as %s: refused as a write: %s", rt, who, w.Body)
			}
		}
	}
	for _, want := range []string{"POST /api/projects/{project}/addons/{addon}/sql/query", "POST /api/projects/{project}/fixes/{playbook}"} {
		if !strings.Contains(strings.Join(covered, "\n"), want) {
			t.Errorf("%s isn't a read route any more; covered %v", want, covered)
		}
	}

	restart := "/api/projects/alpha/services/web/restart"
	viewerFull, err := g.iss.Sign(auth.Claims{UserID: "viewer", Strategy: "token", Scope: &auth.TokenScope{Access: auth.AccessFull, Projects: []string{"alpha"}}})
	if err != nil {
		t.Fatal(err)
	}
	outsider, err := g.iss.Sign(auth.Claims{UserID: "outsider"})
	if err != nil {
		t.Fatal(err)
	}
	for tok, want := range map[string]string{
		toks["viewer"]: `your role on project \"alpha\" is viewer; this changes the project and needs the editor role`,
		viewerFull:     `this API token's owner's role on project \"alpha\" is viewer`,
		outsider:       `your role on project \"alpha\" is none`,
	} {
		w := call(g.r, tok, http.MethodPost, restart, "x")
		if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), want) {
			t.Errorf("restart: %d %s, want 403 saying %q", w.Code, w.Body, want)
		}
	}
}

// The agent that reads production runs a SELECT through POST sql/query,
// as the instance admin who set it up may; a read token without data
// access is told what token can.
func TestReadProductionAgentRunsSQL(t *testing.T) {
	g, d, toks := readPostRig(t)
	dsn, err := url.Parse(os.Getenv("KUSO_TEST_PG_DSN"))
	if err != nil {
		t.Fatal(err)
	}
	role := fmt.Sprintf("kuso_sqltest_%d", os.Getpid())
	if _, err := d.Exec(fmt.Sprintf(`CREATE ROLE %s LOGIN NOSUPERUSER PASSWORD 'pw'`, role)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = d.Exec(`DROP ROLE IF EXISTS ` + role) })
	dbName := strings.TrimPrefix(dsn.Path, "/")

	// A database of the shared instance server: the browser connects as
	// its own unprivileged role.
	u := &unstructured.Unstructured{}
	obj, err := runtime.DefaultUnstructuredConverter.ToUnstructured(&kube.KusoAddon{Spec: kube.KusoAddonSpec{Project: "alpha", Kind: "postgres", UseInstanceAddon: "pg"}})
	if err != nil {
		t.Fatal(err)
	}
	u.Object = obj
	u.SetGroupVersionKind(kube.GVRAddons.GroupVersion().WithKind("KusoAddon"))
	u.SetName("alpha-appdb")
	u.SetNamespace("kuso")
	u.SetLabels(map[string]string{kube.LabelProject: "alpha"})
	if err := g.dyn.Tracker().Create(kube.GVRAddons, u, "kuso"); err != nil {
		t.Fatal(err)
	}
	if _, err := g.cs.CoreV1().Secrets("kuso").Create(t.Context(), &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "alpha-appdb-conn", Namespace: "kuso", Labels: map[string]string{kube.LabelProject: "alpha"}},
		Data: bytesOf(map[string]string{"POSTGRES_HOST": dsn.Hostname(), "POSTGRES_PORT": dsn.Port(),
			"POSTGRES_USER": role, "POSTGRES_PASSWORD": "pw", "POSTGRES_DB": dbName}),
	}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}

	w := call(g.r, toks["admin's agent token"], http.MethodPost, "/api/projects/alpha/addons/appdb/sql/query", `{"query":"select 41 + 1 as answer"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("agent's SELECT: %d %s", w.Code, w.Body)
	}
	var out struct {
		Columns []string   `json:"columns"`
		Rows    [][]string `json:"rows"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || len(out.Rows) != 1 || out.Rows[0][0] != "42" {
		t.Fatalf("agent's SELECT answered %s (%v)", w.Body, err)
	}

	w = call(g.r, toks["project admin's read"], http.MethodPost, "/api/projects/alpha/addons/appdb/sql/query", `{"query":"select 1"}`)
	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "a read token with data access can") || !strings.Contains(w.Body.String(), "--access read") {
		t.Errorf("read token without data: %d %s, want a 403 naming the token that can", w.Code, w.Body)
	}
	w = call(g.r, toks["viewer"], http.MethodPost, "/api/projects/alpha/addons/appdb/sql/query", "x")
	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "is viewer") {
		t.Errorf("viewer with a bad body: %d %s, want a 403 naming the role", w.Code, w.Body)
	}
}
