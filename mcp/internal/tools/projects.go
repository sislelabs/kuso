package tools

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/sislelabs/kuso/mcp/internal/kusoclient"
	"github.com/sislelabs/kuso/mcp/internal/types"
)

// ---------- list_projects ----------

type listProjectsArgs struct{}

type listProjectsItem struct {
	Name     string `json:"name"`
	Repo     string `json:"repo,omitempty"`
	Branch   string `json:"branch,omitempty"`
	Previews bool   `json:"previews"`
}

type listProjectsResult struct {
	Count    int                `json:"count"`
	Projects []listProjectsItem `json:"projects"`
}

func runListProjects(ctx context.Context, client *kusoclient.Client) (listProjectsResult, error) {
	var projects []types.Project
	if err := client.GetJSON(ctx, "/api/projects", &projects); err != nil {
		return listProjectsResult{}, fmt.Errorf("list projects: %w", err)
	}
	sort.Slice(projects, func(i, j int) bool {
		return projects[i].Metadata.Name < projects[j].Metadata.Name
	})
	out := listProjectsResult{Count: len(projects), Projects: make([]listProjectsItem, 0, len(projects))}
	for _, p := range projects {
		out.Projects = append(out.Projects, listProjectsItem{
			Name:     p.Metadata.Name,
			Repo:     p.Spec.DefaultRepo.URL,
			Branch:   p.Spec.DefaultRepo.DefaultBranch,
			Previews: p.Spec.Previews.Enabled,
		})
	}
	return out, nil
}

func registerListProjects(server *mcp.Server, client *kusoclient.Client) {
	addTool(server, toolOpts{title: "List projects", effect: reads}, &mcp.Tool{
		Name: "list_projects",
		Description: "List every kuso project the caller has access to. Returns name, repo, default branch, and previews-on/off per project. " +
			"For full configuration of a single project (services, envs, addons), prefer describe_project(name).",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, _ listProjectsArgs) (*mcp.CallToolResult, listProjectsResult, error) {
		out, err := runListProjects(ctx, client)
		if err != nil {
			return nil, listProjectsResult{}, err
		}
		lines := make([]string, 0, len(out.Projects))
		for _, p := range out.Projects {
			ln := "  " + p.Name
			if p.Repo != "" {
				ln += fmt.Sprintf("  (%s@%s)", p.Repo, p.Branch)
			}
			if p.Previews {
				ln += "  [previews on]"
			}
			lines = append(lines, ln)
		}
		return textResult(fmt.Sprintf("%d project(s).\n", out.Count) + listText(lines, "name the project you want instead")), out, nil
	})
}

// ---------- describe_project ----------

type describeProjectArgs struct {
	Project string `json:"project"`
	Service string `json:"service,omitempty" jsonschema:"only this service and its environments"`
}

type describeProjectResult struct {
	Project      types.Project       `json:"project"`
	Services     []types.Service     `json:"services"`
	Environments []types.Environment `json:"environments"`
	Addons       []types.Addon       `json:"addons"`
}

func runDescribeProject(ctx context.Context, client *kusoclient.Client, args describeProjectArgs) (describeProjectResult, error) {
	if args.Project == "" {
		return describeProjectResult{}, errors.New("project is required")
	}
	var detail types.ProjectDetail
	if err := client.GetJSON(ctx, apiPath("api", "projects", args.Project), &detail); err != nil {
		return describeProjectResult{}, fmt.Errorf("describe project: %w", err)
	}
	// GET /api/projects/:p rolls up project + services + envs only —
	// addons live on their own route.
	var addons []types.Addon
	if err := client.GetJSON(ctx, apiPath("api", "projects", args.Project, "addons"), &addons); err != nil {
		return describeProjectResult{}, fmt.Errorf("list addons: %w", err)
	}
	out := describeProjectResult{
		Project:      detail.Project,
		Services:     detail.Services,
		Environments: detail.Environments,
		Addons:       addons,
	}
	if args.Service != "" {
		fqn := args.Project + "-" + shortServiceName(args.Service, args.Project)
		out.Services, out.Environments = nil, nil
		for _, s := range detail.Services {
			if s.Metadata.Name == fqn {
				out.Services = append(out.Services, s)
			}
		}
		if len(out.Services) == 0 {
			return describeProjectResult{}, fmt.Errorf("service %q is not in project %q", args.Service, args.Project)
		}
		for _, e := range detail.Environments {
			if e.Spec.Service == fqn {
				out.Environments = append(out.Environments, e)
			}
		}
	}
	return out, nil
}

// text is the summary line plus the configuration as one compact JSON line
// per resource, so a large project is cut between resources.
func (r describeProjectResult) text() string {
	var b strings.Builder
	fmt.Fprintf(&b, "project: %s\n", r.Project.Metadata.Name)
	fmt.Fprintf(&b, "  repo: %s@%s\n", r.Project.Spec.DefaultRepo.URL, r.Project.Spec.DefaultRepo.DefaultBranch)
	fmt.Fprintf(&b, "  services: %d, envs: %d, addons: %d\n", len(r.Services), len(r.Environments), len(r.Addons))
	lines := []string{"project " + compactJSON(r.Project.Spec)}
	for _, s := range r.Services {
		lines = append(lines, "service "+shortServiceName(s.Metadata.Name, r.Project.Metadata.Name)+" "+compactJSON(s.Spec))
	}
	for _, e := range r.Environments {
		lines = append(lines, "environment "+envShortName(e.Metadata.Name, e.Spec.Service, e.Spec.Kind)+" of "+
			shortServiceName(e.Spec.Service, r.Project.Metadata.Name)+" "+compactJSON(e.Spec))
	}
	for _, a := range r.Addons {
		lines = append(lines, "addon "+shortServiceName(a.Metadata.Name, r.Project.Metadata.Name)+" "+compactJSON(a.Spec))
	}
	return b.String() + listText(lines, "pass service to see one service")
}

func registerDescribeProject(server *mcp.Server, client *kusoclient.Client) {
	addTool(server, toolOpts{title: "Project configuration", effect: reads}, &mcp.Tool{
		Name: "describe_project",
		Description: "Return a kuso project's declared configuration: project spec (repo, base domain, namespace, placement, previews), " +
			"services (runtime, port, domains, volumes, scale/sleep, placement, security context, release hook), " +
			"environments (production + preview, hosts + TLS hosts), and addons (kind, version, size, HA, storage, backup, TLS, placement, external/instance wiring). " +
			"Fields outside this projection are not included. For the runtime view (is it up?) use status.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, args describeProjectArgs) (*mcp.CallToolResult, describeProjectResult, error) {
		out, err := runDescribeProject(ctx, client, args)
		if err != nil {
			return nil, describeProjectResult{}, err
		}
		return textResult(out.text()), out, nil
	})
}

// ---------- bootstrap_project ----------

type bootstrapProjectArgs struct {
	Name      string `json:"name" jsonschema:"project name (lowercase, alphanumeric + hyphens)"`
	RepoURL   string `json:"repo_url,omitempty" jsonschema:"git repo URL; empty for a project of image services"`
	Branch    string `json:"branch,omitempty" jsonschema:"default branch (default: main)"`
	Domain    string `json:"domain,omitempty" jsonschema:"base domain (services get <name>.<this>; default: cluster default)"`
	Namespace string `json:"namespace,omitempty" jsonschema:"Kubernetes namespace (default: kuso-<name>)"`
	Previews  bool   `json:"previews,omitempty" jsonschema:"enable PR-based preview environments (default: false)"`
	Confirm   bool   `json:"confirm,omitempty" jsonschema:"must be true to actually create — prevents accidental project creation"`
	Launch    bool   `json:"launch,omitempty" jsonschema:"plan it from the repo's code"`
}

type bootstrapProjectResult struct {
	Project string `json:"project"`
	Status  string `json:"status"`
}

func runBootstrapProject(ctx context.Context, client *kusoclient.Client, args bootstrapProjectArgs) (bootstrapProjectResult, error) {
	if !args.Confirm {
		return bootstrapProjectResult{}, errors.New("confirm=true is required for bootstrap_project")
	}
	if client.ReadOnly() {
		return bootstrapProjectResult{}, client.ReadOnlyError("create")
	}
	if args.Name == "" {
		return bootstrapProjectResult{}, errors.New("name is required")
	}
	body := map[string]any{
		"name":     args.Name,
		"previews": map[string]any{"enabled": args.Previews},
	}
	if args.RepoURL != "" {
		body["defaultRepo"] = map[string]string{"url": args.RepoURL, "defaultBranch": fallback(args.Branch, "main")}
	}
	if args.Domain != "" {
		body["baseDomain"] = args.Domain
	}
	if args.Namespace != "" {
		body["namespace"] = args.Namespace
	}
	if err := client.PostJSON(ctx, "/api/projects", body, nil); err != nil {
		return bootstrapProjectResult{}, fmt.Errorf("create project: %w", err)
	}
	return bootstrapProjectResult{Project: args.Name, Status: "created"}, nil
}

func registerBootstrapProject(server *mcp.Server, client *kusoclient.Client) {
	addTool(server, toolOpts{title: "Create project", effect: adds, structured: true}, &mcp.Tool{
		Name: "bootstrap_project",
		Description: "Create a new kuso project. Production environment is auto-created when services are added later via add_service. " +
			"REQUIRES confirm=true. launch=true plans it from the code at repo_url (service, addons, variables) to show the user; confirm=true then applies it and builds.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, args bootstrapProjectArgs) (*mcp.CallToolResult, bootstrapProjectResult, error) {
		if args.Launch {
			res, err := runLaunch(ctx, client, args)
			return res, bootstrapProjectResult{}, err
		}
		out, err := runBootstrapProject(ctx, client, args)
		if err != nil {
			return nil, bootstrapProjectResult{}, err
		}
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: fmt.Sprintf("project %s %s", out.Project, out.Status)}},
		}, out, nil
	})
}

// ---------- update_project ----------

// updateProjectArgs is intentionally pointer-light so the JSON-schema
// stays simple for LLM consumers. Empty strings / zero values mean
// "leave it alone"; the explicit flips for the previews/installation
// have their own dedicated fields with sentinels.
type updateProjectArgs struct {
	Name                    string `json:"name"`
	Description             string `json:"description,omitempty" jsonschema:"new description (omit to leave alone)"`
	Domain                  string `json:"domain,omitempty" jsonschema:"new base domain (omit to leave alone)"`
	RepoURL                 string `json:"repo_url,omitempty" jsonschema:"new default repo URL (omit to leave alone)"`
	Branch                  string `json:"branch,omitempty" jsonschema:"new default branch (omit to leave alone)"`
	GithubInstallationID    int64  `json:"github_installation_id,omitempty" jsonschema:"set the bound GitHub App installation id (omit to leave alone)"`
	ClearGithubInstallation bool   `json:"clear_github_installation,omitempty" jsonschema:"detach the project from any GitHub App installation"`
	Previews                string `json:"previews,omitempty" jsonschema:"preview environments; omit to leave alone" enum:"on,off"`
	PreviewsTTLDays         int    `json:"previews_ttl_days,omitempty" jsonschema:"new preview env TTL in days (omit to leave alone)"`
	BranchEnvs              string `json:"branch_envs,omitempty" jsonschema:"pushes to matching branches (e.g. agent/*) get a preview, no PR; off"`
	BranchEnvsTTL           string `json:"branch_envs_ttl,omitempty" jsonschema:"after last push (default 72h)"`
	PreviewsReclaimDays     *int   `json:"previews_reclaim_days,omitempty" jsonschema:"remove idle previews after N days (7; 0 = keep)"`
	Confirm                 bool   `json:"confirm,omitempty" jsonschema:"must be true — guards against accidental edits"`
}

type updateProjectResult struct {
	Project string `json:"project"`
	Status  string `json:"status"`
}

func runUpdateProject(ctx context.Context, client *kusoclient.Client, args updateProjectArgs) (updateProjectResult, error) {
	if !args.Confirm {
		return updateProjectResult{}, errors.New("confirm=true is required")
	}
	if client.ReadOnly() {
		return updateProjectResult{}, client.ReadOnlyError("update")
	}
	if args.Name == "" {
		return updateProjectResult{}, errors.New("name is required")
	}
	body := map[string]any{}
	if args.Description != "" {
		body["description"] = args.Description
	}
	if args.Domain != "" {
		body["baseDomain"] = args.Domain
	}
	if args.RepoURL != "" || args.Branch != "" {
		repo := map[string]string{}
		if args.RepoURL != "" {
			repo["url"] = args.RepoURL
		}
		if args.Branch != "" {
			repo["defaultBranch"] = args.Branch
		}
		body["defaultRepo"] = repo
	}
	if args.ClearGithubInstallation {
		body["github"] = map[string]any{"installationId": 0}
	} else if args.GithubInstallationID != 0 {
		body["github"] = map[string]any{"installationId": args.GithubInstallationID}
	}
	if args.BranchEnvs == "" && args.BranchEnvsTTL != "" {
		return updateProjectResult{}, errors.New("branch_envs_ttl goes with branch_envs (the setting is replaced as a whole)")
	}
	if args.Previews != "" || args.PreviewsTTLDays > 0 || args.BranchEnvs != "" || args.PreviewsReclaimDays != nil {
		pv := map[string]any{}
		if args.BranchEnvs != "" {
			pattern := args.BranchEnvs
			if strings.EqualFold(pattern, "off") {
				pattern = ""
			}
			pv["branchEnvs"] = map[string]any{"pattern": pattern, "ttl": args.BranchEnvsTTL}
		}
		if args.PreviewsReclaimDays != nil {
			pv["reclaimAfterDays"] = *args.PreviewsReclaimDays
		}
		switch strings.ToLower(args.Previews) {
		case "on", "true", "yes":
			pv["enabled"] = true
		case "off", "false", "no":
			pv["enabled"] = false
		case "":
			// leave alone
		default:
			return updateProjectResult{}, fmt.Errorf("previews must be on|off (got %q)", args.Previews)
		}
		if args.PreviewsTTLDays > 0 {
			pv["ttlDays"] = args.PreviewsTTLDays
		}
		body["previews"] = pv
	}
	if err := client.PatchJSON(ctx, apiPath("api", "projects", args.Name), body, nil); err != nil {
		return updateProjectResult{}, fmt.Errorf("update project: %w", err)
	}
	return updateProjectResult{Project: args.Name, Status: "updated"}, nil
}

func registerUpdateProject(server *mcp.Server, client *kusoclient.Client) {
	addTool(server, toolOpts{title: "Edit project", effect: overwrite, idempotent: true, structured: true}, &mcp.Tool{
		Name: "update_project",
		Description: "Patch a kuso project's spec — flip previews on/off, branch envs, idle reclaim, change default branch, swap or detach a GitHub App installation. " +
			"Only fields explicitly provided are touched; anything omitted is left alone. REQUIRES confirm=true.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, args updateProjectArgs) (*mcp.CallToolResult, updateProjectResult, error) {
		out, err := runUpdateProject(ctx, client, args)
		if err != nil {
			return nil, updateProjectResult{}, err
		}
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: fmt.Sprintf("project %s %s", out.Project, out.Status)}},
		}, out, nil
	})
}

// ---------- add_service ----------

type addServiceArgs struct {
	Project string `json:"project"`
	Name    string `json:"name" jsonschema:"service name (e.g. web, api, worker)"`
	Path    string `json:"path,omitempty" jsonschema:"monorepo subpath (default '.')"`
	Runtime string `json:"runtime,omitempty" jsonschema:"default: dockerfile, or image when image is set" enum:"dockerfile,nixpacks,static,worker,image"`
	Port    int    `json:"port,omitempty" jsonschema:"container port (default: 8080)"`
	Image   string `json:"image,omitempty" jsonschema:"for runtime image, or worker serving no port: registry image:tag, e.g. ghcr.io/acme/app:v1"`
	// ImagePullSecret, FromService and Command cover the other runtimes'
	// required fields; without them add_service could only 400.
	ImagePullSecret string   `json:"imagePullSecret,omitempty" jsonschema:"for runtime image: stored registry login for a private image"`
	FromService     string   `json:"fromService,omitempty" jsonschema:"for runtime worker: the service whose image to run"`
	Command         []string `json:"command,omitempty" jsonschema:"for runtime worker: container argv, one word per element; use sh -c for shell syntax"`
	RepoURL         string   `json:"repo_url,omitempty" jsonschema:"git repo (default: the project's)"`
	Branch          string   `json:"branch,omitempty" jsonschema:"branch production deploys (default: the project's)"`
	// SkipFirstBuild maps to the server's skipFirstBuild.
	SkipFirstBuild bool `json:"skipFirstBuild,omitempty" jsonschema:"create the service without starting its first build (it is otherwise built and deployed right away)"`
	Confirm        bool `json:"confirm,omitempty" jsonschema:"must be true to actually add"`
}

type addServiceResult struct {
	Project    string           `json:"project"`
	Service    string           `json:"service"`
	Status     string           `json:"status"`
	FirstBuild *firstBuildState `json:"firstBuild,omitempty"`
}

// firstBuildState mirrors the server's firstBuild block on the
// create-service response.
type firstBuildState struct {
	Triggered bool   `json:"triggered"`
	Skipped   bool   `json:"skipped,omitempty"`
	Error     string `json:"error,omitempty"`
}

func runAddService(ctx context.Context, client *kusoclient.Client, args addServiceArgs) (addServiceResult, error) {
	if !args.Confirm {
		return addServiceResult{}, errors.New("confirm=true is required")
	}
	if client.ReadOnly() {
		return addServiceResult{}, client.ReadOnlyError("add")
	}
	if args.Project == "" || args.Name == "" {
		return addServiceResult{}, errors.New("project and name are required")
	}
	runtime := args.Runtime
	if runtime == "" {
		runtime = "dockerfile"
		if args.Image != "" {
			runtime = "image"
		}
	}
	body := map[string]any{
		"name":    args.Name,
		"runtime": runtime,
		"port":    fallbackInt(args.Port, 8080),
	}
	setImage := func() error {
		repo, tag := splitImageRef(args.Image)
		if repo == "" {
			return fmt.Errorf("runtime %s needs image, e.g. ghcr.io/acme/app:v1", runtime)
		}
		img := map[string]string{"repository": repo, "tag": tag}
		if args.ImagePullSecret != "" {
			img["pullSecret"] = args.ImagePullSecret
		}
		body["image"] = img
		return nil
	}
	switch runtime {
	case "image":
		if err := setImage(); err != nil {
			return addServiceResult{}, err
		}
	case "worker":
		if (args.FromService == "") == (args.Image == "") {
			return addServiceResult{}, errors.New("runtime worker needs fromService (the service whose image to run) or image (one from a registry), not both")
		}
		if args.Image != "" {
			if err := setImage(); err != nil {
				return addServiceResult{}, err
			}
		} else {
			body["fromService"] = args.FromService
		}
		body["command"] = args.Command
	default:
		if args.Image != "" {
			return addServiceResult{}, fmt.Errorf("image only applies to runtime image (got %q)", runtime)
		}
		body["repo"] = map[string]string{"path": fallback(args.Path, "."), "url": args.RepoURL, "defaultBranch": args.Branch}
	}
	if args.SkipFirstBuild {
		body["skipFirstBuild"] = true
	}
	var resp struct {
		FirstBuild *firstBuildState `json:"firstBuild"`
	}
	if err := client.PostJSON(ctx, apiPath("api", "projects", args.Project, "services"), body, &resp); err != nil {
		return addServiceResult{}, fmt.Errorf("add service: %w", err)
	}
	return addServiceResult{Project: args.Project, Service: args.Name, Status: "added", FirstBuild: resp.FirstBuild}, nil
}

// splitImageRef splits "repo:tag"; a registry port is not a tag, and a
// digest stays with the repository.
func splitImageRef(ref string) (repo, tag string) {
	i := strings.LastIndexByte(ref, ':')
	if i < 0 || i < strings.LastIndexByte(ref, '/') || strings.Contains(ref, "@") {
		return ref, ""
	}
	return ref[:i], ref[i+1:]
}

func (r addServiceResult) text() string {
	s := fmt.Sprintf("%s/%s %s", r.Project, r.Service, r.Status)
	switch fb := r.FirstBuild; {
	case fb == nil:
	case fb.Error != "":
		s += "; its first build did NOT start: " + fb.Error + " — fix that, then call build"
	case fb.Skipped:
		s += "; first build skipped (call build to deploy it)"
	case fb.Triggered:
		s += "; first build started (follow it with build_status)"
	}
	return s
}

func registerAddService(server *mcp.Server, client *kusoclient.Client) {
	addTool(server, toolOpts{title: "Add service", effect: adds, structured: true}, &mcp.Tool{
		Name: "add_service",
		Description: "Add a service to a project. Auto-creates a production environment with default-branch tracking, and starts the first build right away, so adding a service deploys it (pass skipFirstBuild=true to only create it). " +
			"REQUIRES confirm=true.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, args addServiceArgs) (*mcp.CallToolResult, addServiceResult, error) {
		out, err := runAddService(ctx, client, args)
		if err != nil {
			return nil, addServiceResult{}, err
		}
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: out.text()}},
		}, out, nil
	})
}

// ---------- manage_addon ----------

type manageAddonArgs struct {
	Project string `json:"project"`
	Action  string `json:"action" enum:"add,update,delete,reattach"`
	Name    string `json:"name" jsonschema:"addon name (used in connection-secret name)"`
	Kind    string `json:"kind,omitempty" jsonschema:"required for add" enum:"postgres,redis,valkey,mongodb,mysql,rabbitmq,s3,mailpit,nats,meilisearch,clickhouse,redpanda"`
	Version string `json:"version,omitempty"`
	Size    string `json:"size,omitempty" jsonschema:"tiny|small|medium|large (default tiny for light engines, else small)"`
	HA      bool   `json:"ha,omitempty"`
	// Variant can't change after the addon exists.
	Variant     string `json:"variant,omitempty" jsonschema:"postgres with an extension; fixed once added" enum:"pgvector,postgis"`
	StorageSize string `json:"storageSize,omitempty" jsonschema:"disk, e.g. 20Gi"`
	Confirm     bool   `json:"confirm,omitempty" jsonschema:"must be true"`
	// ConfirmName is forwarded as the server's ?confirm= data-loss
	// guard; it must come from the caller, never be copied from Name.
	ConfirmName string `json:"confirmName,omitempty" jsonschema:"delete, reattach: the addon name again, as the user named it"`
	PurgeData   bool   `json:"purgeData,omitempty" jsonschema:"delete: also destroy its data volume and credentials"`
}

type manageAddonResult struct {
	Project string `json:"project"`
	Addon   string `json:"addon"`
	Action  string `json:"action"`
	Status  string `json:"status"`
	Warning string `json:"warning,omitempty"`
}

// allowedAddonKindList is the set of IMPLEMENTED addon kinds — the ones
// the kusoaddon chart renders a real workload + conn Secret for. Ground
// truth is the chart's $supported gate in
// operator/helm-charts/kusoaddon/templates/unsupported.yaml (one
// per-kind template each); keep in sync. Reserved-but-not-implemented
// kinds (memcached, elasticsearch, kafka, cockroachdb, couchdb) render
// only a "pending" marker ConfigMap, so they're refused here rather
// than letting an agent "create" a datastore that never comes up.
// The kind argument's enum tells the agent; a test compares the two.
var allowedAddonKindList = []string{
	"postgres", "redis", "valkey", "mongodb", "mysql", "rabbitmq",
	"s3", "mailpit", "nats", "meilisearch", "clickhouse", "redpanda",
}

var allowedAddonKinds = func() map[string]bool {
	m := make(map[string]bool, len(allowedAddonKindList))
	for _, k := range allowedAddonKindList {
		m[k] = true
	}
	return m
}()

func runManageAddon(ctx context.Context, client *kusoclient.Client, args manageAddonArgs) (manageAddonResult, error) {
	if !args.Confirm {
		return manageAddonResult{}, errors.New("confirm=true is required")
	}
	if client.ReadOnly() {
		return manageAddonResult{}, client.ReadOnlyError("mutate")
	}
	if args.Project == "" || args.Name == "" {
		return manageAddonResult{}, errors.New("project and name are required")
	}
	switch args.Action {
	case "add":
		if !allowedAddonKinds[args.Kind] {
			return manageAddonResult{}, fmt.Errorf("kind %q is not supported (implemented kinds: %s)",
				args.Kind, strings.Join(allowedAddonKindList, ", "))
		}
		body := map[string]any{
			"name":    args.Name,
			"kind":    args.Kind,
			"version": args.Version,
			"size":    args.Size,
			"ha":      args.HA,
		}
		if args.Variant != "" {
			body["variant"] = args.Variant
		}
		if args.StorageSize != "" {
			body["storageSize"] = args.StorageSize
		}
		warning, err := client.PostWithWarning(ctx, apiPath("api", "projects", args.Project, "addons"), body)
		if err != nil {
			return manageAddonResult{}, fmt.Errorf("add addon: %w", err)
		}
		return manageAddonResult{Project: args.Project, Addon: args.Name, Action: "add", Status: "added", Warning: warning}, nil
	case "update":
		body := map[string]any{}
		for k, v := range map[string]string{"version": args.Version, "size": args.Size, "storageSize": args.StorageSize} {
			if v != "" {
				body[k] = v
			}
		}
		if args.HA {
			body["ha"] = true
		}
		if args.Kind != "" || args.Variant != "" {
			return manageAddonResult{}, errors.New("kind and variant can't change on a live addon")
		}
		if len(body) == 0 {
			return manageAddonResult{}, errors.New("update needs size, storageSize, ha or version")
		}
		if err := client.PatchJSON(ctx, apiPath("api", "projects", args.Project, "addons", args.Name), body, nil); err != nil {
			return manageAddonResult{}, fmt.Errorf("update addon: %w", err)
		}
		return manageAddonResult{Project: args.Project, Addon: args.Name, Action: "update", Status: "updated; wait addon=" + args.Name + " blocks until it is up"}, nil
	case "delete":
		// The server's typed-confirmation guard: DELETE requires
		// ?confirm=<addon-name> to acknowledge the data loss (the
		// PVC goes with the addon). Pass the caller's confirmName
		// through so a mismatch fails, rather than echoing args.Name.
		if args.ConfirmName != args.Name {
			return manageAddonResult{}, fmt.Errorf("delete removes addon %q (with purgeData, its data too): pass confirmName equal to the addon name to acknowledge (got %q)", args.Name, args.ConfirmName)
		}
		q := url.Values{"confirm": {args.ConfirmName}}
		status := "deleted (data volume and credentials kept)"
		if args.PurgeData {
			q.Set("purgeData", "true")
			status = "deleted with its data"
		}
		path := apiPath("api", "projects", args.Project, "addons", args.Name) + "?" + q.Encode()
		msg, warning, err := client.DeleteKept(ctx, path)
		if err != nil {
			return manageAddonResult{}, fmt.Errorf("delete addon: %w", err)
		}
		return manageAddonResult{Project: args.Project, Addon: args.Name, Action: "delete", Status: fallback(msg, status), Warning: warning}, nil
	case "reattach":
		if args.ConfirmName != args.Name {
			return manageAddonResult{}, fmt.Errorf("reattach exposes the kept data of %q again: pass confirmName equal to the addon name (got %q)", args.Name, args.ConfirmName)
		}
		body := map[string]string{"confirm": args.ConfirmName}
		if args.Kind != "" {
			body["kind"] = args.Kind
		}
		if args.Version != "" {
			body["version"] = args.Version
		}
		warning, err := client.PostWithWarning(ctx, apiPath("api", "projects", args.Project, "addons", args.Name, "reattach"), body)
		if err != nil {
			return manageAddonResult{}, fmt.Errorf("reattach addon: %w", err)
		}
		return manageAddonResult{Project: args.Project, Addon: args.Name, Action: "reattach", Status: "back with its data", Warning: warning}, nil
	default:
		return manageAddonResult{}, fmt.Errorf("unknown action %q (want add | update | delete | reattach)", args.Action)
	}
}

func registerManageAddon(server *mcp.Server, client *kusoclient.Client) {
	addTool(server, toolOpts{title: "Add, change or delete addon", effect: overwrite, structured: true}, &mcp.Tool{
		Name: "manage_addon",
		Description: "Add, change, delete or bring back an addon of a project. Adding creates the addon and its connection Secret (DATABASE_URL etc.). A service without a subscription list gets it, unless that would replace variables it already has (a second database): the result says so. Every other service needs subscribe_addon. " +
			"update changes size, storageSize (grows only), ha or version within a major; the addon restarts. " +
			"REQUIRES confirm=true. delete also needs confirmName: only delete an addon the user explicitly named. Its data volume and credentials are kept for reattach, which brings the addon back over them (project admin; also needs confirmName), unless purgeData=true, which DESTROYS the data.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, args manageAddonArgs) (*mcp.CallToolResult, manageAddonResult, error) {
		out, err := runManageAddon(ctx, client, args)
		if err != nil {
			return nil, manageAddonResult{}, err
		}
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: manageAddonText(out)}},
		}, out, nil
	})
}

func manageAddonText(r manageAddonResult) string {
	s := fmt.Sprintf("addon %s/%s %s", r.Project, r.Addon, r.Status)
	if r.Warning != "" {
		s += "\nwarning: " + r.Warning
	}
	return s
}

// ---------- subscribe_addon ----------

type subscribeAddonArgs struct {
	Project     string   `json:"project"`
	Service     string   `json:"service" jsonschema:"service short name"`
	Subscribe   []string `json:"subscribe,omitempty" jsonschema:"addon names to mount into the service (their connection Secret is injected)"`
	Unsubscribe []string `json:"unsubscribe,omitempty" jsonschema:"addon names to stop mounting"`
	Confirm     bool     `json:"confirm,omitempty" jsonschema:"must be true — changing subscriptions rolls the service's pods"`
}

type subscribeAddonResult struct {
	Project    string   `json:"project"`
	Service    string   `json:"service"`
	Subscribed []string `json:"subscribed"`
	Available  []string `json:"available"`
}

// subscribedAddonsResponse mirrors GET .../subscribed-addons.
type subscribedAddonsResponse struct {
	Subscribed []string `json:"subscribed"`
	Available  []string `json:"available"`
}

func runSubscribeAddon(ctx context.Context, client *kusoclient.Client, args subscribeAddonArgs) (subscribeAddonResult, error) {
	if args.Project == "" || args.Service == "" {
		return subscribeAddonResult{}, errors.New("project and service are required")
	}
	if len(args.Subscribe) == 0 && len(args.Unsubscribe) == 0 {
		return subscribeAddonResult{}, errors.New("nothing to do: pass subscribe and/or unsubscribe")
	}
	if !args.Confirm {
		return subscribeAddonResult{}, errors.New("confirm=true is required — changing addon subscriptions rolls the service's pods")
	}
	if client.ReadOnly() {
		return subscribeAddonResult{}, client.ReadOnlyError("mutate")
	}
	path := apiPath("api", "projects", args.Project, "services", args.Service, "subscribed-addons")
	var cur subscribedAddonsResponse
	if err := client.GetJSON(ctx, path, &cur); err != nil {
		return subscribeAddonResult{}, fmt.Errorf("read subscribed addons: %w", err)
	}
	available := make(map[string]bool, len(cur.Available))
	for _, a := range cur.Available {
		available[a] = true
	}
	for _, a := range args.Subscribe {
		if !available[a] {
			return subscribeAddonResult{}, fmt.Errorf("addon %q is not in project %q (available: %s)",
				a, args.Project, strings.Join(cur.Available, ", "))
		}
	}
	drop := make(map[string]bool, len(args.Unsubscribe))
	for _, a := range args.Unsubscribe {
		drop[a] = true
	}
	next := make([]string, 0, len(cur.Subscribed)+len(args.Subscribe))
	seen := map[string]bool{}
	for _, a := range append(append([]string{}, cur.Subscribed...), args.Subscribe...) {
		if drop[a] || seen[a] {
			continue
		}
		seen[a] = true
		next = append(next, a)
	}
	// expected makes the PUT conditional on the list read above, so a
	// concurrent change isn't overwritten (the server answers 409).
	expected := cur.Subscribed
	if expected == nil {
		expected = []string{}
	}
	if err := client.PutJSON(ctx, path, map[string][]string{"addons": next, "expected": expected}, nil); err != nil {
		return subscribeAddonResult{}, fmt.Errorf("set subscribed addons (on a 409, re-run to merge into the current list): %w", err)
	}
	return subscribeAddonResult{Project: args.Project, Service: args.Service, Subscribed: next, Available: cur.Available}, nil
}

func registerSubscribeAddon(server *mcp.Server, client *kusoclient.Client) {
	addTool(server, toolOpts{title: "Subscribe service to addons", effect: overwrite, idempotent: true, structured: true}, &mcp.Tool{
		Name: "subscribe_addon",
		Description: "Subscribe a service to project addons (mount their connection Secret: DATABASE_URL, REDIS_URL, …) or unsubscribe it. " +
			"Only subscribed addons are injected into a service's pods, so run this after manage_addon add for every service that needs the connection. " +
			"Read-modify-write: addons you don't name keep their current state. REQUIRES confirm=true (pods roll).",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, args subscribeAddonArgs) (*mcp.CallToolResult, subscribeAddonResult, error) {
		out, err := runSubscribeAddon(ctx, client, args)
		if err != nil {
			return nil, subscribeAddonResult{}, err
		}
		subs := strings.Join(out.Subscribed, ", ")
		if subs == "" {
			subs = "(none)"
		}
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: fmt.Sprintf("%s/%s now subscribed to: %s; pods roll to apply", out.Project, out.Service, subs)}},
		}, out, nil
	})
}

// ---------- helpers ----------

func fallback(v, def string) string {
	if v == "" {
		return def
	}
	return v
}

func fallbackInt(v, def int) int {
	if v == 0 {
		return def
	}
	return v
}
