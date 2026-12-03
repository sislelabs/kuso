package handlers

// exec_http.go is the WebSocket exec (exec_ws.go) as one request, for a
// client that can't hold a WebSocket open: the MCP exec tool, whose hosted
// copy calls the API in process. No stdin, no TTY; output is buffered and
// capped.
//
//	POST /api/projects/{project}/services/{service}/exec

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"k8s.io/client-go/tools/remotecommand"
	utilexec "k8s.io/client-go/util/exec"

	"kuso/server/internal/auth"
)

const (
	serviceExecDefaultTimeout = time.Minute
	serviceExecMaxTimeout     = 10 * time.Minute
	// serviceExecMaxOutput caps each stream; JSON-escaped, both together
	// stay inside what an in-process MCP call buffers (16 MiB).
	serviceExecMaxOutput = 1 << 20
)

// ServiceExecRequest is the body of POST .../services/{service}/exec.
type ServiceExecRequest struct {
	Command        []string `json:"command"`
	Env            string   `json:"env,omitempty"`
	Pod            string   `json:"pod,omitempty"`
	Container      string   `json:"container,omitempty"`
	TimeoutSeconds int      `json:"timeoutSeconds,omitempty"`
}

// ServiceExecResult answers an exec. ExitCode is absent when the command
// didn't finish (Error says why).
type ServiceExecResult struct {
	ExitCode  *int   `json:"exitCode,omitempty"`
	Stdout    string `json:"stdout"`
	Stderr    string `json:"stderr"`
	Truncated bool   `json:"truncated,omitempty"`
	Error     string `json:"error,omitempty"`
	Pod       string `json:"pod"`
	Container string `json:"container"`
}

// RunExec runs one command in one pod of the service and answers its output.
func (h *TerminalWSHandler) RunExec(w http.ResponseWriter, r *http.Request) {
	// Fails closed, unlike the WebSocket routes: no hook means no switch
	// was wired, not that shell access is allowed.
	if h.ConsoleEnabled == nil || !h.ConsoleEnabled() {
		writeErr(w, http.StatusForbidden, "forbidden: shell access is disabled on this instance (kuso.console.enabled is false)")
		return
	}
	claims, ok := auth.ClaimsFromContext(r.Context())
	if !ok {
		writeErr(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	var req ServiceExecRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad request: "+err.Error())
		return
	}
	// Who may comes first, so a refused caller learns nothing from the body.
	project, service := chi.URLParam(r, "project"), chi.URLParam(r, "service")
	t, ok := h.execTarget(w, r, claims, project, service, req.Env, req.Pod, req.Container)
	if !ok {
		return
	}
	defer h.releaseSlot(claims.UserID)
	if err := (execRequest{Command: req.Command}).validate(); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	timeout := serviceExecDefaultTimeout
	if req.TimeoutSeconds < 0 || time.Duration(req.TimeoutSeconds)*time.Second > serviceExecMaxTimeout {
		writeErr(w, http.StatusBadRequest, fmt.Sprintf("timeoutSeconds must be between 1 and %d", int(serviceExecMaxTimeout/time.Second)))
		return
	} else if req.TimeoutSeconds > 0 {
		timeout = time.Duration(req.TimeoutSeconds) * time.Second
	}
	h.auditExec(r.Context(), claims, project, service, t, req.Command)

	execs.running.Add(1)
	defer execs.running.Done()
	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()
	defer context.AfterFunc(execs.stopped, cancel)()

	stdout := &cappedBuffer{max: serviceExecMaxOutput, over: cancel}
	stderr := &cappedBuffer{max: serviceExecMaxOutput, over: cancel}
	run := h.execInPod
	if h.testExec != nil {
		run = h.testExec
	}
	err := run(ctx, t.ns, t.pod, t.container, execRequest{Command: req.Command}, remotecommand.StreamOptions{Stdout: stdout, Stderr: stderr})

	res := ServiceExecResult{Pod: t.pod, Container: t.container, Truncated: stdout.truncated.Load() || stderr.truncated.Load()}
	var exit utilexec.ExitError
	switch {
	case res.Truncated:
		res.Error = fmt.Sprintf("the command wrote more than %d MiB; output stopped there", serviceExecMaxOutput>>20)
	case errors.As(err, &exit) && exit.Exited():
		code := exit.ExitStatus()
		res.ExitCode = &code
	case err == nil:
		code := 0
		res.ExitCode = &code
	case execs.stopped.Err() != nil:
		res.Error = "kuso-server restarted; the command may still be running in the pod"
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		res.Error = fmt.Sprintf("stopped after %s; the command may still be running in the pod", timeout)
	default:
		res.Error = err.Error()
	}
	res.Stdout = strings.ToValidUTF8(stdout.buf.String(), "�")
	res.Stderr = strings.ToValidUTF8(stderr.buf.String(), "�")
	h.Logger.Info("service exec", "user", claims.Username, "project", project, "service", service, "pod", t.pod,
		"stdoutBytes", stdout.buf.Len(), "err", res.Error)
	writeJSON(w, http.StatusOK, res)
}
