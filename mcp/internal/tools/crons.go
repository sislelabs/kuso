// MCP `list_crons` + `manage_cron` tools. A service cron runs on its
// service's image; a project cron pings a URL or runs its own image.

package tools

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/sislelabs/kuso/mcp/internal/kusoclient"
)

type listCronsArgs struct {
	Project string `json:"project"`
	Service string `json:"service,omitempty" jsonschema:"only this service's crons; with name, the service the cron belongs to (empty = a project cron)"`
	Name    string `json:"name,omitempty" jsonschema:"show this cron's recent runs and the output of its newest run"`
	Run     string `json:"run,omitempty" jsonschema:"with name: show this run's output instead of the newest"`
}

// jobRun mirrors the server's handlers.JobRun (cron runs and addon
// backup jobs).
type jobRun struct {
	Name       string `json:"name"`
	Kind       string `json:"kind"`
	Trigger    string `json:"trigger"`
	Phase      string `json:"phase"`
	StartedAt  string `json:"startedAt"`
	FinishedAt string `json:"finishedAt"`
	Message    string `json:"message"`
	ExitCode   *int32 `json:"exitCode"`
}

func (r jobRun) line() string {
	parts := []string{r.Name}
	for _, s := range []string{r.Kind, r.Trigger, r.Phase} {
		if s != "" {
			parts = append(parts, s)
		}
	}
	if r.StartedAt != "" {
		parts = append(parts, "started="+r.StartedAt)
	}
	if r.FinishedAt != "" {
		parts = append(parts, "finished="+r.FinishedAt)
	}
	if r.ExitCode != nil {
		parts = append(parts, fmt.Sprintf("exit=%d", *r.ExitCode))
	}
	if r.Message != "" {
		parts = append(parts, clip(r.Message, 300))
	}
	return "  " + strings.Join(parts, "  ")
}

func cronPath(project, service, name string, rest ...string) string {
	seg := []string{"api", "projects", project}
	if service != "" {
		seg = append(seg, "services", service)
	}
	return apiPath(append(append(seg, "crons", name), rest...)...)
}

func registerCrons(server *mcp.Server, client *kusoclient.Client) {
	addTool(server, toolOpts{title: "Crons and their runs", effect: reads}, &mcp.Tool{
		Name:        "list_crons",
		Description: "List a project's or service's crons with schedule, stored command and last run. With name: that cron's recent runs and the output of its newest (or named) run. Read-only. Older output is in logs with query.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, args listCronsArgs) (*mcp.CallToolResult, struct{}, error) {
		if args.Project == "" {
			return nil, struct{}{}, errors.New("project is required")
		}
		if args.Name != "" {
			text, err := cronRunsText(ctx, client, args)
			if err != nil {
				return nil, struct{}{}, err
			}
			return textResult(text), struct{}{}, nil
		}
		var crons []struct {
			Metadata struct {
				Name string `json:"name"`
			} `json:"metadata"`
			Spec struct {
				Kind     string   `json:"kind"`
				Service  string   `json:"service"`
				Schedule string   `json:"schedule"`
				Suspend  bool     `json:"suspend"`
				URL      string   `json:"url"`
				Command  []string `json:"command"`
			} `json:"spec"`
			Status map[string]any `json:"status"`
		}
		path := apiPath("api", "projects", args.Project, "crons")
		if args.Service != "" {
			path = apiPath("api", "projects", args.Project, "services", args.Service, "crons")
		}
		if err := client.GetJSON(ctx, path, &crons); err != nil {
			return nil, struct{}{}, fmt.Errorf("list crons: %w", err)
		}
		var lines []string
		for _, c := range crons {
			name := strings.TrimPrefix(c.Metadata.Name, args.Project+"-")
			owner := "project cron"
			if c.Spec.Service != "" {
				svc := shortServiceName(c.Spec.Service, args.Project)
				name = strings.TrimPrefix(name, svc+"-")
				owner = "service " + svc
			}
			ln := fmt.Sprintf("  %s  (%s)  schedule=%q", name, owner, c.Spec.Schedule)
			if c.Spec.URL != "" {
				ln += "  url=" + clip(c.Spec.URL, 200)
			}
			if len(c.Spec.Command) > 0 {
				ln += "  command=" + clip(argvJSON(c.Spec.Command), 400)
			}
			if c.Spec.Suspend {
				ln += "  suspended"
			}
			for _, k := range []string{"lastScheduleTime", "lastSuccessfulTime"} {
				if v, _ := c.Status[k].(string); v != "" {
					ln += "  " + k + "=" + v
				}
			}
			lines = append(lines, ln)
		}
		return textResult(fmt.Sprintf("%d cron(s):\n", len(lines)) + listText(lines, "pass service to narrow it")), struct{}{}, nil
	})

	addTool(server, toolOpts{title: "Add, edit, run or delete a cron", effect: overwrite}, &mcp.Tool{
		Name: "manage_cron",
		Description: "Change crons. action add: with service, command runs on its image and secrets; without, url (HTTP ping) or image and command. edit: any of schedule, command, suspend. run: start it now (wait with cron and job blocks till it ends). delete: also needs confirmName. " +
			"command is an argv, one word per element; use [\"sh\",\"-c\",\"…\"] for shell syntax. REQUIRES confirm=true.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, args manageCronArgs) (*mcp.CallToolResult, struct{}, error) {
		text, err := runManageCron(ctx, client, args)
		if err != nil {
			return nil, struct{}{}, err
		}
		return textResult(text), struct{}{}, nil
	})
}

func cronRunsText(ctx context.Context, client *kusoclient.Client, args listCronsArgs) (string, error) {
	var list struct {
		Runs []jobRun `json:"runs"`
	}
	if err := client.GetJSON(ctx, cronPath(args.Project, args.Service, args.Name, "runs"), &list); err != nil {
		return "", fmt.Errorf("list cron runs: %w", err)
	}
	if len(list.Runs) == 0 {
		return "no recent runs of " + args.Name, nil
	}
	var lines []string
	for _, r := range list.Runs {
		lines = append(lines, r.line())
	}
	run := fallback(args.Run, list.Runs[0].Name)
	var logs struct {
		Lines []string `json:"lines"`
	}
	text := fmt.Sprintf("%d recent run(s) of %s, newest first:\n%s", len(lines), args.Name, listText(lines, "only recent runs are kept"))
	if err := client.GetJSON(ctx, cronPath(args.Project, args.Service, args.Name, "runs", run, "logs")+"?lines=200", &logs); err != nil {
		return text + "output of " + run + ": " + err.Error(), nil
	}
	if len(logs.Lines) == 0 {
		return text + "output of " + run + ": none left on the cluster", nil
	}
	for i := range logs.Lines {
		logs.Lines[i] = clip(logs.Lines[i], 1000)
	}
	body, shown := tailLines(logs.Lines, maxBodyBytes/2)
	return text + fmt.Sprintf("output of %s (newest %d lines):\n", run, shown) + wrapUntrusted(body), nil
}

type manageCronArgs struct {
	Project        string   `json:"project"`
	Action         string   `json:"action" jsonschema:"what to do" enum:"add,edit,run,delete"`
	Name           string   `json:"name" jsonschema:"cron name"`
	Service        string   `json:"service,omitempty" jsonschema:"the service the cron belongs to; empty = a project cron"`
	Env            string   `json:"env,omitempty" jsonschema:"env group: web+staging = web-staging"`
	Schedule       string   `json:"schedule,omitempty" jsonschema:"5-field cron expression or @daily-style macro"`
	Command        []string `json:"command,omitempty" jsonschema:"argv, one word per element"`
	URL            string   `json:"url,omitempty" jsonschema:"project cron: URL to ping"`
	Image          string   `json:"image,omitempty" jsonschema:"project cron: image with its tag to run command in"`
	Suspend        *bool    `json:"suspend,omitempty" jsonschema:"pause (true) or resume (false) the schedule"`
	TimeoutSeconds int      `json:"timeoutSeconds,omitempty" jsonschema:"kill a run after this long"`
	ConfirmName    string   `json:"confirmName,omitempty" jsonschema:"for delete: the cron name again"`
	Confirm        bool     `json:"confirm,omitempty" jsonschema:"must be true to actually change or run anything"`
}

func runManageCron(ctx context.Context, client *kusoclient.Client, args manageCronArgs) (string, error) {
	if err := refuseMutation(client, "manage_cron", args.Confirm, "manage_cron changes or runs a job with live secrets"); err != nil {
		return "", err
	}
	if args.Project == "" || args.Name == "" {
		return "", errors.New("project and name are required")
	}
	if args.Env != "" && args.Env != "production" {
		if args.Service == "" {
			return "", errors.New("env needs service: a project cron has no environment")
		}
		args.Service += "-" + args.Env
	}
	collection := apiPath("api", "projects", args.Project, "crons")
	if args.Service != "" {
		collection = apiPath("api", "projects", args.Project, "services", args.Service, "crons")
	}
	body := map[string]any{}
	if args.Schedule != "" {
		body["schedule"] = args.Schedule
	}
	if len(args.Command) > 0 {
		body["command"] = args.Command
	}
	if args.Suspend != nil {
		body["suspend"] = *args.Suspend
	}
	if args.TimeoutSeconds > 0 {
		body["activeDeadlineSeconds"] = args.TimeoutSeconds
	}
	if args.URL != "" {
		body["url"] = args.URL
	}
	if args.Image != "" {
		repo, tag := splitImageRef(args.Image)
		body["image"] = map[string]string{"repository": repo, "tag": fallback(tag, "latest")}
	}
	if args.Service != "" && (args.URL != "" || args.Image != "") {
		return "", errors.New("a service cron runs on its service's image; url and image are for project crons (leave service empty)")
	}
	switch args.Action {
	case "add":
		if args.Schedule == "" {
			return "", errors.New("schedule is required")
		}
		body["name"] = args.Name
		switch {
		case args.Service != "":
			if len(args.Command) == 0 {
				return "", errors.New("command is required for a service cron")
			}
		case args.URL != "":
			body["kind"] = "http"
		case args.Image != "" && len(args.Command) > 0:
			body["kind"] = "command"
		default:
			return "", errors.New("a project cron needs url, or image and command")
		}
		if err := client.PostJSON(ctx, collection, body, nil); err != nil {
			return "", fmt.Errorf("add cron: %w", err)
		}
		text := fmt.Sprintf("cron %s added, schedule %q", args.Name, args.Schedule)
		if len(args.Command) > 0 {
			text += "\n  command: " + argvJSON(args.Command)
		}
		return text, nil
	case "edit":
		if len(body) == 0 {
			return "", errors.New("nothing to change: pass schedule, command, suspend or timeoutSeconds")
		}
		if err := client.PatchJSON(ctx, cronPath(args.Project, args.Service, args.Name), body, nil); err != nil {
			return "", fmt.Errorf("edit cron: %w", err)
		}
		return fmt.Sprintf("cron %s updated", args.Name), nil
	case "run":
		var run jobRun
		// Right after add or edit the operator hasn't rendered the CronJob yet; the
		// server says so with a 409 that a moment's wait clears.
		for deadline := time.Now().Add(20 * waitPoll); ; {
			err := client.PostJSON(ctx, cronPath(args.Project, args.Service, args.Name, "run"), nil, &run)
			if err == nil {
				break
			}
			var ae *kusoclient.APIError
			if !errors.As(err, &ae) || ae.Status != 409 || !strings.Contains(ae.Body, "set up on the cluster yet") || time.Now().After(deadline) {
				return "", fmt.Errorf("run cron: %w", err)
			}
			select {
			case <-ctx.Done():
				return "", fmt.Errorf("run cron: %w", ctx.Err())
			case <-time.After(waitPoll):
			}
		}
		return fmt.Sprintf("run %s started; wait for it with wait (project=%s, service=%s, cron=%s, job=%s)", run.Name, args.Project, args.Service, args.Name, run.Name), nil
	case "delete":
		if args.ConfirmName != args.Name {
			return "", fmt.Errorf("delete stops cron %q for good: pass confirmName equal to its name (got %q)", args.Name, args.ConfirmName)
		}
		if err := client.DeleteJSON(ctx, cronPath(args.Project, args.Service, args.Name)); err != nil {
			return "", fmt.Errorf("delete cron: %w", err)
		}
		return fmt.Sprintf("cron %s deleted", args.Name), nil
	default:
		return "", fmt.Errorf("unknown action %q (want add | edit | run | delete)", args.Action)
	}
}
