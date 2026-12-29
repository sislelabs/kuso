package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/gorilla/websocket"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	kubefake "k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/tools/remotecommand"
	utilexec "k8s.io/client-go/util/exec"

	"kuso/server/internal/auth"
	"kuso/server/internal/kube"
	"kuso/server/internal/projects"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

type execCall struct {
	ns, pod, container string
	req                execRequest
}

// execRig serves the exec route over a service web whose production pod has
// the containers app and sidecar, and records what would run.
func execRig(t *testing.T, run func(opts remotecommand.StreamOptions) error) (dial func(claims auth.Claims, query string) (*websocket.Conn, *http.Response, error), calls func() []execCall) {
	t.Helper()
	h, iss, calls := execHandler(t, func(_ context.Context, o remotecommand.StreamOptions) error { return run(o) })
	r := chi.NewRouter()
	h.Mount(r)
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)
	return func(c auth.Claims, query string) (*websocket.Conn, *http.Response, error) {
		tok, err := iss.Sign(c)
		if err != nil {
			t.Fatal(err)
		}
		d := websocket.Dialer{Subprotocols: []string{"kuso.bearer", tok}}
		conn, resp, err := d.Dial("ws"+strings.TrimPrefix(srv.URL, "http")+"/ws/projects/p1/services/web/exec"+query, nil)
		if conn != nil {
			t.Cleanup(func() { _ = conn.Close() })
		}
		return conn, resp, err
	}, calls
}

func execHandler(t *testing.T, run func(ctx context.Context, opts remotecommand.StreamOptions) error) (*TerminalWSHandler, *auth.Issuer, func() []execCall) {
	t.Helper()
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		kube.GVRProjects: "KusoProjectList", kube.GVRServices: "KusoServiceList", kube.GVREnvironments: "KusoEnvironmentList",
	})
	seed := func(gvr schema.GroupVersionResource, kind, name string, labels map[string]string, obj any) {
		m, err := runtime.DefaultUnstructuredConverter.ToUnstructured(obj)
		if err != nil {
			t.Fatal(err)
		}
		u := &unstructured.Unstructured{Object: m}
		u.SetGroupVersionKind(gvr.GroupVersion().WithKind(kind))
		u.SetName(name)
		u.SetNamespace("kuso")
		u.SetLabels(labels)
		if err := dyn.Tracker().Create(gvr, u, "kuso"); err != nil {
			t.Fatal(err)
		}
	}
	seed(kube.GVRProjects, "KusoProject", "p1", nil, &kube.KusoProject{})
	l := map[string]string{kube.LabelProject: "p1", kube.LabelService: "web", kube.LabelEnv: "production"}
	seed(kube.GVRServices, "KusoService", "p1-web", l, &kube.KusoService{Spec: kube.KusoServiceSpec{Project: "p1"}})
	seed(kube.GVREnvironments, "KusoEnvironment", "p1-web-production", l, &kube.KusoEnvironment{Spec: kube.KusoEnvironmentSpec{Project: "p1", Service: "p1-web"}})
	cs := kubefake.NewSimpleClientset(&corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "web-1", Namespace: "kuso", Labels: map[string]string{"app.kubernetes.io/instance": "p1-web-production"}},
		Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "app"}, {Name: "sidecar"}}},
		Status:     corev1.PodStatus{Phase: corev1.PodRunning, ContainerStatuses: []corev1.ContainerStatus{{Name: "app", Ready: true}}},
	})
	k := &kube.Client{Dynamic: dyn, Clientset: cs}
	iss, err := auth.NewIssuer("test-secret", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	ch := make(chan execCall, 8)
	h := &TerminalWSHandler{Svc: projects.New(k, "kuso"), Kube: k, Issuer: iss, Logger: quietLogger(), Namespace: "kuso",
		ShellAllowed: func() bool { return true },
		testExec: func(ctx context.Context, ns, pod, container string, req execRequest, opts remotecommand.StreamOptions) error {
			ch <- execCall{ns, pod, container, req}
			return run(ctx, opts)
		}}
	return h, iss, func() []execCall {
		var out []execCall
		for {
			select {
			case c := <-ch:
				out = append(out, c)
			default:
				return out
			}
		}
	}
}

var execAdmin = auth.Claims{UserID: "root", Username: "root", Permissions: []string{string(auth.PermSettingsAdmin)}}

// collect reads frames until the result.
func collect(t *testing.T, c *websocket.Conn) (stdout, stderr string, res execResult) {
	t.Helper()
	_ = c.SetReadDeadline(time.Now().Add(10 * time.Second))
	for {
		mt, b, err := c.ReadMessage()
		if err != nil {
			t.Fatalf("no result: %v", err)
		}
		if mt == websocket.TextMessage {
			if err := json.Unmarshal(b, &res); err != nil {
				t.Fatal(err)
			}
			return
		}
		if b[0] == execStdout {
			stdout += string(b[1:])
		} else {
			stderr += string(b[1:])
		}
	}
}

func TestExecRunsTheCommand(t *testing.T) {
	t.Parallel()
	dial, calls := execRig(t, func(o remotecommand.StreamOptions) error {
		in := ""
		if o.Stdin != nil {
			b, err := io.ReadAll(o.Stdin)
			if err != nil {
				return err
			}
			in = string(b)
		}
		_, _ = io.WriteString(o.Stdout, "out:"+in)
		_, _ = io.WriteString(o.Stderr, "err")
		if strings.Contains(in, "fail") {
			return utilexec.CodeExitError{Err: errors.New("command terminated"), Code: 42}
		}
		return nil
	})
	for _, tc := range []struct {
		name, first, stdin, query string
		out                       string
		code                      int
		container                 string
	}{
		{"plain", `{"command":["ls","-l","a b"]}`, "", "", "out:", 0, "app"},
		{"stdin", `{"command":["cat"],"stdin":true}`, "hello", "?container=sidecar&pod=web-1", "out:hello", 0, "sidecar"},
		{"exit code", `{"command":["cat"],"stdin":true}`, "fail", "", "out:fail", 42, "app"},
		{"stdin nobody reads", `{"command":["ls"]}`, "ignored", "", "out:", 0, "app"},
	} {
		c, resp, err := dial(execAdmin, tc.query)
		if err != nil {
			t.Fatalf("%s: %v %v", tc.name, err, resp)
		}
		_ = c.WriteMessage(websocket.TextMessage, []byte(tc.first))
		if tc.stdin != "" {
			_ = c.WriteMessage(websocket.BinaryMessage, []byte(tc.stdin))
			_ = c.WriteMessage(websocket.TextMessage, []byte(`{"eof":true}`))
		}
		out, stderr, res := collect(t, c)
		if out != tc.out || stderr != "err" || res.ExitCode == nil || *res.ExitCode != tc.code || res.Error != "" || res.MayBeRunning {
			t.Errorf("%s: %q %q %+v", tc.name, out, stderr, res)
		}
		if got := resp.Header.Get(execPodHeader); got != "web-1" {
			t.Errorf("%s: pod header %q", tc.name, got)
		}
		got := calls()
		if len(got) != 1 || got[0].ns != "kuso" || got[0].pod != "web-1" || got[0].container != tc.container {
			t.Errorf("%s: ran %+v", tc.name, got)
		}
	}
}

// A stream that breaks before the exit code leaves the command's fate
// unknown: a non-TTY exec isn't killed with its stream.
func TestExecUnfinishedMayBeRunning(t *testing.T) {
	t.Parallel()
	dial, _ := execRig(t, func(remotecommand.StreamOptions) error { return errors.New("stream reset") })
	c, _, err := dial(execAdmin, "")
	if err != nil {
		t.Fatal(err)
	}
	_ = c.WriteMessage(websocket.TextMessage, []byte(`{"command":["sleep","40"]}`))
	if _, _, res := collect(t, c); res.ExitCode != nil || !res.MayBeRunning || res.Error != "stream reset" {
		t.Errorf("%+v", res)
	}
}

func TestExecRefuses(t *testing.T) {
	t.Parallel()
	dial, calls := execRig(t, func(remotecommand.StreamOptions) error { return nil })
	for _, tc := range []struct {
		name   string
		claims auth.Claims
		query  string
		want   int
	}{
		{"not an admin", auth.Claims{UserID: "u"}, "", 403},
		{"full token of another project", scopedExecAdmin(auth.TokenScope{Access: auth.AccessFull, Projects: []string{"p2"}}), "", 403},
		{"deploy token of the project", scopedExecAdmin(auth.TokenScope{Access: auth.AccessDeploy, Projects: []string{"p1"}}), "", 403},
		{"qa token on production", scopedExecAdmin(auth.TokenScope{Access: auth.AccessFull, Environments: []string{"qa"}}), "", 403},
		{"qa token on an unknown environment", scopedExecAdmin(auth.TokenScope{Access: auth.AccessFull, Environments: []string{"qa"}}), "?env=nope", 403},
		{"unknown pod", execAdmin, "?pod=other", 503},
		{"unknown container", execAdmin, "?container=nope", 400},
		{"unknown environment", execAdmin, "?env=nope", 404},
	} {
		_, resp, err := dial(tc.claims, tc.query)
		if err == nil || resp == nil || resp.StatusCode != tc.want {
			t.Errorf("%s: %v %v, want %d", tc.name, err, resp, tc.want)
		}
	}
	for _, first := range []string{`ls`, `{}`, `{"command":[]}`, `{"command":[""]}`, `{"command":["a\u0000b"]}`, `{"command":["` + strings.Repeat("x", execMaxArgBytes+1) + `"]}`} {
		c, _, err := dial(execAdmin, "")
		if err != nil {
			t.Fatal(err)
		}
		_ = c.WriteMessage(websocket.TextMessage, []byte(first))
		if _, _, res := collect(t, c); res.Error == "" || res.ExitCode != nil {
			t.Errorf("%.40s: %+v", first, res)
		}
		_ = c.Close()
	}
	if got := calls(); len(got) != 0 {
		t.Errorf("ran %+v", got)
	}
}

func scopedExecAdmin(s auth.TokenScope) auth.Claims {
	c := execAdmin
	c.Strategy = "token"
	c.Scope = &s
	return c
}

// Output past the cap ends the command with an error, not a clean exit.
func TestExecOutputCap(t *testing.T) {
	t.Parallel()
	e := &execOut{w: &wsStdout{}, over: func() {}}
	e.sent.Store(execMaxBytes)
	if _, err := e.Write([]byte("x")); err == nil || !e.truncated.Load() {
		t.Error("wrote past the cap")
	}
}

// Shutdown waits for a running command, and ends one that outlasts it.
func TestExecDrain(t *testing.T) {
	t.Parallel()
	d := newExecDrain()
	d.running.Add(1)
	time.AfterFunc(20*time.Millisecond, d.running.Done)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	d.drain(ctx)
	if ctx.Err() != nil || d.stopped.Err() != nil {
		t.Error("a command that finished in time was ended")
	}
	d.running.Add(1)
	context.AfterFunc(d.stopped, d.running.Done)
	over, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	d.drain(over)
	if d.stopped.Err() == nil {
		t.Error("a command was left without an answer")
	}
}
