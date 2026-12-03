// HTTP surface for sandboxes (KusoRuns with spec.mode=sandbox):
//
//	GET    /api/projects/{p}/sandboxes[?env=]             list
//	POST   /api/projects/{p}/sandboxes                    create
//	GET    /api/projects/{p}/sandboxes/{sandbox}          get
//	POST   /api/projects/{p}/sandboxes/{sandbox}/extend   move the expiry
//	POST   /api/projects/{p}/sandboxes/{sandbox}/exec     run one command
//	GET    /api/projects/{p}/sandboxes/{sandbox}/logs     container logs
//	DELETE /api/projects/{p}/sandboxes/{sandbox}          delete
//
// Viewers list and read. Changing one, or running a command in it, takes an
// editor in a non-production environment and a project admin in production
// or for a sandbox holding production's data.

package handlers

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/go-chi/chi/v5"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/tools/remotecommand"
	utilexec "k8s.io/client-go/util/exec"

	"kuso/server/internal/audit"
	"kuso/server/internal/auth"
	"kuso/server/internal/db"
	"kuso/server/internal/kube"
	"kuso/server/internal/runs"
)

const (
	// MaxSandboxExecRequestBytes caps the exec body (its stdin, base64).
	MaxSandboxExecRequestBytes = 16 << 20
	sandboxExecMaxOutput       = 4 << 20
	sandboxExecDefaultTimeout  = 5 * time.Minute
	sandboxExecMaxTimeout      = 30 * time.Minute
)

// sandboxExecSlots bounds the commands this replica runs at once; each
// holds its input and output in memory.
var sandboxExecSlots = make(chan struct{}, 16)

// SandboxExecFunc runs command in a pod's container.
type SandboxExecFunc func(ctx context.Context, ns, pod string, command []string, stdin io.Reader, stdout, stderr io.Writer) error

type SandboxesHandler struct {
	Svc    *runs.Service
	DB     *db.DB
	Audit  *audit.Service
	Logger *slog.Logger
	// Exec overrides the kubelet exec stream (tests).
	Exec SandboxExecFunc
	// ShellAllowed is the shell kill switch (see TerminalWSHandler); nil refuses exec.
	ShellAllowed func() bool
}

func (h *SandboxesHandler) Mount(r chi.Router) {
	if h.Svc == nil {
		return
	}
	r.Get("/api/projects/{project}/sandboxes", h.List)
	r.Post("/api/projects/{project}/sandboxes", h.Create)
	r.Get("/api/projects/{project}/sandboxes/{sandbox}", h.Get)
	r.Post("/api/projects/{project}/sandboxes/{sandbox}/extend", h.Extend)
	r.Post("/api/projects/{project}/sandboxes/{sandbox}/exec", h.ExecCommand)
	r.Get("/api/projects/{project}/sandboxes/{sandbox}/logs", h.Logs)
	r.Delete("/api/projects/{project}/sandboxes/{sandbox}", h.Delete)
}

// SandboxExecRequest is the body of POST .../sandboxes/{sandbox}/exec.
type SandboxExecRequest struct {
	Command []string `json:"command"`
	// Stdin is fed to the command; base64 when Base64 is set.
	Stdin string `json:"stdin,omitempty"`
	// Base64: Stdin is base64, and stdout/stderr are answered in base64.
	Base64         bool `json:"base64,omitempty"`
	TimeoutSeconds int  `json:"timeoutSeconds,omitempty"`
}

// SandboxExecResult answers an exec. ExitCode is absent when the command
// didn't finish (Error says why).
type SandboxExecResult struct {
	ExitCode  *int   `json:"exitCode,omitempty"`
	Stdout    string `json:"stdout"`
	Stderr    string `json:"stderr"`
	Base64    bool   `json:"base64,omitempty"`
	Truncated bool   `json:"truncated,omitempty"`
	Error     string `json:"error,omitempty"`
}

// SandboxExtendRequest is the body of POST .../sandboxes/{sandbox}/extend.
type SandboxExtendRequest struct {
	TTL string `json:"ttl"`
}

func sandboxCtx(r *http.Request) (context.Context, context.CancelFunc) {
	return context.WithTimeout(r.Context(), 15*time.Second)
}

func (h *SandboxesHandler) List(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := sandboxCtx(r)
	defer cancel()
	project, env := chi.URLParam(r, "project"), r.URL.Query().Get("env")
	if !requireEnvScope(ctx, w, project, func(ctx context.Context) ([]string, error) {
		if env == "" {
			return nil, errors.New("name an environment")
		}
		return envLabelTarget(h.Svc.Kube, h.Svc.Namespace, project, env)(ctx)
	}) {
		return
	}
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleViewer) {
		return
	}
	out, err := h.Svc.ListSandboxes(ctx, project, env)
	if err != nil {
		h.fail(w, "list", err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (h *SandboxesHandler) Create(w http.ResponseWriter, r *http.Request) {
	var req runs.SandboxRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad request: "+err.Error())
		return
	}
	ctx, cancel := sandboxCtx(r)
	defer cancel()
	project := chi.URLParam(r, "project")
	label := ""
	if !requireEnvScope(ctx, w, project, func(ctx context.Context) ([]string, error) {
		l, err := h.Svc.SandboxEnvLabel(ctx, project, req)
		if err != nil {
			return nil, err
		}
		label = l
		if req.AllowProductionData {
			return []string{l, "production"}, nil
		}
		return []string{l}, nil
	}) {
		return
	}
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleEditor) {
		return
	}
	req.Isolated = envConfined(ctx, project)
	// An environment's values include what it inherits from production,
	// which a caller confined to environments reads masked.
	req.ReadSecrets = callerCanReadSecrets(ctx, h.DB, project) && !req.Isolated
	if label == "" {
		var err error
		if label, err = h.Svc.SandboxEnvLabel(ctx, project, req); err != nil {
			h.fail(w, "create", err)
			return
		}
	}
	if (label == "" || label == "production" || req.AllowProductionData) && !req.ReadSecrets {
		refuseSandboxProduction(w)
		return
	}
	if claims, ok := auth.ClaimsFromContext(ctx); ok && claims != nil {
		req.CreatedBy = claims.Username
	}
	out, err := h.Svc.CreateSandbox(ctx, project, req)
	if err != nil {
		h.fail(w, "create", err)
		return
	}
	v := runs.SandboxView(out)
	h.audit(ctx, "sandbox.create", "warn", v, fmt.Sprintf("created sandbox %s in %s/%s (image %s, expires %s, production data %t)",
		v.Name, project, v.Env, v.Image, v.ExpiresAt.Format(time.RFC3339), v.ProductionData))
	writeJSON(w, http.StatusCreated, v)
}

// sandbox resolves {sandbox} and checks the caller may act on it with
// minRole; changes to one in production or with its data need an admin.
func (h *SandboxesHandler) sandbox(ctx context.Context, w http.ResponseWriter, r *http.Request, minRole db.ProjectRole) (*kube.KusoRun, bool) {
	project, name := chi.URLParam(r, "project"), chi.URLParam(r, "sandbox")
	var found *kube.KusoRun
	if !requireEnvScope(ctx, w, project, func(ctx context.Context) ([]string, error) {
		sb, err := h.Svc.GetSandbox(ctx, project, name)
		if err != nil {
			return nil, err
		}
		found = sb
		return runs.SandboxLabels(sb), nil
	}) {
		return nil, false
	}
	if !requireProjectAccess(ctx, w, h.DB, project, minRole) {
		return nil, false
	}
	if found == nil {
		sb, err := h.Svc.GetSandbox(ctx, project, name)
		if err != nil {
			h.fail(w, "get", err)
			return nil, false
		}
		found = sb
	}
	if minRole != db.ProjectRoleViewer && runs.SandboxTouchesProduction(found) && !callerCanReadSecrets(ctx, h.DB, project) {
		refuseSandboxProduction(w)
		return nil, false
	}
	return found, true
}

func refuseSandboxProduction(w http.ResponseWriter) {
	writeErrCode(w, http.StatusForbidden,
		"forbidden: a sandbox in production, or with production's data, needs the project admin role; project editors can make one in another environment: kuso sandbox create <project> --service <service> --env staging",
		ProductionAccessCode)
}

func (h *SandboxesHandler) Get(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := sandboxCtx(r)
	defer cancel()
	sb, ok := h.sandbox(ctx, w, r, db.ProjectRoleViewer)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, runs.SandboxView(sb))
}

func (h *SandboxesHandler) Extend(w http.ResponseWriter, r *http.Request) {
	var req SandboxExtendRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
		writeErr(w, http.StatusBadRequest, "bad request: "+err.Error())
		return
	}
	ctx, cancel := sandboxCtx(r)
	defer cancel()
	sb, ok := h.sandbox(ctx, w, r, db.ProjectRoleEditor)
	if !ok {
		return
	}
	out, err := h.Svc.ExtendSandbox(ctx, sb.Spec.Project, sb.Name, req.TTL)
	if err != nil {
		h.fail(w, "extend", err)
		return
	}
	v := runs.SandboxView(out)
	h.audit(ctx, "sandbox.extend", "info", v, fmt.Sprintf("extended sandbox %s to %s", v.Name, v.ExpiresAt.Format(time.RFC3339)))
	writeJSON(w, http.StatusOK, v)
}

func (h *SandboxesHandler) Delete(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := sandboxCtx(r)
	defer cancel()
	sb, ok := h.sandbox(ctx, w, r, db.ProjectRoleEditor)
	if !ok {
		return
	}
	if err := h.Svc.DeleteSandbox(ctx, sb.Spec.Project, sb.Name); err != nil {
		h.fail(w, "delete", err)
		return
	}
	v := runs.SandboxView(sb)
	h.audit(ctx, "sandbox.delete", "info", v, fmt.Sprintf("deleted sandbox %s", v.Name))
	w.WriteHeader(http.StatusNoContent)
}

func (h *SandboxesHandler) Logs(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := sandboxCtx(r)
	defer cancel()
	sb, ok := h.sandbox(ctx, w, r, db.ProjectRoleEditor)
	if !ok {
		return
	}
	container := r.URL.Query().Get("container")
	switch container {
	case "":
		container = "run"
	case "run", "clone", "wait-for-addons":
	default:
		writeErr(w, http.StatusBadRequest, "container must be run, clone or wait-for-addons")
		return
	}
	tail := int64(500)
	if v, err := strconv.ParseInt(r.URL.Query().Get("tail"), 10, 64); err == nil && v > 0 && v <= 5000 {
		tail = v
	}
	ns := h.Svc.SandboxNamespace(ctx, sb.Spec.Project)
	pods, err := h.Svc.Kube.Clientset.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{
		LabelSelector: kube.LabelSelector(map[string]string{"kuso.sislelabs.com/run": sb.Name}),
	})
	if err != nil || len(pods.Items) == 0 {
		writeErr(w, http.StatusConflict, "sandbox "+sb.Name+" has no pod yet")
		return
	}
	limit := int64(4 << 20)
	raw, err := h.Svc.Kube.Clientset.CoreV1().Pods(ns).GetLogs(pods.Items[0].Name, &corev1.PodLogOptions{
		Container: container, TailLines: &tail, LimitBytes: &limit,
	}).DoRaw(ctx)
	if err != nil {
		writeErr(w, http.StatusConflict, "no logs for "+container+" yet: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"container": container, "log": string(raw)})
}

// ExecCommand runs one command in a sandbox and answers its output.
func (h *SandboxesHandler) ExecCommand(w http.ResponseWriter, r *http.Request) {
	if shellRefused(w, h.ShellAllowed) {
		return
	}
	var req SandboxExecRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad request: "+err.Error())
		return
	}
	ctx, cancel := sandboxCtx(r)
	sb, ok := h.sandbox(ctx, w, r, db.ProjectRoleEditor)
	if !ok {
		cancel()
		return
	}
	if err := (execRequest{Command: req.Command}).validate(); err != nil {
		cancel()
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	stdin := []byte(req.Stdin)
	if req.Base64 {
		var err error
		if stdin, err = base64.StdEncoding.DecodeString(req.Stdin); err != nil {
			cancel()
			writeErr(w, http.StatusBadRequest, "stdin is not base64")
			return
		}
	}
	timeout := sandboxExecDefaultTimeout
	if req.TimeoutSeconds < 0 || time.Duration(req.TimeoutSeconds)*time.Second > sandboxExecMaxTimeout {
		cancel()
		writeErr(w, http.StatusBadRequest, fmt.Sprintf("timeoutSeconds must be between 1 and %d", int(sandboxExecMaxTimeout/time.Second)))
		return
	} else if req.TimeoutSeconds > 0 {
		timeout = time.Duration(req.TimeoutSeconds) * time.Second
	}
	ns, pod, err := h.Svc.SandboxPod(ctx, sb.Spec.Project, sb.Name)
	cancel()
	if err != nil {
		h.fail(w, "exec", err)
		return
	}
	select {
	case sandboxExecSlots <- struct{}{}:
		defer func() { <-sandboxExecSlots }()
	default:
		writeErr(w, http.StatusTooManyRequests, "too many sandbox commands running on this server; try again")
		return
	}
	v := runs.SandboxView(sb)
	cmd := redactRunCommand(strings.Join(req.Command, " "))
	if len(cmd) > 512 {
		cmd = strings.ToValidUTF8(cmd[:512], "") + "…"
	}
	h.audit(r.Context(), "sandbox.exec", "warn", v, fmt.Sprintf("ran %q in sandbox %s", cmd, sb.Name))

	ectx, ecancel := context.WithTimeout(r.Context(), timeout)
	defer ecancel()
	stdout := &cappedBuffer{max: sandboxExecMaxOutput, over: ecancel}
	stderr := &cappedBuffer{max: sandboxExecMaxOutput, over: ecancel}
	run := h.Exec
	if run == nil {
		run = h.execInPod
	}
	err = run(ectx, ns, pod, req.Command, bytes.NewReader(stdin), stdout, stderr)
	res := SandboxExecResult{Base64: req.Base64, Truncated: stdout.truncated.Load() || stderr.truncated.Load()}
	var exit utilexec.ExitError
	switch {
	case res.Truncated:
		res.Error = fmt.Sprintf("the command wrote more than %d MiB; output stopped there", sandboxExecMaxOutput>>20)
	case errors.As(err, &exit) && exit.Exited():
		code := exit.ExitStatus()
		res.ExitCode = &code
	case err == nil:
		code := 0
		res.ExitCode = &code
	case errors.Is(ectx.Err(), context.DeadlineExceeded):
		res.Error = fmt.Sprintf("stopped after %s; the command may still be running in the sandbox", timeout)
	default:
		res.Error = err.Error()
	}
	if req.Base64 {
		res.Stdout = base64.StdEncoding.EncodeToString(stdout.buf.Bytes())
		res.Stderr = base64.StdEncoding.EncodeToString(stderr.buf.Bytes())
	} else {
		res.Stdout = strings.ToValidUTF8(stdout.buf.String(), "�")
		res.Stderr = strings.ToValidUTF8(stderr.buf.String(), "�")
	}
	writeJSON(w, http.StatusOK, res)
}

func (h *SandboxesHandler) execInPod(ctx context.Context, ns, pod string, command []string, stdin io.Reader, stdout, stderr io.Writer) error {
	u := h.Svc.Kube.Clientset.CoreV1().RESTClient().
		Post().Resource("pods").Name(pod).Namespace(ns).SubResource("exec").
		VersionedParams(&corev1.PodExecOptions{
			Container: "run", Command: command, Stdin: true, Stdout: true, Stderr: true,
		}, scheme.ParameterCodec).URL()
	ex, err := remotecommand.NewSPDYExecutor(h.Svc.Kube.Config, "POST", u)
	if err != nil {
		return err
	}
	return ex.StreamWithContext(ctx, remotecommand.StreamOptions{Stdin: stdin, Stdout: stdout, Stderr: stderr})
}

// cappedBuffer keeps up to max bytes and ends the command past them.
type cappedBuffer struct {
	buf       bytes.Buffer
	max       int
	over      context.CancelFunc
	truncated atomic.Bool
}

func (c *cappedBuffer) Write(p []byte) (int, error) {
	if c.buf.Len()+len(p) > c.max {
		c.buf.Write(p[:max(0, c.max-c.buf.Len())])
		c.truncated.Store(true)
		c.over()
		return 0, errors.New("output cap reached")
	}
	return c.buf.Write(p)
}

func (h *SandboxesHandler) audit(ctx context.Context, action, severity string, v runs.Sandbox, msg string) {
	h.Audit.Log(ctx, audit.Entry{
		User:     auditUser(ctx),
		Severity: severity,
		Action:   action,
		Pipeline: v.Project,
		Phase:    v.Env,
		App:      v.Service,
		Resource: "sandbox",
		Message:  msg,
	})
}

func (h *SandboxesHandler) fail(w http.ResponseWriter, op string, err error) {
	switch {
	case errors.Is(err, runs.ErrInvalid):
		writeErr(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, runs.ErrForbidden):
		writeErr(w, http.StatusForbidden, "forbidden: "+err.Error())
	case errors.Is(err, runs.ErrNotFound):
		writeErr(w, http.StatusNotFound, notFoundMsg(err, runs.ErrNotFound, "sandbox"))
	case errors.Is(err, runs.ErrConflict):
		writeErr(w, http.StatusConflict, err.Error())
	case errors.Is(err, kube.ErrProjectDeleting):
		writeErr(w, http.StatusConflict, kube.ErrProjectDeleting.Error())
	default:
		h.Logger.Error("sandboxes handler", "op", op, "err", err)
		writeErr(w, http.StatusInternalServerError, "internal")
	}
}
