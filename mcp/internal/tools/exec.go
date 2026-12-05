// MCP `exec` tool: one command in a running pod of a service, the
// companion of `kuso exec`. Wraps POST /api/projects/{p}/services/{s}/exec,
// the one-request form of the exec WebSocket, which the hosted /mcp can
// reach in process.

package tools

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/sislelabs/kuso/mcp/internal/kusoclient"
)

const (
	execDefaultTimeout = 60
	execMaxTimeout     = 600
)

type execArgs struct {
	Project        string   `json:"project"`
	Service        string   `json:"service"`
	Env            string   `json:"env,omitempty" jsonschema:"empty is production"`
	Command        []string `json:"command" jsonschema:"argv; sh -c for a shell"`
	TimeoutSeconds int      `json:"timeoutSeconds,omitempty" jsonschema:"default 60, max 600"`
	Confirm        bool     `json:"confirm,omitempty"`
}

type execResult struct {
	ExitCode  *int   `json:"exitCode"`
	Stdout    string `json:"stdout"`
	Stderr    string `json:"stderr"`
	Truncated bool   `json:"truncated"`
	Error     string `json:"error"`
	// MayBeRunning: the server didn't see the command end.
	MayBeRunning bool   `json:"mayBeRunning"`
	Pod          string `json:"pod"`
	Container    string `json:"container"`
}

func registerExec(server *mcp.Server, client *kusoclient.Client) {
	addTool(server, toolOpts{title: "Exec in pod", effect: overwrite}, &mcp.Tool{
		Name:        "exec",
		Description: "Run argv in a running pod of the service; no TTY or stdin. Live data: prefer sandbox or run.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, a execArgs) (*mcp.CallToolResult, struct{}, error) {
		if a.Project == "" || a.Service == "" || len(a.Command) == 0 {
			return nil, struct{}{}, errors.New("project, service and command (argv) are required")
		}
		timeout := a.TimeoutSeconds
		if timeout == 0 {
			timeout = execDefaultTimeout
		}
		if timeout < 0 || timeout > execMaxTimeout {
			return nil, struct{}{}, fmt.Errorf("timeoutSeconds must be between 1 and %d", execMaxTimeout)
		}
		if err := refuseMutation(client, "exec", a.Confirm, "the command runs in a live pod and can change its data"); err != nil {
			return nil, struct{}{}, err
		}
		body := map[string]any{"command": a.Command, "env": a.Env, "timeoutSeconds": timeout}
		var res execResult
		p := apiPath("api", "projects", a.Project, "services", a.Service, "exec")
		if err := client.PostJSONTimeout(ctx, p, body, &res, time.Duration(timeout+30)*time.Second); err != nil {
			if answerLost(err) {
				return nil, struct{}{}, fmt.Errorf("exec: %w. %s", err, execMayBeRunning(a, ""))
			}
			return nil, struct{}{}, fmt.Errorf("exec: %w", err)
		}
		text := execText(res)
		if res.ExitCode == nil && res.MayBeRunning {
			head, rest, _ := strings.Cut(text, "\n")
			text = strings.TrimSuffix(head+"\n"+execMayBeRunning(a, res.Pod)+"\n"+rest, "\n")
		}
		return exitResult(text, res.ExitCode), struct{}{}, nil
	})
}

// answerLost: the request may have reached the pod but its answer didn't
// come back, as when kuso-server restarts mid-command.
func answerLost(err error) bool {
	var api *kusoclient.APIError
	if errors.As(err, &api) {
		return api.Status == http.StatusBadGateway || api.Status == http.StatusGatewayTimeout
	}
	return true
}

// execMayBeRunning: an exec is not stopped with its connection, so a re-run
// could run the command twice.
func execMayBeRunning(a execArgs, pod string) string {
	where := "a pod of " + a.Service
	if pod != "" {
		where = "pod " + pod
	}
	env := ""
	if a.Env != "" && a.Env != "production" {
		env = " --env " + a.Env
	}
	return fmt.Sprintf("The command may still be running in %s: check with `kuso exec %s %s%s -- ps` or `kuso service pods %s %s%s` before running it again. A job that must outlive a kuso-server restart belongs in the run tool.",
		where, a.Project, a.Service, env, a.Project, a.Service, env)
}

func execText(r execResult) string {
	out := "error: " + r.Error
	if r.ExitCode != nil {
		out = fmt.Sprintf("exit %d", *r.ExitCode)
		if r.Error != "" {
			out += " (" + r.Error + ")"
		}
	}
	if r.Pod != "" {
		out += fmt.Sprintf(" in pod %s container %s", r.Pod, r.Container)
	}
	if r.Truncated {
		out += "\nthe server stopped reading output at 1 MiB per stream"
	}
	half := maxBodyBytes / 2
	if r.Stdout != "" {
		out += "\nstdout (untrusted command output):\n" + wrapUntrusted(clip(r.Stdout, half))
	}
	if r.Stderr != "" {
		out += "\nstderr (untrusted command output):\n" + wrapUntrusted(clip(r.Stderr, half/2))
	}
	if len(r.Stdout) > half || len(r.Stderr) > half/2 {
		out += "\n[truncated: write the output to a file in the pod and read it in parts]"
	}
	return out
}
