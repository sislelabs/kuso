package github

import (
	"context"
	"sync/atomic"
	"testing"

	"kuso/server/internal/kube"
	"kuso/server/internal/kube/kubetest"
)

func setProjectPassword(t *testing.T, d *Dispatcher, secret string) {
	t.Helper()
	if _, err := d.Kube.UpdateKusoProjectWithRetry(context.Background(), "kuso", "alpha", func(p *kube.KusoProject) error {
		p.Spec.Previews.BasicAuthSecret = secret
		return nil
	}); err != nil {
		t.Error(err)
	}
}

// A password set (or cleared) after the event read the project, as late as
// the moment the preview is written, still holds for that preview.
func TestPreview_PasswordChangedWhileItIsBuilt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, verb, before, after string
		second                    bool
	}{
		{"new preview", "create", "", "pw", false},
		{"cleared, new preview", "create", "pw", "", false},
		{"existing preview", "update", "", "pw", true},
		{"cleared, existing preview", "update", "pw", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := e2eShapedDispatcher(t, nil)
			setProjectPassword(t, d, tc.before)
			if tc.second {
				dispatchPR7(t, d)
			}
			var done atomic.Bool
			d.Kube.Dynamic = kubetest.Hook(d.Kube.Dynamic, func(verb, resource, name string) error {
				if verb == tc.verb && resource == "kusoenvironments" && name == "alpha-api-pr-7" && done.CompareAndSwap(false, true) {
					setProjectPassword(t, d, tc.after)
				}
				return nil
			})
			if tc.second {
				// Something for the resync to write.
				if _, err := d.Kube.UpdateKusoEnvironmentWithRetry(context.Background(), "kuso", "alpha-api-pr-7", func(e *kube.KusoEnvironment) error { e.Spec.Branch = "moved"; return nil }); err != nil {
					t.Fatal(err)
				}
				done.Store(false)
				setProjectPassword(t, d, tc.before)
			}
			env := dispatchPR7(t, d)
			if !done.Load() {
				t.Fatal("the race never happened")
			}
			if env.Spec.BasicAuthSecret != tc.after || (env.Spec.BasicAuthMarker != "") != (tc.after != "") {
				t.Errorf("password secret %q marker %q, want %q", env.Spec.BasicAuthSecret, env.Spec.BasicAuthMarker, tc.after)
			}
		})
	}
}

// Reopened on another replica while the close is still tearing down.
func TestTeardown_ReopenedMeanwhileKeepsTheClones(t *testing.T) {
	t.Parallel()
	d := e2eShapedDispatcher(t, nil)
	rec := &recordingPreviewDB{}
	d.PreviewDB = rec
	dispatchPR7(t, d)
	repo := "example/alpha"
	var done atomic.Bool
	d.Kube.Dynamic = kubetest.Hook(d.Kube.Dynamic, func(verb, resource, name string) error {
		if verb == "delete" && resource == "kusoenvironments" && done.CompareAndSwap(false, true) {
			d.clearPRClosed(context.Background(), repo, 7)
		}
		return nil
	})
	if err := d.Dispatch(context.Background(), "pull_request", prBody("closed", repo, repo, "feature", 7)); err != nil {
		t.Fatal(err)
	}
	if !done.Load() {
		t.Fatal("the race never happened")
	}
	if got := rec.calls(); len(got) != 0 {
		t.Errorf("clones of the reopened preview dropped: %v", got)
	}
}
