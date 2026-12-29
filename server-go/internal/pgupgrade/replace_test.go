package pgupgrade

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/addons"
	"kuso/server/internal/kube"
)

func (l *lab) toRolledBack() {
	l.t.Helper()
	ctx := context.Background()
	l.toCopied()
	l.now = l.now.Add(time.Minute)
	v, err := l.s.Switch(ctx, "p", "db", Replace{})
	if err != nil {
		l.t.Fatal(err)
	}
	l.want(l.tick(), FinalCopying)
	l.finish(v.Job, batchv1.JobComplete)
	l.want(l.tick(), Switching)
	if v = l.tick(); v.Phase != Switched || !v.HoldsData {
		l.t.Fatalf("after the switch: %+v", v)
	}
	if _, err = l.s.Rollback(ctx, "p", "db"); err != nil {
		l.t.Fatal(err)
	}
	l.want(l.tick(), RolledBack)
	l.now = l.now.Add(time.Minute)
}

// snapshots makes every Snapshot call create a Job it can finish.
func (l *lab) snapshots() {
	l.s.Snapshot = func(ctx context.Context, ns string, a *kube.KusoAddon) (string, string, error) {
		name := "snap-" + l.now.Format("150405")
		_, err := l.cs.BatchV1().Jobs(ns).Create(ctx, &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: name}}, metav1.CreateOptions{})
		return name, "", err
	}
}

// After a rollback the new addon is the only place the writes since the
// switch exist. Copying again and switching again both erase them, so both
// need the addon named and its data stored first.
func TestUpgrade_ReplacingWritesNeedsConfirmAndSnapshot(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for name, act := range map[string]func(*lab, Replace) (*View, error){
		"copy again": func(l *lab, r Replace) (*View, error) {
			return l.s.Start(ctx, "p", "db", Request{Into: "db17", Replace: r})
		},
		"switch again": func(l *lab, r Replace) (*View, error) { return l.s.Switch(ctx, "p", "db", r) },
	} {
		t.Run(name, func(t *testing.T) {
			jobs := func(l *lab) int {
				list, _ := l.cs.BatchV1().Jobs("kuso").List(ctx, metav1.ListOptions{})
				return len(list.Items)
			}
			l := newLab(t, kube.KusoAddonSpec{Version: "16"})
			l.toRolledBack()
			before := jobs(l)
			for _, r := range []Replace{{}, {ConfirmReplace: "db"}, {SkipSnapshot: true}, {ConfirmReplace: "db17"}} {
				if _, err := act(l, r); !errors.Is(err, addons.ErrInvalid) {
					t.Errorf("%+v: err = %v, want ErrInvalid", r, err)
				}
			}
			l.s.Snapshot = func(context.Context, string, *kube.KusoAddon) (string, string, error) {
				return "", "this addon has no backup schedule", nil
			}
			if _, err := act(l, Replace{ConfirmReplace: "db17"}); err == nil || !strings.Contains(err.Error(), "no backup schedule") {
				t.Errorf("without a schedule: %v", err)
			}
			if v, err := l.s.Get(ctx, "p", "db"); err != nil || v.Phase != RolledBack || !v.HoldsData || jobs(l) != before {
				t.Fatalf("a refusal changed something: %+v %v", v, err)
			}

			// The backup fails: nothing is copied, and the data still counts.
			l.snapshots()
			v, err := act(l, Replace{ConfirmReplace: "db17"})
			if err != nil || v.Snapshot == "" || !v.HoldsData {
				t.Fatalf("view = %+v err = %v", v, err)
			}
			l.tick()
			if v = l.tick(); !v.Busy || v.Snapshot == "" || jobs(l) != before+1 || l.a.readOnly["p-db"] {
				t.Fatalf("did not wait for the backup: %+v", v)
			}
			l.finish(v.Snapshot, batchv1.JobFailed)
			if v = l.tick(); v.Busy || !strings.Contains(v.Message, "backup failed") || !v.HoldsData || jobs(l) != before+1 {
				t.Fatalf("after a failed backup: %+v", v)
			}
			if _, err := act(l, Replace{}); !errors.Is(err, addons.ErrInvalid) {
				t.Errorf("after a failed backup: %v, want to be asked again", err)
			}

			// Stored: the copy goes ahead, and what it copied is nobody's.
			l.now = l.now.Add(time.Minute)
			if v, err = act(l, Replace{ConfirmReplace: "db17"}); err != nil {
				t.Fatal(err)
			}
			l.finish(v.Snapshot, batchv1.JobComplete)
			if v = l.tick(); v.Snapshot != "" {
				t.Fatalf("still waiting: %+v", v)
			}
			if v = l.tick(); v.Phase != Copying && v.Phase != FinalCopying {
				t.Fatalf("phase = %s", v.Phase)
			}
			l.finish(v.Job, batchv1.JobFailed)
			if v = l.tick(); !v.HoldsData {
				t.Error("a failed copy rolled back, so the data is still there")
			}
			l.now = l.now.Add(time.Minute)
			if v, err = act(l, Replace{ConfirmReplace: "db17", SkipSnapshot: true}); err != nil || v.Snapshot != "" {
				t.Fatalf("skip: %+v %v", v, err)
			}
			if v = l.tick(); v.Phase != Copying && v.Phase != FinalCopying {
				t.Fatalf("phase = %s", v.Phase)
			}
			l.finish(v.Job, batchv1.JobComplete)
			if v = l.tick(); v.Phase == Copied && v.HoldsData {
				t.Error("a finished copy leaves nothing to lose")
			}
		})
	}
}

// A state saved by an earlier release has no holdsData.
func TestUpgrade_HoldsDataOfOlderState(t *testing.T) {
	t.Parallel()
	for phase, want := range map[string]bool{Copied: false, Failed: false, SwitchFailed: false, Switched: true, RolledBack: true} {
		if got := holdsData(State{Phase: phase}); got != want {
			t.Errorf("%s: %v, want %v", phase, got, want)
		}
	}
}

// Somebody subscribed a service to the copy by hand: it may have written.
func TestUpgrade_CopyInUseNeedsConfirm(t *testing.T) {
	t.Parallel()
	l := newLab(t, kube.KusoAddonSpec{Version: "16"})
	l.toCopied()
	l.a.reading = []string{"p-web-staging"}
	l.now = l.now.Add(time.Minute)
	if _, err := l.s.Switch(context.Background(), "p", "db", Replace{}); !errors.Is(err, addons.ErrInvalid) {
		t.Fatalf("switch: %v", err)
	}
	if _, err := l.s.Start(context.Background(), "p", "db", Request{Into: "db17"}); !errors.Is(err, addons.ErrInvalid) {
		t.Fatalf("copy again: %v", err)
	}
}
