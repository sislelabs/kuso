// MCP tools for release rehearsals: the release hook of a new image run
// on a throwaway copy of the environment's Postgres.

package tools

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/sislelabs/kuso/mcp/internal/kusoclient"
)

type rehearseArgs struct {
	Project string `json:"project"`
	Service string `json:"service" jsonschema:"service short name"`
	Build   string `json:"build,omitempty" jsonschema:"rehearse this build's image (default: what waits to deploy)"`
	Image   string `json:"image,omitempty" jsonschema:"or this image tag"`
	Env     string `json:"env,omitempty" jsonschema:"whose data is copied; empty = production"`
	Confirm bool   `json:"confirm,omitempty" jsonschema:"must be true"`
}

type rehearsalsArgs struct {
	Project string `json:"project"`
	Service string `json:"service" jsonschema:"service short name"`
	ID      int64  `json:"id,omitempty" jsonschema:"one rehearsal's full result"`
	Env     string `json:"env,omitempty" jsonschema:"empty = production"`
}

type rehearsalWire struct {
	ID         int64      `json:"id"`
	Image      string     `json:"image"`
	Status     string     `json:"status"`
	Step       string     `json:"step"`
	Message    string     `json:"message"`
	Superseded bool       `json:"superseded"`
	CreatedAt  time.Time  `json:"createdAt"`
	FinishedAt *time.Time `json:"finishedAt"`
	Result     struct {
		Copies []struct {
			Source   string     `json:"source"`
			Method   string     `json:"method"`
			DataAsOf *time.Time `json:"dataAsOf"`
		} `json:"copies"`
		NotMounted []string `json:"notMounted"`
		ExitCode   *int32   `json:"exitCode"`
		DurationMs int64    `json:"durationMs"`
		Output     string   `json:"output"`
		Locks      []struct {
			Table       string `json:"table"`
			Mode        string `json:"mode"`
			HeldSeconds int    `json:"heldSeconds"`
		} `json:"locks"`
		LongestTransactionSeconds int `json:"longestTransactionSeconds"`
		Samples                   int `json:"samples"`
	} `json:"result"`
}

func (r rehearsalWire) line() string {
	s := fmt.Sprintf("#%d %s %s", r.ID, r.Image, r.Status)
	if r.Step != "" && (r.Status == "pending" || r.Status == "running") {
		s += " (" + r.Step + ")"
	}
	if r.Result.ExitCode != nil {
		s += fmt.Sprintf(" exit %d in %s", *r.Result.ExitCode, (time.Duration(r.Result.DurationMs) * time.Millisecond).Round(time.Second))
	}
	if r.Superseded {
		s += " [retried]"
	}
	if r.Message != "" {
		s += ": " + clip(r.Message, 300)
	}
	return s
}

// detail is everything a rehearsal found; the hook's output is the
// application's, so it goes in the untrusted fence.
func (r rehearsalWire) detail() string {
	var b strings.Builder
	b.WriteString(r.line() + "\n")
	for _, c := range r.Result.Copies {
		fmt.Fprintf(&b, "copy of %s by %s", c.Source, c.Method)
		if c.DataAsOf != nil {
			fmt.Fprintf(&b, ", data as of %s", c.DataAsOf.UTC().Format(time.RFC3339))
		}
		b.WriteString("\n")
	}
	if len(r.Result.NotMounted) > 0 {
		b.WriteString("ran without: " + strings.Join(r.Result.NotMounted, ", ") + "\n")
	}
	if r.Result.Samples > 0 {
		fmt.Fprintf(&b, "longest transaction %ds; locks that block writes:", r.Result.LongestTransactionSeconds)
		if len(r.Result.Locks) == 0 {
			b.WriteString(" none")
		}
		b.WriteString("\n")
		for _, l := range r.Result.Locks {
			fmt.Fprintf(&b, "  %s on %s ~%ds\n", l.Mode, l.Table, l.HeldSeconds)
		}
	}
	if out := r.Result.Output; out != "" {
		tail, _ := tailLines(strings.Split(strings.TrimRight(out, "\n"), "\n"), maxBodyBytes/2)
		b.WriteString("hook output (tail):\n" + wrapUntrusted(tail))
	}
	return b.String()
}

func registerRehearse(server *mcp.Server, client *kusoclient.Client) {
	addTool(server, toolOpts{title: "Rehearse release hook", effect: adds}, &mcp.Tool{
		Name:        "rehearse_release",
		Description: "Run a new image's release hook (migration) on a throwaway copy of the env's Postgres: duration, exit code, locks. Production data is untouched. Follow with list_rehearsals. Project admin. REQUIRES confirm=true.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, args rehearseArgs) (*mcp.CallToolResult, struct{}, error) {
		if err := refuseMutation(client, "rehearse_release", args.Confirm, "it copies the database and runs the hook on the copy"); err != nil {
			return nil, struct{}{}, err
		}
		if args.Project == "" || args.Service == "" {
			return nil, struct{}{}, errors.New("project and service are required")
		}
		body := map[string]string{}
		for k, v := range map[string]string{"build": args.Build, "image": args.Image, "env": args.Env} {
			if v != "" {
				body[k] = v
			}
		}
		var out rehearsalWire
		if err := client.PostJSON(ctx, apiPath("api", "projects", args.Project, "services", args.Service, "rehearsals"), body, &out); err != nil {
			return nil, struct{}{}, fmt.Errorf("rehearse: %w", err)
		}
		return textResult(out.line() + fmt.Sprintf("\ncopying the data can take minutes; call list_rehearsals with id=%d", out.ID)), struct{}{}, nil
	})

	addTool(server, toolOpts{title: "List rehearsals", effect: reads}, &mcp.Tool{
		Name:        "list_rehearsals",
		Description: "A service's release rehearsals, newest first; with id, one's locks and hook output.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, args rehearsalsArgs) (*mcp.CallToolResult, struct{}, error) {
		if args.Project == "" || args.Service == "" {
			return nil, struct{}{}, errors.New("project and service are required")
		}
		path := apiPath("api", "projects", args.Project, "services", args.Service, "rehearsals")
		q := ""
		if args.Env != "" {
			q = "?" + url.Values{"env": {args.Env}}.Encode()
		}
		if args.ID > 0 {
			var r rehearsalWire
			if err := client.GetJSON(ctx, path+"/"+strconv.FormatInt(args.ID, 10)+q, &r); err != nil {
				return nil, struct{}{}, fmt.Errorf("get rehearsal: %w", err)
			}
			return textResult(r.detail()), struct{}{}, nil
		}
		var list []rehearsalWire
		if err := client.GetJSON(ctx, path+q, &list); err != nil {
			return nil, struct{}{}, fmt.Errorf("list rehearsals: %w", err)
		}
		if len(list) == 0 {
			return textResult("no rehearsals yet"), struct{}{}, nil
		}
		lines := make([]string, 0, len(list))
		for _, r := range list {
			lines = append(lines, r.line())
		}
		return textResult(listText(lines, "pass id for one")), struct{}{}, nil
	})
}
