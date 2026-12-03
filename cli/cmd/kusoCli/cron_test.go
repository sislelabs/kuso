package kusoCli

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"kuso/pkg/kusoApi"
)

// spec.image is replaced whole server-side, so a tag-only edit must
// carry the live pull secret (and repo/policy) or the next run of a
// private image is ImagePullBackOff.
func TestCronEditImageTagKeepsPullSecret(t *testing.T) {
	var patched kusoApi.UpdateProjectCronRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPatch {
			b, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(b, &patched)
			_, _ = io.WriteString(w, `{}`)
			return
		}
		_, _ = io.WriteString(w, `[{"metadata":{"name":"shop-sync"},"spec":{"image":{"repository":"ghcr.io/acme/sync","tag":"v3","pullPolicy":"Always","pullSecret":"regcred"}}}]`)
	}))
	t.Cleanup(srv.Close)
	api = &kusoApi.KusoClient{}
	api.Init(srv.URL, "test-token")
	t.Cleanup(func() {
		api = nil
		cronEditCmd.Flags().Lookup("image-tag").Changed = false
		pCronImageTag = "latest"
	})

	captureStdout(t, func() {
		if _, err := runRoot(t, "cron", "edit", "shop", "sync", "--image-tag", "v4"); err != nil {
			t.Fatal(err)
		}
	})
	img := patched.Image
	if img == nil || img.Repository != "ghcr.io/acme/sync" || img.Tag != "v4" || img.PullPolicy != "Always" || img.PullSecret != "regcred" {
		t.Fatalf("image %+v", img)
	}
}

// cron edit on a service's cron names the command that edits it.
func TestCronEditServiceCronPointsAtEditService(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPatch {
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"error":"not found"}`)
			return
		}
		_, _ = io.WriteString(w, `[{"metadata":{"name":"shop-api-report"},"spec":{"service":"shop-api","schedule":"@daily"}}]`)
	}))
	t.Cleanup(srv.Close)
	api = &kusoApi.KusoClient{}
	api.Init(srv.URL, "test-token")
	t.Cleanup(func() {
		api = nil
		cronEditCmd.Flags().Lookup("schedule").Changed = false
	})
	_, err := runRoot(t, "cron", "edit", "shop", "report", "--schedule", "@hourly")
	if err == nil || !strings.Contains(err.Error(), "kuso cron edit-service shop api report") {
		t.Fatalf("err = %v", err)
	}
}
