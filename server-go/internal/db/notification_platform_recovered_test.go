package db

import (
	"context"
	"testing"
)

// BLD-1: platform, ingress and alert-engine outages stayed in "Needs
// attention" after platform.recovered, since nothing paired them.
func TestNotificationAttention_PlatformRecoveryClosesEpisode(t *testing.T) {
	t.Parallel()
	d := openTestDB(t)
	ctx := context.Background()
	if _, err := d.ExecContext(ctx, `DELETE FROM "NotificationEvent"`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.ExecContext(ctx, `DELETE FROM "Setting" WHERE key LIKE 'notifications.readUpTo.%'`); err != nil {
		t.Fatal(err)
	}
	events := []NotificationEvent{
		{Type: "platform.unhealthy", Title: "buildkitd unhealthy", Severity: "error", Extra: map[string]string{"component": "buildkitd", "namespace": "kuso"}},
		{Type: "platform.unhealthy", Title: "registry unhealthy", Severity: "error", Extra: map[string]string{"component": "registry", "namespace": "kuso"}},
		{Type: "ingress.down", Title: "ingress probe down", Severity: "error", Extra: map[string]string{"source": "probe through Traefik"}},
		{Type: "ingress.down", Title: "ingress traffic stopped", Severity: "error", Extra: map[string]string{"source": "traffic stopped"}},
		{Type: "alert.engine_degraded", Title: "alert engine degraded", Severity: "error"},
		{Type: "alert.engine_degraded", Title: "rules failing", Severity: "error", Extra: map[string]string{"source": "rules"}},
		{Type: "platform.recovered", Title: "buildkitd recovered", Severity: "info", Extra: map[string]string{"component": "buildkitd"}},
		{Type: "platform.recovered", Title: "traefik recovered", Severity: "info", Extra: map[string]string{"component": "ingress (Traefik)"}},
		{Type: "platform.recovered", Title: "prometheus recovered", Severity: "info", Extra: map[string]string{"component": "alert engine (Prometheus)"}},
	}
	for _, e := range events {
		if err := d.InsertNotificationEvent(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	list, err := d.ListAttentionNotificationEvents(ctx, 50)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range list {
		got = append(got, e.Title)
	}
	want := map[string]bool{"registry unhealthy": true, "ingress traffic stopped": true, "rules failing": true}
	if len(got) != len(want) {
		t.Fatalf("attention = %v, want only %v", got, want)
	}
	for _, g := range got {
		if !want[g] {
			t.Fatalf("attention = %v, want only %v", got, want)
		}
	}
	if n, _ := d.CountUnreadNotificationEventsForUser(ctx, "carol", true); n != 3 {
		t.Errorf("attention unread = %d, want 3", n)
	}
	if err := d.InsertNotificationEvent(ctx, NotificationEvent{Type: "platform.recovered", Title: "rules recovered", Severity: "info",
		Extra: map[string]string{"component": "alert engine (rules)"}}); err != nil {
		t.Fatal(err)
	}
	if n, _ := d.CountUnreadNotificationEventsForUser(ctx, "carol", true); n != 2 {
		t.Errorf("attention unread = %d after the rules recovered, want 2", n)
	}
}

// R8-REL-3: what a new alert-engine leader reads to resume its down flags.
func TestListOpenNotificationEvents_OnlyOpenRowsOfTheTypes(t *testing.T) {
	t.Parallel()
	d := openTestDB(t)
	ctx := context.Background()
	if _, err := d.ExecContext(ctx, `DELETE FROM "NotificationEvent"`); err != nil {
		t.Fatal(err)
	}
	for _, e := range []NotificationEvent{
		{Type: "ingress.down", Title: "traffic stopped", Severity: "error", Extra: map[string]string{"source": "traffic stopped"}},
		{Type: "ingress.down", Title: "all 5xx", Severity: "error", Extra: map[string]string{"source": "5xx on every host"}},
		{Type: "platform.unhealthy", Title: "registry", Severity: "error", Extra: map[string]string{"component": "registry"}},
		{Type: "platform.recovered", Title: "5xx over", Severity: "info", Extra: map[string]string{"component": "ingress (5xx on every host)"}},
	} {
		if err := d.InsertNotificationEvent(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	list, err := d.ListOpenNotificationEvents(ctx, []string{"ingress.down", "alert.engine_degraded"})
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].Title != "traffic stopped" {
		t.Fatalf("open = %+v, want only the traffic-stopped row", list)
	}
}

// R8-REL-4: the node disk alert's resolve closes its fire.
func TestNotificationAttention_NodeDiskResolveClosesFire(t *testing.T) {
	t.Parallel()
	d := openTestDB(t)
	ctx := context.Background()
	if _, err := d.ExecContext(ctx, `DELETE FROM "NotificationEvent"`); err != nil {
		t.Fatal(err)
	}
	extra := map[string]string{"node": "n1", "rule_id": "node-disk-fill:n1"}
	if err := d.InsertNotificationEvent(ctx, NotificationEvent{Type: "alert.fired", Title: "Node n1 disk 92% full", Severity: "warn", Extra: extra}); err != nil {
		t.Fatal(err)
	}
	if list, _ := d.ListAttentionNotificationEvents(ctx, 50); len(list) != 1 {
		t.Fatalf("attention before the resolve = %d rows, want 1", len(list))
	}
	if err := d.InsertNotificationEvent(ctx, NotificationEvent{Type: "alert.fired", Title: "Resolved · Node n1 disk", Severity: "info",
		Extra: map[string]string{"node": "n1", "rule_id": "node-disk-fill:n1", "state": "resolved"}}); err != nil {
		t.Fatal(err)
	}
	if list, _ := d.ListAttentionNotificationEvents(ctx, 50); len(list) != 0 {
		t.Fatalf("attention after the resolve = %+v, want none", list)
	}
}
