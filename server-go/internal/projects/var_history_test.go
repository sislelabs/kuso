package projects

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"kuso/server/internal/kube"
	"kuso/server/internal/kube/kubetest"
	"kuso/server/internal/secretguard"
)

func secretValues(t *testing.T, s *Service) map[string]string {
	t.Helper()
	return s.readSecretData(context.Background(), "kuso", "alpha", "alpha-web-secrets")
}

func specValues(t *testing.T, s *Service) map[string]string {
	t.Helper()
	svc, err := s.GetService(context.Background(), "alpha", "web")
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, e := range svc.Spec.EnvVars {
		if conn, key := secretRefNameOf(e.ValueFrom); conn != "" {
			out[e.Name] = conn + "/" + key
			continue
		}
		out[e.Name] = e.Value
	}
	return out
}

// newestFirst turns captured revisions into the run an undo of revs[from] covers.
func newestFirst(revs []capturedRevision, from int) []VarRevision {
	var out []VarRevision
	for i := len(revs) - 1; i >= from; i-- {
		out = append(out, VarRevision{Summary: revs[i].summary, Snapshot: revs[i].snapshot})
	}
	return out
}

func undoFrom(t *testing.T, s *Service, env string, revs []capturedRevision, from int) error {
	t.Helper()
	plan, err := s.PlanVarUndo(context.Background(), "alpha", "web", env, newestFirst(revs, from))
	if err != nil {
		return err
	}
	return s.ApplyVarUndo(context.Background(), plan)
}

// H1 repro A: one deploy changes a managed value and adds several others,
// one of them a ref. Undo must put back exactly what was there.
func TestVarUndoRestoresTheWholeAppliedSet(t *testing.T) {
	t.Parallel()
	s := revisionFixture(t, kube.KusoServiceSpec{PublicEnv: []string{"NEXT_PUBLIC_A"}, EnvVars: []kube.KusoEnvVar{{Name: "NEXT_PUBLIC_A", Value: "one"}}},
		managedSecret("alpha", "web", map[string]string{"FOO": "bar", "KEEP": "k"}))
	revs := captureRevisions(s)
	ctx := context.Background()
	if _, err := s.ApplyServiceChanges(ctx, "alpha", "web", ServiceChangesRequest{
		EnvSet: []ServiceChangeEnvSet{
			{Name: "FOO", Value: "baz"}, {Name: "MULTI", Value: "a\nb"}, {Name: "NEW_TOKEN", Value: "t0ken"}, {Name: "NEXT_PUBLIC_A", Value: "two"},
		},
		EnvUnset: []string{"KEEP"},
	}); err != nil {
		t.Fatal(err)
	}
	if got := secretValues(t, s); got["FOO"] != "baz" || got["KEEP"] != "" {
		t.Fatalf("setup: %v", got)
	}
	ids := map[string]bool{}
	for _, r := range *revs {
		_, _, id, _ := RevisionUndoRef(r.snapshot)
		ids[id] = true
		if strings.Contains(string(r.snapshot), "t0ken") || strings.Contains(string(r.snapshot), "bar") {
			t.Fatalf("revision snapshot carries a value: %s", r.snapshot)
		}
	}
	if len(ids) != 1 || ids[""] {
		t.Fatalf("one applied set must share one undo id, got %v", ids)
	}

	if err := undoFrom(t, s, "", *revs, 2); err != nil {
		t.Fatal(err)
	}
	got := secretValues(t, s)
	if fmt.Sprint(got) != fmt.Sprint(map[string]string{"FOO": "bar", "KEEP": "k"}) {
		t.Errorf("managed values after undo = %v", got)
	}
	if v := specValues(t, s); v["NEXT_PUBLIC_A"] != "one" {
		t.Errorf("literal after undo = %v", v)
	}
	last := (*revs)[len(*revs)-1]
	if _, _, id, ok := RevisionUndoRef(last.snapshot); !ok || id == "" {
		t.Errorf("the undo must itself be undoable: %s", last.snapshot)
	}
}

// H1 repro B: after a bad change was reverted, undoing the next one must
// not bring the first back.
func TestVarUndoDoesNotResurrectAnEarlierBrokenChange(t *testing.T) {
	t.Parallel()
	s := revisionFixture(t, kube.KusoServiceSpec{}, managedSecret("alpha", "web", map[string]string{"FOO": "bar"}))
	revs := captureRevisions(s)
	ctx := context.Background()
	if _, err := s.SetEnvVar(ctx, "alpha", "web", "REF", SetEnvVarRequest{Value: "broken"}); err != nil {
		t.Fatal(err)
	}
	if err := undoFrom(t, s, "", *revs, 0); err != nil {
		t.Fatal(err)
	}
	n := len(*revs)
	if _, err := s.SetEnvValue(ctx, "alpha", "web", "WHOAMI_PORT_NUMBER", "abc"); err != nil {
		t.Fatal(err)
	}
	if err := undoFrom(t, s, "", *revs, n); err != nil {
		t.Fatal(err)
	}
	if v := specValues(t, s); len(v) != 0 {
		t.Errorf("spec after undo = %v, want the pre-REF list", v)
	}
	if v := secretValues(t, s); fmt.Sprint(v) != fmt.Sprint(map[string]string{"FOO": "bar"}) {
		t.Errorf("secret after undo = %v", v)
	}
}

// A value that moved from the CR into the managed Secret moves back.
func TestVarUndoRestoresStorageClass(t *testing.T) {
	t.Parallel()
	s := revisionFixture(t, kube.KusoServiceSpec{EnvVars: []kube.KusoEnvVar{{Name: "OLD", Value: "plain"}}})
	revs := captureRevisions(s)
	if _, err := s.SetEnvValue(context.Background(), "alpha", "web", "OLD", "next"); err != nil {
		t.Fatal(err)
	}
	if err := undoFrom(t, s, "", *revs, 0); err != nil {
		t.Fatal(err)
	}
	if v := specValues(t, s); v["OLD"] != "plain" {
		t.Errorf("spec = %v", v)
	}
	if v := secretValues(t, s); v["OLD"] != "" {
		t.Errorf("secret = %v", v)
	}
}

func TestVarUndoRefusesWhatItCannotRestoreExactly(t *testing.T) {
	t.Parallel()
	s := revisionFixture(t, kube.KusoServiceSpec{}, managedSecret("alpha", "web", map[string]string{"FOO": "bar"}))
	revs := captureRevisions(s)
	ctx := context.Background()
	if _, err := s.SetEnvValue(ctx, "alpha", "web", "FOO", "baz"); err != nil {
		t.Fatal(err)
	}
	// Written behind the history's back (kuso secret set).
	if _, err := s.upsertManagedSecretKey(ctx, "kuso", "alpha", "web", "FOO", "elsewhere", false); err != nil {
		t.Fatal(err)
	}
	if err := undoFrom(t, s, "", *revs, 0); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "FOO") || strings.Contains(err.Error(), "elsewhere") {
		t.Errorf("err = %v, want ErrConflict naming FOO and no value", err)
	}
	legacy := []VarRevision{{Summary: "env set FOO (secret)", Snapshot: json.RawMessage(`{"op":"service.envSecret","informational":true,"keys":["FOO"]}`)}}
	if _, err := s.PlanVarUndo(ctx, "alpha", "web", "", legacy); !errors.Is(err, ErrNotRevertable) {
		t.Errorf("a revision without history: err = %v, want ErrNotRevertable", err)
	}
}

// `kuso secret set` writes through the secrets package; its change must be
// the newest undoable one and undo must put the earlier value back.
func TestRecordSecretWriteIsUndoable(t *testing.T) {
	t.Parallel()
	s := revisionFixture(t, kube.KusoServiceSpec{}, managedSecret("alpha", "web", map[string]string{"API_KEY": "old-v4lue"}))
	revs := captureRevisions(s)
	ctx := context.Background()
	write := func(key, value string) func(context.Context) error {
		return func(ctx context.Context) error {
			_, err := s.upsertManagedSecretKey(ctx, "kuso", "alpha", "web", key, value, false)
			return err
		}
	}
	if err := s.RecordSecretWrite(ctx, "alpha", "web", "API_KEY", "secret set API_KEY", write("API_KEY", "new-v4lue")); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordSecretWrite(ctx, "alpha", "web", "FRESH", "secret set FRESH", write("FRESH", "fr3sh")); err != nil {
		t.Fatal(err)
	}
	if len(*revs) != 2 {
		t.Fatalf("want one revision per write, got %d", len(*revs))
	}
	for _, r := range *revs {
		if s := string(r.snapshot); strings.Contains(s, "v4lue") || strings.Contains(s, "fr3sh") {
			t.Fatalf("revision snapshot carries a value: %s", s)
		}
		if _, _, id, _ := RevisionUndoRef(r.snapshot); id == "" {
			t.Fatalf("revision %q holds no undo reference: %s", r.summary, r.snapshot)
		}
	}
	if err := undoFrom(t, s, "", *revs, 1); err != nil {
		t.Fatal(err)
	}
	if got := secretValues(t, s); got["FRESH"] != "" || got["API_KEY"] != "new-v4lue" {
		t.Fatalf("undo of the newest write: %v", got)
	}
	if err := undoFrom(t, s, "", (*revs)[:1], 0); err != nil {
		t.Fatal(err)
	}
	if got := secretValues(t, s); got["API_KEY"] != "old-v4lue" {
		t.Fatalf("undo of the first write: %v", got)
	}
	n := len(*revs)
	if err := s.RecordSecretWrite(ctx, "alpha", "web", "X", "secret set X", func(context.Context) error { return errors.New("boom") }); err == nil || len(*revs) != n {
		t.Fatalf("a failed write: err = %v, revisions %d -> %d", err, n, len(*revs))
	}
}

func TestVarUndoEnvScopedOverride(t *testing.T) {
	t.Parallel()
	s := revisionFixture(t, kube.KusoServiceSpec{EnvVars: []kube.KusoEnvVar{{Name: "MODE", Value: "prod"}}})
	revs := captureRevisions(s)
	ctx := context.Background()
	if _, err := s.SetEnvScopedVar(ctx, "alpha", "web", "staging", "MODE", SetEnvVarRequest{Value: "stage"}); err != nil {
		t.Fatal(err)
	}
	if err := undoFrom(t, s, "staging", *revs, 0); err != nil {
		t.Fatal(err)
	}
	env, err := s.Kube.GetKusoEnvironment(ctx, "kuso", "alpha-web-staging")
	if err != nil {
		t.Fatal(err)
	}
	if len(env.Spec.EnvOverrides) != 0 || len(env.Spec.EnvVars) != 1 || env.Spec.EnvVars[0].Value != "prod" {
		t.Errorf("staging after undo: overrides=%v vars=%v, want the inherited MODE=prod", env.Spec.EnvOverrides, env.Spec.EnvVars)
	}
}

// Removing an override must fall back to the service's value at once, not
// leave the variable missing until the next service edit.
func TestUnsetEnvScopedVarInheritsAgain(t *testing.T) {
	t.Parallel()
	s := revisionFixture(t, kube.KusoServiceSpec{EnvVars: []kube.KusoEnvVar{{Name: "MODE", Value: "prod"}}})
	ctx := context.Background()
	if _, err := s.SetEnvScopedVar(ctx, "alpha", "web", "staging", "MODE", SetEnvVarRequest{Value: "stage"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UnsetEnvScopedVar(ctx, "alpha", "web", "staging", "MODE"); err != nil {
		t.Fatal(err)
	}
	env, err := s.Kube.GetKusoEnvironment(ctx, "kuso", "alpha-web-staging")
	if err != nil {
		t.Fatal(err)
	}
	if len(env.Spec.EnvVars) != 1 || env.Spec.EnvVars[0].Value != "prod" {
		t.Errorf("vars = %v, want the inherited MODE=prod", env.Spec.EnvVars)
	}
}

func TestVarHistoryIsBoundedAndUnreferenceable(t *testing.T) {
	t.Parallel()
	now := time.Now()
	data := map[string][]byte{}
	for i := range varHistoryMaxEntries + 10 {
		b, _ := json.Marshal(varHistoryEntry{At: now.Add(-time.Duration(i) * time.Minute)})
		data[fmt.Sprint(i)] = b
	}
	old, _ := json.Marshal(varHistoryEntry{At: now.Add(-varHistoryMaxAge - time.Hour)})
	data["old"] = old
	trimVarHistory(data, now)
	if len(data) != varHistoryMaxEntries || data["0"] == nil || data["old"] != nil {
		t.Errorf("kept %d entries, newest=%v old=%v", len(data), data["0"] != nil, data["old"] != nil)
	}
	s := revisionFixture(t, kube.KusoServiceSpec{})
	if err := s.validateSecretRefName(context.Background(), "alpha", "web", kube.VarHistorySecretName("alpha", "web")); err == nil {
		t.Error("an env var must not be able to reference the history Secret")
	}
	captureRevisions(s)
	if _, err := s.SetEnvValue(context.Background(), "alpha", "web", "A", "1"); err != nil {
		t.Fatal(err)
	}
	sec, err := s.Kube.Clientset.CoreV1().Secrets("kuso").Get(context.Background(), "alpha-web-var-history", metav1.GetOptions{})
	if err != nil || sec.Labels[kube.LabelProject] != "alpha" {
		t.Errorf("history secret: %v %v", sec, err)
	}
}

// Another replica writes the variable between the undo's check and its write.
func TestVarUndoRefusesAWriteOnAnotherReplica(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	setup := func(t *testing.T) (*Service, *[]capturedRevision) {
		s := revisionFixture(t, kube.KusoServiceSpec{PublicEnv: []string{"NEXT_PUBLIC_A"}, EnvVars: []kube.KusoEnvVar{{Name: "NEXT_PUBLIC_A", Value: "one"}}},
			managedSecret("alpha", "web", map[string]string{"FOO": "bar"}))
		kubetest.Strict(s.Kube.Dynamic.(*dynamicfake.FakeDynamicClient))
		kubetest.Strict(s.Kube.Clientset.(*k8sfake.Clientset))
		revs := captureRevisions(s)
		if _, err := s.ApplyServiceChanges(ctx, "alpha", "web", ServiceChangesRequest{
			EnvSet: []ServiceChangeEnvSet{{Name: "FOO", Value: "baz"}, {Name: "NEXT_PUBLIC_A", Value: "two"}},
		}); err != nil {
			t.Fatal(err)
		}
		return s, revs
	}
	t.Run("on the service", func(t *testing.T) {
		s, revs := setup(t)
		once(s, "update", "kusoservices", "alpha-web", func() {
			if _, err := s.Kube.UpdateKusoServiceWithRetry(ctx, "kuso", "alpha-web", func(c *kube.KusoService) error {
				c.Spec.EnvVars = []kube.KusoEnvVar{{Name: "NEXT_PUBLIC_A", Value: "three"}}
				return nil
			}); err != nil {
				t.Error(err)
			}
		})
		if err := undoFrom(t, s, "", *revs, 0); !errors.Is(err, ErrConflict) {
			t.Errorf("err = %v, want ErrConflict", err)
		}
		if v := specValues(t, s); v["NEXT_PUBLIC_A"] != "three" {
			t.Errorf("value = %v, want the concurrent write's", v)
		}
	})
	t.Run("in the secret", func(t *testing.T) {
		s, revs := setup(t)
		cs := s.Kube.Clientset.(*k8sfake.Clientset)
		var done atomic.Bool
		cs.PrependReactor("update", "secrets", func(a k8stesting.Action) (bool, runtime.Object, error) {
			if a.(k8stesting.UpdateAction).GetObject().(*corev1.Secret).Name == "alpha-web-secrets" && done.CompareAndSwap(false, true) {
				putKey(t, cs, "alpha-web-secrets", "FOO", "three")
			}
			return false, nil, nil
		})
		if err := undoFrom(t, s, "", *revs, 0); !errors.Is(err, ErrConflict) {
			t.Errorf("err = %v, want ErrConflict", err)
		}
		if got := secretValues(t, s); got["FOO"] != "three" {
			t.Errorf("values = %v, want the concurrent write's", got)
		}
	})
}

// r9e A: undoing the change that added a service's only managed variable
// used to delete the Secret behind secretguard's back, so the guard put the
// undone value back ~10s later. The Secret must stay, empty.
func TestVarUndoOfTheOnlySecretVarKeepsTheSecretEmpty(t *testing.T) {
	t.Parallel()
	s := revisionFixture(t, kube.KusoServiceSpec{})
	revs := captureRevisions(s)
	ctx := context.Background()
	v := "x"
	if _, err := s.SetEnvVar(ctx, "alpha", "web", "J1", SetEnvVarRequest{SecretValue: &v}); err != nil {
		t.Fatal(err)
	}
	env, err := s.Kube.GetKusoEnvironment(ctx, "kuso", "alpha-web-production")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(env.Spec.EnvFromSecrets, "alpha-web-secrets") {
		t.Fatalf("production does not mount the managed Secret: %v", env.Spec.EnvFromSecrets)
	}
	guard := &secretguard.Guard{Kube: s.Kube, Namespace: "kuso"}
	if err := guard.SweepNamespace(ctx, "kuso"); err != nil {
		t.Fatal(err)
	}
	if err := undoFrom(t, s, "", *revs, 0); err != nil {
		t.Fatal(err)
	}
	if err := guard.SweepNamespace(ctx, "kuso"); err != nil {
		t.Fatal(err)
	}
	sec, err := s.Kube.Clientset.CoreV1().Secrets("kuso").Get(ctx, "alpha-web-secrets", metav1.GetOptions{})
	if err != nil {
		t.Fatalf("the managed Secret is gone after the undo: %v", err)
	}
	if len(sec.Data) != 0 {
		t.Fatalf("undone variable is back: %v", sec.Data)
	}
}
