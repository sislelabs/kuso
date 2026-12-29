package handlers

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	kubefake "k8s.io/client-go/kubernetes/fake"
	utilexec "k8s.io/client-go/util/exec"

	"kuso/server/internal/auth"
	"kuso/server/internal/kube"
	"kuso/server/internal/runs"
)

func sandboxExecRouter(t *testing.T, exec SandboxExecFunc) *chi.Mux {
	t.Helper()
	return sandboxExecRouterWith(t, exec, func() bool { return true })
}

func sandboxExecRouterWith(t *testing.T, exec SandboxExecFunc, shellAllowed func() bool) *chi.Mux {
	t.Helper()
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{kube.GVRRuns: "KusoRunList"})
	m, err := runtime.DefaultUnstructuredConverter.ToUnstructured(&kube.KusoRun{
		ObjectMeta: metav1.ObjectMeta{Name: "sb1", Namespace: "kuso", Labels: map[string]string{kube.LabelProject: "p1"},
			Annotations: map[string]string{runs.AnnRunEnvLabel: "qa"}},
		Spec: kube.KusoRunSpec{Project: "p1", Service: "p1-web", Mode: kube.RunModeSandbox},
	})
	if err != nil {
		t.Fatal(err)
	}
	u := &unstructured.Unstructured{Object: m}
	u.SetGroupVersionKind(kube.GVRRuns.GroupVersion().WithKind("KusoRun"))
	if err := dyn.Tracker().Create(kube.GVRRuns, u, "kuso"); err != nil {
		t.Fatal(err)
	}
	cs := kubefake.NewSimpleClientset(&corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "sb1-abc", Namespace: "kuso", Labels: map[string]string{"kuso.sislelabs.com/run": "sb1"}},
		Status:     corev1.PodStatus{Phase: corev1.PodRunning},
	})
	h := &SandboxesHandler{Svc: runs.New(&kube.Client{Dynamic: dyn, Clientset: cs}, "kuso", quietLogger()), Logger: quietLogger(), Exec: exec, ShellAllowed: shellAllowed}
	r := chi.NewRouter()
	h.Mount(r)
	return r
}

func execSandbox(t *testing.T, r *chi.Mux, body string) (int, SandboxExecResult) {
	t.Helper()
	req := httptest.NewRequest("POST", "/api/projects/p1/sandboxes/sb1/exec", strings.NewReader(body))
	c := &auth.Claims{UserID: "root", Username: "root", Permissions: []string{string(auth.PermSettingsAdmin)}}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req.WithContext(auth.WithClaimsForTest(req.Context(), c)))
	var out SandboxExecResult
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out
}

func TestSandboxExec(t *testing.T) {
	t.Parallel()
	var gotPod string
	var gotCmd []string
	r := sandboxExecRouter(t, func(_ context.Context, _, pod string, cmd []string, stdin io.Reader, stdout, stderr io.Writer) error {
		gotPod, gotCmd = pod, cmd
		in, _ := io.ReadAll(stdin)
		_, _ = stdout.Write(append([]byte("got:"), in...))
		_, _ = stderr.Write([]byte("warn"))
		if cmd[0] == "false" {
			return utilexec.CodeExitError{Err: io.EOF, Code: 3}
		}
		return nil
	})
	code, out := execSandbox(t, r, `{"command":["cat"],"stdin":"hello"}`)
	if code != 200 || out.ExitCode == nil || *out.ExitCode != 0 || out.Stdout != "got:hello" || out.Stderr != "warn" || gotPod != "sb1-abc" || gotCmd[0] != "cat" {
		t.Errorf("cat: %d %+v pod=%s", code, out, gotPod)
	}
	bin := []byte{0, 255, 10, 13}
	code, out = execSandbox(t, r, `{"command":["cat"],"base64":true,"stdin":"`+base64.StdEncoding.EncodeToString(bin)+`"}`)
	want := base64.StdEncoding.EncodeToString(append([]byte("got:"), bin...))
	if code != 200 || out.Stdout != want || !out.Base64 {
		t.Errorf("binary round trip: %d %+v", code, out)
	}
	if code, out = execSandbox(t, r, `{"command":["false"]}`); code != 200 || out.ExitCode == nil || *out.ExitCode != 3 {
		t.Errorf("exit code: %d %+v", code, out)
	}
	for _, bad := range []string{`{"command":[]}`, `{"command":["x"],"base64":true,"stdin":"%%"}`, `{"command":["x"],"timeoutSeconds":99999}`} {
		if code, _ := execSandbox(t, r, bad); code != 400 {
			t.Errorf("%s: %d", bad, code)
		}
	}
}

// Output past the cap stops the command and says so.
func TestSandboxExecCapsOutput(t *testing.T) {
	t.Parallel()
	r := sandboxExecRouter(t, func(ctx context.Context, _, _ string, _ []string, _ io.Reader, stdout, _ io.Writer) error {
		chunk := make([]byte, 1<<20)
		for {
			if _, err := stdout.Write(chunk); err != nil {
				return err
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
		}
	})
	code, out := execSandbox(t, r, `{"command":["yes"]}`)
	if code != 200 || !out.Truncated || out.ExitCode != nil || len(out.Stdout) != sandboxExecMaxOutput {
		t.Errorf("%d truncated=%t exit=%v len=%d err=%q", code, out.Truncated, out.ExitCode, len(out.Stdout), out.Error)
	}
}
