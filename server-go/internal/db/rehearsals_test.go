package db

import (
	"context"
	"errors"
	"testing"
)

func TestRehearsalLifecycle(t *testing.T) {
	t.Parallel()
	d := openTestDB(t)
	ctx := context.Background()
	in := Rehearsal{Project: "acme", Service: "web", Env: "acme-web-production", Namespace: "kuso",
		Image: "reg/acme/web:v2", ImageSpec: []byte(`{"repository":"reg/acme/web","tag":"v2"}`), RequestedBy: "maya"}

	first, created, err := d.StartRehearsal(ctx, in)
	if err != nil || !created || first.Status != RehearsalPending {
		t.Fatalf("start: %+v created=%v err=%v", first, created, err)
	}
	// A second start of the same image joins the live one.
	again, created, err := d.StartRehearsal(ctx, in)
	if err != nil || created || again.ID != first.ID {
		t.Fatalf("second start: %+v created=%v err=%v", again, created, err)
	}

	code := int32(1)
	first.Status, first.Message, first.Result.ExitCode = RehearsalFailed, "exit 1", &code
	first.Result.Locks = []RehearsalLock{{Table: "public.orders", Mode: "AccessExclusiveLock", HeldSeconds: 38}}
	if err := d.SaveRehearsal(ctx, first); err != nil {
		t.Fatalf("save: %v", err)
	}
	// A final rehearsal never goes live again.
	first.Status = RehearsalRunning
	if err := d.SaveRehearsal(ctx, first); !errors.Is(err, ErrRehearsalNotFound) {
		t.Fatalf("reopening a final rehearsal: %v", err)
	}
	latest, err := d.LatestRehearsal(ctx, in.Env, in.Image)
	if err != nil || latest.ID != first.ID || latest.Status != RehearsalFailed || latest.FinishedAt == nil ||
		len(latest.Result.Locks) != 1 || latest.Result.Locks[0].HeldSeconds != 38 || *latest.Result.ExitCode != 1 {
		t.Fatalf("latest: %+v err=%v", latest, err)
	}

	// A retry forgets the failure, so the gate rehearses again.
	if err := d.SupersedeFailedRehearsals(ctx, "acme", "web", in.Image); err != nil {
		t.Fatal(err)
	}
	if _, err := d.LatestRehearsal(ctx, in.Env, in.Image); !errors.Is(err, ErrRehearsalNotFound) {
		t.Fatalf("after supersede: %v", err)
	}
	second, created, err := d.StartRehearsal(ctx, in)
	if err != nil || !created || second.ID == first.ID {
		t.Fatalf("restart: %+v created=%v err=%v", second, created, err)
	}
	open, err := d.UnfinishedRehearsals(ctx)
	if err != nil || len(open) != 2 {
		t.Fatalf("unfinished = %d, %v", len(open), err)
	}
	list, err := d.ListRehearsals(ctx, "acme", "web", 0)
	if err != nil || len(list) != 2 || list[0].ID != second.ID {
		t.Fatalf("list: %+v %v", list, err)
	}
	if _, err := d.GetRehearsal(ctx, "other", "web", second.ID); !errors.Is(err, ErrRehearsalNotFound) {
		t.Fatalf("another project's rehearsal: %v", err)
	}
}
