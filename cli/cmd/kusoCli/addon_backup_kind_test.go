package kusoCli

import "testing"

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
