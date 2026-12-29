package db

import (
	"context"
	"strings"
	"testing"
	"time"
)

// The Errors tab mixed staging and production in one list: the endpoint
// had no env filter, so staging noise read as production errors.
func TestListErrorGroups_FiltersByEnv(t *testing.T) {
	t.Parallel()
	d := openTestDB(t)
	ctx := context.Background()
	now := time.Now().UTC()
	for _, e := range []ErrorEvent{
		{Project: "p", Service: "p-api", Env: "production", Pod: "p1", Fingerprint: "a", Message: "boom", Ts: now},
		{Project: "p", Service: "p-api", Env: "staging", Pod: "s1", Fingerprint: "a", Message: "boom", Ts: now},
		{Project: "p", Service: "p-api", Env: "staging", Pod: "s1", Fingerprint: "b", Message: "other", Ts: now},
	} {
		if err := d.InsertErrorEvent(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	since := now.Add(-time.Hour)
	all, err := d.ListErrorGroups(ctx, "p", "p-api", "", since, 50, 0)
	if err != nil || len(all) != 2 {
		t.Fatalf("all envs: %d groups, err %v; want 2", len(all), err)
	}
	prod, err := d.ListErrorGroups(ctx, "p", "p-api", "production", since, 50, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(prod) != 1 || prod[0].Count != 1 || prod[0].SampleEnv != "production" || prod[0].SamplePod != "p1" {
		t.Fatalf("production groups = %+v", prod)
	}
}

// The sample is one real row, the newest of its group, and groups last seen
// at the same moment page without repeats.
func TestListErrorGroups_TiesAndPaging(t *testing.T) {
	t.Parallel()
	d := openTestDB(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	for _, fp := range []string{"a", "b", "c"} {
		for i, pod := range []string{"pod-1", "pod-2", "pod-3"} {
			ts := now
			if i == 0 {
				ts = now.Add(-time.Hour)
			}
			if err := d.InsertErrorEvent(ctx, ErrorEvent{Project: "p", Service: "p-api", Env: "env-" + pod, Pod: pod,
				Fingerprint: fp, Message: fp + " " + pod, RawLine: fp + " line of " + pod, Ts: ts}); err != nil {
				t.Fatal(err)
			}
		}
	}
	var got []string
	for offset := range 4 {
		page, err := d.ListErrorGroups(ctx, "p", "p-api", "", now.Add(-24*time.Hour), 1, offset)
		if err != nil {
			t.Fatal(err)
		}
		for _, g := range page {
			got = append(got, g.Fingerprint)
			if g.Count != 3 || !g.FirstSeen.Equal(now.Add(-time.Hour)) || !g.LastSeen.Equal(now) ||
				g.SamplePod != "pod-3" || g.SampleEnv != "env-pod-3" || g.SampleLine != g.Fingerprint+" line of pod-3" {
				t.Errorf("group = %+v", g)
			}
		}
	}
	if strings.Join(got, "") != "abc" {
		t.Errorf("pages held %v, want a, b, c once each", got)
	}
}
