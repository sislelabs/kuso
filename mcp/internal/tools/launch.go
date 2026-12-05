// bootstrap_project launch=true: plan how to run a repo, then apply it on confirm.
package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/sislelabs/kuso/mcp/internal/kusoclient"
)

// launchPlan is the part of the server's LaunchPlan the tool shows.
type launchPlan struct {
	Project string `json:"project"`
	RepoURL string `json:"repoUrl"`
	Branch  string `json:"branch"`
	Service struct {
		Name       string   `json:"name"`
		Runtime    string   `json:"runtime"`
		Port       int      `json:"port"`
		Framework  string   `json:"framework"`
		HealthPath string   `json:"healthPath"`
		Release    []string `json:"release"`
		Why        []string `json:"why"`
	} `json:"service"`
	Addons []struct {
		Name string `json:"name"`
		Kind string `json:"kind"`
		Why  string `json:"why"`
	} `json:"addons"`
	NeedValue []string `json:"needValue"`
	Warnings  []string `json:"warnings"`
	YAML      string   `json:"yaml"`
	Refused   string   `json:"refused"`
}

// runLaunch is bootstrap_project with launch=true: plan from the repo's
// code, and on confirm create the project, apply and start the build.
func runLaunch(ctx context.Context, client *kusoclient.Client, args bootstrapProjectArgs) (*mcp.CallToolResult, error) {
	if strings.TrimSpace(args.RepoURL) == "" {
		return nil, errors.New("repo_url is required with launch")
	}
	body, err := json.Marshal(map[string]string{"repoUrl": args.RepoURL, "project": args.Name, "branch": args.Branch})
	if err != nil {
		return nil, err
	}
	var plan launchPlan
	if err := client.PostRaw(ctx, "/api/launch/plan", "application/json", body, true, &plan); err != nil {
		return nil, fmt.Errorf("plan: %w", err)
	}
	if plan.Refused != "" {
		return textResult(launchPlanText(plan) + "\nNothing changed, and this plan can't be applied as it is."), nil
	}
	if !args.Confirm {
		return textResult(launchPlanText(plan) + "\nNothing changed. Call bootstrap_project again with launch=true confirm=true to apply this plan."), nil
	}
	if err := refuseMutation(client, "launch", true, ""); err != nil {
		return nil, err
	}
	var b strings.Builder
	err = client.GetJSON(ctx, apiPath("api", "projects", plan.Project), nil)
	var apiErr *kusoclient.APIError
	switch {
	case errors.As(err, &apiErr) && apiErr.Status == http.StatusNotFound:
		branch := plan.Branch
		if branch == "" {
			branch = "main"
		}
		create := map[string]any{"name": plan.Project, "defaultRepo": map[string]string{"url": plan.RepoURL, "defaultBranch": branch}}
		if err := client.PostJSON(ctx, "/api/projects", create, nil); err != nil {
			return nil, fmt.Errorf("create project %s: %w", plan.Project, err)
		}
		fmt.Fprintf(&b, "Created project %s.\n", plan.Project)
	case err != nil:
		return nil, fmt.Errorf("look up project %s: %w", plan.Project, err)
	default:
		// Applying over a service or addon of the same name would reset it
		// to the plan's few fields: launch only adds.
		var dry struct {
			ServicesToUpdate, ServicesUnchanged, AddonsToUpdate, AddonsUnchanged []string
		}
		if err := client.PostRaw(ctx, apiPath("api", "projects", plan.Project, "apply")+"?dryRun=1", "application/x-yaml", []byte(plan.YAML), true, &dry); err != nil {
			return nil, fmt.Errorf("plan against %s: %w", plan.Project, err)
		}
		if taken := slices.Concat(dry.ServicesToUpdate, dry.ServicesUnchanged, dry.AddonsToUpdate, dry.AddonsUnchanged); len(taken) > 0 {
			return nil, fmt.Errorf("nothing was changed: project %s already has %s; launch under another name, or change it with plan and apply", plan.Project, strings.Join(taken, ", "))
		}
	}
	var applied applyResult
	if err := client.PostRaw(ctx, apiPath("api", "projects", plan.Project, "apply"), "application/x-yaml", []byte(plan.YAML), false, &applied); err != nil {
		return nil, fmt.Errorf("apply: %w", err)
	}
	if len(applied.Errors) > 0 {
		fmt.Fprintf(&b, "Apply left %d step(s) undone:\n", len(applied.Errors))
		for _, e := range applied.Errors {
			fmt.Fprintf(&b, "  ✖ %s (%s): %s\n", e.Resource, e.Op, e.Message)
		}
		return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: b.String()}}}, nil
	}
	fmt.Fprintf(&b, "Applied the plan to %s.\n", plan.Project)
	var build struct {
		ID string `json:"id"`
	}
	if err := client.PostJSON(ctx, apiPath("api", "projects", plan.Project, "services", plan.Service.Name, "builds"), map[string]string{"branch": plan.Branch}, &build); err != nil {
		return nil, fmt.Errorf("start the first build: %w", err)
	}
	fmt.Fprintf(&b, "Build %s started. Next: wait project=%s service=%s build=%s until it serves; it answers with the URL.\n", build.ID, plan.Project, plan.Service.Name, build.ID)
	if len(plan.NeedValue) > 0 {
		fmt.Fprintf(&b, "Still unset (ask the user, then set_secret): %s\n", strings.Join(plan.NeedValue, ", "))
	}
	return textResult(b.String()), nil
}

func launchPlanText(p launchPlan) string {
	var b strings.Builder
	s := p.Service
	fmt.Fprintf(&b, "Plan for %s (branch %s)\n", p.RepoURL, valueOr(p.Branch, "default"))
	fmt.Fprintf(&b, "  project  %s\n  service  %s: %s %s, port %d\n", p.Project, s.Name, s.Framework, s.Runtime, s.Port)
	if s.HealthPath != "" {
		fmt.Fprintf(&b, "  health   GET %s\n", s.HealthPath)
	}
	if len(s.Release) > 0 {
		fmt.Fprintf(&b, "  release  %s (before every deploy)\n", strings.Join(s.Release, " "))
	}
	for _, a := range p.Addons {
		fmt.Fprintf(&b, "  addon    %s (%s)\n", a.Name, a.Kind)
	}
	if len(p.NeedValue) > 0 {
		fmt.Fprintf(&b, "  unset    %s\n", strings.Join(p.NeedValue, ", "))
	}
	// Everything below comes from the repo's own files.
	var detail strings.Builder
	for _, w := range s.Why {
		detail.WriteString("why: " + w + "\n")
	}
	for _, a := range p.Addons {
		detail.WriteString("addon " + a.Name + ": " + a.Why + "\n")
	}
	for _, w := range p.Warnings {
		detail.WriteString("note: " + w + "\n")
	}
	detail.WriteString("kuso.yml:\n" + p.YAML)
	b.WriteString(wrapUntrusted(detail.String()))
	return b.String()
}

func valueOr(s, def string) string {
	if s == "" {
		return def
	}
	return s
}
