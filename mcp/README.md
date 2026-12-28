# kuso-mcp

A [Model Context Protocol](https://modelcontextprotocol.io) server for kuso. It lets MCP-speaking clients (Claude Code, Cursor, Claude Desktop) drive a kuso PaaS instance — list and describe apps, deploy, troubleshoot, manage secrets, etc.

50 tools registered: what needs attention and one-click fixes, cost estimates, projects, PR previews and branch environments, services, environments, domains, mounted files, addons, backups and point-in-time recovery, volumes, crons, builds, image deploys and promotion, waiting for a deploy, release rehearsals, rollback and undo, change requests and the recycle bin, env vars and secrets, logs, log search and the request log, diagnosis, one-shot runs, commands in a running pod, disposable sandboxes, read-only SQL, image vulnerabilities, config-as-code plan/apply, and `call_api` for any other operation in `/api/openapi.json`.

## Run

Releases carry `kuso-mcp-<os>-<arch>` next to the CLI, and `install-cli.sh` installs both. The shortest way in is the CLI, which passes on its own instance and login and fetches the matching kuso-mcp (checked against the release's signed checksums) when it isn't there:

```bash
claude mcp add kuso -- kuso mcp --read-only
```

From source:

```bash
export KUSO_URL=https://kuso.example.com
export KUSO_TOKEN=<your-api-token>
make build
./bin/kuso-mcp                 # full mode, stdio
./bin/kuso-mcp --read-only     # disables mutating tools
./bin/kuso-mcp --http 127.0.0.1:8765   # streamable HTTP at /mcp
```

### Hosted by the instance

Every kuso server answers MCP (streamable HTTP, stateless) at `<instance>/mcp`, so a client needs a URL and an API token, not this binary. `kuso mcp config` prints the config for Claude Code and Cursor.

- Send the token as `Authorization: Bearer …`. Cookies are ignored; other origins and foreign `Host` names are refused.
- The token decides what the tools may do. A `read` token and any token without a scope only read; `deploy` and `full` tokens limited to projects or environments can also change things. `?readonly=1` on the URL refuses every write.
- Each tool call becomes API requests with that token, run inside the server, so scopes, limits and audit rows are those of the API. Calls of writing tools are audited as `mcp.tool`.
- 240 requests a minute per token, 16 calls at a time per replica, no JSON-RPC batches. `KUSO_MCP_HTTP=off` on the server removes the endpoint.

### HTTP

With `--http` the server speaks streamable HTTP at `/mcp` (`/healthz` for probes). It needs only `KUSO_URL`: every request must carry a kuso API token (`Authorization: Bearer …`), which kuso checks, and every tool call uses that token. `KUSO_TOKEN` is ignored. Requests are stateless, so any number of replicas can sit behind a load balancer. There is no TLS; put it behind your ingress. Requests that reach it on a loopback address with another `Host` header are refused (DNS rebinding protection).

### stdio credentials

Env vars win when set (`KUSO_API_URL`, the name the CLI reads, is
accepted in place of `KUSO_URL`). When either is missing, kuso-mcp falls back to
the kuso CLI's config: the URL comes from `~/.kuso/kuso.yaml` (the
`currentInstance`, or the sole configured instance) and the token from
`~/.kuso/credentials.yaml` (written by `kuso login`). So on a machine
with a logged-in `kuso` CLI you can skip the env vars entirely; set
`KUSO_URL` to pick a non-current instance from a multi-instance config.

### Claude Code config (example)

```json
{
  "mcpServers": {
    "kuso": {
      "command": "/path/to/kuso-mcp",
      "args": ["--read-only"],
      "env": {
        "KUSO_URL": "https://kuso.example.com",
        "KUSO_TOKEN": "..."
      }
    }
  }
}
```

(The `env` block is optional if the machine has a logged-in `kuso` CLI —
see the credentials fallback above.)

**Read-only mode.** The example starts in `--read-only` on purpose: it
neither lists nor runs a mutating tool (apply, build, rollback, set_env,
set_secret, run, manage_addon, …) while leaving the whole read surface —
including `sql_query`, which the server runs in a read-only
transaction — available. That's the right default when the agent's job
is to investigate rather than to ship. To grant write access, remove
`"args": ["--read-only"]`. The flag lives in `args`; it is NOT settable
through `env`. Note the kuso token's own permissions still apply on
top — read-only mode narrows what the *tools* will do, not what the
token can. To limit the token itself, use a scoped one; it is the
recommended credential for an agent:

```bash
kuso token create --name mcp --access read            # investigate only
kuso token create --name mcp --access deploy --project shop
```

A `read` or `deploy` token is refused by the tools that need more:
`get_env`, `sql_query`, `set_env`, `run`, `exec`, config plan/apply.

## Tool surface

All tools are project-shaped (intent-grouped, not REST-mirrored). Registered today:

| Tool                | What it does |
| ------------------- | ------------ |
| `health`            | configured server URL and read-only flag; makes no call to the kuso server |
| `needs`             | what needs attention across projects, most urgent first, with the fix for each (read-only) |
| `fix`               | run a one-click fix `needs` named (mutating; without `confirm: true` it is a dry run) |
| `cost`              | monthly cost estimate from reserved CPU, memory and disk (read-only) |
| `list_projects`     | all projects |
| `describe_project`  | project + services + envs + addons in one call |
| `status`            | a project's environments and addons: state, reason, replicas, URL |
| `logs`              | recent output of running pods, or a search of the stored logs (`query`, `since`, `beforeId`) |
| `bootstrap_project` | create a project (mutating; `confirm: true`); `launch: true` with `repo_url` plans it from the code and, on confirm, applies the plan and starts the first build |
| `update_project`    | patch project fields, including branch environments and the idle-preview reclaim (mutating; `confirm: true`) |
| `list_previews`     | a project's PR previews and branch environments: URLs, last push, when each is removed |
| `add_service`       | add a service from a repo, an `image`, or as a worker (mutating; `confirm: true`) |
| `manage_addon`      | add, resize, delete or reattach an addon (mutating; `confirm: true`; delete and reattach also need `confirmName`, the addon name) |
| `subscribe_addon`   | mount or unmount an addon's connection Secret on a service; services with a subscription list only get a new addon once subscribed (mutating; `confirm: true`) |
| `get_env`           | a service's env vars, including addon `valueFrom` refs (read-only) |
| `set_env`           | upsert / remove individual env vars, same storage rules as `kuso env set`; unnamed keys are untouched; `env` scopes the write to one environment's overrides (mutating; `confirm: true`) |
| `set_secret`        | set secret-backed vars; `generate` has the server make a random value that never comes back (mutating; `confirm: true`) |
| `build`             | trigger a build, optionally for one `env` (mutating; `confirm: true`) |
| `deploy_image`      | deploy an image tag, or promote the image another environment runs (mutating; `confirm: true`) |
| `build_status`      | build state for a service, incl. promotion hold / not-promoted reason |
| `run`               | one-shot command in an `environment` of a service, production when empty (mutating; `confirm: true`) |
| `run_status`        | a run's phase and failure reason, to follow a `run` to completion (read-only) |
| `exec`              | one command in a running pod of a service (argv, no TTY): exit code, stdout, stderr; project admin, `confirm: true`; refused while `kuso.shell.disabled` is set |
| `plan`              | diff a kuso.yaml against live state (read-only) |
| `apply`             | reconcile kuso.yaml (mutating; `confirm: true` when the YAML sets `prune: true` or the plan has a destructive field change such as a dropped volume or domain — other creates/updates apply without it, so `plan` first). A service it creates from a repo starts its first build unless `noBuild: true` |
| `list_builds`       | recent builds for a service, newest first (read-only) |
| `wait`              | block until a change serves, or a build, run or backup job ends; FAILED carries the reason (read-only) |
| `undo`              | put back what the newest settings or variable change replaced (mutating; `confirm: true`; without it, names the change) |
| `requests`          | the ingress request log (read-only) |
| `manage_file`       | mount or remove one read-only config file in a service's containers (mutating; `confirm: true`) |
| `manage_volume`     | add, grow or remove a service's disk (mutating; `confirm: true`; remove also needs `confirmName`) |
| `rehearse_release`  | run a new image's release hook on a throwaway copy of the env's Postgres (mutating; `confirm: true`) |
| `list_rehearsals`   | rehearsals of a service; with `id`, duration, exit code, locks and hook output (read-only) |
| `rollback`          | re-point an env at a previous build's image (mutating; `confirm: true`) |
| `sql_tables`        | list an addon database's tables (read-only) |
| `sql_query`         | one read-only SELECT against an addon (read-only) |
| `get_vulnerabilities` | latest CVE scan + findings for a service or addon image (read-only) |
| `diagnose`          | why a service isn't up: failed build and fix, last crash, kube events (read-only) |
| `list_crons`        | crons; with `name`, one cron's runs and their output (read-only) |
| `manage_cron`       | add, edit, run or delete a cron (mutating; `confirm: true`; delete also needs `confirmName`) |
| `domain_status`     | DNS and certificate state per hostname (read-only) |
| `manage_domain`     | add or remove a hostname, one path of it, or a redirect (mutating; `confirm: true`; remove also needs `confirmName` and fails when the environment does not have the host) |
| `manage_environment` | create or delete a staging-style environment of the whole project or, with `service`, of one service; change the branch it deploys; password, maintenance page, settings of its own (mutating; `confirm: true`; delete also needs `confirmName`, and without `service` it lists what goes and needs `wholeProject: true`) |
| `list_backups`      | stored backups, recent backup/restore jobs, point-in-time recovery windows (read-only) |
| `manage_backup`     | run or restore a backup; turn point-in-time recovery on or off and restore to a time (mutating; `confirm: true`; restore also needs `confirmName`) |
| `manage_service`    | restart, stop, start, wake, scale, change settings with `set`, configure the deploy check, or delete (mutating; `confirm: true`). delete also needs `confirmName`; when environments run copies of the service, it refuses and names them until `withEnvironments: true`, whatever the server's version |
| `sandbox`           | disposable pod in one environment: create, list, exec, cp, extend, delete (mutating; delete needs `confirm: true`) |
| `change_requests`   | propose, list, show, approve or reject production changes that need a project admin (approve and reject need `confirm: true`) |
| `trash`             | list, restore or purge what is in the recycle bin (restore and purge need `confirm: true`; purge also needs `confirmName`) |
| `call_api`          | any operation in `/api/openapi.json` that no other tool covers (anything but GET needs `confirm: true`) |

### Left to `call_api`

These have no tool of their own, because an agent needs them rarely or a person should be the one doing them. Each is one `call_api` call away for a token that may make it:

- shared secrets, alerts, uptime checks, notification channels, metrics, error groups, volume backups, addon engine upgrades, renaming a service, deleting a project
- instance settings, users, roles, groups, tokens, invites, nodes and kuso updates: admin work, better done with the CLI or in the dashboard

Signing in, WebSockets (`kuso shell`, `kuso logs -f`, `kuso db pf`) and the web UIs of addons are refused by `call_api` too.

`--read-only` leaves every mutating tool out of the list and refuses it when called.

Every tool is annotated (`readOnlyHint`, `destructiveHint`, `idempotentHint`, title), so a client can allow the reads and ask before the rest. Results are text, sent once, capped at about 28 KB; a cut result ends in `[truncated: …]` and names the next page or how to narrow it.

## Layout

```
mcp/
├── main.go               # entrypoint: parses flags, builds server, stdio
├── http.go               # streamable HTTP with the caller's token
├── embed/                # the same tools for the kuso server's own /mcp
├── go.mod
├── Makefile
├── internal/
│   ├── config/           # KUSO_URL / KUSO_TOKEN (+ ~/.kuso fallback) / --read-only
│   ├── kusoclient/       # HTTP client for the kuso server REST API
│   ├── types/            # read-side resource shapes decoded from the API
│   └── tools/            # MCP tool implementations
└── README.md
```

Adding a new tool: create a `register<Name>` function in `internal/tools/` that calls `addTool` (annotations and result budget, `common.go`), call it from `Register()`, and define an args struct with jsonschema tags.

## Tests

Unit tests (httptest-driven, fast):

```bash
go test ./...
```

Integration tests (build the binary, spawn it, drive it via the MCP SDK over stdio):

```bash
go test -tags=integration ./...
```

The integration suite is the strongest local check we have short of a real kuso install — it catches tool-registration regressions, JSON shape bugs, transport wiring issues, env var handling, and the read-only flag plumbing.
