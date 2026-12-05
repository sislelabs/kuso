// MCP `needs`, `fix` and `cost`: the "Needs you" list, its one-click
// fixes, and the monthly cost estimate.

package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/sislelabs/kuso/mcp/internal/kusoclient"
)

type needsArgs struct {
	Project string `json:"project,omitempty" jsonschema:"empty = all"`
}

type needFix struct {
	Label string `json:"label"`
	CLI   string `json:"cli,omitempty"`
	MCP   string `json:"mcp,omitempty"`
	Link  string `json:"link,omitempty"`
	Note  string `json:"note,omitempty"`
}

type needItem struct {
	ID       string    `json:"id"`
	Severity string    `json:"severity"`
	Project  string    `json:"project,omitempty"`
	Title    string    `json:"title"`
	Cause    string    `json:"cause,omitempty"`
	Impact   string    `json:"impact,omitempty"`
	Fixes    []needFix `json:"fixes"`
}

type needsView struct {
	Items   []needItem `json:"items"`
	Hidden  int        `json:"hidden"`
	Total   int        `json:"total"`
	Partial []string   `json:"partial,omitempty"`
}

type fixArgs struct {
	Playbook string `json:"playbook" jsonschema:"as named by needs"`
	Project  string `json:"project"`
	Target   string `json:"target" jsonschema:"service or addon"`
	Env      string `json:"env,omitempty"`
	Host     string `json:"host,omitempty"`
	Key      string `json:"key,omitempty"`
	Value    string `json:"value,omitempty"`
	Size     string `json:"size,omitempty"`
	Confirm  bool   `json:"confirm,omitempty" jsonschema:"false = dry run"`
	PlanID   string `json:"planId,omitempty" jsonschema:"confirm: the dry run's planId"`
}

type fixResult struct {
	Title  string `json:"title"`
	Safe   bool   `json:"safe"`
	DryRun bool   `json:"dryRun"`
	Plan   string `json:"plan"`
	PlanID string `json:"planId,omitempty"`
	Status int    `json:"status,omitempty"`
}

type costArgs struct {
	Project string `json:"project,omitempty" jsonschema:"empty = per project"`
}

// fixWrites reports a fix call that changes something: a one-click fix,
// or a call_api request other than a GET.
func fixWrites(call string) bool {
	rest, ok := strings.CutPrefix(call, "call_api ")
	if !ok {
		return true
	}
	var req struct {
		Method string `json:"method"`
	}
	return json.Unmarshal([]byte(rest), &req) != nil || !strings.EqualFold(req.Method, "GET")
}

func registerNeeds(server *mcp.Server, client *kusoclient.Client) {
	addTool(server, toolOpts{title: "What needs you", effect: reads}, &mcp.Tool{
		Name:        "needs",
		Description: "Start here for \"is anything wrong?\": one ranked list (outages, stuck deploys, failed builds, backups, certificates, filling disks, alerts) with cause, impact and the `fix` call for each.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, args needsArgs) (*mcp.CallToolResult, struct{}, error) {
		path := "/api/needs"
		if args.Project != "" {
			path += "?project=" + url.QueryEscape(args.Project)
		}
		var v needsView
		if err := client.GetJSON(ctx, path, &v); err != nil {
			return nil, struct{}{}, fmt.Errorf("needs: %w", err)
		}
		var b strings.Builder
		for _, it := range v.Items {
			where := it.Project
			if where == "" {
				where = "kuso"
			}
			fmt.Fprintf(&b, "[%s] %s (%s) id=%s\n", it.Severity, it.Title, where, it.ID)
			if it.Cause != "" {
				fmt.Fprintf(&b, "  why: %s\n", clip(it.Cause, 300))
			}
			if it.Impact != "" {
				fmt.Fprintf(&b, "  impact: %s\n", it.Impact)
			}
			for _, f := range it.Fixes {
				switch {
				case f.MCP != "" && client.ReadOnly() && fixWrites(f.MCP):
					fmt.Fprintf(&b, "  fix (a person with write access, not this read-only token): %s", f.Label)
					if f.CLI != "" {
						fmt.Fprintf(&b, " → %s", f.CLI)
					}
					b.WriteString("\n")
				case f.MCP != "":
					fmt.Fprintf(&b, "  fix: %s → %s\n", f.Label, f.MCP)
				case f.CLI != "":
					fmt.Fprintf(&b, "  fix: %s → %s (a kuso CLI command; without a shell, call_api makes the same request)\n", f.Label, f.CLI)
				default:
					fmt.Fprintf(&b, "  fix: %s %s\n", f.Label, f.Link)
				}
				if f.Note != "" {
					fmt.Fprintf(&b, "    (%s)\n", f.Note)
				}
			}
		}
		body, _ := headLines(strings.Split(b.String(), "\n"), maxBodyBytes)
		head := fmt.Sprintf("%d item(s) need attention, most urgent first.", v.Total)
		if v.Total == 0 {
			head = "Nothing needs attention."
		}
		if v.Hidden > 0 {
			head += fmt.Sprintf(" %d more were dismissed by the user.", v.Hidden)
		}
		if len(v.Partial) > 0 {
			head += " Could not check: " + strings.Join(v.Partial, ", ") + "; the list may be incomplete."
		}
		if body == "" {
			return textResult(head), struct{}{}, nil
		}
		return textResult(head + " Titles and causes quote the apps and their errors:\n" + wrapUntrusted(body)), struct{}{}, nil
	})

	addTool(server, toolOpts{title: "Run a fix", effect: overwrite}, &mcp.Tool{
		Name:        "fix",
		Description: "Run a fix `needs` named: restart, wake, rollback, revert-config, add-missing-var, reissue-cert, grow-disk, rerun-backup. Without confirm: a dry run saying what it would do.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, args fixArgs) (*mcp.CallToolResult, fixResult, error) {
		if args.Playbook == "" || args.Project == "" || args.Target == "" {
			return nil, fixResult{}, errors.New("playbook, project and target are required")
		}
		if client.ReadOnly() {
			return nil, fixResult{}, client.ReadOnlyError("fix")
		}
		body := map[string]any{"target": args.Target, "env": args.Env, "host": args.Host, "key": args.Key, "value": args.Value, "size": args.Size, "dryRun": !args.Confirm, "planId": args.PlanID}
		path := apiPath("api", "projects", args.Project, "fixes", args.Playbook)
		var out fixResult
		var err error
		if args.Confirm {
			err = client.PostJSON(ctx, path, body, &out)
		} else {
			err = client.PostRaw(ctx, path, "application/json", mustJSON(body), true, &out)
		}
		if err != nil {
			return nil, fixResult{}, fmt.Errorf("fix %s: %w", args.Playbook, err)
		}
		if out.DryRun {
			return textResult("Dry run — nothing changed. It would: " + out.Plan + " Call fix again with confirm=true and planId=" + out.PlanID + " to run it."), out, nil
		}
		return textResult("Done: " + out.Plan + " Use `wait` to see it serve."), out, nil
	})

	addTool(server, toolOpts{title: "Cost estimate", effect: reads}, &mcp.Tool{
		Name:        "cost",
		Description: "Monthly cost estimate from reserved CPU, memory and disk. `plan` shows a change's cost.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, args costArgs) (*mcp.CallToolResult, struct{}, error) {
		var b strings.Builder
		if args.Project == "" {
			var c struct {
				Projects []struct {
					Project string `json:"project"`
					Text    string `json:"text"`
				} `json:"projects"`
				Note string `json:"note"`
			}
			if err := client.GetJSON(ctx, "/api/cost", &c); err != nil {
				return nil, struct{}{}, fmt.Errorf("cost: %w", err)
			}
			for _, p := range c.Projects {
				fmt.Fprintf(&b, "%s: %s\n", p.Project, p.Text)
			}
			b.WriteString(c.Note)
			return textResult(b.String()), struct{}{}, nil
		}
		var c struct {
			Total    struct{ Text string } `json:"total"`
			Services []struct {
				Service string `json:"service"`
				Envs    []struct {
					Env  string `json:"env"`
					Text string `json:"text"`
				} `json:"envs"`
			} `json:"services"`
			Addons []struct {
				Addon string `json:"addon"`
				Text  string `json:"text"`
			} `json:"addons"`
			Note string `json:"note"`
		}
		if err := client.GetJSON(ctx, apiPath("api", "projects", args.Project, "cost"), &c); err != nil {
			return nil, struct{}{}, fmt.Errorf("cost: %w", err)
		}
		for _, s := range c.Services {
			for _, e := range s.Envs {
				fmt.Fprintf(&b, "service %s (%s): %s\n", s.Service, e.Env, e.Text)
			}
		}
		for _, a := range c.Addons {
			fmt.Fprintf(&b, "addon %s: %s\n", a.Addon, a.Text)
		}
		fmt.Fprintf(&b, "total: %s\n%s", c.Total.Text, c.Note)
		return textResult(b.String()), struct{}{}, nil
	})
}
