---
name: mcp-development
description: Use when touching mcp/ — adding or changing a kuso-mcp tool, designing tool shapes, or debugging the MCP integration with Claude Code.
---

# kuso-mcp development

`kuso-mcp` is the Model Context Protocol server that lets agents drive a kuso PaaS. It speaks MCP over stdio (or streamable HTTP with `--http`, where each request carries the caller's own kuso token) and calls the kuso server REST API under the hood.

## Layout

```
mcp/
├── main.go                  # entrypoint, stdio
├── http.go                  # --http: stateless streamable HTTP
├── embed/                   # imported by server-go for <instance>/mcp
├── go.mod                   # module: github.com/sislelabs/kuso/mcp
├── Makefile                 # build, test, vet, run, clean
├── internal/
│   ├── config/              # KUSO_URL / KUSO_TOKEN (falls back to the kuso CLI login) / --read-only
│   │   ├── config.go
│   │   └── config_test.go
│   ├── kusoclient/          # HTTP wrapper for kuso server REST API
│   │   └── client.go
│   ├── types/               # shared request/response types
│   └── tools/               # one file per verb group (projects.go, env.go, ...);
│                            #   tools.go registers them and holds the server
│                            #   Instructions; common.go has addTool, the
│                            #   annotations and the byte budgets
└── README.md
```

The SDK is [`github.com/modelcontextprotocol/go-sdk`](https://github.com/modelcontextprotocol/go-sdk) v1.6+. Requires Go 1.25+ (`go 1.25.0` in `go.mod`).

## Tool design rules

Every tool follows these. `surface_test.go` checks what it can: annotations, read-only refusal, result size.

1. **Intent-grouped, not REST-mirrored.** Wrong: `get_project`, `get_project_services`, `get_project_envs`. Right: `describe_project` returns all of that in one call. Wrong: `delete_addon`, `add_addon`, `update_addon`. Right: `manage_addon(project, action, …)` with one entrypoint per resource.

2. **Composite tools beat chains.** `describe_project(name)` rolls up project metadata + services + environments + addons in one response. `status` and `logs` (in `observe.go`) bundle runtime state the same way. Agents make worse decisions when they have to chain three tools to inspect a project.

3. **One payload, bounded.** Register through `addTool` (`common.go`), never `mcp.AddTool`. Results are text; `structured: true` adds structuredContent for small fixed-size results only, so nothing big is sent twice. No output schemas: they were half of what a client loads up front. Trim lists and logs with `listText`/`headLines`/`tailLines` to `maxBodyBytes`, and say what was cut and how to get it (`offset`, a cursor). Clip single values with `clip`.

   **Annotate.** `effect` is `reads`, `adds` or `overwrite`; a test checks that it matches what the tool sends and that `confirm` exists exactly on the writers. Put reads and writes of one resource in separate tools (`list_crons` / `manage_cron`), so a client can allow the read.

4. **Destructive operations require an explicit `confirm: true` arg.** This is enforced in the tool itself, not the SDK. Examples: `run`, `manage_addon(action="delete")`, and `apply` when the YAML prunes or the plan has a destructive change.

5. **Honor `--read-only`.** Mutating tools start with `refuseMutation`, which checks the flag and `confirm`. Read tools can ignore it.

6. **A description says when another tool fits better.** Example: `logs` sends "why is it failing" to `diagnose`. State what the tool does, its limits and what it leaves out, in plain sentences. No worked examples or capitalised urgency: current models follow a description literally, and every client pays for its bytes.

## Adding a new tool

1. Create or extend a file in `internal/tools/` named after the verb group (e.g. `projects.go`, `env.go`, `observe.go`).
2. Define an args struct with `json:""` and `jsonschema:""` tags. The jsonschema tag is the description the agent sees (it must not start with `word=`).
3. Return text with `textResult`; a result struct only when `structured: true`.
4. Write a `register<Name>(server, client)` function that calls `addTool`. Mutating tools start with `refuseMutation`.
5. Call your `register<Name>` from `Register()` in `tools.go`.
6. Write a test in the same package (table-driven, hits a stub HTTP server).

Example:

```go
addTool(server, toolOpts{title: "Domain DNS and TLS", effect: reads}, &mcp.Tool{
    Name:        "domain_status",
    Description: "...",
}, func(ctx context.Context, _ *mcp.CallToolRequest, args domainStatusArgs) (*mcp.CallToolResult, struct{}, error) {
    ...
    return textResult(head + listText(lines, "how to get the rest")), struct{}{}, nil
})
```

`surface_test.go` runs every tool: annotations, read-only refusal, result size and fence, and the total size of the definitions (under 54.5 KB; past it, fold tools together instead of raising the limit). Update the tool count in `mcp/README.md`; a test compares it.

## Local testing

Bring up a local MCP client, e.g. with the SDK's `CommandTransport`, or wire `kuso-mcp` into Claude Code (see README). The fastest smoke test is the `health` tool — it doesn't need a running kuso server, just env vars set.

```bash
KUSO_URL=https://example.com KUSO_TOKEN=fake make run
# then issue: tools/list, then tools/call name=health
```

## Why a separate module?

`mcp/` is a separate Go module from `cli/` for two reasons:
- Different dependency surface — the MCP SDK is heavy and `cli/` doesn't need it. (`server-go` imports `mcp/embed`; `mcp/` must not import `server-go`.)
- Different release cadence — MCP tool changes ship fast; CLI changes are user-facing and want more care.

The two modules can still share types via a future shared `internal/` package promoted to the repo root if duplication becomes painful. For now, prefer copying small types over premature sharing.
