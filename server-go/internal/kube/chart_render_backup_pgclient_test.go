package kube

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakePGClientRoot builds a stand-in for the image's /usr/libexec holding
// postgresql16/17/18. Each pg_dump and psql reports its major on stderr and
// then runs the PATH stub, so the run records which client was executed.
func fakePGClientRoot(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	for _, v := range []string{"16", "17", "18"} {
		dir := filepath.Join(root, "postgresql"+v)
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		for _, tool := range []string{"pg_dump", "psql"} {
			body := fmt.Sprintf("#!/bin/sh\necho \"ran %s %s\" >&2\nexec %s \"$@\"\n", tool, v, tool)
			if err := os.WriteFile(filepath.Join(dir, tool), []byte(body), 0o755); err != nil {
				t.Fatal(err)
			}
		}
	}
	return root
}

// An 18 pg_dump writes SET transaction_timeout, which a PG16 server rejects
// on restore: backups that exit 0 and cannot be restored. Both backup
// scripts must run the client whose major equals the server's, and the
// newest one only for a server newer than any shipped client.
func TestPostgresBackup_RunsTheServersPgDumpMajor(t *testing.T) {
	t.Parallel()
	inCluster, external := inClusterBackupScript(t), externalBackupScript(t)
	cases := []struct{ versionNum, want string }{
		{"160004", "16"},
		{"170002", "17"},
		{"180001", "18"},
		{"190000", "18"},
	}
	for _, tc := range cases {
		tc := tc
		psql := `case "$*" in *server_version_num*) echo ` + tc.versionNum + `;; esac`
		runs := map[string]func(string, ...string) (string, bool, error){
			"in-cluster": func(s string, r ...string) (string, bool, error) {
				return runInClusterBackup(t, s, "exit 0", psql, r...)
			},
			"external": func(s string, r ...string) (string, bool, error) {
				return runExternalBackup(t, s, "exit 0", psql, r...)
			},
		}
		scripts := map[string]string{"in-cluster": inCluster, "external": external}
		for name, run := range runs {
			name, run := name, run
			t.Run(name+"/"+tc.versionNum, func(t *testing.T) {
				t.Parallel()
				root := fakePGClientRoot(t)
				out, dumped, err := run(scripts[name], "/usr/libexec/", root+"/")
				if err != nil || !dumped {
					t.Fatalf("run failed (dumped=%v): %v\n%s", dumped, err, out)
				}
				if !strings.Contains(out, "ran pg_dump "+tc.want+"\n") {
					t.Errorf("server %s: want pg_dump %s to run:\n%s", tc.versionNum, tc.want, out)
				}
				for _, v := range []string{"16", "17", "18"} {
					if v != tc.want && strings.Contains(out, "ran pg_dump "+v+"\n") {
						t.Errorf("server %s: pg_dump %s ran too:\n%s", tc.versionNum, v, out)
					}
				}
			})
		}
	}
}
