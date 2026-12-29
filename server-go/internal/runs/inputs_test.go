package runs

import (
	"context"
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	kubefake "k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/kube"
	"kuso/server/internal/redact"
)

// inPod plays the kubelet: it reads secretKeyRefs and replaces $(NAME) and
// $$ in plain values and arguments, never in a value read from a Secret.
func inPod(argv []string, env []kube.KusoRunEnv, secret map[string][]byte) ([]string, map[string]string) {
	vars := map[string]string{"HOST": "db.internal"}
	expand := func(s string) string {
		return regexp.MustCompile(`\$\$|\$\([^)]*\)`).ReplaceAllStringFunc(s, func(m string) string {
			if m == "$$" {
				return "$"
			}
			if v, ok := vars[m[2:len(m)-1]]; ok {
				return v
			}
			return m
		})
	}
	for _, e := range env {
		if ref, _ := e.ValueFrom["secretKeyRef"].(map[string]any); ref != nil {
			vars[e.Name] = string(secret[ref["key"].(string)])
		} else {
			vars[e.Name] = expand(e.Value)
		}
	}
	out := slices.Clone(argv)
	for i := range out {
		out[i] = expand(out[i])
	}
	return out, vars
}

// What a person types into a run stayed readable in its record for good. It
// must reach the process unchanged and nothing of it the CR.
func TestInputs_KeepSecretsOutAndTheCommandTheSame(t *testing.T) {
	const pw = "s3cr3t-Passw0rd-xyz"
	argv := []string{"sh", "-c", "PGPASSWORD=" + pw + " psql -h $(HOST) -c 'select $$1' && echo $(date)", "--token", pw, "plain"}
	typed := []EnvVar{{Name: "STRIPE_KEY", Value: pw}, {Name: "DSN", Value: "postgres://u:" + pw + "@$(HOST)/x"}, {Name: "EMPTY", Value: ""}}
	merged := mergeRunEnv([]kube.KusoEnvVar{{Name: "MODE", Value: "prod"}}, typed)
	wantArgv, wantVars := inPod(argv, merged, nil)

	in := newInputs("alpha-web-run-1")
	gotArgv := in.command(argv)
	env := in.env(slices.Clone(merged), typed)
	raw, err := json.Marshal([]any{gotArgv, env})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), pw) {
		t.Errorf("the record holds the password: %s", raw)
	}
	inArgv, inVars := inPod(gotArgv, env, in.data)
	if !slices.Equal(inArgv, wantArgv) {
		t.Errorf("the pod runs %q, want %q", inArgv, wantArgv)
	}
	for k, v := range wantVars {
		if inVars[k] != v {
			t.Errorf("%s = %q in the pod, want %q", k, inVars[k], v)
		}
	}
}

func TestClearFinishedInputs(t *testing.T) {
	ctx := context.Background()
	const key = "sk_live_51AbCdEfGhIjKlMnOp"
	old := gcRun("web", 1, "succeeded", time.Hour)
	old.Spec.Done = true
	old.Spec.Command = []string{"curl", "-H", "Authorization: Bearer " + key}
	old.Spec.Env = []kube.KusoRunEnv{{Name: "STRIPE_KEY", Value: key}}
	live := gcRun("web", 2, "running", time.Minute)
	live.Spec.Env = []kube.KusoRunEnv{{Name: "STRIPE_KEY", Value: key}}
	s := runFakeService(t, old, live)
	s.Kube.Clientset = kubefake.NewClientset()
	secrets := s.Kube.Clientset.CoreV1().Secrets("kuso")
	for _, r := range []*kube.KusoRun{old, live} {
		if _, err := secrets.Create(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "sh.helm.release.v1." + r.Name + ".v1", Labels: map[string]string{"owner": "helm", "name": r.Name}}, Type: "helm.sh/release.v1"}, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	p := &Poller{Svc: s}
	p.sweepFinishedRuns(ctx, time.Now())
	got, err := s.Kube.GetKusoRun(ctx, "kuso", old.Name)
	if err != nil {
		t.Fatal(err)
	}
	if raw, _ := json.Marshal(got); strings.Contains(string(raw), key) || got.Spec.Env[0].Value != redact.Mask {
		t.Errorf("finished run still holds the key: %s", raw)
	}
	if _, err := secrets.Get(ctx, "sh.helm.release.v1."+old.Name+".v1", metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Errorf("its helm record: %v, want it gone", err)
	}
	if got, _ := s.Kube.GetKusoRun(ctx, "kuso", live.Name); got.Spec.Env[0].Value != key {
		t.Errorf("a running run was changed: %+v", got.Spec.Env)
	}
	if _, err := secrets.Get(ctx, "sh.helm.release.v1."+live.Name+".v1", metav1.GetOptions{}); err != nil {
		t.Errorf("a running run lost its release: %v", err)
	}
}

func TestCreate_StoresTypedValuesInTheRunsSecret(t *testing.T) {
	ctx := context.Background()
	const pw = "s3cr3t-Passw0rd-xyz"
	s := runEnvService(t, []*kube.KusoEnvironment{{
		ObjectMeta: metav1.ObjectMeta{Name: "alpha-web-production", Namespace: "kuso", Labels: map[string]string{kube.LabelProject: "alpha", kube.LabelService: "web", kube.LabelEnv: "production"}},
		Spec:       kube.KusoEnvironmentSpec{Project: "alpha", Service: "alpha-web", Kind: "production", Image: &kube.KusoImage{Repository: "r/web", Tag: "1"}},
	}}, nil)
	s.Kube.Clientset = kubefake.NewClientset()
	run, err := s.Create(ctx, "alpha", "web", CreateRunRequest{Command: []string{"deploy", "--password", pw}, Env: []EnvVar{{Name: "STRIPE_KEY", Value: pw}}})
	if err != nil {
		t.Fatal(err)
	}
	if raw, _ := json.Marshal(run); strings.Contains(string(raw), pw) {
		t.Errorf("the CR holds the password: %s", raw)
	}
	if shown := ShownCommand(run); !slices.Equal(shown, []string{"deploy", "--password", redact.Mask}) {
		t.Errorf("shown as %q", shown)
	}
	sec, err := s.Kube.Clientset.CoreV1().Secrets("kuso").Get(ctx, InputsSecretName(run.Name), metav1.GetOptions{})
	if err != nil || len(sec.OwnerReferences) != 1 || sec.OwnerReferences[0].Name != run.Name {
		t.Fatalf("secret %+v, %v; want one owned by the run", sec, err)
	}
	if argv, vars := inPod(run.Spec.Command, run.Spec.Env, sec.Data); argv[2] != pw || vars["STRIPE_KEY"] != pw {
		t.Errorf("the pod gets %q and %q", argv, vars["STRIPE_KEY"])
	}
	if err := s.Cancel(ctx, "alpha", run.Name); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Kube.Clientset.CoreV1().Secrets("kuso").Get(ctx, InputsSecretName(run.Name), metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Errorf("the Secret of a cancelled run: %v, want it gone", err)
	}
}
