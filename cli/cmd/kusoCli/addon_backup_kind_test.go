package kusoCli

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"kuso/pkg/kusoApi"
)

func TestBackupKindNamesTheRestore(t *testing.T) {
	cases := []struct {
		in   map[string]any
		want string
	}{
		{map[string]any{"key": "a"}, ""},
		{map[string]any{"kind": "pre-restore", "restoredKey": "shop/db/2026-11-30.sql.gz", "restoredBy": "ana"}, "before restore of 2026-11-30.sql.gz by ana"},
		{map[string]any{"kind": "pre-restore"}, "before restore"},
	}
	for _, c := range cases {
		if got := backupKind(c.in); got != c.want {
			t.Errorf("backupKind(%v) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestBackupPurgeNamesTheDeletedKeys(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"deleted":3,"reason":"addon-deleted","bytes":10,"keysDeleted":["kuso/shop-db-backup-key"]}`))
	}))
	defer srv.Close()
	api = &kusoApi.KusoClient{}
	api.Init(srv.URL, "test-token")
	defer func() { api = nil }()

	out := captureStdout(t, func() {
		if _, err := runRoot(t, "backup", "purge", "shop", "db", "--yes"); err != nil {
			t.Fatal(err)
		}
	})
	if !strings.Contains(out, "deleted 3 objects (addon-deleted)") || !strings.Contains(out, "kuso/shop-db-backup-key") {
		t.Fatalf("purge output:\n%s", out)
	}
}

func TestAddonBackupStatusSaysWhyAJobWaits(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"jobs":[{"name":"db-backup-1","kind":"backup","phase":"Running","message":"Unschedulable 0/3 nodes are available"},{"name":"db-backup-0","kind":"backup","phase":"Succeeded"}]}`))
	}))
	defer srv.Close()
	api = &kusoApi.KusoClient{}
	api.Init(srv.URL, "test-token")
	defer func() { api = nil }()

	out := captureStdout(t, func() {
		if _, err := runRoot(t, "addon-backup", "status", "p", "db"); err != nil {
			t.Fatal(err)
		}
	})
	if !strings.Contains(out, "db-backup-1 is waiting: Unschedulable 0/3 nodes are available") {
		t.Fatalf("status did not say why the job waits:\n%s", out)
	}
}
