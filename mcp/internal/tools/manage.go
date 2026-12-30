// MCP tools for the rest of a service's life: domains, environments,
// addon backups, and restart / stop / scale.

package tools

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/sislelabs/kuso/mcp/internal/kusoclient"
)

// ---------- domains ----------

type domainStatusArgs struct {
	Project string `json:"project"`
	Service string `json:"service" jsonschema:"service short name"`
	Env     string `json:"env,omitempty" jsonschema:"environment; empty = production"`
	Fresh   bool   `json:"fresh,omitempty" jsonschema:"check now instead of using the result of the last 30 seconds"`
}

type manageDomainArgs struct {
	Project     string `json:"project"`
	Service     string `json:"service" jsonschema:"service short name"`
	Action      string `json:"action" jsonschema:"what to do" enum:"add,remove"`
	Host        string `json:"host" jsonschema:"hostname, e.g. app.example.com"`
	Env         string `json:"env,omitempty" jsonschema:"one environment; empty = the service (its production env)"`
	NoTLS       bool   `json:"noTLS,omitempty" jsonschema:"add a name that can't get a certificate (not public) over HTTP; refused for public hostnames"`
	TLSSecret   string `json:"tlsSecret,omitempty" jsonschema:"add: existing wildcard certificate Secret, for *.hosts"`
	Path        string `json:"path,omitempty" jsonschema:"add: serve only this path and below, e.g. /api"`
	StripPath   bool   `json:"stripPath,omitempty" jsonschema:"add: remove path before the app sees it"`
	RedirectTo  string `json:"redirectTo,omitempty" jsonschema:"add: redirect every request to this hostname"`
	Replace     bool   `json:"replace,omitempty" jsonschema:"add: overwrite the host's existing routing"`
	ConfirmName string `json:"confirmName,omitempty" jsonschema:"required for remove: the hostname typed again"`
	Confirm     bool   `json:"confirm,omitempty" jsonschema:"must be true to actually change routing"`
}

func registerDomains(server *mcp.Server, client *kusoclient.Client) {
	addTool(server, toolOpts{title: "Domain DNS and TLS", effect: reads}, &mcp.Tool{
		Name:        "domain_status",
		Description: "Every hostname an environment serves, with its DNS and certificate state, and the IPs its DNS should point at. Read-only.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, args domainStatusArgs) (*mcp.CallToolResult, struct{}, error) {
		if args.Project == "" || args.Service == "" {
			return nil, struct{}{}, errors.New("project and service are required")
		}
		var out struct {
			ExpectedIPs []string `json:"expectedIPs"`
			Domains     []struct {
				Host string `json:"host"`
				Kind string `json:"kind"`
				DNS  struct {
					Status   string   `json:"status"`
					Resolved []string `json:"resolved"`
					Message  string   `json:"message"`
				} `json:"dns"`
				TLS struct {
					Status   string `json:"status"`
					NotAfter string `json:"notAfter"`
					Reason   string `json:"reason"`
					Message  string `json:"message"`
					Cause    string `json:"cause"`
				} `json:"tls"`
			} `json:"domains"`
		}
		env := fallback(strings.TrimSpace(args.Env), "production")
		path := apiPath("api", "projects", args.Project, "services", args.Service, "envs", env, "domains", "status")
		if args.Fresh {
			path += "?fresh=1"
		}
		if err := client.GetJSON(ctx, path, &out); err != nil {
			return nil, struct{}{}, fmt.Errorf("domain status: %w", err)
		}
		var lines []string
		for _, d := range out.Domains {
			ln := fmt.Sprintf("  %s (%s)  dns=%s", d.Host, d.Kind, d.DNS.Status)
			if len(d.DNS.Resolved) > 0 {
				ln += " [" + strings.Join(d.DNS.Resolved, ", ") + "]"
			}
			ln += "  tls=" + d.TLS.Status
			if d.TLS.NotAfter != "" {
				ln += " until " + d.TLS.NotAfter
			}
			for _, s := range []string{d.DNS.Message, d.TLS.Cause, d.TLS.Reason, d.TLS.Message} {
				if s != "" {
					ln += "; " + clip(s, 300)
				}
			}
			lines = append(lines, ln)
		}
		head := fmt.Sprintf("%d host(s) on %s/%s [%s]; DNS should point at %s\n", len(lines), args.Project, args.Service, env, strings.Join(out.ExpectedIPs, ", "))
		return textResult(head + listText(lines, "use the CLI for the rest: kuso domains status")), struct{}{}, nil
	})

	addTool(server, toolOpts{title: "Add or remove domain", effect: overwrite, idempotent: true}, &mcp.Tool{
		Name:        "manage_domain",
		Description: "Add or remove a custom hostname, or one path of it, or a redirect, on a service or one of its environments. No pod restarts. After adding, check domain_status: DNS must point at the cluster before a certificate is issued. remove cuts traffic to that host and also needs confirmName. REQUIRES confirm=true.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, args manageDomainArgs) (*mcp.CallToolResult, struct{}, error) {
		if err := refuseMutation(client, "manage_domain", args.Confirm, "changing domains changes which traffic reaches the service"); err != nil {
			return nil, struct{}{}, err
		}
		if args.Project == "" || args.Service == "" || args.Host == "" {
			return nil, struct{}{}, errors.New("project, service and host are required")
		}
		seg := []string{"api", "projects", args.Project, "services", args.Service}
		if env := strings.TrimSpace(args.Env); env != "" {
			seg = append(seg, "envs", env)
		}
		seg = append(seg, "domains")
		switch args.Action {
		case "add":
			body := map[string]any{"host": args.Host}
			for k, v := range map[string]any{"tlsSecret": args.TLSSecret, "path": args.Path, "stripPath": args.StripPath, "redirectTo": args.RedirectTo, "replace": args.Replace} {
				if v != "" && v != false {
					body[k] = v
				}
			}
			if args.Env == "" {
				body["tls"] = !args.NoTLS
			} else if args.NoTLS {
				return nil, struct{}{}, errors.New("noTLS is not available per environment")
			}
			if err := client.PostJSON(ctx, apiPath(seg...), body, nil); err != nil {
				return nil, struct{}{}, fmt.Errorf("add domain: %w", err)
			}
			return textResult("added " + args.Host + "; check domain_status for DNS and the certificate"), struct{}{}, nil
		case "remove":
			if args.ConfirmName != args.Host {
				return nil, struct{}{}, fmt.Errorf("remove cuts traffic to %s: pass confirmName equal to the hostname (got %q)", args.Host, args.ConfirmName)
			}
			if env := strings.TrimSpace(args.Env); env != "" {
				if err := requireEnvDomain(ctx, client, args.Project, args.Service, env, args.Host); err != nil {
					return nil, struct{}{}, err
				}
			}
			if err := client.DeleteJSON(ctx, apiPath(append(seg, args.Host)...)); err != nil {
				return nil, struct{}{}, fmt.Errorf("remove domain: %w", err)
			}
			return textResult("removed " + args.Host), struct{}{}, nil
		}
		return nil, struct{}{}, fmt.Errorf("unknown action %q (want add | remove)", args.Action)
	})
}

// ---------- environments ----------

type manageEnvironmentArgs struct {
	Project     string         `json:"project"`
	Service     string         `json:"service,omitempty" jsonschema:"empty for create = every service"`
	Action      string         `json:"action" enum:"create,delete,set_branch,protect,unprotect,maintenance_on,maintenance_off,override"`
	Name        string         `json:"name" jsonschema:"e.g. staging; production only for protect and maintenance"`
	Branch      string         `json:"branch,omitempty" jsonschema:"create (with service), set_branch: the git branch it deploys"`
	Host        string         `json:"host,omitempty" jsonschema:"create: hostname (default <service>-<name>.<base domain>)"`
	SeedFrom    string         `json:"seedFrom,omitempty" jsonschema:"create: copy this environment's databases, e.g. production"`
	ShareAddons bool           `json:"shareAddons,omitempty" jsonschema:"create: use production's addons (no isolation)"`
	Username    string         `json:"username,omitempty" jsonschema:"protect: default kuso"`
	Password    string         `json:"password,omitempty" jsonschema:"protect: empty = generated and returned once"`
	Message     string         `json:"message,omitempty" jsonschema:"maintenance_on: text shown to visitors"`
	RetryAfter  int            `json:"retryAfterSeconds,omitempty" jsonschema:"maintenance_on"`
	Keep        []string       `json:"keep,omitempty" jsonschema:"override: settings it keeps when production changes (scale, sleep, port, ...)"`
	Set         map[string]any `json:"set,omitempty" jsonschema:"override: own values, e.g. {\"replicaCount\":1}"`
	Reset       []string       `json:"reset,omitempty" jsonschema:"override: follow production again"`
	WholeProj   bool           `json:"wholeProject,omitempty" jsonschema:"delete without service: it goes from every service"`
	ConfirmName string         `json:"confirmName,omitempty" jsonschema:"delete: the environment name again"`
	Confirm     bool           `json:"confirm,omitempty" jsonschema:"must be true"`
}

func registerEnvironments(server *mcp.Server, client *kusoclient.Client) {
	addTool(server, toolOpts{title: "Create or delete environment", effect: overwrite}, &mcp.Tool{
		Name:        "manage_environment",
		Description: "Create a long-lived environment (staging, qa) of every service, or of one on a git branch, by default with its own empty databases, or delete one. It starts with production's secret values; the result lists them. Pushes to its branch deploy it; first call build with env (an image service: deploy_image). delete takes its own addons and their data too, and needs confirmName; without service also wholeProject. protect puts a password in front of it; maintenance_on answers visitors with a 503 page; the pods keep running. override gives a non-production environment settings of its own (keep/set) or lets them follow production again (reset). REQUIRES confirm=true.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, args manageEnvironmentArgs) (*mcp.CallToolResult, struct{}, error) {
		if err := refuseMutation(client, "manage_environment", args.Confirm, "it creates or deletes workloads and databases"); err != nil {
			return nil, struct{}{}, err
		}
		if args.Project == "" || args.Name == "" {
			return nil, struct{}{}, errors.New("project and name are required")
		}
		if args.Service == "" && args.Action != "create" && args.Action != "delete" {
			return nil, struct{}{}, fmt.Errorf("%s needs service", args.Action)
		}
		switch args.Action {
		case "create":
			if args.Service == "" {
				text, err := createProjectEnv(ctx, client, args)
				if err != nil {
					return nil, struct{}{}, fmt.Errorf("create environment: %w", err)
				}
				return textResult(text), struct{}{}, nil
			}
			if args.Branch == "" {
				return nil, struct{}{}, errors.New("branch is required")
			}
			body := map[string]any{"name": args.Name, "branch": args.Branch, "shareAddons": args.ShareAddons}
			if args.Host != "" {
				body["host"] = args.Host
			}
			if args.SeedFrom != "" {
				body["seedFrom"] = args.SeedFrom
			}
			var out struct {
				Spec struct {
					Host    string `json:"host"`
					Runtime string `json:"runtime"`
				} `json:"spec"`
				Warnings []string `json:"warnings"`
			}
			if err := client.PostJSON(ctx, apiPath("api", "projects", args.Project, "services", args.Service, "envs"), body, &out); err != nil {
				return nil, struct{}{}, fmt.Errorf("create environment: %w", err)
			}
			next := "deploy it with build env=" + args.Name
			if out.Spec.Runtime == "image" {
				next = "it runs production's image; call wait, or deploy_image for another tag"
			}
			text := fmt.Sprintf("environment %s of %s/%s created (branch %s, host %s); %s", args.Name, args.Project, args.Service, args.Branch, out.Spec.Host, next)
			for _, w := range out.Warnings {
				text += "\nwarning: starts with production's value: " + clip(w, 300)
			}
			if args.SeedFrom != "" && !args.ShareAddons {
				text += "\nthe database copy from " + args.SeedFrom + " runs in the background: until it lands the environment's database is empty, and a failed copy shows in needs"
			}
			return textResult(text), struct{}{}, nil
		case "delete":
			if args.ConfirmName != args.Name {
				return nil, struct{}{}, fmt.Errorf("delete removes environment %q and its own data: pass confirmName equal to its name (got %q)", args.Name, args.ConfirmName)
			}
			if args.Name == "production" {
				return nil, struct{}{}, errors.New("the production environment can't be deleted")
			}
			if args.Service != "" && args.WholeProj {
				return nil, struct{}{}, errors.New("pass service or wholeProject, not both")
			}
			if args.Service == "" {
				text, err := deleteProjectEnv(ctx, client, args)
				if err != nil {
					return nil, struct{}{}, fmt.Errorf("delete environment: %w", err)
				}
				return textResult(text), struct{}{}, nil
			}
			cr := args.Project + "-" + shortServiceName(args.Service, args.Project) + "-" + args.Name
			msg, _, err := client.DeleteKept(ctx, apiPath("api", "projects", args.Project, "envs", cr))
			if err != nil {
				var api *kusoclient.APIError
				if errors.As(err, &api) && api.Status == http.StatusNotFound {
					if copies, cerr := envCopies(ctx, client, args.Project, args.Service); cerr == nil && copies[args.Name] != "" {
						err = fmt.Errorf("%w\n%s is an environment of the whole project, in which %s runs as the service %s. Nothing was deleted: if the user wants only that copy gone, delete the service %s with manage_service", err, args.Name, args.Service, copies[args.Name], copies[args.Name])
					}
				}
				return nil, struct{}{}, fmt.Errorf("delete environment: %w", err)
			}
			return textResult(fallback(msg, "environment "+cr+" deleted")), struct{}{}, nil
		case "set_branch":
			if args.Branch == "" {
				return nil, struct{}{}, errors.New("branch is required")
			}
			path := apiPath("api", "projects", args.Project, "env-groups", args.Name, "services", args.Service, "branch")
			if err := client.PatchJSON(ctx, path, map[string]string{"branch": args.Branch}, nil); err != nil {
				return nil, struct{}{}, fmt.Errorf("set branch: %w", err)
			}
			return textResult(fmt.Sprintf("%s/%s in %s now deploys %s; deploy it with build env=%s", args.Project, args.Service, args.Name, args.Branch, args.Name)), struct{}{}, nil
		case "override":
			text, err := overrideEnv(ctx, client, args)
			if err != nil {
				return nil, struct{}{}, fmt.Errorf("override: %w", err)
			}
			return textResult(text), struct{}{}, nil
		case "protect", "unprotect", "maintenance_on", "maintenance_off":
			text, err := setEnvAccess(ctx, client, args)
			if err != nil {
				return nil, struct{}{}, fmt.Errorf("%s: %w", args.Action, err)
			}
			return textResult(text), struct{}{}, nil
		}
		return nil, struct{}{}, fmt.Errorf("unknown action %q (want create | delete | set_branch | protect | unprotect | maintenance_on | maintenance_off | override)", args.Action)
	})
}

func setEnvAccess(ctx context.Context, client *kusoclient.Client, args manageEnvironmentArgs) (string, error) {
	base := []string{"api", "projects", args.Project, "services", args.Service, "envs", args.Name}
	where := args.Project + "/" + args.Service + " (" + args.Name + ")"
	switch args.Action {
	case "protect":
		var out struct {
			Username  string `json:"username"`
			Password  string `json:"password"`
			Generated bool   `json:"generated"`
		}
		if err := client.PutJSON(ctx, apiPath(append(base, "password")...), map[string]string{"username": args.Username, "password": args.Password}, &out); err != nil {
			return "", err
		}
		text := where + " is password protected, username " + out.Username
		if out.Generated {
			text += ", password " + out.Password + " (shown once)"
		}
		return text, nil
	case "unprotect":
		return where + " is open again", client.DeleteJSON(ctx, apiPath(append(base, "password")...))
	}
	on := args.Action == "maintenance_on"
	body := map[string]any{"enabled": on}
	if on && args.Message != "" {
		body["message"] = args.Message
	}
	if on && args.RetryAfter > 0 {
		body["retryAfterSeconds"] = args.RetryAfter
	}
	text := where + ": maintenance off"
	if on {
		text = where + ": maintenance on, visitors get a 503"
	}
	return text, client.PutJSON(ctx, apiPath(append(base, "maintenance")...), body, nil)
}

func overrideEnv(ctx context.Context, client *kusoclient.Client, args manageEnvironmentArgs) (string, error) {
	if len(args.Keep) == 0 && len(args.Set) == 0 && len(args.Reset) == 0 {
		return "", errors.New("pass keep, set or reset")
	}
	body := map[string]any{}
	if len(args.Keep) > 0 {
		body["pin"] = args.Keep
	}
	if len(args.Set) > 0 {
		body["set"] = args.Set
	}
	if len(args.Reset) > 0 {
		body["reset"] = args.Reset
	}
	var out struct {
		Fields []struct {
			Field  string `json:"field"`
			Origin string `json:"origin"`
		} `json:"fields"`
	}
	path := apiPath("api", "projects", args.Project, "services", args.Service, "envs", args.Name, "overrides")
	if err := client.PatchJSON(ctx, path, body, &out); err != nil {
		return "", err
	}
	var own []string
	for _, f := range out.Fields {
		if f.Origin != "production" {
			own = append(own, f.Field)
		}
	}
	if len(own) == 0 {
		return args.Project + "/" + args.Service + " (" + args.Name + ") follows production in everything", nil
	}
	return args.Project + "/" + args.Service + " (" + args.Name + ") keeps its own " + strings.Join(own, ", "), nil
}

// ---------- backups ----------

type listBackupsArgs struct {
	Project string `json:"project"`
	Addon   string `json:"addon" jsonschema:"addon name"`
	Job     string `json:"job,omitempty" jsonschema:"show one backup or restore job: its phase and, if it failed, why (needs the editor role)"`
	Limit   int    `json:"limit,omitempty" jsonschema:"max stored backups to return (default 20, max 100)"`
	Offset  int    `json:"offset,omitempty" jsonschema:"skip this many newer backups"`
}

type manageBackupArgs struct {
	Project      string `json:"project"`
	Addon        string `json:"addon" jsonschema:"addon name"`
	Action       string `json:"action" jsonschema:"what to do" enum:"run,restore,pitr_enable,pitr_disable,pitr_restore"`
	Key          string `json:"key,omitempty" jsonschema:"restore: the backup key, from list_backups"`
	Into         string `json:"into,omitempty" jsonschema:"restore: an existing addon of the same kind to overwrite instead of this one; pitr_restore: name of the NEW addon"`
	To           string `json:"to,omitempty" jsonschema:"pitr_restore: RFC 3339 time, e.g. 2026-11-30T14:32:07Z"`
	Replace      bool   `json:"replace,omitempty" jsonschema:"restore, postgres: empty the database first, in the same transaction"`
	SkipSnapshot bool   `json:"skipSnapshot,omitempty" jsonschema:"restore: don't back up the destination before overwriting it"`
	ConfirmName  string `json:"confirmName,omitempty" jsonschema:"required for restore: the name of the addon that gets overwritten (addon, or into), as the user named it"`
	Confirm      bool   `json:"confirm,omitempty" jsonschema:"must be true"`
}

func registerBackups(server *mcp.Server, client *kusoclient.Client) {
	addTool(server, toolOpts{title: "Addon backups", effect: reads}, &mcp.Tool{
		Name:        "list_backups",
		Description: "An addon's stored backups, newest first, its recent backup, restore and drill jobs with their phase, and for Postgres whether point-in-time recovery is on and which times it can restore. Read-only.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, args listBackupsArgs) (*mcp.CallToolResult, struct{}, error) {
		if args.Project == "" || args.Addon == "" {
			return nil, struct{}{}, errors.New("project and addon are required")
		}
		base := []string{"api", "projects", args.Project, "addons", args.Addon, "backups"}
		if args.Job != "" {
			var run jobRun
			if err := client.GetJSON(ctx, apiPath(append(base, "jobs", args.Job)...), &run); err != nil {
				return nil, struct{}{}, fmt.Errorf("backup job: %w", err)
			}
			msg := run.Message
			run.Message = ""
			text := strings.TrimSpace(run.line())
			if msg != "" {
				text += "\nreason (from the job's log):\n" + wrapUntrusted(clip(msg, 4000))
			}
			return textResult(text), struct{}{}, nil
		}
		var jobs struct {
			Jobs []jobRun `json:"jobs"`
		}
		var lines []string
		if err := client.GetJSON(ctx, apiPath(append(base, "jobs")...), &jobs); err != nil {
			lines = append(lines, "  jobs: "+err.Error())
		}
		for i, r := range jobs.Jobs {
			if i == 10 {
				lines = append(lines, fmt.Sprintf("  …and %d older", len(jobs.Jobs)-i))
				break
			}
			lines = append(lines, r.line())
		}
		text := fmt.Sprintf("%d recent job(s):\n%s\n", len(jobs.Jobs), strings.Join(lines, "\n")) + pitrText(ctx, client, args.Project, args.Addon)

		var objs []struct {
			Key         string `json:"key"`
			Size        int64  `json:"size"`
			When        string `json:"when"`
			Kind        string `json:"kind"`
			RestoredKey string `json:"restoredKey"`
			RestoredBy  string `json:"restoredBy"`
		}
		if err := client.GetJSON(ctx, apiPath(base...), &objs); err != nil {
			return textResult(text + "stored backups: " + err.Error()), struct{}{}, nil
		}
		sort.SliceStable(objs, func(i, j int) bool { return objs[i].When > objs[j].When })
		limit := min(fallbackInt(args.Limit, 20), 100)
		from := min(max(args.Offset, 0), len(objs))
		page := objs[from:min(from+limit, len(objs))]
		lines = lines[:0]
		for _, o := range page {
			line := fmt.Sprintf("  %s  %d bytes  %s", o.Key, o.Size, o.When)
			if o.Kind == "pre-restore" {
				line += "  (taken before restoring " + fallback(o.RestoredKey, "a backup")
				if o.RestoredBy != "" {
					line += " by " + o.RestoredBy
				}
				line += ")"
			}
			lines = append(lines, line)
		}
		text += fmt.Sprintf("%d stored backup(s), newest first:\n%s", len(objs), listText(lines, "pass a smaller limit"))
		if next := from + len(page); next < len(objs) {
			text += fmt.Sprintf("[truncated: %d-%d of %d; pass offset=%d for the next page]", from+1, next, len(objs), next)
		}
		return textResult(text), struct{}{}, nil
	})

	registerManageBackup(server, client)
}

// pitrText is point-in-time recovery's state, "" for an addon (or server)
// that doesn't have it.
func pitrText(ctx context.Context, client *kusoclient.Client, project, addon string) string {
	var st struct {
		Enabled   bool   `json:"enabled"`
		Supported bool   `json:"supported"`
		State     string `json:"state"`
		Detail    string `json:"detail"`
		Windows   []struct {
			From string `json:"start"`
			To   string `json:"end"`
		} `json:"windows"`
		Restore *struct {
			Phase       string `json:"phase"`
			SourceAddon string `json:"sourceAddon"`
			TargetTime  string `json:"targetTime"`
			RecoveredTo string `json:"recoveredTo"`
			Message     string `json:"message"`
		} `json:"restore"`
	}
	if client.GetJSON(ctx, apiPath("api", "projects", project, "addons", addon, "pitr"), &st) != nil {
		return ""
	}
	text := ""
	if r := st.Restore; r != nil {
		text += fmt.Sprintf("restored from %s to %s: %s %s %s\n", r.SourceAddon, r.TargetTime, r.Phase, r.RecoveredTo, clip(r.Message, 500))
	}
	if st.Supported {
		text += fmt.Sprintf("point-in-time recovery: enabled=%v %s %s\n", st.Enabled, st.State, clip(st.Detail, 300))
		for _, w := range st.Windows {
			text += fmt.Sprintf("  restorable: %s to %s\n", w.From, w.To)
		}
	}
	return text
}

func managePITR(ctx context.Context, client *kusoclient.Client, args manageBackupArgs) (string, error) {
	base := []string{"api", "projects", args.Project, "addons", args.Addon, "pitr"}
	if args.Action != "pitr_restore" {
		on := args.Action == "pitr_enable"
		if err := client.PutJSON(ctx, apiPath(base...), map[string]bool{"enabled": on}, nil); err != nil {
			return "", err
		}
		if on {
			return "point-in-time recovery is on; list_backups shows the restorable times once the first base backup is done", nil
		}
		return "point-in-time recovery is off; times archived so far stay restorable", nil
	}
	if args.To == "" || args.Into == "" {
		return "", errors.New("to and into (a new addon name) are required")
	}
	if err := client.PostJSON(ctx, apiPath(append(base, "restore")...), map[string]string{"targetTime": args.To, "into": args.Into}, nil); err != nil {
		return "", err
	}
	return fmt.Sprintf("restoring %s as of %s into the new addon %s; wait addon=%s blocks until it is up. Nothing uses it until subscribe_addon", args.Addon, args.To, args.Into, args.Into), nil
}

func registerManageBackup(server *mcp.Server, client *kusoclient.Client) {
	addTool(server, toolOpts{title: "Run or restore backup", effect: overwrite}, &mcp.Tool{
		Name:        "manage_backup",
		Description: "run: take the addon's scheduled backup now. restore: overwrite a database with a stored backup (key from list_backups); kuso backs the destination up first, and this also needs confirmName, the addon that gets overwritten. pitr_enable / pitr_disable archive a Postgres continuously; pitr_restore creates a NEW addon with the data of a past second and touches nothing else. Jobs return at once: then wait addon= job=. Only restore when the user asked for it. REQUIRES confirm=true.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, args manageBackupArgs) (*mcp.CallToolResult, struct{}, error) {
		if err := refuseMutation(client, "manage_backup", args.Confirm, "it writes a backup or overwrites a database"); err != nil {
			return nil, struct{}{}, err
		}
		if args.Project == "" || args.Addon == "" {
			return nil, struct{}{}, errors.New("project and addon are required")
		}
		if strings.HasPrefix(args.Action, "pitr_") {
			text, err := managePITR(ctx, client, args)
			if err != nil {
				return nil, struct{}{}, fmt.Errorf("%s: %w", args.Action, err)
			}
			return textResult(text), struct{}{}, nil
		}
		base := []string{"api", "projects", args.Project, "addons", args.Addon, "backups"}
		var out struct {
			Job         string `json:"job"`
			SnapshotJob string `json:"snapshotJob"`
			Warning     string `json:"warning"`
		}
		dest := args.Addon
		switch args.Action {
		case "run":
			if err := client.PostJSON(ctx, apiPath(append(base, "run")...), nil, &out); err != nil {
				return nil, struct{}{}, fmt.Errorf("run backup: %w", err)
			}
		case "restore":
			if args.Key == "" {
				return nil, struct{}{}, errors.New("key is required (see list_backups)")
			}
			dest = fallback(args.Into, args.Addon)
			if args.ConfirmName != dest {
				return nil, struct{}{}, fmt.Errorf("restore overwrites addon %q: pass confirmName equal to its name (got %q)", dest, args.ConfirmName)
			}
			body := map[string]any{"key": args.Key, "confirm": args.ConfirmName, "replace": args.Replace, "skipSnapshot": args.SkipSnapshot}
			if args.Into != "" {
				body["into"] = args.Into
			}
			if err := client.PostJSON(ctx, apiPath(append(base, "restore")...), body, &out); err != nil {
				return nil, struct{}{}, fmt.Errorf("restore: %w", err)
			}
		default:
			return nil, struct{}{}, fmt.Errorf("unknown action %q (want run | restore | pitr_enable | pitr_disable | pitr_restore)", args.Action)
		}
		text := fmt.Sprintf("%s job %s started; wait project=%s addon=%s job=%s blocks until it ends", args.Action, out.Job, args.Project, dest, out.Job)
		if out.SnapshotJob != "" {
			text += "\nit waits for the pre-restore snapshot job " + out.SnapshotJob
		}
		if out.Warning != "" {
			text += "\nwarning: " + out.Warning
		}
		return textResult(text), struct{}{}, nil
	})
}

// ---------- service lifecycle ----------

type manageServiceArgs struct {
	Project     string         `json:"project"`
	Service     string         `json:"service" jsonschema:"service short name"`
	Action      string         `json:"action" enum:"restart,stop,start,wake,scale,set,check,delete"`
	Env         string         `json:"env,omitempty" jsonschema:"restart/wake: environment; empty = production"`
	Min         *int           `json:"min,omitempty" jsonschema:"scale: minimum replicas, at least 1"`
	Max         *int           `json:"max,omitempty" jsonschema:"scale: maximum replicas; equal to min = no autoscaling"`
	Set         map[string]any `json:"set,omitempty" jsonschema:"set: e.g. {\"port\":3000,\"resources\":{\"limits\":{\"memory\":\"1Gi\"}}}"`
	Guard       *bool          `json:"guard,omitempty" jsonschema:"check: revert if regressed"`
	Checks      *[]string      `json:"checks,omitempty" jsonschema:"check: PATH[=STATUS][#TEXT] GETs"`
	WithEnvs    bool           `json:"withEnvironments,omitempty" jsonschema:"delete: also its copies in other environments"`
	ConfirmName string         `json:"confirmName,omitempty" jsonschema:"delete: the service name again"`
	Confirm     bool           `json:"confirm,omitempty" jsonschema:"must be true"`
}

func registerManageService(server *mcp.Server, client *kusoclient.Client) {
	addTool(server, toolOpts{title: "Restart, stop, scale or delete service", effect: overwrite, idempotent: true}, &mcp.Tool{
		Name:        "manage_service",
		Description: "restart rolls an environment's pods on their current image. stop pins the service to zero and shows visitors a stopped page until start; wake brings a sleeping env up. scale sets minimum and maximum replicas. set changes the settings named, spelled as in describe_project (command, healthcheck, resources, sleep, release, autoDeployPaused, ...), and keeps the rest; resources, healthcheck and any list are replaced whole. check sets the deploy check. delete (user's explicit wish, confirmName) moves the service to the trash; it refuses while environments like staging run copies of it: ask the user, then withEnvironments. To undo a bad deploy use rollback, not restart. REQUIRES confirm=true.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, args manageServiceArgs) (*mcp.CallToolResult, struct{}, error) {
		if err := refuseMutation(client, "manage_service", args.Confirm, "it changes what is running"); err != nil {
			return nil, struct{}{}, err
		}
		if args.Project == "" || args.Service == "" {
			return nil, struct{}{}, errors.New("project and service are required")
		}
		base := []string{"api", "projects", args.Project, "services", args.Service}
		if args.Env != "" && args.Action != "restart" && args.Action != "wake" {
			return nil, struct{}{}, fmt.Errorf("env applies to restart and wake only; %s acts on the whole service", args.Action)
		}
		var err error
		warning := ""
		switch args.Action {
		case "restart":
			err = client.PostJSON(ctx, apiPath(append(base, "restart")...), map[string]string{"env": args.Env}, nil)
		case "wake":
			path := apiPath(append(base, "wake")...)
			if args.Env != "" {
				path += "?env=" + url.QueryEscape(args.Env)
			}
			err = client.PostJSON(ctx, path, nil, nil)
		case "stop", "start":
			err = client.PostJSON(ctx, apiPath(append(base, args.Action)...), nil, nil)
		case "scale":
			// An explicit 0 is refused, not dropped: a scale that silently
			// kept the old minimum answered "accepted".
			if args.Min == nil && args.Max == nil || args.Min != nil && *args.Min < 1 || args.Max != nil && *args.Max < 1 {
				return nil, struct{}{}, errors.New("scale needs min and/or max, each at least 1 (use stop for none, or let it sleep)")
			}
			scale := map[string]int{}
			if args.Min != nil {
				scale["min"] = *args.Min
			}
			if args.Max != nil {
				scale["max"] = *args.Max
			}
			err = client.PatchJSON(ctx, apiPath(base...), map[string]any{"scale": scale}, nil)
		case "set":
			if err := checkSettings(args.Set); err != nil {
				return nil, struct{}{}, err
			}
			warning, err = client.PatchWithWarning(ctx, apiPath(base...), args.Set)
		case "check":
			verify := map[string]any{}
			if args.Guard != nil {
				verify["guard"] = *args.Guard
			}
			if args.Checks != nil {
				checks, perr := parseChecks(*args.Checks)
				if perr != nil {
					return nil, struct{}{}, perr
				}
				verify["checks"] = checks
			}
			if len(verify) == 0 {
				return nil, struct{}{}, errors.New("check needs guard and/or checks")
			}
			err = client.PatchJSON(ctx, apiPath(base...), map[string]any{"verify": verify}, nil)
		case "delete":
			text, derr := deleteService(ctx, client, args)
			if derr != nil {
				return nil, struct{}{}, fmt.Errorf("delete: %w", derr)
			}
			return textResult(text), struct{}{}, nil
		default:
			return nil, struct{}{}, fmt.Errorf("unknown action %q (want restart | stop | start | wake | scale | set | check | delete)", args.Action)
		}
		if err != nil {
			return nil, struct{}{}, fmt.Errorf("%s: %w", args.Action, err)
		}
		text := fmt.Sprintf("%s of %s/%s accepted; call wait to see it serving", args.Action, args.Project, args.Service)
		if warning != "" {
			text += "\nwarning: " + warning
		}
		return textResult(text), struct{}{}, nil
	})
}

func deleteService(ctx context.Context, client *kusoclient.Client, args manageServiceArgs) (string, error) {
	name := shortServiceName(args.Service, args.Project)
	if args.ConfirmName != name {
		return "", fmt.Errorf("this removes service %q: pass confirmName equal to its name (got %q)", name, args.ConfirmName)
	}
	path := apiPath("api", "projects", args.Project, "services", name)
	if args.WithEnvs {
		path += "?withEnvironments=true"
	} else if err := refuseWithCopies(ctx, client, args.Project, name); err != nil {
		return "", err
	}
	_, msg, err := deleteKept(ctx, client, path)
	var api *kusoclient.APIError
	if errors.As(err, &api) && api.Envelope().Code == "has_environments" {
		return "", fmt.Errorf("%w\n%s", err, askAboutCopies)
	}
	if err != nil {
		return "", err
	}
	return fallback(msg, fmt.Sprintf("service %s/%s deleted", args.Project, name)), nil
}

const askAboutCopies = "Nothing was deleted: show the user these environments, and only on their go delete again with withEnvironments=true"

// refuseWithCopies refuses a delete of service while other environments run
// copies of it: a server before v0.61 deletes them along without a word.
func refuseWithCopies(ctx context.Context, client *kusoclient.Client, project, service string) error {
	copies, err := envCopies(ctx, client, project, service)
	if err != nil {
		return fmt.Errorf("nothing was deleted: couldn't check for copies of %s in other environments: %w", service, err)
	}
	if len(copies) == 0 {
		return nil
	}
	return fmt.Errorf("deleting %s also deletes it from %s, with the databases of an environment left without services. %s",
		service, strings.Join(slices.Sorted(maps.Keys(copies)), ", "), askAboutCopies)
}

// settingTools are the settings with a tool of their own: PATCH replaces
// their whole list, so naming one entry here would drop the others.
var settingTools = map[string]string{
	"domains": "manage_domain", "volumes": "manage_volume", "files": "manage_file", "envVars": "set_env",
	"subscribedAddons": "subscribe_addon", "stopped": "the stop and start actions", "verify": "the check action",
}

// settingNames are the other settings the server's PATCH takes. It matches
// names whatever their case and drops the ones it doesn't know, so set
// accepts exactly these.
var settingNames = []string{
	"autoDeployPaused", "buildArgs", "buildpacks", "command", "dependencyUpdates", "displayName", "dockerfile", "healthcheck", "image",
	"internal", "placement", "platformApiEgress", "port", "previews", "privateEgress", "privateSubmodules", "publicEnv", "release", "repo", "requestLimits",
	"resources", "runtime", "scale", "securityContext", "sleep", "snapshotBeforeDeploy", "static", "stopGraceSeconds", "strictBuildSecrets", "tcpLiveness",
	"uptime", "waitForCI", "watchPaths",
}

func checkSettings(set map[string]any) error {
	if len(set) == 0 {
		return errors.New("set needs set, the settings to change")
	}
	for _, k := range slices.Sorted(maps.Keys(set)) {
		if tool := settingTools[k]; tool != "" {
			return fmt.Errorf("change %s with %s", k, tool)
		}
		if !slices.Contains(settingNames, k) {
			return fmt.Errorf("%q is not a setting; set takes %s", k, strings.Join(settingNames, ", "))
		}
	}
	return nil
}
