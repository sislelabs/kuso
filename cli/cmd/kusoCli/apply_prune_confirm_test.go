package kusoCli

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"kuso/pkg/kusoApi"
)

// apply with prune: true used to POST straight away and delete whatever
// the file no longer lists. The plan is now fetched first and deletions
// need confirmation, which fails closed off a TTY.
func applyPlanServer(t *testing.T, plan string) *[]string {
	t.Helper()
	var reqs []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reqs = append(reqs, r.Method+" "+r.URL.RequestURI())
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, plan)
	}))
	t.Cleanup(srv.Close)
	api = &kusoApi.KusoClient{}
	api.Init(srv.URL, "test-token")
	orig := stdinIsTTYFn
	stdinIsTTYFn = func() bool { return false }
	t.Cleanup(func() { api = nil; stdinIsTTYFn = orig })
	return &reqs
}

func TestConfirmApplyDeletes_RefusesPruneOffTTY(t *testing.T) {
	reqs := applyPlanServer(t, `{"servicesToDelete":["old"],"addonsToDelete":["db"]}`)
	err := confirmApplyDeletes("shop", []byte("project: shop\nprune: true\n"))
	if err == nil || !strings.Contains(err.Error(), "--yes") {
		t.Fatalf("want refusal naming --yes, got %v", err)
	}
	if len(*reqs) != 1 || !strings.Contains((*reqs)[0], "dryRun=1") {
		t.Fatalf("only the dry-run plan may be requested, got %v", *reqs)
	}
}

func TestConfirmApplyDeletes_NoDeletesNoPrompt(t *testing.T) {
	applyPlanServer(t, `{"servicesToUpdate":["api"],"wouldDelete":["service:old"]}`)
	if err := confirmApplyDeletes("shop", []byte("project: shop\n")); err != nil {
		t.Fatalf("plan without deletions must not prompt: %v", err)
	}
}

func TestConfirmApplyDeletes_RefusesDestructiveFieldOffTTY(t *testing.T) {
	applyPlanServer(t, `{"servicesToUpdate":["web"],"changes":[{"resource":"service:web","fields":[{"field":"domains","from":"a.com","to":"","destructive":true}]}]}`)
	err := confirmApplyDeletes("shop", []byte("project: shop\n"))
	if err == nil || !strings.Contains(err.Error(), "--yes") {
		t.Fatalf("destructive field change must need confirmation, got %v", err)
	}
}

func TestConfirmApplyDeletes_NotAppliedDriftNoPrompt(t *testing.T) {
	applyPlanServer(t, `{"changes":[{"resource":"addon:db","notApplied":true,"fields":[{"field":"storageSize","from":"5Gi","to":"","destructive":true}]}]}`)
	if err := confirmApplyDeletes("shop", []byte("project: shop\n")); err != nil {
		t.Fatalf("drift apply won't act on must not prompt: %v", err)
	}
}

func TestConfirmApply_NamesTheSecretsARotationReplaces(t *testing.T) {
	applyRotateSecrets = true
	t.Cleanup(func() { applyRotateSecrets = false })
	const plan = `{"servicesUnchanged":["api"],"secretsToRotate":[{"resource":"service:api","fields":["SESSION_KEY"]}]}`
	reqs := applyPlanServer(t, plan)
	if err := confirmApplyDeletes("shop", []byte("project: shop\n")); err == nil || !strings.Contains(err.Error(), "--yes") {
		t.Fatalf("want refusal naming --yes, got %v", err)
	}
	if len(*reqs) != 1 || !strings.Contains((*reqs)[0], "rotateSecrets=1") {
		t.Fatalf("the plan was asked for without the rotation: %v", *reqs)
	}
	var out bytes.Buffer
	renderApplyResult(&out, &out, []byte(plan), true)
	if !strings.Contains(out.String(), "would replace api.SESSION_KEY") {
		t.Errorf("plan output = %s", out.String())
	}
}
