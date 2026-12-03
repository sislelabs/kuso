package http

import (
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"kuso/server/internal/auth"
	"kuso/server/internal/db"
	"kuso/server/internal/kube"
)

// A fix is open to every token in the scope table because it is only the
// API call it stands for, made through the router with the same token. So
// that call must be refused exactly as it would be made by hand, and a dry
// run must change nothing.
func TestFixIsJudgedAsTheCallItMakes(t *testing.T) {
	dsn := os.Getenv("KUSO_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("KUSO_TEST_PG_DSN not set: the project role check reads the tenancy tables")
	}
	d, err := db.Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	if _, err := d.ExecContext(t.Context(), `TRUNCATE "User" CASCADE`); err != nil {
		t.Fatal(err)
	}
	d.EvictAllTenancy()
	if _, err := d.ExecContext(t.Context(), `INSERT INTO "User" (id, username, email, password, "isActive", provider, "createdAt", "updatedAt")
		VALUES ('root', 'root', 'root@example.com', 'h', true, 'local', NOW(), NOW())`); err != nil {
		t.Fatal(err)
	}
	if err := d.SetUserInstanceRole(t.Context(), "root", db.InstanceRoleAdmin); err != nil {
		t.Fatal(err)
	}
	g := newEnvScopeRigDB(t, d)
	const path = "/api/projects/alpha/fixes/restart"

	read := g.token(t, auth.TokenScope{Access: auth.AccessRead, Projects: []string{"alpha"}})
	if w := call(g.r, read, http.MethodPost, path, `{"target":"web","dryRun":true}`); w.Code != http.StatusForbidden {
		t.Fatalf("a read token used a fix: %d %s", w.Code, w.Body)
	}
	deploy := g.token(t, auth.TokenScope{Access: auth.AccessDeploy, Projects: []string{"alpha"}})
	w := call(g.r, deploy, http.MethodPost, path, `{"target":"web","dryRun":true}`)
	if w.Code != http.StatusOK {
		t.Fatalf("dry run with a deploy token: %d %s", w.Code, w.Body)
	}
	var plan struct {
		Plan string `json:"plan"`
		Call struct{ Method, Path string }
	}
	if err := json.Unmarshal(w.Body.Bytes(), &plan); err != nil || plan.Call.Path != "/api/projects/alpha/services/web/restart" || !strings.Contains(plan.Plan, "web (production)") {
		t.Fatalf("dry run = %s (%v)", w.Body, err)
	}
	if writes := g.writes(); len(writes) != 0 {
		t.Fatalf("a dry run changed %v", writes)
	}
	// A deploy token may restart, but not grow a disk: the addon PATCH
	// behind grow-disk needs full access.
	w = call(g.r, deploy, http.MethodPost, "/api/projects/alpha/fixes/grow-disk", `{"target":"db","size":"50Gi","dryRun":true}`)
	var grow struct {
		PlanID string `json:"planId"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &grow); err != nil || grow.PlanID == "" {
		t.Fatalf("grow-disk dry run: %d %s", w.Code, w.Body)
	}
	w = call(g.r, deploy, http.MethodPost, "/api/projects/alpha/fixes/grow-disk", `{"target":"db","size":"50Gi","planId":"`+grow.PlanID+`"}`)
	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "API token's scope") {
		t.Fatalf("grow-disk with a deploy token: %d %s", w.Code, w.Body)
	}
	if writes := g.writes(); len(writes) != 0 {
		t.Fatalf("a refused fix changed %v", writes)
	}

	other := g.token(t, auth.TokenScope{Access: auth.AccessFull, Projects: []string{"beta"}})
	if w := call(g.r, other, http.MethodPost, path, `{"target":"web","dryRun":true}`); w.Code != http.StatusForbidden {
		t.Fatalf("another project's token: %d %s", w.Code, w.Body)
	}

	staging := g.token(t, auth.TokenScope{Access: auth.AccessFull, Environments: []string{"qa", "staging"}})
	w = call(g.r, staging, http.MethodPost, path, `{"target":"web","env":"production"}`)
	if w.Code != http.StatusForbidden {
		t.Fatalf("an env-limited token used a fix: %d %s", w.Code, w.Body)
	}
	if writes := g.writes(); len(writes) != 0 {
		t.Fatalf("a refused fix changed %v", writes)
	}
}

// C7-3: a fix runs the plan its dry run showed or nothing. A teammate's
// grow since the dry run makes the same confirm a 409, not a second grow.
func TestFixRunsOnlyThePlanShown(t *testing.T) {
	dsn := os.Getenv("KUSO_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("KUSO_TEST_PG_DSN not set: the project role check reads the tenancy tables")
	}
	d, err := db.Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	if _, err := d.ExecContext(t.Context(), `TRUNCATE "User" CASCADE`); err != nil {
		t.Fatal(err)
	}
	d.EvictAllTenancy()
	if _, err := d.ExecContext(t.Context(), `INSERT INTO "User" (id, username, email, password, "isActive", provider, "createdAt", "updatedAt")
		VALUES ('root', 'root', 'root@example.com', 'h', true, 'local', NOW(), NOW())`); err != nil {
		t.Fatal(err)
	}
	if err := d.SetUserInstanceRole(t.Context(), "root", db.InstanceRoleAdmin); err != nil {
		t.Fatal(err)
	}
	g := newEnvScopeRigDB(t, d)
	full := g.token(t, auth.TokenScope{Access: auth.AccessFull, Projects: []string{"alpha"}})
	const path = "/api/projects/alpha/fixes/grow-disk"

	w := call(g.r, full, http.MethodPost, path, `{"target":"db-qa","dryRun":true}`)
	var plan struct {
		Plan   string `json:"plan"`
		PlanID string `json:"planId"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &plan); err != nil || plan.PlanID == "" {
		t.Fatalf("dry run: %d %s", w.Code, w.Body)
	}
	if w := call(g.r, full, http.MethodPost, path, `{"target":"db-qa"}`); w.Code != http.StatusBadRequest {
		t.Errorf("run without the plan id: %d %s, want 400", w.Code, w.Body)
	}
	// A teammate grows the disk while the dialog is open.
	patch := []byte(`{"spec":{"storageSize":"7Gi"}}`)
	if _, err := g.dyn.Resource(kube.GVRAddons).Namespace("kuso").Patch(t.Context(), "alpha-db-qa", types.MergePatchType, patch, metav1.PatchOptions{}); err != nil {
		t.Fatal(err)
	}
	g.writes()
	w = call(g.r, full, http.MethodPost, path, `{"target":"db-qa","planId":"`+plan.PlanID+`"}`)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "plan_changed") || !strings.Contains(w.Body.String(), "from 7Gi") {
		t.Errorf("confirm of the plan from before the grow: %d %s, want 409 plan_changed", w.Code, w.Body)
	}
	if writes := g.writes(); len(writes) != 0 {
		t.Errorf("a stale plan changed %v", writes)
	}
}
