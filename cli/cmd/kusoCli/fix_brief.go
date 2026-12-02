package kusoCli

import (
	"encoding/json"
	"fmt"
	"strings"

	"kuso/pkg/kusoApi"
)

var buildWhyEnv string

// buildWhyResult is `build why -o json` for a build: the build row plus the
// fix brief.
type buildWhyResult struct {
	buildWhyRow
	FixBrief *kusoApi.FixBrief `json:"fixBrief,omitempty"`
}

// fetchFixBrief asks the server for the brief; nil when it can't say
// (an older server, or a failed request: the rest of `why` still stands).
func fetchFixBrief(project, service, env, build string) *kusoApi.FixBrief {
	resp, err := api.GetFixBrief(project, service, env, build)
	if err != nil || resp.StatusCode() != 200 {
		return nil
	}
	var b kusoApi.FixBrief
	if json.Unmarshal(resp.Body(), &b) != nil {
		return nil
	}
	return &b
}

func printFixBrief(b *kusoApi.FixBrief) {
	if b == nil || b.Status != "failing" {
		return
	}
	fmt.Println()
	if b.LastGood != nil && b.FirstBad != nil {
		fmt.Printf("What changed since the last good build (%s → %s):\n", b.LastGood.ID, b.FirstBad.ID)
	} else {
		fmt.Println("What changed (no earlier good build to compare with):")
	}
	switch {
	case len(b.Commits) > 0:
		fmt.Printf("  commits %s: %d commits, %d files\n", b.CommitRange, len(b.Commits), len(b.Files))
		for i, c := range b.Commits {
			if i == 5 {
				fmt.Printf("    and %d more\n", len(b.Commits)-5)
				break
			}
			who := ""
			if c.Author != "" {
				who = " (" + c.Author + ")"
			}
			fmt.Printf("    %.7s %s%s\n", c.SHA, truncate(c.Message, 80), who)
		}
		if len(b.Files) > 0 {
			files := b.Files
			more := ""
			if len(files) > 8 {
				files, more = files[:8], fmt.Sprintf(" and %d more", len(b.Files)-8)
			}
			fmt.Printf("  files: %s%s\n", strings.Join(files, ", "), more)
		}
	case b.CommitRange != "":
		fmt.Printf("  commits %s (%s)\n", b.CommitRange, b.CompareNote)
	}
	for _, c := range b.ConfigChanges {
		line := c.Summary
		if len(c.Names) > 0 && !strings.Contains(line, c.Names[0]) {
			line += " (" + strings.Join(c.Names, ", ") + ")"
		}
		if c.Actor != "" {
			line += " by " + c.Actor
		}
		fmt.Printf("  configuration: %s\n", line)
	}
	if b.ImageFrom != "" || b.ImageTo != "" {
		fmt.Printf("  image: %s → %s\n", b.ImageFrom, b.ImageTo)
	}
	for _, a := range b.AddonUpdates {
		fmt.Printf("  addon %s's image was updated (%s)\n", a.Name, a.Image)
	}
	if len(b.Nodes) > 0 {
		fmt.Printf("  nodes: %s\n", strings.Join(b.Nodes, ", "))
	}
	n := b.Next
	what := n.Kind
	if n.Target != "" {
		what += " " + n.Target
	}
	fmt.Printf("Next: %s\n  why: %s\n", what, n.Why)
	if n.Command != "" {
		fmt.Printf("  run: %s\n", n.Command)
	}
}
