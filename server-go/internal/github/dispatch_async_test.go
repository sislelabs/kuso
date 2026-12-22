package github

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"

	"kuso/server/internal/builds"
	"kuso/server/internal/kube"
)

type chanEmitter chan builds.EventEnvelope

func (c chanEmitter) Emit(e builds.EventEnvelope) { c <- e }

// BUILD-02: the webhook handler records a delivery for dedup in onSuccess.
// A push whose build could not be created (transient apiserver error) must
// not reach onSuccess, or a redelivery from GitHub is swallowed as a replay
// and the commit is never deployed. The failure must also be surfaced.
func TestDispatchAsync_BuildCreateFailure_SkipsOnSuccessAndNotifies(t *testing.T) {
	t.Parallel()
	body := []byte(`{
		"ref": "refs/heads/main",
		"after": "abcdef0123456789abcdef0123456789abcdef01",
		"repository": {"full_name": "example/alpha", "default_branch": "main"}
	}`)
	for name, failCreate := range map[string]bool{"create fails": true, "create ok": false} {
		t.Run(name, func(t *testing.T) {
			d := newDispatcher(t,
				seedProj("alpha", "https://github.com/example/alpha", "main", false, 0),
				seedSvc("alpha", "web"),
			)
			if failCreate {
				d.Kube.Dynamic.(*dynamicfake.FakeDynamicClient).PrependReactor("create", "kusobuilds",
					func(k8stesting.Action) (bool, runtime.Object, error) {
						return true, nil, errors.New("etcdserver: request timed out")
					})
			}
			notes := make(chanEmitter, 4)
			d.Notifier = notes
			done := make(chan struct{})
			succeeded := false
			d.DispatchAsync(context.Background(), "push", "guid-1", body, time.Minute, func() { succeeded = true })
			go func() {
				// Wait for the serializer to drain the push's key.
				for {
					d.serial.mu.Lock()
					_, running := d.serial.queues[dispatchKey("push", body)]
					d.serial.mu.Unlock()
					if !running {
						close(done)
						return
					}
					time.Sleep(5 * time.Millisecond)
				}
			}()
			select {
			case <-done:
			case <-time.After(10 * time.Second):
				t.Fatal("dispatch did not finish")
			}
			if succeeded == failCreate {
				t.Errorf("onSuccess called = %v, want %v", succeeded, !failCreate)
			}
			if failCreate && len(notes) == 0 {
				t.Error("failed dispatch was not surfaced through the notifier")
			}
		})
	}
}

// dispatchHandled runs one delivery to the end and reports whether it was
// recorded as handled.
func dispatchHandled(d *Dispatcher, event string, body []byte) bool {
	handled := false
	d.DispatchAsync(context.Background(), event, "g", body, time.Minute, func() { handled = true })
	for {
		d.serial.mu.Lock()
		_, running := d.serial.queues[dispatchKey(event, body)]
		d.serial.mu.Unlock()
		if !running {
			return handled
		}
		time.Sleep(3 * time.Millisecond)
	}
}

// failWhile makes verb on resource fail while *on.
func failWhile(d *Dispatcher, on *bool, verb, resource string) {
	d.Kube.Dynamic.(*dynamicfake.FakeDynamicClient).PrependReactor(verb, resource, func(k8stesting.Action) (bool, runtime.Object, error) {
		if *on {
			return true, nil, errors.New("etcdserver: request timed out")
		}
		return false, nil, nil
	})
}

func pushOf(ref, sha string) []byte {
	return fmt.Appendf(nil, `{"ref":"refs/heads/%s","after":"%s","forced":true,"repository":{"full_name":"example/alpha","default_branch":"main"}}`, ref, sha)
}

// ops-3: a pull request event that hit an API error must be told and stay
// redeliverable, and the redelivery must finish the job.
func TestDispatchAsync_FailedPREventIsRedeliverable(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, action, verb, res string }{
		{"opened, env create fails", "opened", "create", "kusoenvironments"},
		{"opened, build create fails", "opened", "create", "kusobuilds"},
		{"opened, list builds fails", "opened", "list", "kusobuilds"},
		{"opened, list services fails", "opened", "list", "kusoservices"},
		{"closed, list services fails", "closed", "list", "kusoservices"},
		{"closed, env delete fails", "closed", "delete", "kusoenvironments"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := newDispatcher(t, seedProj("alpha", "https://github.com/example/alpha", "main", true, 5), seedSvc("alpha", "web"))
			body := func(action string) []byte { return prBody(action, "example/alpha", "example/alpha", "f", 9) }
			if tc.action == "closed" && !dispatchHandled(d, "pull_request", body("opened")) {
				t.Fatal("setup: open failed")
			}
			on := true
			failWhile(d, &on, tc.verb, tc.res)
			notes := make(chanEmitter, 8)
			d.Notifier = notes
			if dispatchHandled(d, "pull_request", body(tc.action)) || len(notes) != 1 {
				t.Errorf("during the fault: want not handled and one notification, got %d", len(notes))
			}
			on = false
			if !dispatchHandled(d, "pull_request", body(tc.action)) {
				t.Error("redelivery failed")
			}
			n := len(buildPhases(t, d, "web"))
			if open := tc.action == "opened"; envExists(d, "alpha-web-pr-9") != open || (open && n != 1) {
				t.Errorf("after redelivery: env exists=%v builds=%d", !open, n)
			}
		})
	}
}

// ops-6: a staging push whose environment list failed builds on redelivery.
func TestDispatchAsync_StagingPushSurvivesListError(t *testing.T) {
	t.Parallel()
	d := newDispatcher(t, seedProj("alpha", "https://github.com/example/alpha", "main", false, 0), seedSvc("alpha", "web"))
	on := true
	failWhile(d, &on, "list", "kusoenvironments")
	push := pushOf("staging", strings.Repeat("c", 40))
	if dispatchHandled(d, "push", push) {
		t.Error("push recorded as handled though its branch could not be checked")
	}
	on = false
	if !dispatchHandled(d, "push", push) || len(buildPhases(t, d, "web")) != 1 {
		t.Error("redelivery did not build")
	}
}

type branchHead string

func (h *branchHead) HeadSHA(context.Context, string, string, string) (string, error) {
	return string(*h), nil
}

// ops-1 end to end: `git push -f` back to a built commit deploys it.
func TestPush_ForcedBackToBuiltCommitDeploysIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	d := newDispatcher(t, seedProj("alpha", "https://github.com/example/alpha", "main", false, 0), seedSvc("alpha", "web"),
		seedPersistentEnv("alpha", "web", "production", "main"))
	head := new(branchHead)
	d.Builds.Remote = head
	shaA, shaB := strings.Repeat("a", 40), strings.Repeat("b", 40)
	for _, sha := range []string{shaA, shaB} {
		*head = branchHead(sha)
		if !dispatchHandled(d, "push", pushOf("main", sha)) {
			t.Fatal("push failed")
		}
		finishBuilds(t, d, "succeeded")
	}
	*head = branchHead(shaA)
	if !dispatchHandled(d, "push", pushOf("main", shaA)) {
		t.Fatal("push back failed")
	}
	e, err := d.Kube.GetKusoEnvironment(ctx, "kuso", "alpha-web-production")
	if err != nil || e.Spec.Image == nil || e.Spec.Image.Tag != shaA[:12] {
		t.Errorf("production image = %+v (err %v), want the build of %s", e.Spec.Image, err, shaA[:12])
	}
}

// finishBuilds ends every running build in phase.
func finishBuilds(t *testing.T, d *Dispatcher, phase string) {
	t.Helper()
	bs, err := d.Kube.ListKusoBuilds(context.Background(), "kuso")
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range bs {
		if b.Spec.Done {
			continue
		}
		patch := fmt.Appendf(nil, `{"metadata":{"annotations":{%q:%q},"labels":{%q:%q}},"spec":{"done":true}}`,
			builds.AnnBuildPhase, phase, builds.LabelBuildState, builds.BuildStateDone)
		if _, err := d.Kube.Dynamic.Resource(kube.GVRBuilds).Namespace("kuso").
			Patch(context.Background(), b.Name, types.MergePatchType, patch, metav1.PatchOptions{}); err != nil {
			t.Fatal(err)
		}
	}
}

// ops-4: a push to a PR keeps the running preview up until the new build is
// promoted, and a preview that never had a build has no image to run.
func TestDispatch_PRSyncKeepsTheRunningImage(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	d := newDispatcher(t, seedProj("alpha", "https://github.com/example/alpha", "main", true, 5), seedSvc("alpha", "web"))
	push := func(action, c string) *kube.KusoImage {
		t.Helper()
		body := strings.ReplaceAll(string(prBody(action, "example/alpha", "example/alpha", "f", 9)), sha40, strings.Repeat(c, 40))
		if err := d.Dispatch(ctx, "pull_request", []byte(body)); err != nil {
			t.Fatal(err)
		}
		e, err := d.Kube.GetKusoEnvironment(ctx, "kuso", "alpha-web-pr-9")
		if err != nil {
			t.Fatal(err)
		}
		return e.Spec.Image
	}
	if img := push("opened", "a"); img != nil {
		t.Fatalf("new preview has image %+v before any build", img)
	}
	if img := push("synchronize", "b"); img != nil {
		t.Fatalf("preview has image %+v before its first build finished", img)
	}
	if _, err := d.Kube.UpdateKusoEnvironmentWithRetry(ctx, "kuso", "alpha-web-pr-9", func(e *kube.KusoEnvironment) error {
		e.Spec.Image = &kube.KusoImage{Repository: "reg/alpha/web", Tag: "b"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	finishBuilds(t, d, "succeeded")
	if img := push("synchronize", "c"); img == nil || img.Tag != "b" {
		t.Errorf("image after the next push = %+v, want the running one", img)
	}
}
