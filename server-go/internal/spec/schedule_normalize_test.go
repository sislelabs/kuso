package spec

import "testing"

// The server stores Sunday as 0; a file that says 7 must not plan a change
// on every apply.
func TestParse_SchedulesAsTheyAreStored(t *testing.T) {
	t.Parallel()
	f, err := Parse([]byte(`project: p
services:
  - name: web
    runtime: dockerfile
    crons:
      - {name: tidy, schedule: "0 4 * * 7", command: [./tidy]}
addons:
  - {name: db, kind: postgres, backup: {schedule: "0 3 * * 7"}}
crons:
  - {name: ping, kind: http, schedule: "@Daily", url: "https://x"}
`))
	if err != nil {
		t.Fatal(err)
	}
	got := []string{(*f.Services[0].Crons)[0].Schedule, f.Addons[0].Backup.Schedule, f.Crons[0].Schedule}
	for i, want := range []string{"0 4 * * 0", "0 3 * * 0", "@daily"} {
		if got[i] != want {
			t.Errorf("schedules = %q, want %q at %d", got, want, i)
		}
	}
}
