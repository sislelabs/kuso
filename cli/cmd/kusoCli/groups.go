// Command grouping for `kuso --help`.
//
// The CLI has ~50 top-level commands. Ungrouped, cobra prints them as one
// flat alphabetical wall where `alert` sits next to `apply` sits next to
// `audit` — nothing tells a newcomer (human or agent) which three commands
// they actually need to ship an app, or which ones are cluster-operator
// surface they should leave alone.
//
// Groups are assigned here rather than in each command's own file so the
// whole taxonomy is visible in one place. A command without a group lands
// under "Additional Commands"; TestEveryTopLevelCommandHasAHelpGroup fails.
package kusoCli

import "github.com/spf13/cobra"

// Group IDs. Ordered by how often you reach for them: the deploy loop
// first, then the things you configure once, then operator surface.
const (
	groupDeploy   = "deploy"
	groupInspect  = "inspect"
	groupData     = "data"
	groupConfig   = "config"
	groupAccess   = "access"
	groupPlatform = "platform"
	groupSetup    = "setup"
)

// registerCommandGroups declares the groups and assigns every top-level
// command to one. Commands are looked up by name so this stays decoupled
// from the init()-registration order in each file.
func registerCommandGroups(root *cobra.Command) {
	root.AddGroup(
		&cobra.Group{ID: groupDeploy, Title: "Deploy and roll back:"},
		&cobra.Group{ID: groupInspect, Title: "See what's running:"},
		&cobra.Group{ID: groupData, Title: "Databases and backups:"},
		&cobra.Group{ID: groupConfig, Title: "Projects, variables and domains:"},
		&cobra.Group{ID: groupAccess, Title: "People and access:"},
		&cobra.Group{ID: groupPlatform, Title: "Servers (admins):"},
		&cobra.Group{ID: groupSetup, Title: "Sign in and set up:"},
	)

	assign := map[string]string{
		// The deploy loop — what you use every day.
		"build":       groupDeploy,
		"redeploy":    groupDeploy,
		"run":         groupDeploy,
		"dev":         groupDeploy,
		"apply":       groupDeploy,
		"service":     groupDeploy,
		"environment": groupDeploy,
		"cron":        groupDeploy,
		"mcp":         groupSetup,
		"revision":    groupDeploy,
		"launch":      groupDeploy,
		"session":     groupDeploy,
		"deploy":      groupDeploy,
		"promote":     groupDeploy,
		"rollout":     groupDeploy,
		"release":     groupDeploy,
		"fix":         groupDeploy,
		"staged":      groupDeploy,
		"sandbox":     groupDeploy,
		"setup":       groupSetup,

		// Finding out what's going on.
		"status":        groupInspect,
		"logs":          groupInspect,
		"requests":      groupInspect,
		"get":           groupInspect,
		"shell":         groupInspect,
		"doctor":        groupInspect,
		"health":        groupInspect,
		"incident":      groupInspect,
		"uptime":        groupInspect,
		"alert":         groupInspect,
		"audit":         groupInspect,
		"notifications": groupInspect,
		"usage":         groupInspect,
		"needs":         groupInspect,
		"exec":          groupInspect,
		"cp":            groupInspect,
		"cost":          groupInspect,
		"capacity":      groupInspect,
		"vulns":         groupInspect,
		"deps":          groupInspect,

		// Databases, caches, queues, and their backups.
		"db":             groupData,
		"backup":         groupData,
		"restore":        groupData,
		"addon-backup":   groupData,
		"marketplace":    groupData,
		"instance-addon": groupData,
		"instance-pg":    groupData,

		// Per-project configuration.
		"project":       groupConfig,
		"env":           groupConfig,
		"env-group":     groupConfig,
		"secret":        groupConfig,
		"shared-secret": groupConfig,
		"domains":       groupConfig,
		"trash":         groupConfig,
		"drain":         groupConfig,
		"registry":      groupConfig,
		"request":       groupAccess,

		// Who can do what.
		"user":   groupAccess,
		"group":  groupAccess,
		"role":   groupAccess,
		"invite": groupAccess,
		"token":  groupAccess,

		// Cluster-operator surface. NOTE: there is no top-level
		// "instance" or "grant" command — instances are managed via
		// `remote`, and grants nest under `project grant`. Entries for
		// them here would be silent no-ops (the loop below matches on
		// cmd.Name()), so don't add them back.
		"node":            groupPlatform,
		"instance-config": groupPlatform,
		"instance-secret": groupPlatform,
		"incident-agent":  groupPlatform,
		"upgrade":         groupPlatform,
		"ssh-key":         groupPlatform,
		"remote":          groupPlatform,

		// First-run and session.
		"login":    groupSetup,
		"logout":   groupSetup,
		"init":     groupSetup,
		"github":   groupSetup,
		"import":   groupSetup,
		"migrate":  groupSetup,
		"api":      groupSetup,
		"version":  groupSetup,
		"whoami":   groupSetup,
		"commands": groupSetup,

		"self-update": groupSetup,
	}

	for _, c := range root.Commands() {
		if id, ok := assign[c.Name()]; ok {
			c.GroupID = id
		}
	}
	// cobra adds these two itself, at Execute.
	root.SetHelpCommandGroupID(groupSetup)
	root.SetCompletionCommandGroupID(groupSetup)
}
