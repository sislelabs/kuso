// MCP `manage_volume` tool: a service's persistent disks.

package tools

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/sislelabs/kuso/mcp/internal/kusoclient"
)

type manageVolumeArgs struct {
	Project     string `json:"project" jsonschema:"project name"`
	Service     string `json:"service" jsonschema:"service short name (no project prefix)"`
	Action      string `json:"action" jsonschema:"what to do" enum:"add,resize,remove"`
	Name        string `json:"name" jsonschema:"volume name"`
	MountPath   string `json:"mountPath,omitempty" jsonschema:"add: where the container sees it, e.g. /data"`
	SizeGi      int    `json:"sizeGi,omitempty" jsonschema:"add, resize: size in GiB (default 1; it only grows)"`
	ConfirmName string `json:"confirmName,omitempty" jsonschema:"required for remove: the volume name typed again"`
	Confirm     bool   `json:"confirm" jsonschema:"must be true"`
}

func registerVolumes(server *mcp.Server, client *kusoclient.Client) {
	addTool(server, toolOpts{title: "Manage volume", effect: overwrite}, &mcp.Tool{
		Name:        "manage_volume",
		Description: "Add, grow or remove a persistent disk of a service (describe_project lists them). One pod can use it, so add also sets the service to a single replica; pods restart with a short gap. remove unmounts it; its data is kept on disk, and it also needs confirmName. A run does not mount volumes. REQUIRES confirm=true. Refused in --read-only mode.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, args manageVolumeArgs) (*mcp.CallToolResult, struct{}, error) {
		if err := refuseMutation(client, "manage_volume", args.Confirm, "it changes the service's disks and restarts its pods"); err != nil {
			return nil, struct{}{}, err
		}
		if args.Project == "" || args.Service == "" || args.Name == "" {
			return nil, struct{}{}, errors.New("project, service and name are required")
		}
		if args.Action == "add" && args.MountPath == "" {
			return nil, struct{}{}, errors.New("mountPath is required")
		}
		if args.Action == "resize" && args.SizeGi <= 0 {
			return nil, struct{}{}, errors.New("sizeGi is required")
		}
		if args.Action == "remove" && args.ConfirmName != args.Name {
			return nil, struct{}{}, fmt.Errorf("remove unmounts volume %q: pass confirmName equal to its name (got %q)", args.Name, args.ConfirmName)
		}
		path := apiPath("api", "projects", args.Project, "services", args.Service)
		var svc struct {
			Spec struct {
				Volumes []map[string]any `json:"volumes"`
			} `json:"spec"`
		}
		if err := client.GetJSON(ctx, path, &svc); err != nil {
			return nil, struct{}{}, fmt.Errorf("get service: %w", err)
		}
		vols := svc.Spec.Volumes
		if vols == nil {
			vols = []map[string]any{}
		}
		i := slices.IndexFunc(vols, func(v map[string]any) bool { return v["name"] == args.Name })
		if (i >= 0) == (args.Action == "add") {
			if i >= 0 {
				return nil, struct{}{}, fmt.Errorf("volume %q already exists", args.Name)
			}
			return nil, struct{}{}, fmt.Errorf("%s/%s has no volume %q", args.Project, args.Service, args.Name)
		}
		body := map[string]any{}
		switch args.Action {
		case "add":
			vols = append(vols, map[string]any{"name": args.Name, "mountPath": args.MountPath, "sizeGi": fallbackInt(args.SizeGi, 1)})
			body["scale"] = map[string]int{"min": 1, "max": 1}
		case "resize":
			vols[i]["sizeGi"] = args.SizeGi
		case "remove":
			vols = slices.Delete(vols, i, i+1)
		default:
			return nil, struct{}{}, fmt.Errorf("unknown action %q (want add | resize | remove)", args.Action)
		}
		body["volumes"] = vols
		if err := client.PatchJSON(ctx, path, body, nil); err != nil {
			return nil, struct{}{}, fmt.Errorf("%s volume: %w", args.Action, err)
		}
		return textResult(fmt.Sprintf("%s of volume %s on %s/%s saved; call wait to see it serving", args.Action, args.Name, args.Project, args.Service)), struct{}{}, nil
	})
}
