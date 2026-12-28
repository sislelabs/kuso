# kuso

**Self-hosted, agent-native PaaS on real Kubernetes.**
Push to deploy. Sleep when idle. Drive it from a dashboard, a CLI, an MCP server — or let your AI agent run the whole thing.

[![Latest release](https://img.shields.io/github/v/release/sislelabs/kuso)](https://github.com/sislelabs/kuso/releases)
[![License: AGPL-3.0](https://img.shields.io/badge/license-AGPL--3.0-blue)](./LICENSE)

---

## What is kuso?

kuso is a **single-tenant** Kubernetes-native PaaS — one team per cluster, like [Coolify](https://coolify.io/), but Kubernetes-native and built for the age of AI agents. Connect a GitHub repo, and every push builds, migrates, and rolls a zero-downtime deploy with a real Let's Encrypt cert. Idle services scale to zero and wake on the next request. Postgres, Redis, ClickHouse, Kafka-compatible Redpanda and more are one command away, with credentials injected straight into your pods.

Underneath, it's honest Kubernetes: `KusoProject`, `KusoService`, `KusoEnvironment`, `KusoAddon`, `KusoBuild`, `KusoCron`, and `KusoRun` are real CRDs. GitOps works. `kubectl edit` works. When the abstraction leaks, you're on familiar ground — not trapped inside someone's proprietary control plane.

```bash
kuso project create shop --repo https://github.com/you/shop --domain shop.example.com
kuso project addon add shop db --kind postgres --version 16
kuso project service add shop web --runtime dockerfile --port 3000   # starts the first build
kuso build list shop web           # every push to main after this auto-deploys
kuso logs shop web -f
```

The service is served at `web.shop.example.com`: each service gets `<service>.<project domain>`, and a service named the same as the project (`shop`) gets the bare `shop.example.com`. Point an A record for that host (or `*.shop.example.com`) at the same IP as your kuso domain.

## Why kuso?

- **Agent-native, not bolted on.** Every UI action has a typed CLI command (`-o json` on all but the streaming ones, errors included) and a first-party MCP server. There's a [drop-in Claude Code skill](./skills/kuso/) that teaches an agent the full operating surface — deploy, debug, migrate, backup — so "fix the failing deploy" is a one-line request.
- **Deploy = push.** GitHub webhooks drive builds; a merge to `main` *is* the production deploy. Release hooks run your migrations as a gated Job before the new image is promoted — a failed migration never takes down running pods.
- **Environments that match how teams work.** PR previews with cloned, seeded, isolated databases. Long-lived `staging`/`qa` envs that track their own branch and auto-deploy on push. Per-env config overrides that can't rewrite production.
- **Sleep, wake, stop.** Idle services scale to zero and wake on the next request via the activator. Payment-webhook paths can pin a service warm. Or hard-stop a service (or a whole project) — deliberately off, with a clean "stopped" page, until you say otherwise.
- **Managed addons with batteries.** Postgres (optionally HA via CloudNativePG — 3 replicas, ~30s failover), Redis/Valkey, MySQL, MongoDB, RabbitMQ, ClickHouse, Redpanda (Kafka API), NATS, S3-compatible storage, Meilisearch, Mailpit. Connection secrets auto-inject; per-service subscriptions keep DB creds out of your public frontend; scheduled and on-demand backups included.
- **A marketplace for the usual suspects.** `kuso marketplace deploy n8n --set host=n8n.example.com` — 45 apps including Gitea, Metabase, n8n, Obsidian LiveSync, Plausible, Umami, Uptime Kuma, Vaultwarden, rendered into ordinary kuso services you manage like everything else.
- **Self-healing, not just self-hosting.** `kuso doctor` diagnoses first-run setup (DNS, TLS, webhook delivery). `kuso health` flags stuck helm releases and drift cluster-wide, with one-command remediation. Failed builds come back with a classified cause and a suggested fix (`kuso build why`), not a raw log dump.
- **Zero-downtime self-update.** Each instance checks GitHub for new releases. When one is out, Settings → Updates shows an Update button once the release is a day old (`KUSO_UPDATE_MIN_AGE_HOURS`), and `kuso upgrade` does the same from the CLI (it upgrades the server, not the CLI, and asks before starting): an in-cluster Job swaps the images, rolls the operator and applies CRDs. Nothing updates until you click or run it. Platform workloads your install customised are not overwritten: the update status and Settings → Health name any that need a manual `kubectl apply`. No ssh from your laptop.
- **Built to scale up.** Postgres-backed, stateless, multi-replica control plane. Multi-node clusters with token-based bootstrap (NAT-friendly), label-driven placement, auto-cordon on node failure. Point the control plane at managed Postgres when you outgrow the bundled one.
- **Honest about what's missing.** Multi-region active/active, edge functions, a WAF, a Grafana clone — not on the roadmap. Cloudflare and managed Postgres already do those well. kuso does the control plane and the cluster, and does them properly.

## Install

One command on a fresh Ubuntu 22/24 or Debian 12/13 box. x86_64/amd64 only: release images are not built for arm64, and the installer stops on other architectures. Provisions k3s + Traefik + cert-manager + Let's Encrypt + Postgres + the kuso operator/server/registry. About 5 minutes from `curl` to a logged-in dashboard.

The smallest box it's sized for is 2 vCPU and 4 GB of RAM. That fits kuso, a small app, its database and one build at a time. The installer warns on anything smaller, and its final summary shows how much CPU and memory is left for your apps.

Idle, a fresh install uses about 1.6 GiB of memory: k3s itself takes about 0.9 GiB, containerd 0.2 GiB and kuso's own pods 0.5 GiB. CPU use is around 0.1 core. Kubernetes schedules by what pods reserve rather than what they use, and the platform reserves about 1 core and 1.8 GiB. On a 2 GB box that leaves no room for an app, so 4 GB is the real floor.

k3s and containerd run outside any pod, so the installer tells Kubernetes to keep their memory free: 512 MiB plus 1/16 of RAM on the server (768 MiB to 1 GiB), and 384 MiB plus 1/32 of RAM on a joined node (512 to 768 MiB). It goes in a kubelet drop-in, `/var/lib/rancher/k3s/agent/etc/kubelet.conf.d/50-kuso-system-reserved.conf`, written only when k3s is first installed. Older installs don't have it, and upgrading doesn't add it, because the change needs a k3s restart. To add it yourself, write that file on each node (`systemReserved:` with `memory: 1024Mi` under it, or the size above for that node, plus the `apiVersion: kubelet.config.k8s.io/v1beta1` and `kind: KubeletConfiguration` lines), then run `systemctl restart k3s` on the server or `systemctl restart k3s-agent` on a worker at a quiet time. Running pods keep going through the restart. Afterwards, check that `kuso-buildkitd` came back on build nodes: an old daemon process can hold its lock.

Disk is sized from what's free when you install. With 96 GB or more free, the build cache is capped at 16 GB, the image registry gets 20 GiB, kuso's own database 10 GiB and metrics 2 GB. With less, all four shrink in step to fit in half the free disk, down to 4 GB, 5 GiB, 2 GiB and 512 MB. A 40 GB VPS with 32 GiB free gets 5 GB, 6 GiB, 3 GiB and 682 MB. Re-running the installer keeps the sizes it chose the first time. `KUSO_REGISTRY_STORAGE` sets the registry's size on a fresh install.

**Before you run it**, point DNS at the box's public IP:

```
kuso.example.com         A   <your-server-ip>
*.kuso.example.com       A   <your-server-ip>
```

Then on the server:

```bash
curl -sfL https://raw.githubusercontent.com/sislelabs/kuso/main/hack/install.sh \
  | sudo bash -s -- --domain kuso.example.com --email you@example.com
```

The script prints the admin password at the end. Log in at `https://kuso.example.com`.

Certificates come from Let's Encrypt **prod** by default — a real cert from the first page load. A DNS pre-flight catches most misconfigs before any ACME call, so rate limits rarely bite; if you're still iterating on DNS, pass `--le-staging`. The installer is **idempotent**: re-running preserves the admin password, JWT secret, Postgres credentials, and GitHub App config.

### Connect GitHub (one click)

Open **Settings → GitHub → Create GitHub App**. kuso authors the entire app manifest — name, URLs, permissions, webhook events — GitHub creates it, and the credentials (private key included) flow back automatically. Nothing to copy-paste, no `.pem` to download. A manual paste-the-secrets path exists behind "set up manually" if you prefer.

Without GitHub connected, services still build from any public repo URL via `kuso build trigger` — the repo picker just stays empty.

### Install the CLI

On your workstation (replace the host with your instance):

```bash
curl -fsSL https://kuso.example.com/install-cli.sh | sh
kuso login --api https://kuso.example.com -u admin
kuso doctor          # verifies DNS, TLS, auth, and the GitHub webhook round-trip
```

The CLI keeps itself current: once a day it updates to the server's version (or the latest signed release) in the background, along with any kuso skill copies older than it. `kuso self-update` does it on demand; `KUSO_AUTO_UPDATE=0` turns it off.

### Set up your agent

From any project repo deployed on kuso:

```bash
curl -fsSL https://raw.githubusercontent.com/sislelabs/kuso/main/skills/kuso/install.sh | bash
```

That drops the [kuso Claude Code skill](./skills/kuso/) into `.claude/skills/`, teaching the agent the CLI surface, the deploy lifecycle, the `${{ ... }}` env-reference syntax, and the standard debugging playbook. Prefer MCP? `claude mcp add kuso -- kuso mcp --read-only` runs the first-party [MCP server](./mcp/): intent-grouped tools over your CLI login, or over HTTP with each caller's own token.

## A tour in eleven commands

```bash
kuso status shop                                  # what's running, where, on which build
kuso logs shop web -f                             # stream logs; `logs search --q "..."` for the archive
kuso build why shop web                           # classified failure cause + suggested fix
kuso env set shop web FEATURE_X=1                 # rolls a new pod; per-env with --env staging
kuso environment add shop web staging --branch develop --seed-from production
kuso dev shop web --env staging -- pnpm dev       # run locally with staging's env and addons
kuso db sql shop db "SELECT count(*) FROM users"  # query an addon without exposing it
kuso addon-backup download shop db                # on-demand pg_dump to your laptop
kuso run shop api -- ./bin/console               # one-shot Job with the service's env
kuso marketplace deploy uptime-kuma --project tools --set host=status.example.com
kuso upgrade --check                              # is a newer kuso out?
```

Every command has `--help`. Every command takes `-o json` for scripting, except those that stream or write raw content: `logs`, `shell`, `db connect`, `project export` and the like.

## How a deploy flows

```
git push → GitHub webhook → KusoBuild CR → buildkit build → image pushed
   → release hook Job (your migrations — failure blocks promotion)
   → env image tag patched → operator reconciles
   → rolling update (maxSurge 1, maxUnavailable 0) → zero downtime
```

Previews follow the same flow per PR, with their own cloned database, and are torn down on merge.

## Migrating from somewhere else?

- **docker-compose:** `kuso import compose docker-compose.yml` converts services and datastores into kuso resources — dry-run by default, with a report of anything that has no equivalent.
- **Coolify v4:** `kuso migrate coolify` walks an existing instance.

## Operations

| Concern | Where to look |
| --- | --- |
| Backups (control plane + addon data, DR paths) | [docs/BACKUP_RESTORE.md](./docs/BACKUP_RESTORE.md) |
| External managed DBs (Neon / Supabase / RDS) with kuso-run backups | [docs/EXTERNAL_DB_BACKUPS.md](./docs/EXTERNAL_DB_BACKUPS.md) |
| What's safe to edit on a live deployment (per-field blast radius) | [docs/EDIT_SAFETY.md](./docs/EDIT_SAFETY.md) |
| Adding nodes, node pools, placement labels | [docs/NODE_BOOTSTRAP.md](./docs/NODE_BOOTSTRAP.md) · [docs/BUILD_NODE_POOL.md](./docs/BUILD_NODE_POOL.md) |
| HA addons (CloudNativePG, Redis Sentinel) | [docs/ADDON_HA.md](./docs/ADDON_HA.md) |
| Sharing one Postgres server across projects | [docs/SHARED_ADDONS.md](./docs/SHARED_ADDONS.md) |
| Prometheus metrics + what to alert on | [docs/METRICS.md](./docs/METRICS.md) |
| Running a service locally with its environment | [docs/LOCAL_DEV.md](./docs/LOCAL_DEV.md) |
| Server environment variables | [docs/ENV_REFERENCE.md](./docs/ENV_REFERENCE.md) |
| HTTP API: main workflows with request/response shapes | [docs/WORKFLOWS.md](./docs/WORKFLOWS.md) (not a full list) |
| HTTP API: every route | `kuso api --spec` (OpenAPI 3, paths and access only), or `server-go/internal/http/router.go` and each handler's `Mount` in `server-go/internal/http/handlers/`; call any of them with `kuso api <METHOD> <path>` |
| GitHub App manual setup | [docs/GITHUB_APP_SETUP.md](./docs/GITHUB_APP_SETUP.md) |

## Repo layout

| Path         | What it is                                                                |
| ------------ | ------------------------------------------------------------------------- |
| `server-go/` | Go backend + REST API. Postgres-backed. Serves the embedded SPA from `internal/web`. Also runs the **activator** (scale-to-zero / stopped-service proxy) in `--activator` mode. |
| `web/`       | Next.js 16 frontend. Built into `server-go/internal/web/dist`.            |
| `operator/`  | Kubernetes operator that reconciles the `Kuso*` CRs.                      |
| `cli/`       | `kuso` command-line tool (Go, Cobra).                                     |
| `mcp/`       | `kuso-mcp` Model Context Protocol server (Go).                            |
| `skills/`    | The published Claude Code skill.                                          |
| `deploy/`    | Production manifests applied at install time.                             |
| `docs/`      | Architecture + operations docs.                                           |

## License

[AGPL-3.0](./LICENSE). Network use triggers the source-disclosure obligation — if you run kuso as a hosted service, your modifications must be available to your users.

© SisleLabs and contributors.
