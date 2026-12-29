package pitr

import (
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
)

func TestJudge(t *testing.T) {
	t.Parallel()
	now := day(12, 12)
	arch := func(state string, mark time.Time, reason string, started time.Time, baseAt time.Time) *Archive {
		id := started.Format("20060102T150405Z") + "-1"
		g := Generation{ID: id, Reason: reason, MarkTime: mark, MarkWAL: seg(300)}
		if !baseAt.IsZero() {
			g.Bases = []Base{{StartWAL: seg(1), StopWAL: seg(2), StopTime: baseAt}}
		}
		return &Archive{Current: id, Generations: []Generation{g}, Status: &ArchiverStatus{State: state, At: now.Format(time.RFC3339)}}
	}
	up := Database{ReadySince: now.Add(-48 * time.Hour)}
	old := now.Add(-240 * time.Hour)
	fresh := now.Add(-time.Minute)
	for name, tc := range map[string]struct {
		a       *Archive
		db      Database
		since   time.Time
		state   string
		healthy bool
	}{
		"archiving":             {arch("archiving", fresh, "enabled", old, now.Add(-time.Hour)), up, old, StateArchiving, true},
		"alive, nothing landed": {arch("archiving", now.Add(-16*time.Minute), "enabled", old, now.Add(-time.Hour)), up, old, StateBehind, false},
		"failing for 10 min":    {arch("failed", now.Add(-10*time.Minute), "enabled", old, now.Add(-time.Hour)), up, old, StateFailed, true},
		"database stopped":      {arch("waiting", now.Add(-5*time.Hour), "enabled", old, now.Add(-30*time.Hour)), Database{}, old, StateStarting, true},
		"database just back":    {arch("waiting", now.Add(-5*time.Hour), "enabled", old, now.Add(-30*time.Hour)), Database{ReadySince: fresh}, old, StateStarting, true},
		"just enabled":          {&Archive{}, up, fresh, StateStarting, true},
		"archiver never came":   {&Archive{}, up, now.Add(-20 * time.Minute), StateBehind, false},
		"first base running":    {arch("starting", fresh, "enabled", now.Add(-2*time.Hour), time.Time{}), up, old, StateStarting, true},
		"first base failing":    {arch("failed", fresh, "enabled", now.Add(-2*time.Hour), time.Time{}), up, old, StateFailed, false},
		"first base stuck":      {arch("starting", fresh, "enabled", now.Add(-25*time.Hour), time.Time{}), up, old, StateFailed, false},
		"bases stopped":         {arch("archiving", fresh, "enabled", old, now.Add(-60*time.Hour)), up, old, StateFailed, false},
		"fresh gap":             {arch("gap", fresh, "slot lost", now.Add(-10*time.Minute), time.Time{}), up, old, StateGap, false},
		"gap, base done":        {arch("archiving", fresh, "slot lost", now.Add(-30*time.Minute), now.Add(-20*time.Minute)), up, old, StateArchiving, false},
		"old gap":               {arch("archiving", fresh, "slot lost", now.Add(-20*time.Hour), now.Add(-19*time.Hour)), up, old, StateArchiving, true},
	} {
		v := Judge(tc.a, tc.db, tc.since, now)
		if v.State != tc.state || v.Healthy != tc.healthy {
			t.Errorf("%s: %s healthy=%t (%s), want %s healthy=%t", name, v.State, v.Healthy, v.Detail, tc.state, tc.healthy)
		}
	}
	if v := Judge(arch("gap", fresh, "slot lost", now.Add(-10*time.Minute), time.Time{}), up, old, now); !strings.Contains(v.Detail, "slot lost") {
		t.Errorf("gap reason not surfaced: %s", v.Detail)
	}
}

func TestRestorePhaseFromPod(t *testing.T) {
	t.Parallel()
	st := func(name string, s corev1.ContainerState, last *corev1.ContainerStateTerminated) corev1.ContainerStatus {
		return corev1.ContainerStatus{Name: name, State: s, LastTerminationState: corev1.ContainerState{Terminated: last}}
	}
	ended := func(code int32, msg string) corev1.ContainerState {
		return corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: code, Message: msg}}
	}
	running := corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}
	backoff := corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}}
	waiting := corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "PodInitializing"}}
	done := `{"restored":"r1","target":"t","recoveredTo":"2026-11-30T12:00:00.000000Z","replayedToEnd":true}`
	for name, tc := range map[string]struct {
		cs    []corev1.ContainerStatus
		phase string
		msg   string
	}{
		"fetching":  {[]corev1.ContainerStatus{st("tls-prep", ended(0, ""), nil), st("pitr-fetch", running, nil), st("pitr-recover", waiting, nil)}, RestoreRunning, "downloading"},
		"replaying": {[]corev1.ContainerStatus{st("pitr-fetch", ended(0, ""), nil), st("pitr-recover", running, nil)}, RestoreRunning, "replaying"},
		"failed":    {[]corev1.ContainerStatus{st("pitr-fetch", backoff, &corev1.ContainerStateTerminated{ExitCode: 1, Message: "restore failed: archived WAL segment X is missing"})}, RestoreFailed, "segment X is missing"},
		"done":      {[]corev1.ContainerStatus{st("pitr-fetch", ended(0, ""), nil), st("pitr-recover", ended(0, done), nil), st("pitr-fetch-again", running, nil)}, RestoreDone, ""},
		// The first pass hands over to a replay to the end: not done yet.
		"second pass": {[]corev1.ContainerStatus{st("pitr-fetch", ended(0, ""), nil), st("pitr-recover", ended(0, "no transaction after the target"), nil), st("pitr-fetch-again", running, nil)}, RestoreRunning, "downloading"},
	} {
		res := RestoreResult{Phase: RestoreRunning}
		fromPod(&corev1.Pod{Status: corev1.PodStatus{InitContainerStatuses: tc.cs}}, &res)
		if res.Phase != tc.phase || !strings.Contains(res.Message, tc.msg) {
			t.Errorf("%s: %+v, want %s %q", name, res, tc.phase, tc.msg)
		}
		if name == "done" && (res.RecoveredTo == "" || !res.ReplayedToEnd) {
			t.Errorf("done: %+v", res)
		}
	}
}
