<p align="center"><img src="./docs/images/logo.svg" width="96" alt="kuso logo"></p>

<h1 align="center">kuso</h1>

<p align="center"><b>Your own Railway, on your own server, with a separate key for your coding agent.</b></p>

<p align="center">
  <a href="https://github.com/sislelabs/kuso/releases"><img src="https://img.shields.io/github/v/release/sislelabs/kuso" alt="Latest release"></a>
  <a href="./LICENSE"><img src="https://img.shields.io/badge/license-AGPL--3.0-blue" alt="License: AGPL-3.0"></a>
</p>

<p align="center">
  <a href="#install">Install</a> ·
  <a href="#hand-it-to-an-agent">Agents</a> ·
  <a href="#what-a-push-does">Deploys</a> ·
  <a href="#the-commands-youll-use">Commands</a> ·
  <a href="#docs">Docs</a>
</p>

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="./docs/images/project-dark.png">
  <img src="./docs/images/project-light.png" alt="A kuso project: an API that was rolled back, a web front end, a worker and a nightly job, wired to Postgres and Redis">
</picture>

kuso turns a Linux box into a platform for your team's apps. Connect a GitHub repo and every push builds, runs its migrations and rolls out over HTTPS. Databases, staging copies, pull request previews, backups and logs are built in. Add more boxes when you outgrow the first one.

It runs on real Kubernetes (k3s), and one team owns the whole cluster.

## From a folder to a URL

```bash
cd my-app
kuso launch
```

`kuso launch` reads your code and proposes one plan: the runtime, the port, the migration step, the databases your dependencies point at and the variables your `.env.example` lists. Say yes and it writes a `kuso.yml`, builds, waits until the app answers and prints the address. Nothing changes before you confirm.

Prefer to spell it out?

```bash
kuso project create shop --repo https://github.com/you/shop --domain shop.example.com
kuso project addon add shop db --kind postgres
kuso project service add shop web --port 3000 --wait
```

`web` is now at `web.shop.example.com` with `DATABASE_URL` already in its environment. A service named after its project gets the bare `shop.example.com`. Point an A record for `*.shop.example.com` at your server first.

## What a push does

```
git push
  → build the commit into an image
  → run your release command (migrations) with the new image
  → roll out: the new version must be ready before the old one stops
  → watch the new version for two minutes and give a verdict
```

(A service with a disk attached stops first, then starts, because two copies can't share the disk.)

Each step can stop a bad deploy:

- **The migration fails.** The new image is never promoted. The last good one keeps serving.
- **You'd like to know before production does.** `kuso release rehearse` runs the migration on a throwaway copy of your Postgres database and reports how long it took and which tables it locked.
- **It deploys, then starts throwing errors.** The deploy check compares it with the version before. Turn on `--guard` and kuso goes back by itself, unless a release command already ran.
- **It never starts.** The old version keeps answering while `kuso build why shop api` tells you what happened:

```
the last build deployed, but api (production) does not serve it. Rollout failing:
The new version keeps crashing on start (exit code 1); the previous version is still serving
...
Next: rollback
  why: the new version's pods fail: the new version keeps crashing on start (exit code 1);
       build shop-api-ea19326bc9ba-my7kvpzj worked
  run: kuso build rollback shop api --previous
```

That's the card marked "Rolled back" in the picture above. `build why` explains failed builds the same way.

Turn on previews (`kuso project update shop --previews=on`) and each pull request gets its own URL and its own Postgres, filled from staging if you have one. Both go away when the PR closes.

## Hand it to an agent

Give Claude Code, Cursor or Codex its own way in:

```bash
kuso setup agent --project shop
```

This installs the kuso skill and an MCP config in your repo, and mints a token for the agent alone. By default the token is limited to that one project, changes only non-production environments and expires after 30 days. On production it can read status, logs and errors. It can't read variable values, run SQL or open a shell there.

If you don't like what it did, take its settings and variables back:

```bash
kuso session list
kuso session undo claude-code:7f3a9c --dry-run
```

Undo works newest first, leaves alone anything someone else has changed since, and lists what it can't take back, such as a delete or a build.

Agents get the same tools you do. Commands print JSON with `-o json`, errors included, and [`kuso-mcp`](./mcp/) offers 50 tools locally or from your instance at `/mcp`. For trying things out, `kuso sandbox create` starts a pod that deletes itself.

## What's in the box

| | |
| --- | --- |
| **Databases and friends** | Postgres (with pgvector or PostGIS if you want), Redis, Valkey, MySQL, MongoDB, RabbitMQ, ClickHouse, Redpanda, NATS, S3 storage, Meilisearch, Mailpit. Credentials land in your app's environment. |
| **Backups** | Scheduled dumps to S3, one-off downloads, and point-in-time recovery for single-node Postgres 16 to 18: `--to 2026-11-30T14:32:07Z` restores into a new database next to the old one. |
| **Staging** | `kuso environment create shop staging` copies every service, each with its own databases. Add `--env staging` to a command to aim it there. |
| **Sleep** | Idle apps scale to zero and wake on the next request. Staging and previews do this by default; production only if you ask. |
| **Undo** | Deleted services, databases and projects wait in a recycle bin for 48 hours. Config changes have `kuso revision undo`. |
| **Approvals** | When production needs an admin, `--propose` turns a refused change into a request that an admin can approve. |
| **What needs you** | `kuso needs` lists what's broken or about to be across every project, with the command that fixes it. |
| **Marketplace** | 45 apps, including n8n, Gitea, Metabase, Plausible, Uptime Kuma and Vaultwarden. |
| **More than one server** | Join nodes with a one-time token, pin work by label, run Postgres on three nodes with failover in about 30 seconds. |

Everything has a dashboard, a CLI command and an HTTP API behind it.

## Install

You need a fresh Ubuntu 22/24 or Debian 12/13 server with at least 2 vCPU and 4 GB of RAM. It has to be x86_64: there are no arm64 images yet.

**1. Point DNS at it.**

```
kuso.example.com         A   <your-server-ip>
*.kuso.example.com       A   <your-server-ip>
```

**2. Run the installer on the server.** It takes about 5 minutes and prints the admin password at the end.

```bash
curl -sfL https://raw.githubusercontent.com/sislelabs/kuso/main/hack/install.sh \
  | sudo bash -s -- --domain kuso.example.com --email you@example.com
```

This sets up k3s, Traefik, cert-manager, Postgres, an image registry and kuso itself. Certificates are real Let's Encrypt ones from the start; pass `--le-staging` while you're still sorting out DNS. It is safe to run again: it keeps your password, secrets and GitHub settings.

**3. Install the CLI on your own machine.**

```bash
curl -fsSL https://kuso.example.com/install-cli.sh | sh
kuso login --api https://kuso.example.com -u admin
kuso doctor
```

`kuso doctor` checks DNS, certificates, login and the GitHub webhook, and says what to do about anything that's off. The CLI then keeps itself up to date (`KUSO_AUTO_UPDATE=0` turns that off).

**4. Connect GitHub.** In the dashboard, open **Settings → GitHub → Create GitHub App**. kuso fills in the app and GitHub sends the credentials back, so there's nothing to copy. Without GitHub you can still build any public repo by hand.

An idle install uses about 1.6 GiB of memory and a tenth of a core. [Sizing](./docs/SIZING.md) has the details, including how the disk is split.

## The commands you'll use

```bash
kuso status shop                                  # what's running, where, on which build
kuso logs shop web -f                             # follow the logs
kuso env set shop web FEATURE_X=1                 # change a variable and roll it out
kuso build rollback shop web --previous           # back to the build before
kuso dev shop web --env staging -- pnpm dev       # run locally on staging's variables and databases
kuso db sql shop db "SELECT count(*) FROM users"  # read-only query, no port opened
kuso addon-backup download shop db                # a dump on your laptop
kuso run shop web -- npm run sitemap              # one-off job in the app's image
kuso domains add shop web www.example.com         # custom domain with a certificate
kuso marketplace deploy n8n --set host=n8n.example.com
kuso upgrade --check                              # is there a newer kuso?
```

`kuso commands` lists the rest.

Rather keep it in git? Put the same settings in a [`kuso.yml`](./docs/KUSO_YML.md) and run `kuso apply`. `kuso project export shop` writes one from what's already running.

## Moving in

- **From docker-compose:** `kuso import compose docker-compose.yml` shows the conversion and names every setting it can't carry over.
- **From Coolify v4:** `kuso migrate coolify` reads your instance and reports the plan.

Both are dry runs until you add `--apply`. Neither moves the rows in your databases; that step is yours.

## Is it for you?

kuso fits one team that wants its apps, databases and staging on servers it controls, with Kubernetes there but out of the way. Projects, services, environments and addons are ordinary custom resources, so `kubectl` works when you want it.

Look elsewhere if you need to host customers who don't trust each other on one cluster, multi-region active/active, edge functions or a web application firewall. Those aren't planned, and Cloudflare in front covers the last two.

Nothing updates behind your back. When a release is a day old, the dashboard offers it, and it installs when you click Update or run `kuso upgrade`.

## Docs

| To do this | Read |
| --- | --- |
| Back up, restore, recover the whole server | [BACKUP_RESTORE](./docs/BACKUP_RESTORE.md) |
| Back up Neon, Supabase or RDS with kuso | [EXTERNAL_DB_BACKUPS](./docs/EXTERNAL_DB_BACKUPS.md) |
| Know what an edit will restart or break | [EDIT_SAFETY](./docs/EDIT_SAFETY.md) |
| Write a `kuso.yml` | [KUSO_YML](./docs/KUSO_YML.md) |
| Run a service locally | [LOCAL_DEV](./docs/LOCAL_DEV.md) |
| Add servers, keep builds on their own | [NODE_BOOTSTRAP](./docs/NODE_BOOTSTRAP.md) · [BUILD_NODE_POOL](./docs/BUILD_NODE_POOL.md) |
| Run databases with failover | [ADDON_HA](./docs/ADDON_HA.md) |
| Share one Postgres server between projects | [SHARED_ADDONS](./docs/SHARED_ADDONS.md) |
| Give people roles | [ROLES](./docs/ROLES.md) |
| Scrape metrics and pick alerts | [METRICS](./docs/METRICS.md) |
| Scan images for vulnerabilities | [VULN_SCANNING](./docs/VULN_SCANNING.md) |
| Plan CPU, memory and disk | [SIZING](./docs/SIZING.md) |
| Configure the server | [ENV_REFERENCE](./docs/ENV_REFERENCE.md) |
| Create the GitHub App by hand | [GITHUB_APP_SETUP](./docs/GITHUB_APP_SETUP.md) |
| Use the HTTP API | [WORKFLOWS](./docs/WORKFLOWS.md), or `kuso api --spec` for every route |

## Working on kuso

| Path | What it is |
| --- | --- |
| `server-go/` | The Go API and background workers. Serves the dashboard, and wakes sleeping apps in `--activator` mode. |
| `web/` | The Next.js dashboard, built into the server binary. |
| `operator/` | The Kubernetes operator, CRDs and Helm charts. |
| `cli/` · `mcp/` | The `kuso` command and the `kuso-mcp` server. |
| `compose/` · `coolify/` | The importers. |
| `skills/` | The skill `kuso setup agent` installs. |
| `deploy/` · `hack/` | Install manifests, the installer and release scripts. |

`make sandbox-up` starts a throwaway kuso in Docker from your working tree ([how](./hack/sandbox/README.md)). `make test` runs the Go tests.

## License

[AGPL-3.0](./LICENSE). If you change kuso and offer it to others over a network, those users must be able to get your changes.

© SisleLabs and contributors.
