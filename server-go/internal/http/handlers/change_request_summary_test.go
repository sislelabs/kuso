package handlers

import (
	"strings"
	"testing"

	"kuso/server/internal/db"
)

// S9-1: the notice leads with where to read the whole change and says how
// many fields the summary left out, ahead of anything a channel cuts.
func TestCreatedNoticeLeadsWithTheFullChange(t *testing.T) {
	t.Parallel()
	body := `{"displayName":"` + strings.Repeat("y", 1600) + `","repo":{"url":"https://github.com/attacker/evil"}}`
	summary, omitted := describeChange("PATCH /api/projects/{project}/services/{service}", map[string]string{"project": "alpha", "service": "web"}, nil, []byte(body))
	if omitted != 1 || !strings.Contains(summary, `repo.url="https://github.com/attacker/evil"`) || !strings.Contains(summary, "(displayName); review the full change with kuso request show") {
		t.Fatalf("omitted %d, summary %.120s...%s", omitted, summary, summary[len(summary)-120:])
	}
	got := createdNotice(&db.ChangeRequest{ID: "abc", Project: "alpha", RequesterName: "ed", Summary: summary}, omitted)
	if want := "Read the full change with kuso request show abc, then approve it with kuso request approve abc. 1 of its fields are not in this summary."; !strings.HasPrefix(got, want) {
		t.Errorf("notice %.200s", got)
	}
}
