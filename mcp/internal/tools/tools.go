// Package tools registers the MCP tool surface on a kuso-mcp server.
//
// Current tool surface:
//
//   health             smoke test (no HTTP)
//   list_projects      list every project rolled up
//   describe_project   one project with services / envs / addons
//   bootstrap_project  create a new project (mutating)
//   update_project     edit a project (mutating)
//   add_service        add a service to a project (mutating)
//   manage_addon       add | delete an addon (mutating)
//   subscribe_addon    mount / unmount addon conn Secrets on a service (mutating)
//   plan               dry-run apply: diff a desired-state kuso.yml
//                      against the live project (read-only)
//   apply              apply a desired-state kuso.yml (mutating)
//   build              trigger a build of a service (mutating)
//   build_status       newest build's status for a service (read-only)
//   get_env            a service's env vars incl. valueFrom refs (read-only)
//   set_env            upsert/remove individual env vars (mutating)
//   set_secret         upsert one secret key on a service (mutating)
//   logs               tail or search a service's logs (read-only)
//   status             a project's runtime rollup (read-only)
//   run                fire a one-shot task pod against a service
//                      (migrations, seeds, scripts) — mutating
//   run_status         a run's phase + failure reason (read-only)
//   list_builds        recent builds for a service (read-only)
//   rollback           re-point an env at a previous build's image
//                      (mutating) — so an agent can UNDO a deploy
//                      without switching to the CLI mid-incident
//   sql_tables         list an addon database's tables (read-only)
//   sql_query          run one read-only SELECT against an addon
//                      (read-only; server enforces a read-only tx)
//   diagnose           why a service isn't up: failed build + fix, last
//                      crash, kube events (read-only)
//   list_crons         crons, one cron's runs and their output (read-only)
//   manage_cron        add | edit | run | delete a cron (mutating)
//   domain_status      DNS + certificate state per hostname (read-only)
//   manage_domain      add | remove a hostname (mutating)
//   manage_environment create | delete an environment (mutating)
//   list_backups       stored backups + backup/restore jobs (read-only)
//   manage_backup      run | restore a backup (mutating)
//   manage_service     restart | stop | start | wake | scale (mutating)
//   get_vulnerabilities latest CVE scan + findings for a service or
//                      addon image (read-only)
//
// With apply + build + status + logs an agent can drive a deploy
// end-to-end (init/author kuso.yml → apply → build → status → logs)
// without ever shelling out to the kuso CLI or kubectl.
//
// All mutating tools are refused in --read-only.

package tools

import (
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/sislelabs/kuso/mcp/internal/config"
	"github.com/sislelabs/kuso/mcp/internal/kusoclient"
)

// Register attaches every kuso-mcp tool to server.
func Register(server *mcp.Server, cfg *config.Config) {
	client := kusoclient.New(cfg)

	registerHealth(server, client)
	registerListProjects(server, client)
	registerDescribeProject(server, client)
	registerBootstrapProject(server, client)
	registerUpdateProject(server, client)
	registerAddService(server, client)
	registerManageAddon(server, client)
	registerSubscribeAddon(server, client)
	registerPlan(server, client)
	registerApply(server, client)
	registerBuild(server, client)
	registerGetEnv(server, client)
	registerSetEnv(server, client)
	registerSetSecret(server, client)
	registerLogs(server, client)
	registerStatus(server, client)
	registerRun(server, client)
	registerRollback(server, client)
	registerDB(server, client)
	registerDiagnose(server, client)
	registerCrons(server, client)
	registerDomains(server, client)
	registerEnvironments(server, client)
	registerBackups(server, client)
	registerManageService(server, client)
	registerVulns(server, client)
}
