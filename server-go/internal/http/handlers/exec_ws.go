package handlers

// exec_ws.go runs one command in a service's pod without a TTY, for `kuso
// exec` and `kuso cp`. Same gate, slots and audit as the terminal. A token
// with full access to the project may use it, and one limited to
// environments only in an environment it names, like a run.
//
//	GET /ws/projects/{project}/services/{service}/exec?env=X&pod=Y&container=Z
//
// Client frames: first a text frame {"command":["ls"],"stdin":true}; then
// stdin as binary frames, ended by the text frame {"eof":true}.
// Server frames: output as binary frames whose first byte is the stream
// (1 stdout, 2 stderr), then one text frame {"exitCode":0} or
// {"error":"...","mayBeRunning":true}. The upgrade response names the
// pod in X-Kuso-Exec-Pod, so a client that loses the socket can say where
// the command may still run: a non-TTY exec gets no signal when its stream
// ends.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/gorilla/websocket"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/tools/remotecommand"
	utilexec "k8s.io/client-go/util/exec"

	"kuso/server/internal/audit"
	"kuso/server/internal/auth"
	"kuso/server/internal/kube"
	"kuso/server/internal/redact"
	"kuso/server/internal/releaserun"
)

const (
	execStdout = 1
	execStderr = 2

	execMaxArgs     = 256
	execMaxArgBytes = 32 << 10
	// execMaxBytes caps each direction of one exec.
	execMaxBytes = 1 << 30
	execMaxTime  = 30 * time.Minute

	execPodHeader = "X-Kuso-Exec-Pod"
)

type execRequest struct {
	Command []string `json:"command"`
	Stdin   bool     `json:"stdin"`
}

type execResult struct {
	ExitCode *int   `json:"exitCode,omitempty"`
	Error    string `json:"error,omitempty"`
	// MayBeRunning: the command started and its end wasn't seen.
	MayBeRunning bool `json:"mayBeRunning,omitempty"`
}

func (req execRequest) validate() error {
	if len(req.Command) == 0 || req.Command[0] == "" {
		return errors.New("command required")
	}
	size := 0
	for _, a := range req.Command {
		size += len(a)
		if strings.ContainsRune(a, 0) {
			return errors.New("an argument contains a NUL byte")
		}
	}
	if len(req.Command) > execMaxArgs || size > execMaxArgBytes {
		return fmt.Errorf("the command is too long (max %d arguments, %d KiB)", execMaxArgs, execMaxArgBytes>>10)
	}
	return nil
}

// Exec runs one command in one pod of the service.
func (h *TerminalWSHandler) Exec(w http.ResponseWriter, r *http.Request) {
	if shellRefused(w, h.ShellAllowed) {
		return
	}
	claims, respHeader, ok := authenticateWS(w, r, h.Issuer)
	if !ok {
		return
	}
	r = r.WithContext(auth.ContextWithClaims(r.Context(), claims))
	project, service := chi.URLParam(r, "project"), chi.URLParam(r, "service")
	q := r.URL.Query()
	t, ok := h.execTarget(w, r, claims, project, service, q.Get("env"), q.Get("pod"), q.Get("container"))
	if !ok {
		return
	}
	defer h.releaseSlot(claims.UserID)

	if respHeader == nil {
		respHeader = http.Header{}
	}
	respHeader.Set(execPodHeader, t.pod)
	conn, err := upgrader.Upgrade(w, r, respHeader)
	if err != nil {
		return
	}
	defer conn.Close()
	conn.SetReadLimit(wsTerminalMaxInbound)

	// Not the request's context: that ends with the stop signal, and a
	// command started before it gets the rest of the shutdown (DrainExec).
	execs.running.Add(1)
	defer execs.running.Done()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), execMaxTime)
	defer cancel()
	stopWatching := context.AfterFunc(execs.stopped, cancel)
	defer stopWatching()
	watchWSAccess(ctx, cancel, conn, h.Issuer, claims, func(ctx context.Context, _ *auth.Claims) bool {
		return shellAllowed(h.ShellAllowed) && callerHasProjectPerm(ctx, h.DB, project, auth.PermShellExec)
	})
	ka := startWSKeepalive(ctx, conn)
	out := &wsStdout{conn: conn}

	var req execRequest
	mt, first, err := ka.read()
	if err != nil {
		return
	}
	if mt != websocket.TextMessage || json.Unmarshal(first, &req) != nil {
		err = errors.New(`the first frame must be {"command":[...]}`)
	} else {
		err = req.validate()
	}
	if err != nil {
		finishExec(out, execResult{Error: err.Error()})
		return
	}
	h.auditExec(r.Context(), claims, project, t, req.Command)

	stdinR, stdinW := io.Pipe()
	defer stdinR.Close()
	if !req.Stdin {
		_ = stdinR.Close()
	}
	go readExecStdin(ka, stdinW, cancel)

	stdout := &execOut{w: out, stream: execStdout, over: cancel}
	stderr := &execOut{w: out, stream: execStderr, over: cancel}
	opts := remotecommand.StreamOptions{Stdout: stdout, Stderr: stderr}
	if req.Stdin {
		opts.Stdin = stdinR
	}
	run := h.execInPod
	if h.testExec != nil {
		run = h.testExec
	}
	err = run(ctx, t.ns, t.pod, t.container, req, opts)

	res := execResult{}
	var exit utilexec.ExitError
	switch {
	case stdout.truncated.Load() || stderr.truncated.Load():
		res.Error = fmt.Sprintf("the command wrote more than %d MiB; output stopped there", execMaxBytes>>20)
	case errors.As(err, &exit) && exit.Exited():
		code := exit.ExitStatus()
		res.ExitCode = &code
	case err == nil:
		code := 0
		res.ExitCode = &code
	case execs.stopped.Err() != nil:
		res.Error = "kuso-server restarted; the command may still be running in the pod"
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		res.Error = fmt.Sprintf("stopped after %s; the command may still be running in the pod", execMaxTime)
	default:
		res.Error = err.Error()
	}
	res.MayBeRunning = res.ExitCode == nil
	h.Logger.Info("service exec", "user", claims.Username, "project", project, "service", service, "pod", t.pod,
		"stdoutBytes", stdout.sent.Load(), "err", res.Error)
	finishExec(out, res)
}

// execPod is the container a checked exec runs in.
// service and env are the names its environment is shown under.
type execPod struct{ ns, pod, container, service, env string }

// execTarget makes every check an exec makes, takes one of the caller's
// shell slots and picks the container. On refusal it has answered and holds
// no slot.
func (h *TerminalWSHandler) execTarget(w http.ResponseWriter, r *http.Request, claims *auth.Claims, project, service, env, podName, container string) (execPod, bool) {
	var scoped *kube.KusoEnvironment
	sctx, scancel := context.WithTimeout(r.Context(), 10*time.Second)
	err := checkEnvScope(sctx, claims, project, envTarget(func(ctx context.Context) (*kube.KusoEnvironment, error) {
		if h.Kube == nil {
			return nil, errors.New("no kube client")
		}
		ns := projectNamespace(ctx, h.Kube, h.Namespace, project)
		if ns == "" {
			return nil, errors.New("project namespace unknown")
		}
		var err error
		scoped, err = h.Kube.ResolveServiceEnv(ctx, ns, project, service, env)
		return scoped, err
	}))
	if err == nil && claims.EnvConfined(project) {
		err = refuseProductionData(sctx, h.Kube, h.Namespace, project, scoped)
	} else {
		scoped = nil
	}
	scancel()
	if err != nil {
		writeErr(w, http.StatusForbidden, "forbidden: "+err.Error())
		return execPod{}, false
	}
	if !callerHasProjectPerm(r.Context(), h.DB, project, auth.PermShellExec) {
		writeErr(w, http.StatusForbidden, "forbidden: shell access requires the admin role")
		return execPod{}, false
	}
	if !h.acquireSlot(claims.UserID) {
		writeErr(w, http.StatusTooManyRequests, "too many concurrent shell sessions")
		return execPod{}, false
	}
	t, ok := h.pickExecPod(w, r, project, service, env, podName, container, scoped)
	if !ok {
		h.releaseSlot(claims.UserID)
	}
	return t, ok
}

func (h *TerminalWSHandler) pickExecPod(w http.ResponseWriter, r *http.Request, project, service, env, podName, container string, scoped *kube.KusoEnvironment) (execPod, bool) {
	rctx, rcancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer rcancel()
	podSvc, podEnv := envGroupTarget(rctx, h.Kube, h.Namespace, project, service, env)
	if scoped != nil {
		// The env that was checked, not a second lookup of the name.
		podSvc, podEnv = scoped.Spec.Service, scoped.Name
	}
	podList, err := h.Svc.ListPods(rctx, project, podSvc, podEnv)
	if err != nil || podList == nil || len(podList.Pods) == 0 {
		status, msg := h.noPodsReason(rctx, project, service, env, scoped)
		writeErr(w, status, msg)
		return execPod{}, false
	}
	pod := pickPod(podList.Pods, podName)
	if pod == nil {
		writeErr(w, http.StatusServiceUnavailable, "requested pod not found or not ready")
		return execPod{}, false
	}
	if container == "" && len(pod.Containers) > 0 {
		container = pod.Containers[0]
	}
	if !slices.Contains(pod.Containers, container) {
		writeErr(w, http.StatusBadRequest, fmt.Sprintf("pod %s has no container %q (it has %s)", pod.Name, container, strings.Join(pod.Containers, ", ")))
		return execPod{}, false
	}
	shownSvc, shownEnv := shownAs(rctx, h.Kube, h.Namespace, project, service, env)
	return execPod{ns: podList.Namespace, pod: pod.Name, container: container, service: shownSvc, env: shownEnv}, true
}

func (h *TerminalWSHandler) auditExec(ctx context.Context, claims *auth.Claims, project string, t execPod, command []string) {
	if h.Audit == nil {
		return
	}
	cmd := auditArgv(command)
	if len(cmd) > 512 {
		cmd = strings.ToValidUTF8(cmd[:512], "") + "…"
	}
	h.Audit.Log(ctx, audit.Entry{
		User:     claims.UserID,
		Severity: "warn",
		Action:   "service.exec",
		Pipeline: project,
		Phase:    t.env,
		App:      t.service,
		Resource: "kuspod",
		Message:  fmt.Sprintf("ran %s in pod %s (container %s)", cmd, t.pod, t.container),
	})
}

// auditArgv is the redacted argv with its argument boundaries kept: an
// argument with anything but plain characters is quoted, so
// ["sh","-c","a; b"] and ["sh","-c","a;","b"] read differently.
func auditArgv(argv []string) string {
	parts := redact.Argv(argv)
	for i, a := range parts {
		if a == "" || strings.Trim(a, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_-./:=@%+,") != "" {
			parts[i] = strconv.Quote(a)
		}
	}
	return strings.Join(parts, " ")
}

// execInPod runs the command over the kubelet's exec stream.
func (h *TerminalWSHandler) execInPod(ctx context.Context, ns, pod, container string, req execRequest, opts remotecommand.StreamOptions) error {
	u := h.Kube.Clientset.CoreV1().RESTClient().
		Post().
		Resource("pods").
		Name(pod).
		Namespace(ns).
		SubResource("exec").
		VersionedParams(&corev1.PodExecOptions{
			Container: container,
			Command:   req.Command,
			Stdin:     req.Stdin,
			Stdout:    true,
			Stderr:    true,
		}, scheme.ParameterCodec).URL()
	ex, err := remotecommand.NewSPDYExecutor(h.Kube.Config, "POST", u)
	if err != nil {
		return err
	}
	return ex.StreamWithContext(ctx, opts)
}

// execDrain holds the running commands of this server.
type execDrain struct {
	running sync.WaitGroup
	stopped context.Context
	stop    context.CancelFunc
}

func newExecDrain() *execDrain {
	d := &execDrain{}
	d.stopped, d.stop = context.WithCancel(context.Background())
	return d
}

var execs = newExecDrain()

// DrainExec lets running commands finish until ctx ends, then ends the rest
// and tells their clients. For shutdown, once no new session can start.
func DrainExec(ctx context.Context) { execs.drain(ctx) }

func (d *execDrain) drain(ctx context.Context) {
	done := make(chan struct{})
	go func() { d.running.Wait(); close(done) }()
	select {
	case <-done:
		return
	case <-ctx.Done():
	}
	d.stop()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
	}
}

// readExecStdin feeds binary frames to the command until {"eof":true}. A
// client that goes away ends the session; frames past the cap end it too.
func readExecStdin(ka *wsKeepalive, w *io.PipeWriter, cancel context.CancelFunc) {
	left := int64(execMaxBytes)
	for {
		mt, data, err := ka.read()
		if err != nil {
			cancel()
			_ = w.CloseWithError(io.ErrUnexpectedEOF)
			return
		}
		if mt == websocket.TextMessage {
			var c struct {
				EOF bool `json:"eof"`
			}
			if json.Unmarshal(data, &c) == nil && c.EOF {
				_ = w.Close()
			}
			continue
		}
		if left -= int64(len(data)); left < 0 {
			_ = w.CloseWithError(fmt.Errorf("more than %d MiB of input", execMaxBytes>>20))
			cancel()
			return
		}
		// An error means the command stopped reading; keep draining so a
		// close or a pong is still seen.
		_, _ = w.Write(data)
	}
}

// execOut sends one output stream as tagged binary frames, up to a cap.
type execOut struct {
	w         *wsStdout
	stream    byte
	sent      atomic.Int64
	over      context.CancelFunc
	truncated atomic.Bool
}

func (e *execOut) Write(p []byte) (int, error) {
	if e.sent.Add(int64(len(p))) > execMaxBytes {
		e.truncated.Store(true)
		e.over()
		return 0, errors.New("output cap reached")
	}
	if _, err := e.w.Write(append([]byte{e.stream}, p...)); err != nil {
		return 0, err
	}
	return len(p), nil
}

func finishExec(out *wsStdout, res execResult) {
	b, _ := json.Marshal(res)
	out.mu.Lock()
	defer out.mu.Unlock()
	_ = out.conn.SetWriteDeadline(time.Now().Add(wsWriteTimeout))
	_ = out.conn.WriteMessage(websocket.TextMessage, b)
	_ = out.conn.WriteControl(websocket.CloseMessage,
		websocket.FormatCloseMessage(websocket.CloseNormalClosure, "done"), time.Now().Add(2*time.Second))
}

// refuseProductionData is the check a run makes for a caller limited to
// environments (runs.CreateRunRequest.Isolated): the env's pods must not
// hold the credentials of any production addon.
func refuseProductionData(ctx context.Context, k *kube.Client, homeNS, project string, e *kube.KusoEnvironment) error {
	if e == nil {
		return fmt.Errorf("%w: no environment", auth.ErrScope)
	}
	hits, err := releaserun.ProductionAddons(ctx, k, projectNamespace(ctx, k, homeNS, project), e, true, func(kind string) bool { return kind == "mailpit" })
	if err != nil {
		return fmt.Errorf("check production data: %w", err)
	}
	if len(hits) > 0 {
		return fmt.Errorf("%w: environment %s uses production's %s, which this access may not reach", auth.ErrScope, e.Labels[kube.LabelEnv], strings.Join(hits, ", "))
	}
	return nil
}

// noPodsReason tells apart the three reasons an exec finds no pod: the
// service or environment doesn't exist, it is asleep, or it has no ready pod.
func (h *TerminalWSHandler) noPodsReason(ctx context.Context, project, service, env string, e *kube.KusoEnvironment) (int, string) {
	if env == "" {
		env = "production"
	}
	if e == nil && h.Kube != nil {
		if ns := projectNamespace(ctx, h.Kube, h.Namespace, project); ns != "" {
			var err error
			e, err = h.Kube.ResolveServiceEnv(ctx, ns, project, service, env)
			if errors.Is(err, kube.ErrEnvNotFound) {
				return http.StatusNotFound, fmt.Sprintf("%s has no service %q with an environment %q: see kuso get services %s", project, service, env, project)
			}
		}
	}
	if e != nil && (e.Spec.AutoSleep || (e.Spec.Sleep != nil && e.Spec.Sleep.Enabled)) {
		return http.StatusServiceUnavailable, fmt.Sprintf("%s (%s) has no running pod, likely asleep: wake it with kuso project service wake %s %s --env %s, then retry", service, env, project, service, env)
	}
	return http.StatusServiceUnavailable, fmt.Sprintf("no running pods for %s in %s: see kuso service pods %s %s --env %s", service, env, project, service, env)
}
