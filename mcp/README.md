# kuso-mcp

A [Model Context Protocol](https://modelcontextprotocol.io) server for kuso. It lets MCP-speaking clients (Claude Code, Cursor, Claude Desktop) drive a kuso PaaS instance — list and describe apps, deploy, troubleshoot, manage secrets, etc.

**Status:** pre-release and unversioned (`make ship` doesn't build it; unstamped binaries report their VCS revision), but functional: 24 tools registered covering project bootstrap, services, addons, builds, env/secrets, logs, status, one-shot runs, rollback, addon SQL, image vulnerability findings, and config-as-code plan/apply.

## Run

Build and run:

```bash
export KUSO_URL=https://kuso.example.com
export KUSO_TOKEN=<your-api-token>
make build
./bin/kuso-mcp                 # full mode
./bin/kuso-mcp --read-only     # disables mutating tools
```

Env vars win when set (`KUSO_API_URL`, the name the CLI reads, is
accepted in place of `KUSO_URL`). When either is missing, kuso-mcp falls back to
the kuso CLI's config: the URL comes from `~/.kuso/kuso.yaml` (the
`currentInstance`, or the sole configured instance) and the token from
`~/.kuso/credentials.yaml` (written by `kuso login`). So on a machine
with a logged-in `kuso` CLI you can skip the env vars entirely; set
`KUSO_URL` to pick a non-current instance from a multi-instance config.

The server speaks MCP over stdio. Wire it up in your client by pointing at the `kuso-mcp` binary.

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
refuses every mutating tool (apply, build, rollback, set_env,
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
`get_env`, `sql_query`, `set_env`, `run`, config plan/apply.

## Tool surface

All tools are project-shaped (intent-grouped, not REST-mirrored). Registered today:

| Tool                | What it does |
| ------------------- | ------------ |
| `health`            | smoke test: server reachability + read-only flag |
| `list_projects`     | all projects |
| `describe_project`  | project + services + envs + addons in one call |
| `status`            | runtime rollup for a project/service |
| `logs`              | fetch service logs |
| `bootstrap_project` | create a project (mutating; `confirm: true`) |
| `update_project`    | patch project fields (mutating; `confirm: true`) |
| `add_service`       | add a service (mutating; `confirm: true`) |
| `manage_addon`      | add / delete addons (mutating; `confirm: true`; delete also needs `confirmName` equal to the addon name) |
| `subscribe_addon`   | mount or unmount an addon's connection Secret on a service; services with a subscription list only get a new addon once subscribed (mutating; `confirm: true`) |
| `get_env`           | a service's env vars, including addon `valueFrom` refs (read-only) |
| `set_env`           | upsert / remove individual env vars, same storage rules as `kuso env set`; unnamed keys are untouched; `env` scopes the write to one environment's overrides (mutating; `confirm: true`) |
| `set_secret`        | set secret-backed vars (mutating; `confirm: true`) |
| `build`             | trigger a build, optionally for one `env` (mutating; `confirm: true`) |
| `build_status`      | build state for a service, incl. promotion hold / not-promoted reason |
| `run`               | one-shot Job in a service's context (mutating; `confirm: true`) |
| `run_status`        | a run's phase and failure reason, to follow a `run` to completion (read-only) |
| `plan`              | diff a kuso.yaml against live state (read-only) |
| `apply`             | reconcile kuso.yaml (mutating; `confirm: true` when the YAML sets `prune: true` or the plan has a destructive field change such as a dropped volume or domain — other creates/updates apply without it, so `plan` first) |
| `list_builds`       | recent builds for a service, newest first (read-only) |
| `rollback`          | re-point an env at a previous build's image (mutating; `confirm: true`) |
| `sql_tables`        | list an addon database's tables (read-only) |
| `sql_query`         | one read-only SELECT against an addon (read-only) |
| `get_vulnerabilities` | latest CVE scan + findings for a service or addon image (read-only) |

`--read-only` disables every mutating tool.

## Layout

```
mcp/
├── main.go               # entrypoint: parses flags, builds server, wires transports
├── go.mod
├── Makefile
├── internal/
│   ├── config/           # KUSO_URL / KUSO_TOKEN (+ ~/.kuso fallback) / --read-only
│   ├── kusoclient/       # HTTP client for the kuso server REST API
│   ├── types/            # read-side resource shapes decoded from the API
│   └── tools/            # MCP tool implementations
└── README.md
```

Adding a new tool: create a `register<Name>` function in `internal/tools/`, call it from `Register()`, define an args struct (with jsonschema tags) and a result struct.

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
