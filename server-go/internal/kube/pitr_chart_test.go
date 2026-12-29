package kube

import (
	"regexp"
	"strings"
	"testing"
)

var pitrVolatile = regexp.MustCompile(`(?m)^(\s+(?:[A-Z_]+|password|key|tls\.crt|tls\.key)): "?[A-Za-z0-9+/=]{8,}"?$`)

func renderedKind(t *testing.T, out, kind, name string) string {
	t.Helper()
	for _, doc := range strings.Split(out, "\n---\n") {
		if strings.Contains(doc, "\nkind: "+kind+"\n") && strings.Contains(doc, name) {
			return strings.TrimSpace(pitrVolatile.ReplaceAllString(doc, "$1: X"))
		}
	}
	return ""
}

// Turning archiving on must not change the database's own objects: any
// difference in the StatefulSet restarts it.
func TestPITRChart_DatabaseUntouched(t *testing.T) {
	t.Parallel()
	for _, base := range [][]string{
		{"version=16"}, {"version=18", "appRole=true"}, {"version=17", "tls=require", "podHardening=true", "backup.schedule=0 3 * * *"},
	} {
		off := helmTemplateAddon(t, "postgres", base...)
		on := helmTemplateAddon(t, "postgres", append(append([]string{}, base...), "backup.pitr.enabled=true")...)
		for _, kind := range []string{"StatefulSet", "Service"} {
			a, b := renderedKind(t, off, kind, "test-addon"), renderedKind(t, on, kind, "test-addon")
			if a == "" || a != b {
				t.Errorf("%v: %s changes when pitr is enabled", base, kind)
			}
		}
		if strings.Contains(off, "wal-archiver") || strings.Contains(off, "pitr-") {
			t.Errorf("%v: pitr objects render by default", base)
		}
		if strings.Contains(renderedKind(t, off, "StatefulSet", "test-addon"), "network-egress-public") {
			t.Errorf("%v: an ordinary database got public egress", base)
		}
		if a := renderedKind(t, on, "Deployment", "test-addon-wal"); !strings.Contains(a, "wal-archiver") {
			t.Errorf("%v: no archiver rendered", base)
		}
		if renderedKind(t, on, "Secret", `"test-addon-backup-key"`) == "" {
			t.Errorf("%v: archiving without an encryption key Secret", base)
		}
	}
}

func TestPITRChart_OnlySupportedShapes(t *testing.T) {
	t.Parallel()
	for _, sets := range [][]string{
		{"version=15"}, {"version=19"}, {"version=latest"}, {"version=16", "ha=true"}, {"version=16", "useInstanceAddon=pg"}, {"version=16", "external.secretName=x"},
	} {
		if out := helmTemplateAddon(t, "postgres", append(sets, "backup.pitr.enabled=true")...); strings.Contains(out, "wal-archiver") {
			t.Errorf("%v renders an archiver", sets)
		}
	}
	if out := helmTemplateAddon(t, "mysql", "backup.pitr.enabled=true"); strings.Contains(out, "wal-archiver") {
		t.Error("mysql renders an archiver")
	}
}

// A restored addon's pod template may depend only on what its own spec
// stamps: a release's backup image or other settings must not restart it.
func TestPITRChart_RestoreTemplateIsStable(t *testing.T) {
	t.Parallel()
	base := []string{"version=16", "restoreFrom.id=r", "restoreFrom.image=img@sha256:1", "restoreFrom.keySecret=k", "restoreFrom.s3Secret=s"}
	a := renderedKind(t, helmTemplateAddon(t, "postgres", base...), "StatefulSet", "test-addon")
	b := renderedKind(t, helmTemplateAddon(t, "postgres", append(base, "backup.image=other:v9", "backup.schedule=0 3 * * *", "backup.bucket=zzz", "backup.pitr.enabled=true")...), "StatefulSet", "test-addon")
	if a == "" || a != b {
		t.Error("backup settings change a restored database's pod template")
	}
	if strings.Contains(a, "kuso-backup:") || !strings.Contains(a, "img@sha256:1") {
		t.Error("the restore containers don't use the stamped image")
	}
	if strings.Count(a, "optional: true") < 2 {
		t.Error("the restore's Secret refs must be optional: the source may be gone")
	}
	if !strings.Contains(a, "network-egress-public") {
		t.Error("the restore can't reach the bucket")
	}
	done := renderedKind(t, helmTemplateAddon(t, "postgres", append(base, "restoreFrom.finished=true")...), "StatefulSet", "test-addon")
	if strings.Contains(done, "network-egress-public") || !strings.Contains(done, "pitr-fetch") {
		t.Error("a finished restore must lose its internet egress and nothing else")
	}
	for _, c := range strings.Split(a, "- name: pitr-fetch")[1:] {
		if !strings.Contains(strings.Split(c, "volumeMounts")[0], "limits:") {
			t.Error("restore fetch container without limits")
		}
	}
	if strings.Contains(a, "restore-tmp\n          emptyDir: {}") || strings.Count(a, "sizeLimit") == 0 {
		t.Error("restore-tmp without a sizeLimit")
	}
	w := renderedKind(t, helmTemplateAddon(t, "postgres", "version=16", "backup.pitr.enabled=true"), "Deployment", "test-addon-wal")
	if !strings.Contains(w, "limits:") || !strings.Contains(w, "sizeLimit") {
		t.Error("archiver without limits")
	}
	if strings.Contains(renderedKind(t, helmTemplateAddon(t, "mysql", "restoreFrom.id=r"), "StatefulSet", "test-addon"), "pitr-") {
		t.Error("restore containers on mysql")
	}
}
