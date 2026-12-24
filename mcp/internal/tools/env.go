// MCP `get_env`, `set_env` + `set_secret` tools.
//
//   get_env     read a service's env vars, including valueFrom refs
//   set_env     upsert / remove individual env vars (per key; the server picks storage)
//   set_secret  upsert ONE secret-typed key into the service's Secret
//
// set_env used to POST the whole list to /env, which replaced
// spec.envVars: keys the agent omitted were deleted, and since its
// {name,value} shape can't carry valueFrom, every secretKeyRef (addon
// refs) was dropped on every call. It now sends only the keys it names:
// service-level writes as one POST /changes batch (one rollout), per-env
// overrides through the per-key /envs/{env}/env-vars/{name} routes. All
// writes are refused in --read-only.

package tools

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/sislelabs/kuso/mcp/internal/kusoclient"
)

type envKV struct {
	Name  string `json:"name" jsonschema:"env var name"`
	Value string `json:"value" jsonschema:"env var value; may be a ${{ addon.KEY }} varref"`
}

type setEnvArgs struct {
	Project string   `json:"project"`
	Service string   `json:"service" jsonschema:"service short name"`
	EnvVars []envKV  `json:"envVars,omitempty" jsonschema:"vars to create or overwrite; others are left untouched"`
	Unset   []string `json:"unset,omitempty" jsonschema:"env var names to remove"`
	Env     string   `json:"env,omitempty" jsonschema:"write overrides on one environment (staging, preview-pr-N) instead of service-level vars, which reach EVERY env incl. production"`
	Force   bool     `json:"force,omitempty" jsonschema:"override a shared or addon key"`
	Confirm bool     `json:"confirm,omitempty" jsonschema:"must be true: writes to the live service and rolls its pods"`
}

// serviceChangesRequest / serviceChangesResult mirror the server's
// POST .../changes batch, which applies every env write in one rollout.
type serviceChangesRequest struct {
	EnvSet   []envKV  `json:"envSet,omitempty"`
	EnvUnset []string `json:"envUnset,omitempty"`
	Force    bool     `json:"force,omitempty"`
}

type serviceChangesResult struct {
	Results []struct {
		Kind  string `json:"kind"`
		Name  string `json:"name,omitempty"`
		OK    bool   `json:"ok"`
		Error string `json:"error,omitempty"`
		// NotFound: an unset named a variable that wasn't there.
		NotFound bool `json:"notFound,omitempty"`
	} `json:"results"`
	RolledOut  bool   `json:"rolledOut"`
	FlushError string `json:"flushError,omitempty"`
}

// setEnvVarRequest mirrors apiv1.SetEnvVarRequest in its unified form, the
// same write `kuso env set` sends: with Auto the server resolves ${{ }} refs
// into addon/shared wiring and stores anything that isn't build-relevant as
// a managed secret. Without it the value is stored verbatim as a CR literal.
type setEnvVarRequest struct {
	Value string `json:"value"`
	Auto  bool   `json:"auto"`
}

type getEnvArgs struct {
	Project string `json:"project"`
	Service string `json:"service" jsonschema:"service short name"`
	Env     string `json:"env,omitempty" jsonschema:"read one environment's overrides (staging, preview-pr-N) instead of the service-level list"`
}

// envVarOut mirrors projects.EnvVar. ValueFrom carries secretKeyRef
// pointers (addon / shared-secret refs) that a plain value can't express.
type envVarOut struct {
	Name      string         `json:"name"`
	Value     string         `json:"value,omitempty"`
	ValueFrom map[string]any `json:"valueFrom,omitempty"`
	Source    string         `json:"source,omitempty"`
	Addon     string         `json:"addon,omitempty"`
	// Plain: a managed-secret row written as a plain value.
	Plain   *bool `json:"plain,omitempty"`
	EnvOnly bool  `json:"envOnly,omitempty"`
}

type getEnvResult struct {
	EnvVars []envVarOut `json:"envVars"`
	Masked  bool        `json:"masked"`
	// EnvService: the env runs as this copy of the service, and EnvVars is
	// its whole list.
	EnvService string `json:"envService,omitempty"`
}

type setSecretArgs struct {
	Project  string `json:"project"`
	Service  string `json:"service" jsonschema:"service short name"`
	Key      string `json:"key" jsonschema:"secret key name"`
	Value    string `json:"value,omitempty" jsonschema:"may be empty"`
	Env      string `json:"env,omitempty" jsonschema:"scope to one environment; empty = shared across all envs"`
	Force    bool   `json:"force,omitempty" jsonschema:"override a project-shared key of the same name"`
	Confirm  bool   `json:"confirm,omitempty" jsonschema:"must be true: it can overwrite an existing credential, and pods roll"`
	Generate string `json:"generate,omitempty" jsonschema:"server makes a random 32-char value instead" enum:"hex,base64,alnum,uuid"`
}

// setSecretRequest mirrors the server's setSecretRequest.
type setSecretRequest struct {
	Key   string `json:"key"`
	Value string `json:"value"`
	Env   string `json:"env,omitempty"`
	Force bool   `json:"force,omitempty"`
}

func registerGetEnv(server *mcp.Server, client *kusoclient.Client) {
	addTool(server, toolOpts{title: "Read env vars", effect: reads}, &mcp.Tool{
		Name:        "get_env",
		Description: "List a service's env vars, incl. secretKeyRef entries (addon / shared-secret refs) and managed secret keys. Values are masked unless the token may read secrets. Read-only.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, args getEnvArgs) (*mcp.CallToolResult, getEnvResult, error) {
		if args.Project == "" || args.Service == "" {
			return nil, getEnvResult{}, errors.New("project and service are required")
		}
		path := apiPath("api", "projects", args.Project, "services", args.Service, "env")
		if env := strings.TrimSpace(args.Env); env != "" {
			path += "?env=" + url.QueryEscape(env)
		}
		var out getEnvResult
		if err := client.GetJSON(ctx, path, &out); err != nil {
			return nil, getEnvResult{}, fmt.Errorf("get env: %w", err)
		}
		head := fmt.Sprintf("%d env var(s) on %s", len(out.EnvVars), args.Service)
		switch env := strings.TrimSpace(args.Env); {
		case env != "" && out.EnvService != "":
			head += " [env=" + env + " runs as service " + out.EnvService + ": this is everything it runs with; (env only) marks its overrides]"
		case env != "":
			head += " [env=" + env + ", set on this env only (values and secrets): it also gets the service-level vars]"
		}
		if out.Masked {
			head += " (values masked)"
		}
		lines := make([]string, 0, len(out.EnvVars))
		for _, e := range out.EnvVars {
			n := len(lines)
			switch {
			case e.ValueFrom != nil:
				lines = append(lines, fmt.Sprintf("  %s  <from %s>", e.Name, describeValueFrom(e.ValueFrom)))
			case e.Addon != "":
				lines = append(lines, fmt.Sprintf("  %s  <from addon %s>", e.Name, e.Addon))
			case e.Source == "env-secret" && e.Value == "":
				lines = append(lines, fmt.Sprintf("  %s  <secret set on this env>", e.Name))
			case e.Source == "managed-secret" && e.Plain != nil && *e.Plain:
				lines = append(lines, fmt.Sprintf("  %s=%s  (plain)", e.Name, clip(e.Value, 500)))
			case e.Source == "managed-secret" && e.Value == "":
				lines = append(lines, fmt.Sprintf("  %s  <secret, masked>", e.Name))
			case e.Source != "":
				lines = append(lines, fmt.Sprintf("  %s=%s  (%s)", e.Name, clip(e.Value, 500), e.Source))
			default:
				lines = append(lines, fmt.Sprintf("  %s=%s", e.Name, clip(e.Value, 500)))
			}
			if out.EnvService != "" && e.EnvOnly {
				lines[n] += "  (env only)"
			}
		}
		return textResult(head + ":\n" + listText(lines, "the rest are in the kuso CLI: kuso env list")), out, nil
	})
}

func describeValueFrom(vf map[string]any) string {
	if ref, ok := vf["secretKeyRef"].(map[string]any); ok {
		name, _ := ref["name"].(string)
		key, _ := ref["key"].(string)
		return "secret " + name + "/" + key
	}
	return "valueFrom"
}

func registerSetEnv(server *mcp.Server, client *kusoclient.Client) {
	addTool(server, toolOpts{title: "Set env vars", effect: overwrite, idempotent: true}, &mcp.Tool{
		Name:        "set_env",
		Description: "Set the env vars in envVars and remove the names in unset; the rest (addon refs included) stay. Same write as `kuso env set`: the server picks storage (${{ addon.KEY }} becomes an addon secret ref, a build-relevant name a spec literal, the rest managed secrets). Without env it applies to EVERY environment incl. production, in one rollout; env writes overrides on that environment only (stored as given). REQUIRES confirm=true: pods roll. Read first with get_env. Use set_secret only to scope a secret to one env or to override a project-shared key.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, args setEnvArgs) (*mcp.CallToolResult, struct{}, error) {
		if args.Project == "" || args.Service == "" {
			return nil, struct{}{}, errors.New("project and service are required")
		}
		if len(args.EnvVars) == 0 && len(args.Unset) == 0 {
			return nil, struct{}{}, errors.New("nothing to do: pass envVars and/or unset")
		}
		for _, kv := range args.EnvVars {
			if kv.Name == "" {
				return nil, struct{}{}, errors.New("every envVars entry needs a name")
			}
		}
		env := strings.TrimSpace(args.Env)
		if !args.Confirm {
			if env == "" && !client.ReadOnly() {
				if err := previewServiceEnv(ctx, client, args); err != nil {
					return nil, struct{}{}, err
				}
			}
			return nil, struct{}{}, errors.New("confirm=true is required — set_env writes to the live service and triggers a rolling restart")
		}
		if env == "" {
			return setServiceEnv(ctx, client, args)
		}
		set, unset := 0, 0
		for _, kv := range args.EnvVars {
			path := apiPath("api", "projects", args.Project, "services", args.Service, "envs", env, "env-vars", kv.Name)
			if err := client.PutJSON(ctx, path, setEnvVarRequest{Value: kv.Value}, nil); err != nil {
				return nil, struct{}{}, fmt.Errorf("set env %s on env %s (after %d set, %d unset): %w", kv.Name, env, set, unset, err)
			}
			set++
		}
		for _, name := range args.Unset {
			path := apiPath("api", "projects", args.Project, "services", args.Service, "envs", env, "env-vars", name)
			if err := client.DeleteJSON(ctx, path); err != nil {
				return nil, struct{}{}, fmt.Errorf("unset env %s on env %s (after %d set, %d unset): %w", name, env, set, unset, err)
			}
			unset++
		}
		text := fmt.Sprintf("set %d and removed %d override(s) on %s [env=%s]; other keys and envs unchanged", set, unset, args.Service, env)
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: text}},
		}, struct{}{}, nil
	})
}

// setServiceEnv writes service-level vars in one batch, so the pods roll
// once instead of once per key. Items that fail are left unapplied; the
// result is marked an error so a partial write can't read as success.
func setServiceEnv(ctx context.Context, client *kusoclient.Client, args setEnvArgs) (*mcp.CallToolResult, struct{}, error) {
	var res serviceChangesResult
	path := apiPath("api", "projects", args.Project, "services", args.Service, "changes")
	if err := client.PostJSON(ctx, path, serviceChangesRequest{EnvSet: args.EnvVars, EnvUnset: args.Unset, Force: args.Force}, &res); err != nil {
		return nil, struct{}{}, fmt.Errorf("set env: %w", err)
	}
	set, unset := 0, 0
	var failed, missing []string
	for _, r := range res.Results {
		switch {
		case !r.OK:
			failed = append(failed, fmt.Sprintf("%s %s: %s", r.Kind, r.Name, r.Error))
		case r.NotFound:
			missing = append(missing, r.Name)
		case r.Kind == "env-set":
			set++
		case r.Kind == "env-unset":
			unset++
		}
	}
	if res.FlushError != "" {
		failed = append(failed, "rollout: "+res.FlushError)
	}
	text := fmt.Sprintf("set %d and removed %d env var(s) on %s; other keys unchanged", set, unset, args.Service)
	if res.RolledOut {
		text += "; pods roll once"
	}
	if len(missing) > 0 {
		text += "; not set, so nothing to remove: " + strings.Join(missing, ", ")
	}
	if len(failed) > 0 {
		text += "\nFAILED (not applied):\n  " + strings.Join(failed, "\n  ")
	}
	return &mcp.CallToolResult{
		IsError: len(failed) > 0,
		Content: []mcp.Content{&mcp.TextContent{Text: text}},
	}, struct{}{}, nil
}

func registerSetSecret(server *mcp.Server, client *kusoclient.Client) {
	addTool(server, toolOpts{title: "Set secret", effect: overwrite, idempotent: true}, &mcp.Tool{
		Name:        "set_secret",
		Description: "Upsert ONE secret key into a service's Secret, optionally for one env. generate (JWT_SECRET and the like) keeps the value out of the conversation. REQUIRES confirm=true: it may overwrite a credential. Shadowing a project-shared key answers 409 (code \"shadowed\"); force=true overrides it.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, args setSecretArgs) (*mcp.CallToolResult, struct{}, error) {
		if args.Project == "" || args.Service == "" {
			return nil, struct{}{}, errors.New("project and service are required")
		}
		if args.Key == "" {
			return nil, struct{}{}, errors.New("key is required")
		}
		if !args.Confirm {
			return nil, struct{}{}, errors.New("confirm=true is required — set_secret writes a secret to the live service and can overwrite an existing credential")
		}
		scope := "shared"
		if args.Env != "" {
			scope = "env=" + args.Env
		}
		if args.Generate != "" {
			if args.Value != "" {
				return nil, struct{}{}, errors.New("pass value or generate, not both")
			}
			var out struct {
				Format      string `json:"format"`
				Length      int    `json:"length"`
				Generated   bool   `json:"generated"`
				Fingerprint string `json:"fingerprint"`
			}
			body := map[string]any{"key": args.Key, "env": args.Env, "format": args.Generate, "force": args.Force}
			path := apiPath("api", "projects", args.Project, "services", args.Service, "secrets", "generate")
			if err := client.PostJSON(ctx, path, body, &out); err != nil {
				return nil, struct{}{}, fmt.Errorf("generate secret: %w", err)
			}
			text := fmt.Sprintf("secret %s on %s (%s) already set; left as it is", args.Key, args.Service, scope)
			if out.Generated {
				text = fmt.Sprintf("generated secret %s on %s (%s): %d %s characters, %s; the value stays on the server", args.Key, args.Service, scope, out.Length, out.Format, out.Fingerprint)
			}
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}}, struct{}{}, nil
		}
		body := setSecretRequest{Key: args.Key, Value: args.Value, Env: args.Env, Force: args.Force}
		path := apiPath("api", "projects", args.Project, "services", args.Service, "secrets")
		if err := client.PostJSON(ctx, path, body, nil); err != nil {
			return nil, struct{}{}, fmt.Errorf("set secret: %w", err)
		}
		text := fmt.Sprintf("set secret %s on %s (%s)", args.Key, args.Service, scope)
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: text}},
		}, struct{}{}, nil
	})
}

// previewServiceEnv asks the server what a service-level write would do.
// The answer is the refusal: what it would change, or the server's reason
// it would be refused. A server without the preview says nothing.
func previewServiceEnv(ctx context.Context, client *kusoclient.Client, args setEnvArgs) error {
	var p struct {
		DryRun bool `json:"dryRun"`
		Env    []struct {
			Name   string `json:"name"`
			Action string `json:"action"`
		} `json:"env"`
		RollsOut bool `json:"rollsOut"`
	}
	path := apiPath("api", "projects", args.Project, "services", args.Service, "changes") + "?dryRun=true"
	err := client.PostJSON(ctx, path, serviceChangesRequest{EnvSet: args.EnvVars, EnvUnset: args.Unset, Force: args.Force}, &p)
	var api *kusoclient.APIError
	switch {
	case errors.As(err, &api) && api.Status != http.StatusNotFound && api.Status != http.StatusMethodNotAllowed:
		return fmt.Errorf("this write would be refused: %w", err)
	case err != nil || !p.DryRun:
		return nil
	}
	var parts []string
	for _, e := range p.Env {
		if e.Action == "absent" {
			parts = append(parts, e.Name+" is not set")
			continue
		}
		parts = append(parts, e.Action+" "+e.Name)
	}
	what := strings.Join(parts, ", ")
	if p.RollsOut {
		what += "; every environment rolls out"
	}
	return fmt.Errorf("confirm=true is required: this would %s", what)
}
