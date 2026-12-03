// MCP `sandbox` tool: disposable pods an agent runs commands in. The
// companion of `kuso sandbox`; wraps /api/projects/{p}/sandboxes.

package tools

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/sislelabs/kuso/mcp/internal/kusoclient"
)

// sandboxExecMax keeps one exec inside the client's request timeout.
const sandboxExecMax = 50

type sandboxArgs struct {
	Project     string   `json:"project"`
	Action      string   `json:"action" enum:"create,list,exec,cp,extend,delete"`
	Sandbox     string   `json:"sandbox,omitempty"`
	Service     string   `json:"service,omitempty"`
	Environment string   `json:"environment,omitempty" jsonschema:"empty is production"`
	Image       string   `json:"image,omitempty"`
	TTL         string   `json:"ttl,omitempty" jsonschema:"e.g. 2h"`
	RepoRef     string   `json:"repoRef,omitempty" jsonschema:"check out at this ref; HEAD: the env's branch"`
	Command     []string `json:"command,omitempty"`
	Path        string   `json:"path,omitempty"`
	Content     string   `json:"content,omitempty" jsonschema:"cp: write this to path; omit to read path"`
	Confirm     bool     `json:"confirm,omitempty" jsonschema:"delete: true"`
}

type sandboxView struct {
	Name      string    `json:"name"`
	Service   string    `json:"service"`
	Env       string    `json:"env"`
	Image     string    `json:"image"`
	Phase     string    `json:"phase"`
	Message   string    `json:"message"`
	ExpiresAt time.Time `json:"expiresAt"`
	Withheld  []string  `json:"withheld"`
	Repo      *struct {
		URL string `json:"url"`
		Ref string `json:"ref"`
	} `json:"repo"`
}

func (s sandboxView) line() string {
	out := fmt.Sprintf("%s  env=%s phase=%s image=%s expires in %s", s.Name, s.Env, s.Phase, s.Image, time.Until(s.ExpiresAt).Round(time.Minute))
	if s.Message != "" {
		out += " (" + clip(s.Message, 200) + ")"
	}
	return out
}

type sandboxExecResult struct {
	ExitCode  *int   `json:"exitCode"`
	Stdout    string `json:"stdout"`
	Stderr    string `json:"stderr"`
	Base64    bool   `json:"base64"`
	Truncated bool   `json:"truncated"`
	Error     string `json:"error"`
}

func registerSandbox(server *mcp.Server, client *kusoclient.Client) {
	addTool(server, toolOpts{title: "Disposable sandbox", effect: overwrite}, &mcp.Tool{
		Name: "sandbox",
		Description: "Disposable pod to run commands in as one environment, with its own databases but never production's data. " +
			"create (service+environment; repoRef checks out into /workspace/src), then list until phase=running; exec runs argv (50s max, nohup longer jobs); " +
			"cp writes content to path or reads path; extend; delete. Deleted at its ttl. Editors: non-production.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, a sandboxArgs) (*mcp.CallToolResult, struct{}, error) {
		if a.Project == "" {
			return nil, struct{}{}, errors.New("project is required")
		}
		base := apiPath("api", "projects", a.Project, "sandboxes")
		one := func() (string, error) {
			if a.Sandbox == "" {
				return "", fmt.Errorf("sandbox is required for %s (from list or create)", a.Action)
			}
			return apiPath("api", "projects", a.Project, "sandboxes", a.Sandbox), nil
		}
		if a.Action != "list" && client.ReadOnly() {
			return nil, struct{}{}, client.ReadOnlyError("sandbox " + a.Action)
		}
		switch a.Action {
		case "list":
			p := base
			if a.Environment != "" {
				p += "?env=" + url.QueryEscape(a.Environment)
			}
			var list []sandboxView
			if err := client.GetJSON(ctx, p, &list); err != nil {
				return nil, struct{}{}, fmt.Errorf("list sandboxes: %w", err)
			}
			if len(list) == 0 {
				return textResult("no sandboxes in " + a.Project), struct{}{}, nil
			}
			lines := make([]string, len(list))
			for i, s := range list {
				lines[i] = s.line()
			}
			return textResult(strings.Join(lines, "\n")), struct{}{}, nil
		case "create":
			body := map[string]any{"service": a.Service, "env": a.Environment, "image": a.Image, "ttl": a.TTL}
			if a.RepoRef != "" {
				ref := a.RepoRef
				if ref == "HEAD" {
					ref = ""
				}
				body["repo"] = map[string]string{"ref": ref}
			}
			var sb sandboxView
			if err := client.PostJSON(ctx, base, body, &sb); err != nil {
				return nil, struct{}{}, fmt.Errorf("create sandbox: %w", err)
			}
			text := "created " + sb.line()
			if sb.Repo != nil {
				text += fmt.Sprintf("\ncheckout: %s at %s into /workspace/src", sb.Repo.URL, sb.Repo.Ref)
			}
			if len(sb.Withheld) > 0 {
				text += "\nwithheld: " + clip(strings.Join(sb.Withheld, ", "), 600)
			}
			next := "\nnext: list until phase=running, then exec"
			if a.Environment != "" {
				next = "\nnext: list environment=" + a.Environment + " until phase=running, then exec"
			}
			return textResult(text + next), struct{}{}, nil
		case "exec", "cp":
			p, err := one()
			if err != nil {
				return nil, struct{}{}, err
			}
			req, err := sandboxExecBody(a)
			if err != nil {
				return nil, struct{}{}, err
			}
			var res sandboxExecResult
			if err := client.PostJSON(ctx, p+"/exec", req, &res); err != nil {
				return nil, struct{}{}, fmt.Errorf("%s: %w", a.Action, err)
			}
			return exitResult(sandboxExecText(a, res), res.ExitCode), struct{}{}, nil
		case "extend":
			p, err := one()
			if err != nil {
				return nil, struct{}{}, err
			}
			var sb sandboxView
			if err := client.PostJSON(ctx, p+"/extend", map[string]string{"ttl": a.TTL}, &sb); err != nil {
				return nil, struct{}{}, fmt.Errorf("extend sandbox: %w", err)
			}
			return textResult("extended " + sb.line()), struct{}{}, nil
		case "delete":
			p, err := one()
			if err != nil {
				return nil, struct{}{}, err
			}
			if err := refuseMutation(client, "sandbox", a.Confirm, "delete removes the sandbox and everything in its workspace"); err != nil {
				return nil, struct{}{}, err
			}
			if err := client.DeleteJSON(ctx, p); err != nil {
				return nil, struct{}{}, fmt.Errorf("delete sandbox: %w", err)
			}
			return textResult("sandbox " + a.Sandbox + " deleted"), struct{}{}, nil
		}
		return nil, struct{}{}, fmt.Errorf("unknown action %q (want create | list | exec | cp | extend | delete)", a.Action)
	})
}

func sandboxExecBody(a sandboxArgs) (map[string]any, error) {
	const timeout = sandboxExecMax
	if a.Action == "exec" {
		if len(a.Command) == 0 {
			return nil, errors.New("command (argv) is required")
		}
		return map[string]any{"command": a.Command, "timeoutSeconds": timeout}, nil
	}
	if a.Path == "" {
		return nil, errors.New("path is required")
	}
	if a.Content != "" {
		return map[string]any{
			"command": []string{"sh", "-c", `mkdir -p -- "$(dirname -- "$1")" && cat > "$1"`, "sh", a.Path},
			"stdin":   base64.StdEncoding.EncodeToString([]byte(a.Content)), "base64": true, "timeoutSeconds": timeout,
		}, nil
	}
	return map[string]any{"command": []string{"cat", "--", a.Path}, "timeoutSeconds": timeout}, nil
}

func sandboxExecText(a sandboxArgs, r sandboxExecResult) string {
	status := "error: " + r.Error
	if r.ExitCode != nil {
		status = fmt.Sprintf("exit %d", *r.ExitCode)
	}
	if a.Action == "cp" && a.Content != "" && r.ExitCode != nil && *r.ExitCode == 0 {
		return fmt.Sprintf("wrote %d bytes to %s", len(a.Content), a.Path)
	}
	out := status
	if r.Truncated {
		out += " (output cut at 4 MiB)"
	}
	half := maxBodyBytes / 2
	if r.Stdout != "" {
		out += "\nstdout (untrusted command output):\n" + wrapUntrusted(clip(r.Stdout, half))
	}
	if r.Stderr != "" {
		out += "\nstderr (untrusted command output):\n" + wrapUntrusted(clip(r.Stderr, half/2))
	}
	return out
}
