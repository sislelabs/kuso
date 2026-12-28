package coolify

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSnapshot_TellsARefusedTokenFromAnOutage(t *testing.T) {
	for status, refused := range map[int]bool{401: true, 403: true, 500: false, 502: false} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) }))
		_, err := Snapshot(context.Background(), New(srv.URL, "t"))
		srv.Close()
		if err == nil || errors.Is(err, ErrTokenRefused) != refused {
			t.Errorf("Coolify answers %d: err = %v, want ErrTokenRefused = %v", status, err, refused)
		}
	}
}

func TestSnapshot_ReportsStoragesTasksAndDeployCommands(t *testing.T) {
	answers := map[string]string{
		"/projects":  `[]`,
		"/services":  `[]`,
		"/databases": `[]`,
		"/applications": `[{"uuid":"a","build_pack":"nixpacks","git_repository":"acme/web","ports_exposes":"3000","ports_mappings":"9000:3000",
			"post_deployment_command":"npx prisma migrate deploy","pre_deployment_command":null,"limits_memory":"512m","limits_cpus":0,
			"custom_docker_run_options":"--cap-add=NET_ADMIN","is_http_basic_auth_enabled":true,"http_basic_auth_username":"ops","swarm_replicas":1},
			{"uuid":"old","build_pack":"nixpacks","git_repository":"acme/old","ports_exposes":"3000","limits_memory":"0"}]`,
		"/applications/a/storages":        `{"persistent_storages":[{"name":"uploads","mount_path":"/app/uploads"}],"file_storages":[{"mount_path":"/app/conf","is_directory":true}]}`,
		"/applications/a/scheduled-tasks": `[{"name":"purge","command":"node purge.js","frequency":"0 * * * *"}]`,
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, ok := answers[strings.TrimPrefix(r.URL.Path, "/api/v1")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()
	inv, err := Snapshot(context.Background(), New(srv.URL, "t"))
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Join(PlanService(inv.Items[0].App).Dropped, "\n")
	for _, want := range []string{"post_deployment_command", "limits_memory", "ports_mappings", "custom_docker_run_options", "http_basic_auth",
		"volume uploads at /app/uploads", "directory at /app/conf", "purge (0 * * * *): node purge.js"} {
		if !strings.Contains(got, want) {
			t.Errorf("no report line for %s:\n%s", want, got)
		}
	}
	for _, unwanted := range []string{"pre_deployment_command", "limits_cpus", "swarm_replicas", "could not be read"} {
		if strings.Contains(got, unwanted) {
			t.Errorf("report line for unset %s:\n%s", unwanted, got)
		}
	}
	if old := PlanService(inv.Items[1].App).Dropped; len(old) != 1 || !strings.Contains(old[0], "persistent storage and scheduled tasks could not be read") {
		t.Errorf("a Coolify without the endpoints: %q", old)
	}
}
