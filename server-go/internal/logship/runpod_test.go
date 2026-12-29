package logship

import (
	"context"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"kuso/server/internal/db"
)

// A kuso run pod is deleted seconds after it exits (spec.done), so between
// two ticks. The pod event has to bring the reconcile forward.
func TestRunPodShippedBeforeItIsDeleted(t *testing.T) {
	t.Parallel()
	logs := &fakeLogs{lines: map[string][]fakeLine{}}
	s, cs := newTestShipper(logs)
	tick(t, s)

	run := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name: "shop-api-run-abc-x1", Namespace: "kuso", UID: types.UID("uid-run"),
			Labels: map[string]string{
				"app.kubernetes.io/name":     "kusorun",
				"app.kubernetes.io/instance": "shop-api-run-abc",
				"kuso.sislelabs.com/project": "shop",
				"kuso.sislelabs.com/service": "shop-api",
				"kuso.sislelabs.com/run":     "shop-api-run-abc",
				"kuso.sislelabs.com/env":     "production",
			},
		},
		Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "run"}}},
		Status: corev1.PodStatus{Phase: corev1.PodSucceeded, ContainerStatuses: []corev1.ContainerStatus{{
			Name: "run", State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{}},
		}}},
	}
	logs.add(run.Name, "run", time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC), "migrated 3 tables")
	ctx := context.Background()
	if _, err := cs.CoreV1().Pods("kuso").Create(ctx, run, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}

	s.notePod(run)
	select {
	case <-s.kick:
	default:
		t.Fatal("a new run pod did not kick a reconcile")
	}
	tick(t, s)
	s.notePod(run)
	select {
	case <-s.kick:
		t.Fatal("an already shipped pod kicked another reconcile")
	default:
	}
	if err := cs.CoreV1().Pods("kuso").Delete(ctx, run.Name, metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	tick(t, s)

	s.bufMu.Lock()
	lines := append([]db.LogLine(nil), s.buf...)
	s.bufMu.Unlock()
	if len(lines) != 1 {
		t.Fatalf("shipped %d lines, want 1: %+v", len(lines), lines)
	}
	if l := lines[0]; l.Project != "shop" || l.Service != "shop-api" || l.Env != "production" || l.Line != "migrated 3 tables" {
		t.Fatalf("stored as %+v", l)
	}
}
