---
name: kuso
description: Use when working in a project deployed to kuso (a self-hosted Kubernetes PaaS) — any time the user mentions deploys, builds, logs, env vars, secrets, addons (postgres/redis/valkey/mongodb/rabbitmq/clickhouse/redpanda/s3/nats/…), addon subscriptions, staging/preview/PR environments, branch tracking, domains, release hooks, migrations, docker-compose import, marketplace apps, sleeping/stopped pods, callback webhooks, backups, or anything related to their kuso instance. Covers the kuso CLI surface, the deploy lifecycle, env-var `${{ }}` reference syntax, and the standard debugging playbook.
allowed-tools: Bash(kuso:*), Bash(curl:*), Bash(awk:*), Bash(ssh:*), Read, Edit, Write, Grep, Glob
---

# kuso — operating a project on this PaaS

This project is deployed via [kuso](https://github.com/sislelabs/kuso), a self-hosted Kubernetes PaaS. The user has a `kuso` CLI on their PATH and a logged-in session. **Always drive operations through `kuso`, not raw `kubectl`**: the CLI goes through the same auth and permission layers users hit, so what you see is what they see.

This skill is current to **v0.64.0**. Run `kuso version` to see what's on the user's machine. The CLI updates itself and this skill once a day in the background; `kuso self-update` does it now, `KUSO_AUTO_UPDATE=0` turns it off (`references/setup.md`).

## Read only what the task needs

Details are in `references/`, next to this file. Open the one that matches and skip the rest. `kuso <command> --help` is the authority on flags.

| Task | Read |
|---|---|
| Query prod data, run code or a local script in a pod, local tools against a remote DB, wait for a push, prod is down | `references/recipes.md` |
| Set env vars or secrets, `${{ }}` references, an addon's variables missing, build-time values | `references/env-vars.md` |
| Databases and other addons: connection keys, queries, TLS, pooler, public access | `references/addons.md` |
| Backups, restore, point-in-time recovery | `references/backups.md` |
| Is anything wrong (`kuso needs`), one-click fixes, cost, disks filling up | `references/needs.md` |
| An editor needs a production change approved (`kuso request`), undo a delete (`kuso trash restore`) | `references/requests-and-trash.md` |
| A build or service is failing, "not working", safe edits | `references/debugging.md` |
| How a push becomes a deploy, release hooks and migrations, wait-for-CI, PR previews | `references/deploys.md` |
| Create a project, service or staging environment | `references/create.md` |
| kuso.yml, `kuso apply`, docker-compose import | `references/config-as-code.md` |
| Sleep, stop, maintenance page, passwords, settings one environment keeps (overrides), scaling, request limits | `references/runtime.md` |
| Cron jobs | `references/crons.md` |
| A disposable pod to run commands or tests in | `references/sandboxes.md` |
| Domains, DNS, certificates | `references/domains.md` |
| Alerts, uptime checks, log and metrics drains | `references/observability.md` |
| CVE findings, a `vuln-blocked` build | `references/vulnerabilities.md` |
| Dependency bump PRs (Renovate): red bumps to fix, opting out, the instance switch | `references/deps.md` |
| One-click apps | `references/marketplace.md` |
| Login, which identity the CLI uses (a repo's agent token, `KUSO_AS_ME=1`), MCP server, `-o json`, error codes, what needs `--yes` | `references/setup.md` |
| A command you don't see here | `references/commands.md` |
| Users, tokens, roles, nodes, platform settings | `references/admin.md` |

## Mental model

- **Project**: the top-level grouping. One repo or many; one base domain.
- **Service**: one deployable app. Has a runtime (`dockerfile`, `nixpacks`, `static`, `worker`, `image`), a port, env vars.
- **Environment**: one running instance of a service. Every service has `production`; PR previews and named envs (`staging`) are extra. A named env tracks a git branch and by default has its own databases, but **starts with production's secret values**.
- **Addon**: a managed datastore. It writes a `<project>-<addon>-conn` Secret that kuso injects into the services subscribed to it, so you do NOT set `DATABASE_URL` by hand. A service with a subscription list, or the same variables already, gets a new addon only by `kuso project addon subscribe`.
- **Build**: compiles a commit into an image and, when the release hook passes, promotes it to the environments that track its branch.
- **Deploy = push.** A push or merge to a tracked branch builds and rolls out by itself. **A merge to the production branch is already a production deploy; run nothing.** `kuso build trigger` is for out-of-band rebuilds only.
- **Release hook**: a command (migrations) run against the new image before it is promoted. If it fails, the last green image keeps serving.
- **kuso.yml**: optional config as code. Prefer imperative commands unless the project already uses it.

## Rules

1. **Look before you change**: `kuso status <p>`, `kuso build why`, `kuso service crash|events`. Say what you will change on production before doing it.
2. **Staging is `--env staging`, everywhere.** Without `--env`, `kuso env set` reaches every environment except one made by kuso.yml or `kuso environment create` (`references/create.md`). For an environment made by `kuso environment create`, every command that takes a service takes `--env`. For one made by `kuso environment add`, only the commands whose `--help` lists `--env` do; `service set --env` changes only the image, and its other settings go through `kuso environment override <p> <svc> --env <env> --set <field>=<value>` (`references/runtime.md`).
3. **Read data with `kuso db sql`, change it with a migration** (release hook, or `kuso run`). `kuso run` uses production's real secrets unless you pass `--env`.
4. **Never paste a credential into a command.** A value that only has to be random (JWT_SECRET) you never see: `kuso secret generate <p> <s> KEY`. Others go through stdin (`secret set … -`, `login --token -`, `login --password-stdin`, `registry login --password-stdin`). Addon credentials are already in the pod's environment.
5. **`--purge-data`, `prune: true`, `db row`, restores and deletes are irreversible or close to it.** Only when the user asked for that, by name. Run `kuso apply --dry-run` before every `kuso apply` and read each delete line.
6. **A change is done when it serves.** Wait with the CLI, never a poll loop: after `git push`, `kuso build wait <p> <s> --commit $(git rev-parse HEAD)`; else `build trigger --follow`, `build wait`, `rollout wait` (after anything else; or `--wait` on the command), `run --follow`, `cron run --wait`. Non-zero means it failed, with the reason. A build superseded by a newer push is followed to the newer build, which ships the change too. Once a change serves, these also wait out the 2-minute deploy check, so a fresh service takes 2–4 minutes: give the call that long, or pass `--no-verify` to return as soon as it serves.
7. **Destructive commands need `--yes` when there is no terminal.** They refuse with exit 1 and say so; nothing runs half way.
8. **Script with `-o json`.** Errors are one object on stderr (`{"ok": false, "error", "code", "status"}`). Never scrape ids out of prose.
9. **Your changes are an undoable session.** Run by Claude Code, Cursor or Codex, the CLI labels each change with this conversation (`claude-code:<conversation>`), so `kuso session list` shows them and `kuso session undo` takes back their setting and variable changes. What it created stays: undo prints the delete command for each. Set `KUSO_SESSION=<agent>:<task>` to name it yourself.
10. A command that prints success and did something else is a kuso bug. Report it; don't work around it with `kubectl`.

## Argument shapes that differ

| Command | Shape |
|---|---|
| `run` | argv after `--`: `kuso run <p> <s> -- sh -c '…'` |
| `cron add`, `cron add-command` | `--cmd '<command line>'`; shell syntax is stored as `sh -c '…'` and the stored argv is printed |
| `service set/add --release-cmd` | same as `--cmd` |
| `service set --command` | one command line, or repeated once per argv word; `''` clears |
| `env set` | `KEY=VALUE …`, `--env <name>` for one environment |
| `secret set` | `<p> <s> KEY [VALUE]`, VALUE `-` = stdin; without `--env` it reaches production, not staging copies or previews (the output names them) |
| `shared-secret set` | one `KEY=value` per call |
| `cron run`, `cron runs`, `cron logs` | `<p> <name>` for a project cron, `<p> <service> <name>` for a service cron |
| `logs search` | the text is `--q "…"` (or `-q`), not positional; at least 3 characters; repeat it for lines with any of up to 10 texts |
| `environment delete` | the full name from `kuso environment list` (`<project>-<service>-<env>`) |
| `revision list` | `<p> service <name>` (kind first) |

`accepts N arg(s), received M` means the shape is wrong.

## Everyday commands

```bash
kuso doctor                                     # login, DNS, reachability, webhooks
kuso get projects
kuso status <p>                                 # services, URLs, state + reason, last build, addons

# Look
kuso logs <p> <s> [-f] [--env staging]          # running pods
kuso logs <p> <s> --env run:<run>               # a one-shot run; --build <id> for a build
kuso logs search <p> [<s>] --q "ECONNREFUSED" --since 24h   # stored logs: dead pods, crons, every env
kuso build list <p> <s>;  kuso build why <p> <s>
kuso service errors|crash|events|pods|metrics <p> <s>
kuso env list <p> <s>                           # values masked
kuso db tables|sql <p> <addon> ["SELECT …"]     # read-only

# Change
kuso env set <p> <s> KEY=val [--env staging]
kuso secret set <p> <s> KEY -                   # value on stdin
kuso build trigger <p> <s> [--env staging] --follow   # until it serves, or why not
kuso build rollback <p> <s> --previous --yes    # undo a bad deploy
kuso revision undo <p> <s> --dry-run            # undo the newest config change; again re-applies it
kuso service restart <p> <s>
kuso run <p> <s> [--env staging] --follow -- <cmd>
kuso cron run <p> <s> <name> --wait
kuso domains add <p> <s> app.example.com;  kuso domains status <p> <s>
kuso addon-backup run <p> <addon> --wait
kuso project service set <p> <s> --replicas 2 --max-replicas 4   # minimum 1; for none use service stop or sleep

kuso api GET projects/<p>/…                     # any endpoint without a command
```

## When something is broken

1. `kuso status <p>`: every environment has a state and a reason. `Rollout failing` means the new version fails while the previous one still serves.
2. Build failed: `kuso build why <p> <s>` names the cause and the fix.
3. Pod keeps dying or won't start: `kuso service crash <p> <s>`, then `kuso service events <p> <s>`.
4. Running but wrong: `kuso logs search`, `kuso service errors --since-deploy`, `kuso env list`.
5. Undo first when production is down: `kuso build rollback --previous` for a deploy, `kuso revision undo` for a config change.

Frequent causes: the app ignores `$PORT`; a build step needs a secret (secrets exist at runtime only, so move it to a release hook); a `${{ addon.KEY }}` with the wrong key name (there is no `${{ db.URL }}`; postgres is `DATABASE_URL`); the service isn't subscribed to the addon; a migration in the entrypoint instead of a release hook.

## Best practices

- Put schema changes in a release hook (`service set --release-cmd`), not in the entrypoint or the build.
- Subscribe each service only to the addons and shared secrets it needs; a public frontend usually needs none.
- Give an agent its own token: `kuso setup agent --project <p>` (changes outside production). To read production data, `kuso setup agent --project <p> --env production --access read` (its token has `--data`): `kuso db sql` in a read-only transaction and plain variable values, no secrets, no changes. A plain `kuso token create --access read` token gets neither unless created with `--data`.
- Take a backup before anything destructive, and check `kuso backup health`.
- Don't leave `public-tcp` on: it is an internet port guarded only by the database password.
- Prefer a named environment over testing in production.

## When not to use kuso

For non-kuso pods or raw cluster state, `kubectl` is fine, but the user's machine usually has no kubeconfig. When a feature has no command, use `kuso api PATCH …`, which handles auth; that is the sanctioned path.
