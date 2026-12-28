package github

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/runtime"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"

	"kuso/server/internal/kube"
	"kuso/server/internal/notify"
)

// recordRemoved lists the previews d reports gone, as "project env services".
func recordRemoved(d *Dispatcher) *[]string {
	var got []string
	d.PreviewRemoved = func(_ context.Context, project, env string, services []string) error {
		slices.Sort(services)
		got = append(got, project+" "+env+" "+strings.Join(services, ","))
		return nil
	}
	return &got
}

func recordHandled(d *Dispatcher) *[]notify.PushEvent {
	var got []notify.PushEvent
	d.PushHandled = func(_ context.Context, p notify.PushEvent) error { got = append(got, p); return nil }
	return &got
}

func TestPRClosed_ReportsItsPreviewRemoved(t *testing.T) {
	t.Parallel()
	d := newDispatcher(t,
		seedProj("alpha", "https://github.com/example/alpha", "main", true, 5),
		seedSvc("alpha", "web"), seedSvc("alpha", "api"),
		seedPreviewEnv("alpha", "web", 7, "feat/x"),
	)
	// api's preview never came up; its failure is closed all the same.
	d.Kube.Dynamic.(*dynamicfake.FakeDynamicClient).PrependReactor("delete", "kusoenvironments", func(a k8stesting.Action) (bool, runtime.Object, error) {
		if a.(k8stesting.DeleteAction).GetName() == "alpha-web-pr-7" {
			return true, nil, errors.New("etcdserver: request timed out")
		}
		return false, nil, nil
	})
	got := recordRemoved(d)
	if err := d.Dispatch(context.Background(), "pull_request", prBody("closed", "example/alpha", "example/alpha", "feat/x", 7)); err == nil {
		t.Fatal("the failed delete was not reported")
	}
	if want := []string{"alpha preview-pr-7 api"}; !slices.Equal(*got, want) {
		t.Errorf("removed = %q, want %q: web's preview is still there", *got, want)
	}
}

func TestBranchDeleted_ReportsPreviewsThatNeverCameUp(t *testing.T) {
	t.Parallel()
	d := newDispatcher(t, branchProj("agent/*", 0), seedSvc("alpha", "api"), seedSvc("alpha", "web"), seedBranchEnv("api", "agent/x"))
	d.DeleteEnvironment = func(context.Context, string, string) error { return nil } // closes api's own
	got := recordRemoved(d)
	if err := d.DispatchHookBranchPush(context.Background(), "alpha", "api", "agent/x", "", "", "", PushChanges{}, true, nil); err != nil {
		t.Fatal(err)
	}
	if want := []string{"alpha " + kube.BranchEnvScopePrefix + kube.BranchSlug("agent/x") + " web"}; !slices.Equal(*got, want) {
		t.Errorf("removed = %q, want %q", *got, want)
	}
}

// A failed delivery's event says what it was about, and a later delivery
// about the same thing reports that as handled.
func TestDispatchAsync_LaterDeliveryIsReportedHandled(t *testing.T) {
	t.Parallel()
	d := newDispatcher(t, seedProj("alpha", "https://github.com/example/alpha", "main", false, 0), seedSvc("alpha", "web"))
	rec := &recordingEmitter{}
	d.Notifier = rec
	got := recordHandled(d)
	down := true
	failWhile(d, &down, "create", "kusobuilds")
	if dispatchHandled(d, "push", pushOf("main", sha40)) {
		t.Fatal("the failed delivery counted as handled")
	}
	if len(*got) != 0 {
		t.Errorf("a failure was reported handled: %+v", *got)
	}
	const key = "push:example/alpha@refs/heads/main"
	if len(rec.events) != 1 || rec.events[0].Extra["pushKey"] != key || rec.events[0].Extra["delivery"] != "g" {
		t.Fatalf("events = %+v, want one failure about %s", rec.events, key)
	}
	down = false
	if !dispatchHandled(d, "push", pushOf("main", sha40)) {
		t.Fatal("the later delivery failed")
	}
	if len(*got) != 1 || (*got)[0].Key != key {
		t.Errorf("handled = %+v, want %s", *got, key)
	}
}

func TestPullRequestHandled_OnlyWhenTheEventDidTheWork(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		action string
		closed bool
		same   bool
	}{
		{"synchronize", false, true},
		{"reopened", false, true},
		{"closed", true, true},
		{"synchronize", true, false},
		{"edited", false, false},
		{"labeled", false, false},
	} {
		d := newDispatcher(t)
		if tc.closed {
			d.markPRClosed(context.Background(), "example/alpha", 7, time.Now())
		}
		got := recordHandled(d)
		d.pullRequestHandled(context.Background(), notify.PushEvent{Key: "k", ID: "g"}, tc.action, "example/alpha", 7)
		want := notify.PushEvent{ID: "g"}
		if tc.same {
			want.Key = "k"
		}
		if len(*got) != 1 || (*got)[0] != want {
			t.Errorf("%s (closed %v): handled = %+v, want %+v", tc.action, tc.closed, *got, want)
		}
	}
}

func TestHookPullRequest_IsReportedHandled(t *testing.T) {
	t.Parallel()
	d := newDispatcher(t, seedPreviewProj("gl", glRepo, kube.KusoPreviewsSpec{}), seedSvc("gl", "web"))
	got := recordHandled(d)
	if err := runHookPR(t, d, "gl", "web", glPR(PRActionClosed), &hookForge{}); err != nil {
		t.Fatal(err)
	}
	want := "hook:gl:pr:gitlab.example.com/group/app#4"
	if len(*got) != 1 || (*got)[0].Key != want {
		t.Errorf("handled = %+v, want %s", *got, want)
	}
}
