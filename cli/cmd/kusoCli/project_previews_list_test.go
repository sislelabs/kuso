package kusoCli

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"kuso/pkg/kusoApi"
)

func TestProjectUpdate_BranchEnvAndReclaimFlags(t *testing.T) {
	var bodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		bodies = append(bodies, r.Method+" "+r.URL.Path+" "+string(b))
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(srv.Close)
	api = &kusoApi.KusoClient{}
	api.Init(srv.URL, "test-token")
	t.Cleanup(func() { api = nil; resetCmdFlags(projectUpdateCmd) })

	const path = "PATCH /api/projects/shop "
	for _, tc := range []struct {
		flags []string
		want  string
	}{
		{[]string{"--branch-envs", "agent/*", "--branch-envs-ttl", "48h"},
			path + `{"previews":{"branchEnvs":{"pattern":"agent/*","ttl":"48h"}}}`},
		{[]string{"--branch-envs", ""}, path + `{"previews":{"branchEnvs":{"pattern":""}}}`},
		{[]string{"--previews-reclaim-days", "0"}, path + `{"previews":{"reclaimAfterDays":0}}`},
		{[]string{"--deps", "off", "--deps-automerge", "all"}, path + `{"dependencyUpdates":{"enabled":false,"automerge":"all"}}`},
		{[]string{"--config-as-code", "off"}, path + `{"configAsCode":{"enabled":false}}`},
		{[]string{"--config-as-code", "on", "--config-as-code-prune", "on"}, path + `{"configAsCode":{"enabled":true,"allowPrune":true}}`},
	} {
		resetCmdFlags(projectUpdateCmd)
		bodies = nil
		captureStdout(t, func() {
			if _, err := runRoot(t, append([]string{"project", "update", "shop"}, tc.flags...)...); err != nil {
				t.Fatalf("%v: %v", tc.flags, err)
			}
		})
		if len(bodies) != 1 || bodies[0] != tc.want {
			t.Errorf("%v: sent %q, want %q", tc.flags, bodies, tc.want)
		}
	}

	resetCmdFlags(projectUpdateCmd)
	bodies = nil
	if _, err := runRoot(t, "project", "update", "shop", "--branch-envs-ttl", "48h"); err == nil {
		t.Error("--branch-envs-ttl alone: want error")
	}
	if len(bodies) != 0 {
		t.Errorf("sent %q without a pattern", bodies)
	}
}

func TestPrintPreviews_SaysWhatGoesFirst(t *testing.T) {
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	var buf bytes.Buffer
	printPreviews(&buf, []kusoApi.Preview{
		{Name: "preview-br-agent-x", Kind: "branch", Branch: "agent/x",
			Services:   []kusoApi.PreviewService{{Service: "web", URL: "https://web-agent-x.example.com"}},
			LastPushAt: now.Add(-2 * time.Hour).Format(time.RFC3339),
			ExpiresAt:  now.Add(70 * time.Hour).Format(time.RFC3339),
			ReclaimAt:  now.Add(6*24*time.Hour + 22*time.Hour).Format(time.RFC3339)},
		{Name: "preview-pr-7", Kind: "pull-request", PullRequest: 7,
			Services:  []kusoApi.PreviewService{{Service: "web"}},
			ReclaimAt: now.Add(5 * time.Hour).Format(time.RFC3339)},
	}, now)
	out := buf.String()
	for _, want := range []string{"branch agent/x", "web https://web-agent-x.example.com", "2h ago", "2d from now (time to live)", "PR #7", "5h from now (no push)", "(no address)"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
}
