// MCP tools that put something into running environments without a build:
// an image tag, another environment's image, a mounted file.

package tools

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/sislelabs/kuso/mcp/internal/kusoclient"
)

type deployImageArgs struct {
	Project    string `json:"project"`
	Service    string `json:"service" jsonschema:"service short name"`
	Env        string `json:"env" jsonschema:"environment to deploy to, e.g. staging"`
	Tag        string `json:"tag,omitempty" jsonschema:"image tag, or tag@sha256:... to pin it (runtime=image services)"`
	Repository string `json:"repository,omitempty" jsonschema:"with tag: another image repository (default: the one it runs)"`
	From       string `json:"from,omitempty" jsonschema:"instead of tag: promote the exact image this environment runs"`
	Force      bool   `json:"force,omitempty" jsonschema:"with from: promote an image not seen healthy there; only when the user asked"`
	Confirm    bool   `json:"confirm,omitempty" jsonschema:"must be true"`
}

type manageFileArgs struct {
	Project   string `json:"project"`
	Service   string `json:"service" jsonschema:"service short name"`
	Action    string `json:"action" jsonschema:"what to do" enum:"set,remove"`
	Path      string `json:"path" jsonschema:"absolute path in the container"`
	Content   string `json:"content,omitempty" jsonschema:"set: the text, up to 64 KiB"`
	SecretKey string `json:"secretKey,omitempty" jsonschema:"set: a key of the service's Secret (set_secret) instead of content"`
	Mode      string `json:"mode,omitempty" jsonschema:"set: octal, e.g. 0644"`
	Confirm   bool   `json:"confirm,omitempty" jsonschema:"must be true"`
}

type deployedImage struct {
	Service     string `json:"service"`
	Environment string `json:"environment"`
	Image       string `json:"image"`
	Digest      string `json:"digest"`
	Pending     bool   `json:"pending"`
	Unchanged   bool   `json:"unchanged"`
	ScanPending bool   `json:"scanPending"`
}

func (d deployedImage) text(project string) string {
	ref := d.Image
	if d.Digest != "" {
		ref += "@" + d.Digest
	}
	where := project + "/" + d.Service + " (" + d.Environment + ")"
	switch {
	case d.Unchanged:
		return where + " already runs " + ref
	case d.ScanPending:
		return where + " gets " + ref + " once its vulnerability scan passes; call wait"
	case d.Pending:
		return where + " gets " + ref + " once its release hook succeeds; call wait"
	}
	return where + " deploys " + ref + "; call wait"
}

func registerRelease(server *mcp.Server, client *kusoclient.Client) {
	addTool(server, toolOpts{title: "Deploy or promote image", effect: overwrite, idempotent: true}, &mcp.Tool{
		Name:        "deploy_image",
		Description: "Deploy without a build: an image tag to one environment of an image service, or with from, the exact image another environment runs (staging to production). The release hook runs first. Services built from a repo take from only; use build for a commit. REQUIRES confirm=true.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, args deployImageArgs) (*mcp.CallToolResult, struct{}, error) {
		if err := refuseMutation(client, "deploy_image", args.Confirm, "it changes what a live environment runs"); err != nil {
			return nil, struct{}{}, err
		}
		if args.Project == "" || args.Service == "" || args.Env == "" || (args.Tag == "") == (args.From == "") {
			return nil, struct{}{}, errors.New("project, service, env and one of tag or from are required")
		}
		base := []string{"api", "projects", args.Project, "services", args.Service}
		var out deployedImage
		var err error
		if args.From != "" {
			err = client.PostJSON(ctx, apiPath(append(base, "promote")...), map[string]any{"from": args.From, "to": args.Env, "force": args.Force}, &out)
		} else {
			body := map[string]string{"tag": args.Tag}
			if args.Repository != "" {
				body["repository"] = args.Repository
			}
			err = client.PutJSON(ctx, apiPath(append(base, "envs", args.Env, "image")...), body, &out)
		}
		if err != nil {
			return nil, struct{}{}, fmt.Errorf("deploy image: %w", err)
		}
		return textResult(out.text(args.Project)), struct{}{}, nil
	})

	addTool(server, toolOpts{title: "Mount or remove file", effect: overwrite, idempotent: true}, &mcp.Tool{
		Name:        "manage_file",
		Description: "Mount one read-only file into a service's containers (a config file), in every environment, or remove it. Pods roll. Not a place for secrets: use secretKey. Needs project admin. REQUIRES confirm=true.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, args manageFileArgs) (*mcp.CallToolResult, struct{}, error) {
		if err := refuseMutation(client, "manage_file", args.Confirm, "every environment's pods roll"); err != nil {
			return nil, struct{}{}, err
		}
		if args.Project == "" || args.Service == "" || args.Path == "" {
			return nil, struct{}{}, errors.New("project, service and path are required")
		}
		path := apiPath("api", "projects", args.Project, "services", args.Service, "files")
		switch args.Action {
		case "set":
			if args.Content != "" && args.SecretKey != "" {
				return nil, struct{}{}, errors.New("pass content or secretKey, not both")
			}
			body := map[string]string{"path": args.Path}
			for k, v := range map[string]string{"content": args.Content, "secretKey": args.SecretKey, "mode": args.Mode} {
				if v != "" {
					body[k] = v
				}
			}
			if err := client.PutJSON(ctx, path, body, nil); err != nil {
				return nil, struct{}{}, fmt.Errorf("set file: %w", err)
			}
		case "remove":
			if err := client.DeleteJSON(ctx, path+"?"+url.Values{"path": {args.Path}}.Encode()); err != nil {
				return nil, struct{}{}, fmt.Errorf("remove file: %w", err)
			}
		default:
			return nil, struct{}{}, fmt.Errorf("unknown action %q (want set | remove)", args.Action)
		}
		var list struct {
			Files []struct {
				Path    string   `json:"path"`
				Missing []string `json:"missing"`
			} `json:"files"`
		}
		text := "done, pods roll; call wait"
		if err := client.GetJSON(ctx, path, &list); err == nil {
			var lines []string
			for _, f := range list.Files {
				ln := "  " + f.Path
				if len(f.Missing) > 0 {
					ln += "  (not mounted in " + strings.Join(f.Missing, ", ") + ": its secret key isn't set there)"
				}
				lines = append(lines, ln)
			}
			text += fmt.Sprintf("\n%d file(s) now:\n%s", len(lines), listText(lines, "kuso service file list"))
		}
		return textResult(text), struct{}{}, nil
	})
}
