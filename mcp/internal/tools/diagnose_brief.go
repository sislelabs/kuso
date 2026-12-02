package tools

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/sislelabs/kuso/mcp/internal/kusoclient"
)

// fixBrief is GET .../fix-brief.
type fixBrief struct {
	Status   string `json:"status"`
	Problem  string `json:"problem"`
	FirstBad *struct {
		ID string `json:"id"`
	} `json:"firstBad"`
	LastGood *struct {
		ID string `json:"id"`
	} `json:"lastGood"`
	CommitRange string `json:"commitRange"`
	Commits     []struct {
		SHA     string `json:"sha"`
		Message string `json:"message"`
		Author  string `json:"author"`
	} `json:"commits"`
	Files         []string `json:"files"`
	CompareNote   string   `json:"compareNote"`
	ConfigChanges []struct {
		At      string   `json:"at"`
		Summary string   `json:"summary"`
		Names   []string `json:"names"`
	} `json:"configChanges"`
	ImageFrom    string `json:"imageFrom"`
	ImageTo      string `json:"imageTo"`
	AddonUpdates []struct {
		Name  string `json:"name"`
		Image string `json:"image"`
	} `json:"addonUpdates"`
	Nodes []string `json:"nodes"`
	Next  struct {
		Kind    string `json:"kind"`
		Target  string `json:"target"`
		Command string `json:"command"`
		Why     string `json:"why"`
	} `json:"next"`
}

// diagnoseBrief is the fix brief section: what changed between the last
// good build and the first bad one, and the next action.
func diagnoseBrief(ctx context.Context, client *kusoclient.Client, args diagnoseArgs) string {
	q := url.Values{}
	if args.Env != "" {
		q.Set("env", args.Env)
	}
	if args.Build != "" {
		q.Set("build", args.Build)
	}
	path := apiPath("api", "projects", args.Project, "services", args.Service, "fix-brief")
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	var b fixBrief
	if err := client.GetJSON(ctx, path, &b); err != nil {
		var ae *kusoclient.APIError
		if errors.As(err, &ae) && ae.Status == http.StatusNotFound && args.Build == "" {
			return "" // a server without the fix brief
		}
		return "fix brief: " + err.Error()
	}
	if b.Status != "failing" {
		return "fix brief: nothing failing (no failed build, regressed deploy or failing rollout)"
	}
	out := "fix brief: " + b.Problem
	if b.LastGood != nil && b.FirstBad != nil {
		out += fmt.Sprintf("\n  last good build %s, first bad %s", b.LastGood.ID, b.FirstBad.ID)
	}
	var untrusted []string
	switch {
	case len(b.Commits) > 0:
		out += fmt.Sprintf("\n  commits %s: %d, files: %d", b.CommitRange, len(b.Commits), len(b.Files))
		for i, c := range b.Commits {
			if i == 10 {
				break
			}
			untrusted = append(untrusted, fmt.Sprintf("%.7s %s (%s)", c.SHA, clip(c.Message, 120), c.Author))
		}
		files := b.Files
		if len(files) > 40 {
			files = files[:40]
		}
		if len(files) > 0 {
			untrusted = append(untrusted, "files: "+strings.Join(files, ", "))
		}
	case b.CommitRange != "":
		out += fmt.Sprintf("\n  commits %s (%s)", b.CommitRange, b.CompareNote)
	}
	for _, c := range b.ConfigChanges {
		out += fmt.Sprintf("\n  config change at %s: %s", c.At, clip(c.Summary, 200))
		if len(c.Names) > 0 {
			out += " [" + strings.Join(c.Names, ", ") + "]"
		}
	}
	if b.ImageFrom != "" || b.ImageTo != "" {
		out += fmt.Sprintf("\n  image %s -> %s", b.ImageFrom, b.ImageTo)
	}
	for _, a := range b.AddonUpdates {
		out += fmt.Sprintf("\n  addon %s's image was updated (%s)", a.Name, a.Image)
	}
	if len(b.Nodes) > 0 {
		out += "\n  nodes: " + strings.Join(b.Nodes, ", ")
	}
	if len(untrusted) > 0 {
		// Commit messages and paths come from the repository.
		out += "\n" + wrapUntrusted(strings.Join(untrusted, "\n"))
	}
	n := b.Next
	out += "\n  next action: " + n.Kind
	if n.Target != "" {
		out += " " + n.Target
	}
	out += "\n  why: " + clip(n.Why, 600)
	if n.Command != "" {
		out += "\n  CLI: " + n.Command
	}
	return out
}
