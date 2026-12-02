// Package playbooks names the one-click fixes kuso offers for its common
// problems. Each one maps to an API call a person could make by hand; this
// package only holds what they are called, what they act on and how to run
// them from the CLI or MCP, so the "Needs you" list, the crash box, the CLI
// and the MCP tool all offer the same fixes in the same words.
package playbooks

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// ID names a playbook.
type ID string

const (
	Restart       ID = "restart"
	Rollback      ID = "rollback"
	RevertConfig  ID = "revert-config"
	GrowDisk      ID = "grow-disk"
	ReissueCert   ID = "reissue-cert"
	Wake          ID = "wake"
	AddMissingVar ID = "add-missing-var"
	RerunBackup   ID = "rerun-backup"
)

// On is what a playbook's target name refers to.
type On string

const (
	OnService On = "service"
	OnAddon   On = "addon"
)

// Playbook describes one fix.
type Playbook struct {
	ID    ID     `json:"id"`
	Title string `json:"title"`
	// What says in plain words what running it does.
	What string `json:"what"`
	On   On     `json:"on"`
	// Safe fixes change nothing a person would want to keep: they can't
	// lose data or put different code or config in front of users.
	Safe bool `json:"safe"`
	// Needs lists the Target fields besides project and target it must
	// have.
	Needs []string `json:"needs,omitempty"`
}

// All is every playbook, in the order a list shows them.
var All = []Playbook{
	{ID: Restart, Title: "Restart", On: OnService, Safe: true,
		What: "Replaces the service's pods one at a time. Use it for a pod that is stuck or holding bad state."},
	{ID: Wake, Title: "Wake", On: OnService, Safe: true,
		What: "Starts a sleeping environment now instead of on its next request."},
	{ID: Rollback, Title: "Roll back", On: OnService,
		What: "Puts the build that served before the current one back in front of users. Code changes since then stop serving until the next deploy."},
	{ID: RevertConfig, Title: "Undo the last config change", On: OnService,
		What: "Puts back the settings or variables the newest config change replaced, then rolls the pods."},
	{ID: AddMissingVar, Title: "Add the missing variable", On: OnService, Needs: []string{"key", "value"},
		What: "Sets a variable the app reads but the service does not have, then rolls the pods."},
	{ID: ReissueCert, Title: "Get a new certificate", On: OnService, Needs: []string{"host"},
		What: "Throws away the failing certificate so a new one is requested now. The site shows a certificate warning until the new one arrives, usually within two minutes."},
	{ID: GrowDisk, Title: "Grow the disk", On: OnAddon,
		What: "Makes the addon's disk bigger without stopping it. A disk can't be made smaller again."},
	{ID: RerunBackup, Title: "Back up now", On: OnAddon, Safe: true,
		What: "Runs the addon's backup now instead of waiting for the schedule."},
}

// Get returns the playbook named id.
func Get(id ID) (Playbook, bool) {
	i := slices.IndexFunc(All, func(p Playbook) bool { return p.ID == id })
	if i < 0 {
		return Playbook{}, false
	}
	return All[i], true
}

// Target is what a playbook acts on.
type Target struct {
	Project string `json:"project"`
	// Name is the service or addon (Playbook.On).
	Name  string `json:"target"`
	Env   string `json:"env,omitempty"`
	Host  string `json:"host,omitempty"`
	Key   string `json:"key,omitempty"`
	Value string `json:"value,omitempty"`
	Size  string `json:"size,omitempty"`
}

// Check reports what t is missing for p.
func (p Playbook) Check(t Target) error {
	if t.Project == "" || t.Name == "" {
		return fmt.Errorf("%s needs a project and a %s", p.ID, p.On)
	}
	for _, n := range p.Needs {
		if t.field(n) == "" {
			return fmt.Errorf("%s needs %s", p.ID, n)
		}
	}
	return nil
}

func (t Target) field(n string) string {
	switch n {
	case "key":
		return t.Key
	case "value":
		return t.Value
	case "host":
		return t.Host
	case "size":
		return t.Size
	}
	return ""
}

// CLI is the kuso command that runs p on t. A value the caller has to
// supply shows as <value>; a real value is never echoed into a command.
func (p Playbook) CLI(t Target) string {
	parts := []string{"kuso", "fix", string(p.ID), t.Project, t.Name}
	if t.Env != "" && t.Env != "production" {
		parts = append(parts, "--env", t.Env)
	}
	if t.Host != "" {
		parts = append(parts, "--host", t.Host)
	}
	if t.Key != "" {
		parts = append(parts, "--key", t.Key, "--value", "<value>")
	}
	if t.Size != "" {
		parts = append(parts, "--size", t.Size)
	}
	return strings.Join(parts, " ")
}

// MCP is the kuso-mcp `fix` tool call that runs p on t.
func (p Playbook) MCP(t Target) string {
	args := map[string]string{"playbook": string(p.ID), "project": t.Project, "target": t.Name}
	if t.Env != "" && t.Env != "production" {
		args["env"] = t.Env
	}
	if t.Host != "" {
		args["host"] = t.Host
	}
	if t.Key != "" {
		args["key"], args["value"] = t.Key, "<value>"
	}
	if t.Size != "" {
		args["size"] = t.Size
	}
	b, _ := json.Marshal(args)
	return "fix " + string(b)
}
