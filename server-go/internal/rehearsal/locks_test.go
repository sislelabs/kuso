package rehearsal

import (
	"strings"
	"testing"

	"kuso/server/internal/db"
)

func rows(lines ...string) string {
	return strings.ReplaceAll(strings.Join(lines, "\n"), "|", "\x1f")
}

func TestSummarizeLocks(t *testing.T) {
	t.Parallel()
	log := rows(
		"T|100||||",
		"L|100|71|AccessExclusiveLock|public.orders|true",
		"X|100|71|3||",
		"T|101||||",
		"L|101|71|AccessExclusiveLock|public.orders|true",
		"L|101|72|ShareLock|public.users|false",
		"X|101|71|4||",
		"T|102||||",
		"L|104|71|AccessExclusiveLock|public.orders|true",
		"L|102|71|ShareLock|public.users|true",
		"psql: error: connection refused",
		"X|102|71|notanumber||",
	)
	s := summarizeLocks([]string{log, rows("T|100||||", "X|100|90|40||")})
	if s.Samples != 4 || s.LongestTxS != 40 {
		t.Fatalf("samples=%d longest=%d", s.Samples, s.LongestTxS)
	}
	want := []db.RehearsalLock{
		{Table: "public.orders", Mode: "AccessExclusiveLock", HeldSeconds: 5},
		{Table: "public.users", Mode: "ShareLock", HeldSeconds: 1},
	}
	if len(s.Locks) != len(want) {
		t.Fatalf("locks = %+v", s.Locks)
	}
	for i := range want {
		if s.Locks[i] != want[i] {
			t.Fatalf("lock %d = %+v, want %+v (a lock only waited for is not held)", i, s.Locks[i], want[i])
		}
	}
}
