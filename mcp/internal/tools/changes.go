// MCP `change_requests` and `trash` tools: production changes waiting for
// a project admin, and what deletes keep for a while.

package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/sislelabs/kuso/mcp/internal/kusoclient"
)

type changeRequestsArgs struct {
	Action    string         `json:"action" enum:"propose,list,show,approve,reject"`
	Tool      string         `json:"tool,omitempty" jsonschema:"propose: the writing tool to call"`
	Arguments map[string]any `json:"arguments,omitempty" jsonschema:"propose: its arguments"`
	Reason    string         `json:"reason,omitempty" jsonschema:"propose: why, for the admin"`
	ID        string         `json:"id,omitempty"`
	Project   string         `json:"project,omitempty" jsonschema:"list: only this project"`
	Status    string         `json:"status,omitempty" jsonschema:"list: e.g. pending"`
	Mine      bool           `json:"mine,omitempty" jsonschema:"list: only this user's"`
	Note      string         `json:"note,omitempty"`
	Confirm   bool           `json:"confirm,omitempty" jsonschema:"approve, reject: must be true"`
}

type changeRequest struct {
	ID            string `json:"id"`
	Project       string `json:"project"`
	Method        string `json:"method"`
	Path          string `json:"path"`
	Query         string `json:"query"`
	Body          string `json:"body"`
	Summary       string `json:"summary"`
	Reason        string `json:"reason"`
	RequesterName string `json:"requesterName"`
	Status        string `json:"status"`
	DeciderName   string `json:"deciderName"`
	ResultMessage string `json:"resultMessage"`
	CreatedAt     string `json:"createdAt"`
	ExpiresAt     string `json:"expiresAt"`
}

func registerChangeRequests(server *mcp.Server, client *kusoclient.Client) {
	addTool(server, toolOpts{title: "Change requests", effect: adds}, &mcp.Tool{
		Name: "change_requests",
		Description: "Production changes waiting for a project admin. propose calls a writing tool; if production refuses it, it becomes a request instead (only when the user wants that). " +
			"approve makes it as this user, checks run again, unless its target changed since; reject declines or withdraws. approve/reject: user's wish, confirm=true.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, args changeRequestsArgs) (*mcp.CallToolResult, struct{}, error) {
		switch args.Action {
		case "propose":
			if client.ReadOnly() {
				return nil, struct{}{}, client.ReadOnlyError("change_requests")
			}
			raw, err := json.Marshal(args.Arguments)
			if err != nil {
				return nil, struct{}{}, err
			}
			res, err := propose(ctx, server, req, args.Tool, raw, args.Reason)
			return res, struct{}{}, err
		case "list":
			q := url.Values{}
			for k, v := range map[string]string{"project": args.Project, "status": args.Status} {
				if v != "" {
					q.Set(k, v)
				}
			}
			if args.Mine {
				q.Set("mine", "1")
			}
			var list []changeRequest
			if err := client.GetJSON(ctx, "/api/change-requests?"+q.Encode(), &list); err != nil {
				return nil, struct{}{}, fmt.Errorf("list change requests: %w", err)
			}
			if len(list) == 0 {
				return textResult("no change requests"), struct{}{}, nil
			}
			var b strings.Builder
			for _, c := range list {
				fmt.Fprintf(&b, "%s  %s  %s: %s  (asked by %s, %s)\n", c.ID, c.Status, c.Project, c.Summary, c.RequesterName, c.CreatedAt)
			}
			return textResult(b.String()), struct{}{}, nil
		case "show":
			if args.ID == "" {
				return nil, struct{}{}, errors.New("id is required")
			}
			var d struct {
				ChangeRequest changeRequest `json:"changeRequest"`
				StaleBecause  string        `json:"staleBecause"`
				MayDecide     bool          `json:"mayDecide"`
			}
			if err := client.GetJSON(ctx, apiPath("api", "change-requests", args.ID), &d); err != nil {
				return nil, struct{}{}, fmt.Errorf("show change request: %w", err)
			}
			c := d.ChangeRequest
			target := c.Path
			if c.Query != "" {
				target += "?" + c.Query
			}
			out := fmt.Sprintf("%s: %s in %s\nasked by %s at %s, because: %s\nstatus: %s\nrequest: %s %s %s\n",
				c.ID, c.Summary, c.Project, c.RequesterName, c.CreatedAt, fallbackStr(c.Reason, "(no reason given)"), c.Status, c.Method, target, c.Body)
			if d.StaleBecause != "" {
				out += "out of date: " + d.StaleBecause + "\n"
			}
			if c.Status == "pending" {
				out += fmt.Sprintf("expires %s; this user may decide it: %t\n", c.ExpiresAt, d.MayDecide)
			}
			if c.ResultMessage != "" {
				out += "result: " + c.ResultMessage + "\n"
			}
			return textResult(out), struct{}{}, nil
		case "approve", "reject":
			if err := refuseMutation(client, "change_requests", args.Confirm, args.Action+" acts on a project admin's behalf"); err != nil {
				return nil, struct{}{}, err
			}
			if args.ID == "" {
				return nil, struct{}{}, errors.New("id is required")
			}
			var d struct {
				ChangeRequest changeRequest `json:"changeRequest"`
			}
			if err := client.PostJSON(ctx, apiPath("api", "change-requests", args.ID, args.Action), map[string]string{"note": args.Note}, &d); err != nil {
				return nil, struct{}{}, fmt.Errorf("%s change request: %w", args.Action, err)
			}
			return textResult(fmt.Sprintf("change request %s is now %s %s", d.ChangeRequest.ID, d.ChangeRequest.Status, d.ChangeRequest.ResultMessage)), struct{}{}, nil
		}
		return nil, struct{}{}, fmt.Errorf("unknown action %q (want list | show | approve | reject)", args.Action)
	})
}

type trashArgs struct {
	Action      string `json:"action" enum:"list,restore,purge"`
	Project     string `json:"project,omitempty" jsonschema:"list: empty = every project"`
	Item        string `json:"item,omitempty" jsonschema:"kind:name, e.g. service:web, addon:db"`
	ConfirmName string `json:"confirmName,omitempty" jsonschema:"purge: the name again"`
	Confirm     bool   `json:"confirm,omitempty"`
}

func registerTrash(server *mcp.Server, client *kusoclient.Client) {
	addTool(server, toolOpts{title: "Recycle bin", effect: overwrite}, &mcp.Tool{
		Name: "trash",
		Description: "Deleted services, environments, addons and projects wait in the recycle bin, stopped with their data, for 48h by default. " +
			"restore brings one back; purge deletes it now (user's wish, confirmName, confirm=true).",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, args trashArgs) (*mcp.CallToolResult, struct{}, error) {
		item := strings.Replace(args.Item, "/", ":", 1)
		switch args.Action {
		case "list":
			path := "/api/trash"
			if args.Project != "" {
				path = apiPath("api", "projects", args.Project, "trash")
			}
			var list []struct {
				ID, Kind, Project, Name, DeletedBy, DeletedByName, LastError string
				PurgeData                                                    bool
				PurgeAt                                                      time.Time
			}
			hdr, err := client.GetJSONHeader(ctx, path, &list)
			if err != nil {
				return nil, struct{}{}, fmt.Errorf("list the recycle bin: %w", err)
			}
			hidden := ""
			if n, _ := strconv.Atoi(hdr.Get("X-Kuso-Hidden")); n > 0 {
				hidden = fmt.Sprintf("%d more item(s) in environments this token can not see\n", n)
			}
			if len(list) == 0 {
				if hidden != "" {
					return textResult("nothing visible in the recycle bin; " + hidden), struct{}{}, nil
				}
				return textResult("the recycle bin is empty"), struct{}{}, nil
			}
			var b strings.Builder
			for _, it := range list {
				by := it.DeletedByName
				if by == "" {
					by = it.DeletedBy
				}
				fmt.Fprintf(&b, "%s  %s:%s in %s, deleted by %s, gone in %s, data too: %t", it.ID, it.Kind, it.Name, it.Project, by, time.Until(it.PurgeAt).Round(time.Minute), it.PurgeData)
				if it.LastError != "" {
					b.WriteString(", last purge failed: " + it.LastError)
				}
				b.WriteString("\n")
			}
			b.WriteString(hidden)
			return textResult(b.String()), struct{}{}, nil
		case "restore":
			if err := refuseMutation(client, "trash", args.Confirm, "restore starts what was deleted again"); err != nil {
				return nil, struct{}{}, err
			}
			if args.Project == "" || item == "" {
				return nil, struct{}{}, errors.New("project and item are required")
			}
			if err := client.PostJSON(ctx, apiPath("api", "projects", args.Project, "trash", item, "restore"), nil, nil); err != nil {
				return nil, struct{}{}, fmt.Errorf("restore: %w", err)
			}
			return textResult("restored " + args.Item + " in " + args.Project + "; call status to see it come up"), struct{}{}, nil
		case "purge":
			if err := refuseMutation(client, "trash", args.Confirm, "purge deletes for good"); err != nil {
				return nil, struct{}{}, err
			}
			if args.Project == "" || item == "" {
				return nil, struct{}{}, errors.New("project and item are required")
			}
			_, name, _ := strings.Cut(item, ":")
			if name == "" || args.ConfirmName != name {
				return nil, struct{}{}, fmt.Errorf("purge deletes %s for good: pass item as kind:name and confirmName equal to the name (got %q)", args.Item, args.ConfirmName)
			}
			if err := client.DeleteJSON(ctx, apiPath("api", "projects", args.Project, "trash", item)+"?confirm="+url.QueryEscape(name)); err != nil {
				return nil, struct{}{}, fmt.Errorf("purge: %w", err)
			}
			return textResult("purged " + args.Item + " from the recycle bin of " + args.Project), struct{}{}, nil
		}
		return nil, struct{}{}, fmt.Errorf("unknown action %q (want list | restore | purge)", args.Action)
	})
}

func fallbackStr(v, def string) string {
	if v == "" {
		return def
	}
	return v
}
