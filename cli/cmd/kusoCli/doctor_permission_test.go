package kusoCli

import "testing"

func TestPermissionGapEffect(t *testing.T) {
	if got, want := permissionGapEffect([]string{"issues:read"}), "dependency bump runs fail on private repos"; got != want {
		t.Fatalf("issues = %q, want %q", got, want)
	}
	if got := permissionGapEffect([]string{"statuses:write", "checks:read"}); got != "kuso can't post build or deploy checks, the wait-for-CI gate can't read CI results" {
		t.Fatalf("statuses+checks = %q", got)
	}
}
