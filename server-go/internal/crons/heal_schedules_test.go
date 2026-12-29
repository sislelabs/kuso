package crons

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/kube"
)

func TestHealSchedules(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cron := func(name, schedule string) *kube.KusoCron {
		return &kube.KusoCron{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "kuso"},
			Spec: kube.KusoCronSpec{Project: "a", Kind: "command", Schedule: schedule, Command: []string{"x"}}}
	}
	s := overlapFixture(t, cron("a-spaced", "@daily "), cron("a-good", "0 3 * * MON"))
	if _, err := s.Kube.CreateKusoProject(ctx, "kuso", &kube.KusoProject{ObjectMeta: metav1.ObjectMeta{Name: "a"}}); err != nil {
		t.Fatal(err)
	}
	for name, schedule := range map[string]string{"a-pg": "0 3 * * 7", "a-typo": "0 25 * * *", "a-off": ""} {
		if _, err := s.Kube.CreateKusoAddon(ctx, "kuso", &kube.KusoAddon{ObjectMeta: metav1.ObjectMeta{Name: name},
			Spec: kube.KusoAddonSpec{Project: "a", Kind: "postgres", Backup: &kube.KusoBackup{Schedule: schedule, RetentionDays: 9}}}); err != nil {
			t.Fatal(err)
		}
	}
	var logs bytes.Buffer
	s.HealSchedules(ctx, slog.New(slog.NewTextHandler(&logs, nil)))
	for name, want := range map[string]string{"a-pg": "0 3 * * 0", "a-typo": "0 25 * * *", "a-off": ""} {
		a, err := s.Kube.GetKusoAddon(ctx, "kuso", name)
		if err != nil || a.Spec.Backup.Schedule != want || a.Spec.Backup.RetentionDays != 9 {
			t.Errorf("%s backup = %+v (%v), want schedule %q", name, a.Spec.Backup, err, want)
		}
	}
	for name, want := range map[string]string{"a-spaced": "@daily", "a-good": "0 3 * * MON"} {
		if c, err := s.Kube.GetKusoCron(ctx, "kuso", name); err != nil || c.Spec.Schedule != want {
			t.Errorf("%s schedule = %q (%v), want %q", name, c.Spec.Schedule, err, want)
		}
	}
	if !strings.Contains(logs.String(), "never runs") || !strings.Contains(logs.String(), "a-typo") {
		t.Errorf("the schedule that can't be fixed isn't reported:\n%s", logs.String())
	}
}
