package github

import (
	"context"
	"fmt"
	"sort"

	gogithub "github.com/google/go-github/v66/github"
)

// RequiredInstallationPermissions are the permissions kuso needs that an
// App created from an older manifest may lack: commit statuses on every
// build, checks for the wait-for-CI gate, and issues for the Renovate
// deps runs. Editing the App's
// permissions on GitHub doesn't apply them until each installation
// accepts, so the installation is what gets checked.
var RequiredInstallationPermissions = map[string]string{
	"statuses": "write",
	"checks":   "read",
	"issues":   "read",
}

// PermissionGap is one installation missing required permissions,
// rendered as "<permission>:<level>" in sorted order.
type PermissionGap struct {
	InstallationID int64    `json:"installationId"`
	Account        string   `json:"account"`
	Missing        []string `json:"missing"`
}

// InstallationPermissionGaps lists every installation whose granted
// permissions fall short of RequiredInstallationPermissions.
func (c *Client) InstallationPermissionGaps(ctx context.Context) ([]PermissionGap, error) {
	cli := c.App()
	out := []PermissionGap{}
	page := 1
	for {
		insts, resp, err := cli.Apps.ListInstallations(ctx, &gogithub.ListOptions{Page: page, PerPage: 100})
		if err != nil {
			return nil, fmt.Errorf("github: list installations: %w", err)
		}
		for _, ins := range insts {
			missing := missingPermissions(ins.GetPermissions(), RequiredInstallationPermissions)
			if len(missing) > 0 {
				out = append(out, PermissionGap{
					InstallationID: ins.GetID(),
					Account:        ins.GetAccount().GetLogin(),
					Missing:        missing,
				})
			}
		}
		if resp == nil || resp.NextPage == 0 {
			return out, nil
		}
		page = resp.NextPage
	}
}

// depsPermissions are what a dependency run needs: the ones MintDepsToken
// asks for (GitHub refuses the whole token if one isn't granted), and
// statuses:write, without which kuso's deploy check never reaches its PRs.
var depsPermissions = map[string]string{
	"contents":      "write",
	"pull_requests": "write",
	"statuses":      "write",
	"checks":        "read",
	"issues":        "read",
}

// MissingDepsPermissions lists what installationID lacks for dependency
// runs, as "<permission>:<level>"; empty = nothing.
func (c *Client) MissingDepsPermissions(ctx context.Context, installationID int64) ([]string, error) {
	ins, _, err := c.App().Apps.GetInstallation(ctx, installationID)
	if err != nil {
		return nil, fmt.Errorf("github: get installation %d: %w", installationID, err)
	}
	return missingPermissions(ins.GetPermissions(), depsPermissions), nil
}

func missingPermissions(p *gogithub.InstallationPermissions, required map[string]string) []string {
	granted := map[string]string{
		"contents":      p.GetContents(),
		"pull_requests": p.GetPullRequests(),
		"statuses":      p.GetStatuses(),
		"checks":        p.GetChecks(),
		"issues":        p.GetIssues(),
	}
	var missing []string
	for perm, level := range required {
		if !permissionCovers(granted[perm], level) {
			missing = append(missing, perm+":"+level)
		}
	}
	sort.Strings(missing)
	return missing
}

func permissionCovers(granted, want string) bool {
	switch want {
	case "read":
		return granted == "read" || granted == "write" || granted == "admin"
	case "write":
		return granted == "write" || granted == "admin"
	default:
		return granted == want
	}
}
