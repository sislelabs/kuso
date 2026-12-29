package handlers

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/failures"
	"kuso/server/internal/kube"
	"kuso/server/internal/needs"
	"kuso/server/internal/playbooks"
	"kuso/server/internal/projects"
)

type crashReportSvc struct {
	ProjectsAPI
	report *projects.CrashReport
}

func (c crashReportSvc) CrashReport(context.Context, string, string, string) (*projects.CrashReport, *projects.ContainerWaiting, error) {
	return c.report, nil, nil
}

func TestNeedsWorkloads_MissingVariableIsTheFix(t *testing.T) {
	t.Parallel()
	cs := fake.NewSimpleClientset(needsPod("web", "shop-web-production", "CrashLoopBackOff", false))
	cls := failures.Classify([]string{"Error: environment variable DATABASE_URL not set"}, failures.Signal{Reason: "Error", ExitCode: 1, Runtime: true})
	h := &ProjectsHandler{Kube: &kube.Client{Clientset: cs}, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Svc: crashReportSvc{report: &projects.CrashReport{Classification: &cls}}}
	envs := map[string]needsEnv{"kuso/shop-web-production": {project: "shop", service: "web", env: "production"}}
	items, err := h.needsWorkloads(t.Context(), envs)
	if err != nil || len(items) != 1 {
		t.Fatalf("items = %+v, err %v", items, err)
	}
	it := items[0]
	if !strings.Contains(it.Cause, "DATABASE_URL is not set") {
		t.Fatalf("cause = %q", it.Cause)
	}
	if it.Fixes[0].CLI != "kuso env set shop web DATABASE_URL=<value>" {
		t.Fatalf("first fix = %+v", it.Fixes[0])
	}
	for _, f := range it.Fixes {
		if f.Playbook == playbooks.Restart {
			t.Fatalf("a restart can't set a variable: %+v", it.Fixes)
		}
	}
}

func TestOfferableFixes_OnlyWhatTheFixHandlerWouldRun(t *testing.T) {
	t.Parallel()
	builds := `[]`
	revisions := `[]`
	mux := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/builds"):
			io.WriteString(w, builds)
		case strings.Contains(r.URL.Path, "/revisions/service/"):
			io.WriteString(w, revisions)
		default:
			http.NotFound(w, r)
		}
	})
	sub := subCaller{h: mux, r: httptest.NewRequest(http.MethodGet, "/api/needs", nil)}
	tgt := svcTarget("shop", "web", "staging")
	item := func() []needs.Item {
		return []needs.Item{{ID: "x", Fixes: []needs.Fix{
			needs.PlaybookFix(playbooks.Restart, "", tgt),
			needs.PlaybookFix(playbooks.Rollback, "", tgt),
			needs.PlaybookFix(playbooks.RevertConfig, "", tgt),
			needs.CommandFix("See why", "kuso service crash shop web --env staging", ""),
		}}}
	}
	playbooksOf := func(fs []needs.Fix) []playbooks.ID {
		var out []playbooks.ID
		for _, f := range fs {
			out = append(out, f.Playbook)
		}
		return out
	}

	items := item()
	shared := items[0].Fixes
	offerableFixes(sub, items)
	if got := playbooksOf(items[0].Fixes); len(got) != 2 || got[0] != playbooks.Restart || got[1] != "" {
		t.Fatalf("no live build and no config change: fixes = %v", got)
	}
	if shared[1].Playbook != playbooks.Rollback {
		t.Fatal("the snapshot's fixes were edited in place")
	}

	builds = `[{"id":"b2","branch":"main","status":"succeeded","imageTag":"t2","liveEnvs":["staging"]},{"id":"b1","branch":"main","status":"succeeded","imageTag":"t1"}]`
	revisions = `[{"id":"r1","createdAt":"2026-12-01T00:00:00Z"}]`
	items = item()
	offerableFixes(sub, items)
	if got := playbooksOf(items[0].Fixes); len(got) != 4 {
		t.Fatalf("both preconditions hold: fixes = %v", got)
	}
}
