package kusoCli

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"kuso/pkg/kusoApi"
)

type volumeCall struct {
	method, path string
	body         string
}

// volumeServer answers the routes the volume backup commands use and records
// the writes.
func volumeServer(t *testing.T) *[]volumeCall {
	t.Helper()
	var calls []volumeCall
	phases := []string{"Stopping", "Running", "Succeeded"}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		if r.Method != http.MethodGet {
			calls = append(calls, volumeCall{r.Method, r.URL.Path, string(raw)})
		}
		switch {
		case strings.HasSuffix(r.URL.Path, "/services/api") && r.Method == http.MethodGet:
			_, _ = w.Write([]byte(`{"spec":{"volumes":[{"name":"data","mountPath":"/data","backup":{"enabled":true,"schedule":"0 1 * * *","stopDuring":true}},{"name":"cache","mountPath":"/cache"}]}}`))
		case strings.Contains(r.URL.Path, "/jobs/"):
			p := phases[0]
			if len(phases) > 1 {
				phases = phases[1:]
			}
			_, _ = w.Write([]byte(`{"job":"j","phase":"` + p + `"}`))
		case strings.HasSuffix(r.URL.Path, "/run"), strings.HasSuffix(r.URL.Path, "/restore"):
			w.WriteHeader(http.StatusAccepted)
			_, _ = w.Write([]byte(`{"job":"j","stops":true}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	t.Cleanup(srv.Close)
	api = &kusoApi.KusoClient{}
	api.Init(srv.URL, "tok")
	t.Cleanup(func() { api = nil })
	return &calls
}

func runVolumeBackup(args ...string) error {
	c := newServiceVolumeBackupCmd()
	c.SilenceUsage, c.SilenceErrors = true, true
	c.SetArgs(args)
	return c.Execute()
}

// Turning backups on for one volume sends the whole list back with the other
// volumes untouched, and keeps the settings that weren't passed.
func TestVolumeBackupEnable_KeepsTheRest(t *testing.T) {
	calls := volumeServer(t)
	if err := runVolumeBackup("enable", "shop", "api", "data", "--retention", "0"); err != nil {
		t.Fatal(err)
	}
	if len(*calls) != 1 || (*calls)[0].method != http.MethodPatch {
		t.Fatalf("calls = %+v", *calls)
	}
	var req struct {
		Volumes []kusoApi.VolumePatch `json:"volumes"`
	}
	if err := json.Unmarshal([]byte((*calls)[0].body), &req); err != nil || len(req.Volumes) != 2 {
		t.Fatalf("%v %s", err, (*calls)[0].body)
	}
	b := req.Volumes[0].Backup
	if b == nil || !b.Enabled || b.Schedule != "0 1 * * *" || !b.StopDuring || b.RetentionDays == nil || *b.RetentionDays != 0 {
		t.Errorf("data backup = %+v", b)
	}
	if req.Volumes[1].Name != "cache" || req.Volumes[1].Backup != nil {
		t.Errorf("cache = %+v", req.Volumes[1])
	}
	if err := runVolumeBackup("enable", "shop", "api", "nope"); err == nil {
		t.Error("unknown volume accepted")
	}
}

// An in-place restore needs the volume's name typed back; into a new volume
// it doesn't. --wait follows the job to its end.
func TestVolumeBackupRestore_ConfirmAndWait(t *testing.T) {
	defer func(d time.Duration) { restorePollEvery = d }(restorePollEvery)
	restorePollEvery = time.Millisecond
	calls := volumeServer(t)
	for _, args := range [][]string{{"restore", "shop", "api", "data", "k"}, {"restore", "shop", "api", "data", "k", "--confirm", "api"}} {
		if err := runVolumeBackup(args...); err == nil || !strings.Contains(err.Error(), "--confirm data") {
			t.Errorf("%v: %v", args, err)
		}
	}
	if len(*calls) != 0 {
		t.Fatalf("an unconfirmed restore reached the server: %+v", *calls)
	}
	if err := runVolumeBackup("restore", "shop", "api", "data", "k", "--into", "copy", "--wait"); err != nil {
		t.Fatal(err)
	}
	if len(*calls) != 1 || !strings.Contains((*calls)[0].body, `"into":"copy"`) {
		t.Errorf("calls = %+v", *calls)
	}
}

func TestVolumeBackupWords(t *testing.T) {
	for _, c := range []struct {
		healthy, unprotected, scheduled bool
		want                            string
	}{{false, true, false, "UNPROTECTED"}, {false, false, true, "FAILING"}, {true, true, true, "pending"}, {true, false, true, "ok"}} {
		if got := volumeHealthWord(c.healthy, c.unprotected, c.scheduled); got != c.want {
			t.Errorf("%+v = %s", c, got)
		}
	}
	if done, err := volumePhase(volumeJobView{Job: "j", Phase: "Failed", Message: "disk full"}); !done || err == nil || !strings.Contains(err.Error(), "disk full") {
		t.Errorf("failed: %v %v", done, err)
	}
	if done, err := volumePhase(volumeJobView{Phase: "Stopping"}); done || err != nil {
		t.Errorf("stopping: %v %v", done, err)
	}
}
