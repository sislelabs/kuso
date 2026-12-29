package needs

import (
	"strings"
	"testing"
	"time"

	"kuso/server/internal/playbooks"
)

func at(h int) *time.Time {
	t := time.Date(2026, 12, 1, h, 0, 0, 0, time.UTC)
	return &t
}

func ids(v View) string {
	var s []string
	for _, it := range v.Items {
		s = append(s, it.ID)
	}
	return strings.Join(s, ",")
}

func TestSelect_RanksSeverityThenProductionThenAge(t *testing.T) {
	t.Parallel()
	items := []Item{
		{ID: "low", Severity: Low, Project: "a"},
		{ID: "high-staging", Severity: High, Project: "a", Env: "staging", Since: at(1)},
		{ID: "high-prod-new", Severity: High, Project: "a", Env: "production", Since: at(5)},
		{ID: "high-prod-old", Severity: High, Project: "a", Since: at(2)},
		{ID: "crit", Severity: Critical, Project: "a"},
	}
	v := Select(items, Viewer{Admin: true}, nil, time.Now(), false, 0)
	if got := ids(v); got != "crit,high-prod-old,high-prod-new,high-staging,low" {
		t.Fatalf("order = %s", got)
	}
	if v.Total != 5 || v.Hidden != 0 {
		t.Fatalf("counts = %+v", v)
	}
}

func TestSelect_ViewerSeesOnlyOwnProjectsAndNoPlatform(t *testing.T) {
	t.Parallel()
	items := []Item{
		{ID: "mine", Severity: High, Project: "a"},
		{ID: "theirs", Severity: Critical, Project: "b"},
		{ID: "platform", Severity: Critical},
		{ID: "my-token", Severity: Medium, Self: "u1"},
		{ID: "their-token", Severity: Medium, Self: "u2"},
	}
	v := Select(items, Viewer{Projects: map[string]bool{"a": true}, Self: "u1"}, nil, time.Now(), false, 0)
	if got := ids(v); got != "mine,my-token" {
		t.Fatalf("member sees %s", got)
	}
	v = Select(items, Viewer{Admin: true, Self: "u9"}, nil, time.Now(), false, 0)
	if got := ids(v); got != "platform,theirs,mine" {
		t.Fatalf("admin sees %s (another user's token must stay private)", got)
	}
}

func TestSelect_DismissHoldsForOneEpisodeSnoozeForItsTime(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	later := now.Add(time.Hour)
	earlier := now.Add(-time.Hour)
	items := []Item{
		{ID: "dismissed", Severity: High, Project: "a", Episode: "e1"},
		{ID: "came-back", Severity: High, Project: "a", Episode: "e2"},
		{ID: "snoozed", Severity: High, Project: "a"},
		{ID: "snooze-over", Severity: High, Project: "a"},
	}
	dis := map[string]Dismissal{
		"dismissed":   {Episode: "e1"},
		"came-back":   {Episode: "e1"},
		"snoozed":     {Until: &later},
		"snooze-over": {Until: &earlier},
	}
	v := Select(items, Viewer{Admin: true}, dis, now, false, 0)
	if got := ids(v); got != "came-back,snooze-over" || v.Hidden != 2 || v.Total != 2 {
		t.Fatalf("visible = %s hidden=%d total=%d", got, v.Hidden, v.Total)
	}
	v = Select(items, Viewer{Admin: true}, dis, now, true, 0)
	if len(v.Items) != 4 || v.Items[1].ID != "dismissed" || v.Items[1].Hidden == nil || v.Items[0].Hidden != nil {
		t.Fatalf("include hidden = %+v", v.Items)
	}
}

func TestSelect_DedupKeepsWorstAndCaps(t *testing.T) {
	t.Parallel()
	var items []Item
	for i := range 80 {
		items = append(items, Item{ID: ID("x", string(rune('a'+i%26)), string(rune('a'+i/26))), Severity: Low, Project: "a"})
	}
	items = append(items, Item{ID: items[0].ID, Severity: Critical, Project: "a"})
	v := Select(items, Viewer{Admin: true}, nil, time.Now(), false, 0)
	if len(v.Items) != Limit || v.Total != 80 || v.Items[0].Severity != Critical {
		t.Fatalf("len=%d total=%d first=%s", len(v.Items), v.Total, v.Items[0].Severity)
	}
}

func TestStale_OnlyClosedDismissalsInVisibleProjects(t *testing.T) {
	t.Parallel()
	until := time.Now().Add(time.Hour)
	dis := map[string]Dismissal{
		"open":         {},
		"closed-a":     {},
		"closed-b":     {},
		"snoozed-a":    {Until: &until},
		"closed-plat":  {},
		"closed-a-two": {},
	}
	proj := map[string]string{"open": "a", "closed-a": "a", "closed-a-two": "a", "closed-b": "b", "snoozed-a": "a", "closed-plat": ""}
	got := Stale(dis, []Item{{ID: "open"}}, Viewer{Projects: map[string]bool{"a": true}}, func(id string) string { return proj[id] })
	if strings.Join(got, ",") != "closed-a,closed-a-two" {
		t.Fatalf("stale = %v", got)
	}
}

func TestPlaybookFix_CommandsNeverEchoAValue(t *testing.T) {
	f := PlaybookFix(playbooks.AddMissingVar, "", playbooks.Target{Project: "shop", Name: "web", Env: "staging", Key: "API_KEY", Value: "s3cret"})
	if strings.Contains(f.CLI, "s3cret") || strings.Contains(f.MCP, "s3cret") {
		t.Fatalf("value leaked: %s | %s", f.CLI, f.MCP)
	}
	if f.CLI != "kuso fix add-missing-var shop web --env staging --key API_KEY --value <value>" {
		t.Fatalf("cli = %s", f.CLI)
	}
	if !strings.HasPrefix(f.MCP, `fix {`) || !strings.Contains(f.MCP, `"playbook":"add-missing-var"`) {
		t.Fatalf("mcp = %s", f.MCP)
	}
}

// r9h A9H-L9: a command fix also carries the MCP request that does it,
// so needs over MCP doesn't hand a shell-less agent a CLI line.
func TestCommandFixCallAPI(t *testing.T) {
	t.Parallel()
	f := CommandFix("Back it up", "kuso addon-backup schedule p db", "").CallAPI("PATCH", "/api/projects/p/addons/db", map[string]any{"backup": map[string]string{"schedule": "0 3 * * *"}})
	if f.CLI == "" || f.MCP != `call_api {"body":{"backup":{"schedule":"0 3 * * *"}},"confirm":true,"method":"PATCH","path":"/api/projects/p/addons/db"}` {
		t.Fatalf("fix = %+v", f)
	}
}
