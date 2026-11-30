---
name: kuso
description: Use when working in a project deployed to kuso (a self-hosted Kubernetes PaaS) — any time the user mentions deploys, builds, logs, env vars, secrets, addons (postgres/redis/valkey/mongodb/rabbitmq/clickhouse/redpanda/s3/nats/…), addon subscriptions, staging/preview/PR environments, branch tracking, domains, release hooks, migrations, docker-compose import, marketplace apps, sleeping/stopped pods, callback webhooks, backups, or anything related to their kuso instance. Covers the kuso CLI surface, the deploy lifecycle, env-var `${{ }}` reference syntax, and the standard debugging playbook.
allowed-tools: Bash(kuso:*), Bash(curl:*), Bash(awk:*), Bash(ssh:*), Read, Edit, Write, Grep, Glob
---

# kuso — operating a project on this PaaS

This project is deployed via [kuso](https://github.com/sislelabs/kuso), a self-hosted Kubernetes PaaS. The user has a `kuso` CLI on their PATH and a logged-in session against their instance. **Always drive operations through `kuso`, not raw `kubectl`** — the CLI exercises the same auth/tenancy/perm layers users hit, so what you see is what they see.

This skill is current to **v0.53.1**. Run `kuso version` to confirm what's on the user's machine; several gotchas below are version-gated.

> **Env vars & secrets — the default rule:** set variables (sensitive or
> not) through `kuso env set` (service-level) or `kuso shared-secret set`
> (project-level). `env set` lets the server pick storage: a `${{ }}` ref
> becomes addon/shared wiring, a name declared in `--public-env`/`--build-arg`
> stays a literal on the spec (the build needs it), and every other value goes
> to the service's managed Secret `<project>-<service>-secrets` — off the
> rendered spec, but listed (masked) in `kuso env list` and the Variables tab.
> `kuso secret set` writes to that same Secret; reach for it to scope a value to
> one env (`--env`), to read it from stdin/a file, to override a project-shared
> key (`--force`), or when a project's CLAUDE.md explicitly requires it. Full
> rules in the "Env vars & secrets" section below — read it before touching any
> variable.

## Mental model — read this first

- **Project** = the top-level grouping. One repo or many; one base domain.
- **Service** = one deployable app inside a project. Has a runtime, a port, and env vars.
- **Environment** = one running instance of a service. Each service auto-gets a `production` env. PR previews AND long-lived named envs (`staging`, `qa`) are extra envs. A named env **tracks a git branch** — pushes to that branch auto-build+deploy it (v0.18.120+). See "Persistent environments".
- **Addon** = a managed datastore. Each addon writes a `<project>-<addon>-conn` Secret that kuso injects into a service via `envFromSecrets` — you do NOT wire `DATABASE_URL` etc. by hand; they appear in `process.env`. Which addons a service gets is its `subscribedAddons` list. A service with no list (unset) mounts every addon, including ones added later. A service with an explicit list mounts only those addons, so a newly added addon does NOT reach it until you run `kuso project addon subscribe <p> <svc> <addon>`. A new service starts unset, but the next kuso-server restart (every upgrade is one) writes the list out as the addons that existed then. If `DATABASE_URL` is missing after `kuso project addon add`, check `subscribedAddons` in `kuso get services <p> -o json` and subscribe. See "Subscriptions".
- **Build** = a Job (rendered by kuso-server's build controller) that sends the build to the shared `kuso-buildkitd` daemon, produces an image and patches the env's `image.tag`. One build per `(service, ref)`. Helm-operator rolls the new pod.
- **Deploy = push.** kuso auto-deploys on `git push` to a branch some env tracks (production tracks the service default, usually `main`): the GitHub webhook fires a build, which promotes and rolls the new pod with zero manual steps. **A merge to `main` is already a production deploy — you do NOT run anything to ship it.** `kuso build trigger` / `kuso redeploy` are only for *out-of-band* rebuilds (rebuild without a new commit, deploy a non-tracked ref, re-run after a transient failure) — not part of the normal ship flow.
- **Release hook** (v0.16+) = an optional Job that runs **before** the new image is promoted. Heroku-style migration phase. Set via `spec.release.command`.
- **kuso.yml** = optional config-as-code at repo root. **See "Config-as-code caveats" below before using `kuso apply`.**

The CLI is rooted at `kuso <command>`. Run `kuso <command> --help` whenever shape is unclear — every command has examples.

## Two flag conventions — learn the difference

| Command | Command argv syntax |
|---|---|
| `cron add` / `cron add-command` / `cron add-http` | `--cmd '<shell string>'` flag (`add-http` uses `--url`) |
| `run` | `--` separator: `kuso run <p> <s> -- sh -c '...'` |
| `env set` | `KEY=VALUE` (multiple per command); `--env <name>` scopes to one environment |
| `env unset` | `KEY [KEY ...]`; `--env <name>` for a per-env override |
| `env share` / `env unshare` | `<p> <s> KEY [KEY ...]` — subscribe/unsubscribe a service to project/instance shared-secret keys |
| `shared-secret set` | `KEY=value` (ONE pair per call — `accepts 2 arg(s)` if you pass more) |
| `secret set` | positional `<p> <s> KEY [VALUE]` (VALUE `-` = stdin, or `--from-file <path>`); same Secret `env set` uses, keys show masked in `env list` + `secret list`. Shadowing a project-shared key 409s unless `--force` |
| `instance-addon register` | positional: `register <name> <dsn>` (no `--name`/`--dsn` flags) |

This inconsistency is real. When you get `Error: accepts N arg(s), received M`, you've hit the wrong convention.

## First-time setup

```bash
# Verify session — token, DNS, server reachability, auth, GitHub webhook health.
kuso doctor

# If doctor fails on token: log in. (`kuso login https://kuso.<your-domain>` works too.)
kuso login --api https://kuso.<your-domain> --token <pat>
```

### Finding your way around the CLI

`kuso --help` groups its ~60 commands by task — **Ship code**, **Inspect &
debug**, **Data & addons**, **Configure a project**, **Users & access**,
**Cluster & platform**, **Setup & session** (`drain`, `registry` and `vulns`
sit under Additional Commands). Start there rather than guessing command names.

```bash
kuso --help                  # grouped command index
kuso <group> --help          # e.g. `kuso db --help`, `kuso env --help`
kuso <group> <cmd> --help    # every leaf command carries a worked Example
kuso api GET projects        # raw escape hatch for anything without a command
```

Shell completion knows your real project and service names (it queries the
API), so `kuso logs <TAB>` lists projects and `kuso logs myapp <TAB>` lists that
project's services:

```bash
kuso completion zsh  > "${fpath[1]}/_kuso"   # zsh
kuso completion bash > /etc/bash_completion.d/kuso
```

### CLI or MCP? (for agents)

kuso ships **two** agent surfaces. They hit the same API and the same
auth/permission layers, so they see the same truth:

- **The `kuso` CLI** — the complete surface (~60 commands). Use it
  for anything not covered below.
- **The `kuso-mcp` server** — a focused tool set: `health`, `list_projects`,
  `describe_project`, `status`, `logs`, `plan`/`apply`, `build`,
  `build_status`, `list_builds`, `rollback`, `sql_tables`, `sql_query`,
  `get_vulnerabilities`,
  `get_env`, `set_env`, `set_secret`, `run`, `run_status`, `manage_addon`,
  `subscribe_addon`, `add_service`, `bootstrap_project`, `update_project`.
  `set_env` stores values the way `kuso env set` does, and a new addon
  usually reaches a service only after `subscribe_addon`. Mutating tools require
  `confirm=true`, with one exception: `apply` needs it only when the YAML
  sets `prune: true` (deletes) or the plan has a destructive change (a
  dropped volume or domain, a cleared release hook, scale to 0). Other
  creates and updates go through without it, so run `plan` first.
  `set_env` without `env` writes service-level vars that reach every env,
  production included; pass `env` for one environment's overrides. After
  `run`, follow it with `run_status`. `manage_addon` delete also needs `confirmName`
  equal to the addon name. `--read-only` refuses every mutating tool — worth running
  when you only mean to investigate. Auth: `KUSO_URL`/`KUSO_TOKEN` env
  vars win when set; otherwise `kuso-mcp` reuses the CLI's
  `~/.kuso/credentials.yaml` + `currentInstance`, so a logged-in `kuso`
  CLI needs no extra token plumbing.

The full loop — deploy → inspect → debug → query the DB → roll back —
works on either. Prefer MCP when it covers the task (the confirm gates
and read-only mode are real guardrails); fall back to the CLI for
everything else.

**Parsing failures (v0.23.0+):** every API error is a uniform JSON envelope
`{"error":"<human message>","code":"<machine code>"}` (`not_found`, `conflict`,
`bad_request`, `forbidden`, `unauthorized`, `rate_limited`, `internal`, …). The
CLI and MCP already unwrap it to the human message; when you hit the API raw with
`kuso api`, branch on `.code` and show `.error`. A 409 conflict passes the real
reason through (`"addon foo/bar already exists"`), not a bare status. Large list
endpoints (`build list`, `audit`, `service errors`) signal truncation via response
headers (`X-Kuso-Truncated`, `X-Kuso-Next-Offset`/`X-Kuso-Next-After`) — a capped
result is not silently "everything"; page with the matching `--limit`/`--offset`/
`--after` flags. `kuso api -i` shows the headers.

## Imperative path (recommended) — create everything via subcommands

```bash
# 1. Project. --repo is REQUIRED. --domain sets the base domain.
kuso project create papelito \
  --repo https://github.com/biznesguys/papelito \
  --domain papelito.example.com

# 2. Addons. Their conn secret injects into every service that
#    subscribes (see "Subscriptions" for the default; tighten in step 5b).
kuso project addon add papelito db --kind postgres --version 16 --size small
kuso project addon add papelito storage --kind s3
kuso project addon add papelito cache --kind redis
# All IMPLEMENTED kinds (chart renders a real workload + conn secret):
#   postgres, redis, valkey, mongodb, mysql, rabbitmq, s3, mailpit,
#   nats, meilisearch, clickhouse, redpanda (Kafka API).
# RESERVED-but-not-implemented (creating one renders only a "pending"
# marker — DON'T use as if it works): memcached, elasticsearch,
# kafka (use redpanda), cockroachdb, couchdb.
# Postgres wire TLS (off by default): --tls require  (see "Addon TLS").

# 3. Service from a repo (default: build via dockerfile)
kuso project service add papelito web \
  --runtime dockerfile --port 3000
# 3a. Monorepo with a non-standard Dockerfile name/path (v0.18+):
#     --dockerfile is RELATIVE to --path; default is "Dockerfile".
kuso project service add papelito web \
  --runtime dockerfile --path . --dockerfile apps/web/Dockerfile.dev --port 3000

# 3b. OR: service from a pre-built registry image (no build)
#     --image-repo + --image-tag are SEPARATE; don't put X:Y in --image-repo
kuso project service add papelito web \
  --runtime image \
  --image-repo ghcr.io/sislelabs/papelito \
  --image-tag v1.2.3 \
  --port 3000
#     Private registry? Store a login, then attach it to the service.
#     The password is read from stdin and never returned.
echo "$GHCR_TOKEN" | kuso registry login papelito ghcr.io --username octo --password-stdin
kuso project service set papelito web --image-pull-secret ghcr.io   # '' detaches
kuso registry list papelito        # logout refuses while a service uses it

# 4. Domains
kuso domains add papelito web papelito.example.com

# 5. Env vars — default `kuso env set` (the server stores most values in the
#    service's managed Secret). `kuso secret set` writes the same Secret; use it
#    for --env scoping, stdin input, or when the project's CLAUDE.md requires it.
kuso env set papelito web NODE_ENV=production NEXT_TELEMETRY_DISABLED=1
kuso secret set papelito web STRIPE_SECRET_KEY sk_live_xxx
# Values shared across services → project-level shared secret (one K=V/call):
kuso shared-secret set papelito JWT_SECRET=...        # subscribed services inherit it
# Addon-conn key whose NAME differs from what your app reads → ${{ }} alias:
kuso env set papelito web 'S3_ACCESS_KEY=${{ storage.S3_ACCESS_KEY_ID }}'

# 5b. Least privilege: trim a public frontend to no addons + no secrets.
kuso env share papelito web ENVIRONMENT                # only this shared key
kuso project addon unsubscribe papelito web db cache   # drop DB/redis conns
kuso project addon list papelito web                   # verify what's mounted

# 6. The first build starts on its own: `service add` triggers it for
#    repo-based runtimes and prints whether it started (`--no-build` skips it, so
#    you can set env vars first). After that, every push
#    to the tracked branch auto-builds+deploys. Run `kuso build trigger` only if
#    the add output says the first build did not start.
#    Monorepo: every push builds every service of the repo unless the service
#    sets watch paths; then a push builds it only if a changed file matches.
#    List shared code the service depends on too:
#      kuso project service set papelito web --watch-paths 'apps/web/**,packages/ui/**'
#    ('' clears them; kuso.yml: `watchPaths: [...]`). A push whose file
#    list GitHub truncated builds anyway. `[skip ci]`, `[ci skip]` or
#    `[skip kuso]` in the head commit message makes kuso ignore the push
#    entirely (no builds, no kuso.yml apply). PR previews ignore both.
kuso build list papelito web

# Watch it
kuso logs papelito web -f
kuso status papelito
```

This imperative path is **the safe one**. Use it unless you have a specific reason to prefer config-as-code.

## Persistent environments & branch tracking (v0.18.120+)

Long-lived non-production envs (`staging`, `qa`, `client-demo`) are first-class:

```bash
# Create a staging env for one service, tracking the develop branch.
kuso environment add papelito web staging --branch develop   # a branch the service doesn't deploy yet needs project admin

# Options:
#   --host <fqdn>       custom host for the env (else auto <svc>-staging.<base>)
#   --seed-from <env>   copy a DB snapshot from another env (e.g. production)
#   --addons <kinds>    which stateful kinds get their OWN per-env instance
#   --share-addons      legacy: share production's addons instead (no isolation;
#                       s3 buckets are mounted read-only unless --s3-read-write)
kuso environment list papelito
kuso environment delete papelito papelito-web-staging   # full env name from `environment list`; production can't be deleted

# Per-env extra hostnames:
kuso environment domain add papelito web staging staging.papelito.bg
```

- **By default a new env gets its own isolated addons** (its own DB/redis), same machinery as PR-preview DB clones. `--share-addons` opts back into sharing production's.
- **Pushes to the tracked branch auto-build that env** — same webhook flow as production. First build after creation may need a manual `kuso build trigger`.
- **Config-as-code stays production-safe:** a push to a non-default branch deploys its **image only**; `kuso.yml` changes are applied from the default branch alone, so a staging branch can't rewrite production-shared settings.
- Per-env env-var overrides: `kuso env set <p> <svc> --env staging KEY=val`.
- `kuso env-group create <p> <name>` clones every service+addon into a whole new env set at once (project-wide staging).

## Release hooks (v0.16+) — migrations the right way

The footgun this replaces: people stuff `migrate up && exec /app/api` into the API's entrypoint. With ≥2 replicas, both pods race the migration; with a long migration, the readiness probe fails before it finishes and the deploy thrashes. **Second footgun (v0.23.0+):** migrations in the *build script* (`prisma migrate deploy && next build`) now break — build-time secrets are withheld, so the migrate step gets an empty `DATABASE_URL`. The release hook is the correct home either way. Keep `prisma generate` (schema-only, no DB) in the build; move `migrate deploy` here.

`spec.release.command` runs as a **separate Job against the NEW build's image** before the image tag is promoted to the env. On non-zero exit, the build is marked `release-failed`, the image is NOT promoted, and existing pods keep running on the previous image. A `build.failed` notify event fires.

Set it with `service set` (or `service add`, or `kuso.yml`'s `services[].release` + `kuso apply`):

```bash
# --release-cmd is shell-quoted; --release-timeout is seconds (default 900).
# Passing only one of them keeps the other's current value.
kuso project service set tickero api --release-cmd 'npx prisma migrate deploy' --release-timeout 600
# Back up subscribed postgres addons right before the hook runs (one-click restore on failure):
kuso project service set tickero api --snapshot-before-deploy on

# Trigger a build — the release Job fires automatically before promote
kuso build trigger tickero api

# Inspect a failed release: build why classifies it, or read the Job logs
kuso build why tickero api
```

Job naming: `<env-name>-release-<short-image-tag>`. Re-deploying the same tag is a no-op (Job exists, already succeeded). The Job runs with the env's effective envVars + envFromSecrets (so `DATABASE_URL` etc. are available) and waits for addons to be reachable first.

To clear the hook: `kuso project service set <p> <svc> --release-clear`.

## GitHub commit statuses and wait-for-CI

Every build of a real commit on a GitHub repo posts a commit status: context `kuso/<service>`, or `kuso/<service> (<env>)` for a non-production env or PR preview. It goes `pending` (queued / waiting for CI / building), then `success` when deployed, `failure` on a build, release-hook or CI failure, and `error` when cancelled or superseded. The status links to the service's Deployments tab. This needs the GitHub App's **Commit statuses: write** and **Checks: read** permissions. Installs made before these were added must accept the new permissions on GitHub first. Until then, statuses fail quietly (server log only).

```bash
kuso project service set <p> <svc> --wait-for-ci on    # kuso.yml: services[].waitForCI: true
```

With `waitForCI` on, builds from a push or PR preview are created **queued** and don't start until every check run and commit status on the commit is green. kuso's own `kuso/*` statuses don't count. A red check cancels the build with `CI failed: <check>`. CI still running after 60 minutes (`KUSO_CI_GATE_TIMEOUT`) also cancels it. A commit that reports no checks within 3 minutes builds anyway. Manual `kuso build trigger` is never held. `kuso build list` shows a held build as queued with the message "waiting for GitHub CI checks to pass".

## Sleep, wake, and hard-stop

Three distinct states — don't conflate them:

- **Sleep (scale-to-zero):** an env idle for `sleep.afterMinutes` (default 30) scales to zero; the activator wakes it on the next request (hold-and-proxy: the request waits for the cold start, it is not replayed). `kuso status` shows it as `state=sleeping`.
  - **Production** sleeps only when the service opts in (`sleep.enabled`, or `scale.min=0`).
  - **Every other env** (named envs like staging, env-group clones, PR previews) sleeps **by default**. Opt a service out with `sleep.nonProduction: off`.
  - Autoscaled services (`scale.max > scale.min`) sleep too. The HPA pauses at 0 replicas and resumes on wake.
  - Never sleeps: workers, `internal` services, services with `wakeOn.excludePaths`, stopped services, and every service in a project with `alwaysOn`.
  - Toggle: `kuso project service sleep <p> <s> on|off [--after 30m] [--non-production on|off]`. With no state, it prints the current settings. The web UI has the same controls under Settings → Sleep.
  - `--serve-stale on` (`sleep.serveStale`, off by default): while an env wakes, anonymous GET/HEAD requests get the last cacheable 200 the activator proxied for that URL at once (`X-Kuso-Stale: 1`, `Cache-Control: no-store`). Cookie/Authorization requests, POSTs and URLs with no stored copy still wait. Per activator replica, in memory: the copy is lost on restart.
- **Wake:** `kuso project service wake <p> <s>` forces a sleeping production env up now. Any request to a sleeping env's URL also wakes it.
- **Hard-stop:** `kuso project service stop <p> <s>` (or `kuso project stop <p>` for everything) pins 0 replicas and does NOT wake on traffic — visitors get a "service stopped" page until `... start`.

### Password and maintenance mode (per environment)

```bash
kuso environment protect <p> <svc> --env staging                    # generates a password, printed once
... | kuso environment protect <p> <svc> --env staging --username team --password-stdin
kuso environment unprotect <p> <svc> --env staging
kuso environment maintenance on <p> <svc> --env production --message "Back at 14:00 UTC" --retry-after 30m
kuso environment maintenance off <p> <svc> --env production
kuso environment access <p> <svc> [--env X] [-o json]               # current state, never the password
```

- Both apply to ONE environment (`--env`, default production) and never restart pods. They are not in `kuso.yml`, and `kuso apply` leaves them alone. Clones start with neither.
- `protect` uses HTTP basic auth at the ingress. The `Authorization` header is consumed and removed before the app, so a bearer-token API or a webhook on that env stops working. In-cluster calls skip it. Traefik must have middlewares on (same requirement as ingress limits below), else 409.
- `maintenance on` answers visitors with a 503 page (JSON for JSON clients) while pods keep running. It doesn't wake a sleeping env and pauses uptime checks. Service status reads `Maintenance`. Use it instead of `service stop` when background work must go on.
- Preview envs: 409. Their password is the project's `previews.basicAuthSecret`.

### Autoscaling speed

A service autoscales on CPU when `scale.max > scale.min`. The defaults are deliberately slow: a 120s wait, then +1 pod per 60s, so **min 2 → max 8 takes roughly 8 minutes** of sustained load. Scale-down waits 300s, then removes 1 pod per 60s. For bursty traffic (a ticket on-sale), override per service:

| `scale` key | CLI flag on `service set` | Range | Default |
|---|---|---|---|
| `scaleUpStabilizationSeconds` | `--scale-up-stabilization` | 0-3600 | 120 |
| `scaleUpPods` (pods added per 60s) | `--scale-up-pods` | 1-100 | 1 |
| `scaleUpPercent` (% of current pods per 60s; the larger of the two applies) | `--scale-up-percent` | 1-1000 | off |
| `scaleDownStabilizationSeconds` | `--scale-down-stabilization` | 0-3600 | 300 |

```bash
kuso project service set <p> <svc> --scale-up-stabilization 0 --scale-up-pods 4   # 2 → 8 in ~2 min
kuso project service set <p> <svc> --scale-up-stabilization -1 --scale-up-pods 0  # back to defaults
```

Also settable in `kuso.yml` (`services[].scale`), the service PATCH body (`{"scale":{"scaleUpPods":4}}`) and Settings → Scale. In `kuso.yml`, omitting a key resets it to the default. A short scale-up window can add a spare pod during deploys, because new pods report no CPU metrics for up to a minute. Previews never autoscale.

**Faster scale-up needs a memory limit.** `scaleUpPods` above 1, any `scaleUpPercent`, or a scale-up window under 60s is rejected (400) unless the service has a memory limit, so that `scale.max` × limit is a known ceiling. Set a pod size first: `kuso project service set <p> <svc> --size medium`. A service already scaling fast without one keeps running and gets the error on its next scale or resources edit. CPU is not capped per pod (pod sizes set a CPU request, no CPU limit); under contention pods get CPU in proportion to their requests.

### Ingress limits — one service can't take the shared ingress down

All public services share the same Traefik pods. Each service has a cap on requests in flight (default **1000 per ingress replica**); past it that service answers **429** and every other host keeps being served. A rate limit is optional. Counts are per hostname and per Traefik replica (two on a standard install).

```bash
kuso project service set <p> <svc> --max-concurrent 2000                 # raise the cap
kuso project service set <p> <svc> --rate-limit 300 --rate-burst 600     # add a rate limit
kuso project service set <p> <svc> --max-concurrent -1                   # no cap (websocket/SSE fan-out)
kuso project service set <p> <svc> --max-concurrent 0                    # back to the project default
kuso project update <p> --max-concurrent 500                             # default for every service in the project
```

- A websocket or SSE stream holds a slot while it is open. A service with more than 1000 long-lived connections per replica needs a higher cap or `-1`.
- `kuso.yml`: `requestLimits: {maxConcurrent, ratePerSecond, burst}` on a service or at the top level (project default). A missing block leaves the live limits alone.
- PATCH: `{"requestLimits":{"maxConcurrent":2000}}` on the service or project. Web UI: service Settings → Networking, and Project Settings.
- 429s from the cap are in Traefik's metrics as normal responses for the service, not in the app's logs: the request never reaches the pod.
- Needs the operator's `traefik.io` middlewares RBAC. On installs that predate this feature, apply `deploy/operator.yaml` from the release; kuso-server logs `per-service ingress limits are OFF` at boot until then.

**Logs under load:** a service is stored at up to 6000 log lines a minute (`KUSO_LOG_MAX_LINES_PER_MIN`), and the whole cluster at up to 30000 (`KUSO_LOG_MAX_LINES_PER_MIN_TOTAL`; past it, services above their fair share are cut first). Past a cap kuso stops reading the service's logs until the minute ends, so the lines in between are not in `kuso logs`. Use a log drain for a service that needs every line. Stored logs also have a size budget (`KUSO_LOG_MAX_BYTES`, default 40% of the control-plane Postgres volume): past it the oldest lines are deleted first, before the 7-day retention would remove them. If that volume is over 90% full with no reusable space in the log table, kuso stops storing logs (drains included) and sends a `platform.unhealthy` notification for `control-plane-db`.

### wakeOn excludePaths — keep callback paths warm

ePay.bg / Stripe / GitHub webhooks have short retry timeouts; a cold-start can exceed the sender's window. `spec.sleep.wakeOn.excludePaths` is the "this deployment MUST stay reachable" signal: when set, no env of the service sleeps, even with `scale.min=0`. Not a kuso.yml field (the strict parser rejects it; `kuso apply` leaves it untouched) — set it with the sleep command:

```bash
kuso project service sleep tickero api --exclude-path /api/v1/payments/notify   # repeatable; replaces the list
kuso project service sleep tickero api --exclude-paths-clear                    # envs can sleep again
```

**Semantic:** whole-deployment, not per-path routing. If any path matters, the whole deployment stays warm. For per-path isolation, split into two services.

## Cron jobs & failure webhooks

```bash
kuso cron add <p> <svc> --name nightly --schedule '0 3 * * *' --cmd './bin/sweep'   # runs on the service's image
kuso cron add-command <p> --name sweep --schedule '0 * * * *' --image ghcr.io/org/api --image-tag v1.2.3 --cmd '/app/bin/sweep-refunds'
kuso cron add-http <p> --name ping --schedule '*/5 * * * *' --url 'https://...'
kuso cron sync <p> <svc> <name>       # re-resolve image/env from production now
# Service crons follow the service's builds unless created/edited with --pin-image.
kuso cron edit <p> <name> --schedule '...' --suspend=false              # project crons (http / command)
kuso cron edit-service <p> <svc> <name> --schedule '...' --suspend=false  # service crons
kuso cron edit-service <p> <svc> <name> --cmd './bin/sweep --all' --concurrency Replace --display-name 'Nightly sweep'
kuso cron get <p> <svc> <name> [-o json]                                  # one service cron
# Deadlines (seconds) on every add/edit: --timeout kills a run that's still going
# (0 = no limit); --starting-deadline skips a missed run once it's that late (default 300).
# add-command / edit: --pull-policy Always|IfNotPresent|Never, --pull-secret <dockerconfigjson-secret>
# --schedule: 5-field cron (`*/15 * * * *`, names OK: `0 9 * * MON-FRI`, `0 0 1 JAN *`)
# or @yearly/@annually/@monthly/@weekly/@daily/@midnight/@hourly. Rejected: @every, @reboot, `?`, seconds field.
```

Crons can POST an HMAC-signed payload to a webhook when they fail — anything where silent cron failure is a revenue leak. Project crons (`add-http` / `add-command` / `edit`) take it as flags; it is not a kuso.yml field:

```bash
kuso cron edit tickero refund-deadline-sweep \
  --on-failure-webhook https://hooks.slack.com/services/... \
  --on-failure-secret tickero-slack-conn:signing-secret     # optional signing key, <secret>:<key>
kuso cron edit tickero refund-deadline-sweep --on-failure-clear
```

The signing secret must be an addon conn Secret of the project (a name ending in `-conn`); the CRD rejects anything else. Editing the webhook always needs `--on-failure-webhook`, since the URL and secret are replaced together.

The watcher polls Jobs labeled `kuso.sislelabs.com/cron` every 30s; on terminal failure it POSTs `{project, service, cron, jobName, startedAt, finishedAt, logsURL}` with `X-Kuso-Signature: sha256=<hex>` when `secretRef` is set, retrying 3x with linear backoff. It also emits `cron.failed` to notify subscribers — make sure the Discord/Slack channel subscribes to that event.

## Log & metrics drains — ship to Grafana / OTLP / Loki (admin)

```bash
kuso drain add --type otlp --url https://otlp-gateway-….grafana.net/otlp --header "Authorization=Basic <b64 id:token>"
kuso drain add --type loki --url https://USER:TOKEN@logs-….grafana.net --project shop   # userinfo → Basic auth header
kuso drain add --type http --url https://logs.example.com/in --secret "$HMAC_KEY"      # X-Kuso-Signature HMAC
kuso drain test <id>      # one sample line; prints upstream status (401 = bad creds)
kuso drain list / delete <id>
```

Drains forward exactly what the log viewer stores (post per-service rate cap), batched (500 lines / 2s), retried 4x on 5xx/429/network errors, then dropped. A slow sink drops its own lines (`kuso_drain_lines_dropped_total{reason=buffer_full|send_failed}` on `/metrics`) and never slows log collection. Shipping runs on the leader replica only; config edits apply within ~30s. `/v1/logs` and `/loki/api/v1/push` are appended to base URLs. `service` is the short name; `env` is the env CR name.

Metrics are pull-only: scrape `GET /api/metrics/export` (Prometheus text, bearer = admin API token or `KUSO_METRICS_SCRAPE_TOKEN`) for per-env `kuso_env_http_requests_per_second`, `_5xx_per_second`, `_p95_latency_seconds`, `kuso_env_cpu_cores`, `kuso_env_memory_bytes`, `kuso_env_pods` labelled project/service/env.

## Backups — addon data and control plane

```bash
# On-demand dump straight to your disk — no S3 config needed (editor role).
# postgres → .sql.gz, s3 → .tar.gz; other kinds not supported.
kuso addon-backup download <p> <addon> [--file dump.sql.gz] [--force]

# Scheduled dumps to the cluster-wide S3 bucket:
kuso addon-backup schedule <p> <addon> --schedule '0 3 * * *' --retention 14
kuso addon-backup list <p> <addon>                 # stored dumps
kuso addon-backup run <p> <addon>                  # take a scheduled-style dump now
kuso addon-backup download <p> <addon> --key <s3-key>   # fetch a stored dump (admin)
kuso addon-backup restore <p> <addon> <s3-key>     # in-place or --into <sibling>; overwrites the target, needs --confirm <target>
                                                   # postgres, mysql, mongodb, s3, redis, valkey; --replace (postgres) drops objects newer than the dump first
kuso project addon retained <p>                    # deleted addons whose data was kept
kuso project addon reattach <p> <addon> --confirm <addon>   # bring one back over its data

# Point-in-time recovery: single-node Postgres 16-18. Enabling never restarts
# the DB. Restore always creates a NEW addon; nothing is subscribed to it.
kuso addon-backup pitr enable|disable|status <p> <addon>
kuso addon-backup pitr restore <p> <addon> --to 2026-11-30T14:32:07Z --into <new> --wait

# The S3 bucket + health for all of the above (admin):
kuso backup settings get / set --bucket ... --endpoint ... --access-key-id ...
kuso backup health                                  # are backups actually landing?
kuso backup --file kuso-backup-$(date +%s).sql.gz # control-plane DB dump
```

### External-DB backups — PlanetScale / Neon / Supabase / RDS

When your addon is `external` (BYO managed Postgres via `spec.external.secretName`; create one with `kuso project addon connect-external <p> <name> --kind postgres --secret <secret>` or `--set DATABASE_URL=…`), kuso renders a `pg_dump` CronJob that snapshots to the cluster-wide S3 bucket:

```yaml
apiVersion: application.kuso.sislelabs.com/v1alpha1
kind: KusoAddon
spec:
  project: tickero
  kind: postgres
  external:
    secretName: tickero-planetscale   # user creates this Secret with DATABASE_URL
  backup:
    schedule: "0 3 * * *"
    retentionDays: 14
```

The user must create the source Secret with `DATABASE_URL=postgres://...` and configure the S3 bucket (`kuso backup settings set`, or Settings → Backups in the UI). Without it, the CronJob installs but every run fails — `kuso addon-backup list` and `kuso backup health` will tell you. Uses `pg_dump --no-owner --no-acl`, which is what managed providers recommend.

## Config-as-code caveats — `kuso apply`

`kuso apply` reads `kuso.yml` and reconciles it against the live project. Discipline:

- `--dry-run` prints the plan but doesn't write. **Always run with `--dry-run` first; eyeball every `delete` line before running without it.**
- Deletes only happen when the file sets `prune: true`. With prune on, `kuso apply` lists what it will delete and asks first; it asks the same for a destructive change (a dropped volume or domain, a cleared release hook, scale to 0). `--yes` skips the prompt (required when not on a TTY, e.g. CI). With `prune: false` (the default) would-be deletions are only reported.
- A misspelled addon name in `addons:` looks identical to "user wants the live addon deleted." Plan diffs are merciless.
- (Historical: kuso servers older than the addon-scoping fix could list OTHER projects' addons in `addonsToDelete`. Current servers scope the plan to the file's project — but the dry-run discipline stays.)
- `--rotate-secrets` re-mints `{generate:}` secrets — only when you mean it.

```bash
kuso init --project myproj --runtime dockerfile --port 8080
# edit kuso.yml
kuso apply --dry-run        # always first
# Read every line. Confirm only your project's resources appear.
kuso apply                  # only after the dry-run is clean
```

## Importing a docker-compose project (v0.18+)

`kuso import compose <docker-compose.yml>` converts a local compose file into kuso resources. Datastore services become managed **addons**; app services become build (`runtime=dockerfile`) or image (`runtime=image`) services; `depends_on` env refs are rewritten to `${{ addon.KEY }}`. Anything kuso has no equivalent for is **reported, never silently dropped**.

```bash
kuso import compose docker-compose.yml                  # dry-run: prints the report + generated kuso.yaml
kuso import compose docker-compose.yml --file kuso.yaml  # write the kuso.yaml for review
kuso import compose docker-compose.yml --apply           # create resources (auto-creates the project first)
kuso import compose docker-compose.yml --project shop --apply
```

Caveats:
- Only **implemented** addon kinds map; images with no managed addon equivalent stay as flagged image services.
- `build:` services land with a blank `repo:` — set the git repo before they'll build (the report flags this).
- It does NOT migrate data — move addon data separately (`kuso addon-backup`, or pg_dump/restore).
- `--apply` refuses risky conversions until you acknowledge them: `--allow-empty-addons` (new addons start empty), `--allow-missing-env-files` (env_file values aren't read), `--allow-unresolved-env` (`${VAR}` with no default, or a bare `- KEY`).
- kuso has no CMD/args override, so a compose `command:` without `entrypoint:` replaces the image ENTRYPOINT (the report flags it).

## Marketplace — one-click self-hosted apps

```bash
kuso marketplace list                     # catalog (~45 apps): gitea, grafana, metabase, n8n,
kuso marketplace info uptime-kuma         #   obsidian-livesync, plausible, umami, uptime-kuma, vaultwarden, …
kuso marketplace deploy uptime-kuma --project tools --set host=status.example.com   # prompt keys: `info`
kuso marketplace deploy n8n --dry-run     # render without applying
```

Deploy renders the app's kuso.yaml server-side (prompts filled via `--set`), ensures the project exists, and applies it through the normal apply flow — so the result is ordinary kuso services/addons you manage like any other.

**Images that drop root themselves (setpriv/gosu) crash with exit 127** because kuso drops ALL capabilities by default. Fix is the opt-in per-service securityContext:

```bash
kuso project service set tools uptime-kuma \
  --cap-add SETUID --cap-add SETGID --allow-privilege-escalation on
```

Capabilities pass a server-side allowlist (escape-equivalent caps like `SYS_ADMIN` are rejected).

`--user-namespace on` runs a service's pods in a Kubernetes user namespace, so root in the container isn't root on the node (`default` turns it off; it rolls every env).

**`obsidian-livesync`** is CouchDB set up for the Obsidian Self-hosted LiveSync plugin; there's no init script to run.

- Password: `kuso shell <project> couchdb`, then `echo $COUCHDB_PASSWORD` (`secret list` never shows values). The username is the `admin_user` prompt, `admin` by default.
- First device: configure CouchDB by hand in the plugin (URL `https://<host>`, username, password, a database name) and set an end-to-end encryption passphrase. The plugin creates the database.
- Other devices: on the first one, run "Copy settings as a new Setup URI" and paste it on each new device.
- Changing `COUCHDB_PASSWORD` later, including `kuso apply --rotate-secrets`, does nothing: the admin is stored in the `local.d` volume on first start and the entrypoint never overwrites it. Change it through CouchDB's `_config` API instead.
- `kuso addon-backup` doesn't cover service volumes, so the vault isn't backed up by kuso.

## Env vars & secrets — the complete model

There are four places a variable can live. Pick by scope. Default to `env set` /
`shared-secret set`; use `secret set` for the cases in the note under the table.

| Where | Set with | Scope |
|---|---|---|
| Service-level | `kuso env set <p> <svc> KEY=val` | all envs of one service (propagates to production + previews) |
| Per-env override | `kuso env set <p> <svc> --env <name> KEY=val` | ONE env only; wins over the service-level value for that key |
| Project shared | `kuso shared-secret set <p> KEY=value` | every service that subscribes (see subscriptions) |
| Addon-injected | (automatic) | the `<project>-<addon>-conn` Secret, mounted per subscription |

**The default: `kuso env set` / `kuso shared-secret set`.** You don't pick
plain-vs-secret: `env set` (service-level) lets the server choose storage. A
`${{ }}` ref becomes a `secretKeyRef`; a name listed in `publicEnv` or
`buildArgs` stays a literal on `spec.envVars` so the build can read it; every
other value — JWT secrets and API tokens included — goes to the managed Secret
`<project>-<service>-secrets`, off the CR and the rendered spec. Those keys show
in `kuso env list` and the Variables tab with masked values (`env list --reveal`
for admins). `env set --secret` forces the managed-Secret path.

**`secret set` writes that same Secret** (its keys show in `kuso secret list <p>
<svc>`, which never returns values, and in `env list`). Use it when you need what
`env set` lacks: `--env <name>` scoping to a per-env Secret, VALUE `-`/`--from-file`
to keep the value out of shell history, or `--force` to shadow a project-shared
key (409 otherwise). Some project scaffolds' CLAUDE.md mandate `secret set` for
provider secrets (`STRIPE_SECRET_KEY`, `RESEND_API_KEY`, webhook signing
secrets); follow that when it says so.

### Build-time vs runtime: secrets are NOT available during the build (v0.23.0+)

**The rule:** a `secret set` / addon-conn / any `secretKeyRef`-sourced value is
available to your app **at runtime only**, never during the image build. As of
v0.23.0 kuso deliberately **withholds** secret-sourced env vars from the build so
they can't be baked into published image layers (where anyone with registry read
could recover them via `docker history`). This closed a real credential-leak; the
tradeoff is that a build step which reads a secret now gets an **empty value**.

Concretely, the next build of an affected app fails (or silently bakes wrong
config) with **nothing obviously pointing at the cause** except a WARNING line in
the build log: `secret-sourced build env vars are no longer passed as build-args`.

**What breaks, and the fix:**

- **`prisma migrate deploy` (or any DB-connecting step) in the build script.**
  It needs a live `DATABASE_URL`, now empty at build time. Fix: move it to a
  **release hook** (`kuso.yml` `release: { command: [...] }`, or `service set --release-cmd`)
  — it then runs post-build, pre-promote, WITH runtime secrets and last-green
  semantics (a failed migration blocks promotion instead of half-deploying). See
  "Release hooks". Keep schema-only steps like `prisma generate` in the build —
  they read the schema file, no DB connection, so they're unaffected.
- **A Dockerfile that does `ARG DATABASE_URL` and consumes it at build time.**
  For `dockerfile` builds only, secrets are still reachable at build time via a
  **BuildKit secret mount** — but not as a build-arg. Migrate:
  `RUN --mount=type=secret,id=DATABASE_URL   DATABASE_URL="$(cat /run/secrets/DATABASE_URL)" your-build-step`
  The value exists only for that RUN, never in a layer.
- **`nixpacks` / `static` builds needing a secret at build time.** No mount escape
  hatch exists (nixpacks bakes build env into layers). The value is withheld
  entirely — consume it at **runtime** instead (release hook + the env mounts the
  deployed pod already gets).

**Only literals on the spec reach the build** (as `--build-arg` for dockerfile,
`ENV` for nixpacks). `env set` keeps a value there only when its name is declared
in `--public-env` or `--build-arg`; any other `env set` value lands in the managed
Secret and the build never sees it. The
`NEXT_PUBLIC_*`-style build-time-inlining problem has its own mechanism
(`publicEnv` sentinels — see docs/FRONTEND_BUILD_TIME_ENVS.md; set the names with
`service set --public-env NEXT_PUBLIC_API_URL`, repeatable, `--public-env-clear` to drop). Only
`secretKeyRef`-sourced values are withheld.

**Dedicated non-secret build-time channel: `buildArgs` (v0.23.1+).** When you want
a value available at build time that is NOT part of the app's runtime env, set it
as a service `buildArgs` entry (a plain `KEY: value` map in `kuso.yml`'s
`services[].buildArgs`, or `kuso project service set <p> <svc> --build-arg KEY=value`
— repeatable, and it replaces ALL build args, so pass every one; `--build-args-clear`
removes them). It flows to both dockerfile
builds (as `--build-arg`) and nixpacks builds (as build-time `ENV`), and — unlike
runtime env — is the *explicit* build-time-constant channel. It can only hold plain
literals: a `secretKeyRef` can never be routed through `buildArgs` (the server drops
any secret-shaped value defensively), so it is safe to persist in image layers by
design. Use it for build-time toggles/versions/public config; never for secrets
(those go to a release hook or `--mount=type=secret`).

**Agent playbook when a build newly fails after an upgrade:** check the build log
for the `secret-sourced build env vars` WARNING; if present, the app was relying
on a build-time secret. Move the offending step to a release hook (DB/migration
work) or a `--mount=type=secret` RUN (dockerfile build-time need), then re-trigger.

### Addon connection secrets — auto-injected, but mind the key NAMES

Add a postgres addon `db` → kuso writes `<project>-db-conn` and mounts it. Keys land on the pod automatically; you do NOT set `DATABASE_URL: ${{ db.DATABASE_URL }}`.

| Addon kind | Keys it injects (verify per-instance: `kuso get addons <p> -o json`) |
|---|---|
| `postgres` | `DATABASE_URL` (direct; pooled only on an instance-shared DB with a pooler), `DIRECT_URL` (always direct — use for migrations), `POSTGRES_HOST/PORT/USER/PASSWORD/DB`, `POOLER_*`; `--ha` adds `READONLY_DATABASE_URL` |
| `mysql`    | `MYSQL_URL`, `DATABASE_URL`, `MYSQL_HOST/PORT/USER/PASSWORD/DB` |
| `meilisearch` | `MEILI_URL`, `MEILI_HOST/PORT/MASTER_KEY` |
| `redis`    | `REDIS_URL`, `REDIS_HOST/PORT/PASSWORD` |
| `valkey`   | `VALKEY_URL/HOST/PORT` + Redis-compatible `REDIS_URL/HOST/PORT/PASSWORD` |
| `mongodb`  | `MONGO_URL`, `MONGODB_URI`, `DATABASE_URL`, `MONGO_HOST/PORT/USER/PASSWORD/DB` |
| `rabbitmq` | `AMQP_URL`, `RABBITMQ_URL`, `RABBITMQ_HOST/PORT/USER/PASSWORD` |
| `s3`       | `S3_ENDPOINT`, `S3_ACCESS_KEY_ID`, `S3_SECRET_ACCESS_KEY`, `S3_BUCKET`, `S3_REGION`, `AWS_*` |
| `nats`     | `NATS_URL`, `NATS_HOST/PORT/TOKEN`, `NATS_MONITOR_URL` |
| `clickhouse` | `CLICKHOUSE_URL`, `CLICKHOUSE_HOST/HTTP_PORT/NATIVE_PORT/USER/PASSWORD/DATABASE`, `CLICKHOUSE_NATIVE_URL` |
| `redpanda` | `KAFKA_BROKERS` (bootstrap host:port), `KAFKA_HOST/PORT`, `REDPANDA_URL`, `REDPANDA_ADMIN/SCHEMA_REGISTRY/PROXY_URL` |
| `mailpit`  | `SMTP_HOST/PORT/FROM`, `MAIL_*`, `MAILPIT_UI_URL` |

> The canonical "connection URL" key is **per kind** — `postgres`→`DATABASE_URL`,
> `redis`→`REDIS_URL`, `clickhouse`→`CLICKHOUSE_URL`, `redpanda`→`KAFKA_BROKERS`.
> There is **no generic `.URL` key on an addon** (that's only the
> service-to-service form, `${{ api.URL }}`). Writing `${{ db.URL }}` for a
> postgres addon resolves to a non-existent secret key and the pod fails with
> `couldn't find key URL in Secret`. Always use the kind's real key name.

**Key-name mismatch is the #1 footgun.** kuso injects `S3_ACCESS_KEY_ID` but your app may read `S3_ACCESS_KEY`; kuso injects `DATABASE_URL` but you also want a read-replica `DATABASE_READ_URL`. Alias with `${{ <addon>.<KEY> }}`:

```bash
kuso env set <p> api 'S3_ACCESS_KEY=${{ storage.S3_ACCESS_KEY_ID }}'
kuso env set <p> api 'S3_SECRET_KEY=${{ storage.S3_SECRET_ACCESS_KEY }}'
kuso env set <p> api 'DATABASE_READ_URL=${{ db.DATABASE_URL }}'
```

### Addon TLS (postgres, v0.18.123+)

- **Default is `sslmode=disable`** — the managed postgres serves plaintext and
  `DATABASE_URL`/`DIRECT_URL` say so. Apps that reject non-TLS DSNs need the
  addon flipped: `kuso project addon add ... --tls require` at create, or
  `kuso project addon update <p> <addon> --tls require` live.
- `--tls require` is **postgres-only**; serves a self-signed `<name>-tls` cert
  (node-postgres rejects it; Go pgx/libpq accept it). `POOLER_URL` is **always**
  `sslmode=disable` — PgBouncer serves plaintext on :6432.
- A live flip is data-safe BUT consuming pods resolve `envFrom` at container
  start — they keep the stale `sslmode` until restarted. Flip the addon, then
  restart every subscribed env (`kuso service restart <p> <svc> [--env e]`).

### Connection pooler (postgres)

An opt-in PgBouncer in front of a postgres addon. Apps reach it via
`${{ <addon>.POOLER_URL }}`; `DATABASE_URL` stays direct.

```bash
kuso project addon add <p> db --kind postgres --pooler [--pool-size 20]       # at create
kuso project addon pooler enable <p> <addon> [--pool-size N]
kuso project addon pooler set <p> <addon> --pool-size N                       # tune, on/off untouched
kuso project addon pooler disable <p> <addon>                                 # POOLER_URL users lose the DB
# External managed postgres that caps connections (connect-external first):
kuso project addon pooler enable <p> <addon> --external-backend on --host <provider-host> --port 5432 --pool-size 6
```

`--pool-size` is PgBouncer's `default_pool_size` (0 = 25). With an external
backend keep it below what the provider leaves you (PlanetScale's 25-slot plan:
6).

### Public (external) addon access — the `:PORT` NodePort + `PUBLIC_URL`

The conn keys above are all **in-cluster** — `POSTGRES_HOST` is an in-cluster DNS
name only a pod inside kuso can reach. To connect from **outside** (laptop, CI,
migration tool), the addon must be explicitly exposed. It is **off by default**.

```bash
kuso project addon public-tcp enable <project> <addon>    # admin-only
#   → "addon <project>/<addon> exposed on public TCP port <PORT>"
kuso project addon public-tcp enable <project> <addon> --allow-cidr 203.0.113.7/32  # only these sources (repeatable)
kuso project addon public-tcp enable <project> <addon> --max-connections 20         # per-client-IP cap
kuso project addon public-tcp disable <project> <addon> --yes   # frees the port (prompts without --yes)
```

Re-running `enable` keeps the port and changes only the restrictions you pass
(`--clear-allow-cidrs` and `--max-connections 0` remove them). The allow-list
matches the source address Traefik sees. That is the real client only when the
Traefik Service keeps it (`externalTrafficPolicy: Local`); otherwise every
client shows up with an in-cluster address and a public CIDR blocks everyone.

s3 addons can't be exposed this way: MinIO speaks plain HTTP, so kuso refuses.

- **The port is server-allocated from a fixed pool** (`KUSO_TCP_PROXY_PORTS`).
  Read it back via the UI's `public · :<PORT>` badge or `kuso get addons <p> -o json`
  → `spec.publicTCP.{enabled,port}`. If the cluster has no pool configured the
  enable call fails with "public TCP proxy is not configured".
- **Connect at `<cluster-host>:<PORT>`** (e.g. `kuso.sislelabs.com:30001`), NOT
  at `POSTGRES_HOST:5432`.
- **`PUBLIC_URL` is a convenience DSN shown in the UI overview only** — the
  primary conn URL with its host rewritten to `<cluster-host>:<PORT>`. It is
  **NOT injected into pods** — no `${{ db.PUBLIC_URL }}`, no `PUBLIC_URL` in
  `process.env`. Its `?sslmode=` mirrors the addon's TLS setting (`disable`
  unless `--tls require`).
- **Auth is the addon's own protocol auth ONLY** — kuso adds no extra gate, so
  the endpoint is internet-reachable by anyone with the creds. Prefer a
  firewall/allowlist in front, and disable when done. Not every kind supports it.

### Querying an addon DB without exposing it

You don't need public-TCP (or a port-forward) just to run a query — the CLI
proxies read queries through the kuso API (postgres AND clickhouse addons):

```bash
kuso db tables <project> <addon>                       # list tables
kuso db columns <project> <addon> --table users        # schema of one table
kuso db sql <project> <addon> "SELECT count(*) FROM users"   # ad-hoc query
kuso db rows <project> <addon> --table users --limit 20      # browse rows
```

All `kuso db` commands are **admin-gated**. `kuso db sql` is read-oriented. For
an interactive session use `kuso db connect <p> <addon>` (`--exec` launches
psql / redis-cli / mongosh; clickhouse gets a built-in HTTP shell that reads SQL
on stdin, handy for migrations; mysql has no built-in client, so use the printed
DSN); for a raw local socket use
`kuso db port-forward`. Single-row edits (`kuso db row insert|update|delete`,
same as the web data-grid) exist for fixing one record; anything bigger belongs
in a migration.

### Picking a DB access path — decision guide

Four ways in, in order of preference. **Start at the top and stop at the first
one that works** — each step down widens the blast radius.

| # | Path | Use when | Cost / risk |
|---|------|----------|-------------|
| 1 | `kuso db sql/tables/columns/rows` | Reading data, inspecting schema, debugging | None — proxied through the API, audited, read-oriented, nothing exposed |
| 2 | `kuso run <p> <s> -- <cmd>` | Writes, migrations, backfills, seeds | Runs with the service's real prod env; one-shot pod, no open port |
| 3 | `kuso db port-forward` / `db connect` | Interactive session, a tool that needs a real socket (psql, DBeaver, `\copy`) | Local socket only, dies with the process — no public exposure |
| 4 | `kuso project addon public-tcp enable` | An **external, long-lived** consumer genuinely outside the cluster (managed BI, a SaaS ETL, a teammate's GUI) | **Internet-exposed.** Addon protocol auth is the ONLY gate |

**Agents: default to #1 for reads and #2 for writes.** Both are one command,
leave an audit trail, and require no cleanup. Reach for #3 only when a tool
needs a socket. **Do not reach for #4 to answer a question** — a query you can
run with `kuso db sql` never justifies opening a database to the internet.

**Before enabling public-TCP, confirm with the user.** It is admin-only,
internet-facing, and unauthenticated beyond the DB's own password. If you do
enable it:

```bash
kuso project addon public-tcp enable <project> <addon>   # note the port it prints
kuso get addons <project> -o json                        # → spec.publicTCP.{enabled,port}
# ... do the external work ...
kuso project addon public-tcp disable <project> <addon> --yes  # ALWAYS close it after
```

Treat it like a firewall hole: open it deliberately, say why, close it when
done. Leaving it open is the failure mode — nothing expires it for you.

### Writing to a database — do it as a migration, not by hand

Ad-hoc `UPDATE`/`DELETE` against production is the most common way to lose data
on any PaaS. `kuso db row` edits exactly one row by primary key, which is fine for
fixing a single record; for anything broader, write a migration.

```bash
# Preferred: the change lives in the repo, runs once, is reviewable + repeatable
kuso run <project> <service> -- npx prisma migrate deploy
kuso run <project> <service> -- python manage.py migrate

# Schema changes on deploy: use a release hook so a failed migration
# BLOCKS the image promotion instead of half-deploying (see "Release hooks")
```

Rules that save you:

- **Snapshot first for anything destructive.** `spec.snapshotBeforeDeploy` on the
  env takes a pre-deploy Postgres snapshot automatically; for a manual one use
  the backup surface before you start.
- **`kuso run` carries REAL production secrets** — the same `envFromSecrets` the
  service runs with. A "quick test" here writes to live data. `kuso run` has no
  env selector — it always uses production. To test against staging, use a
  separate staging service/project, or a read-only `kuso db sql` first.
- **Read before you write.** `kuso db sql "SELECT count(*) …"` to confirm the row
  count you expect, then make the change, then re-check.
- **Never paste credentials into a command.** They're already in the pod's env —
  `kuso run` inherits them; `kuso db …` resolves them server-side.

### `${{ ... }}` reference syntax

The `${{ ... }}` must be the ENTIRE value (no `prefix-${{ ... }}-suffix`).

1. **Addon key (rename/alias)** — `${{ <addon-name>.<KEY> }}` → a `secretKeyRef` into `<project>-<addon>-conn`.
2. **Service-to-service URL** — `${{ api.URL }}` → `http://<project>-api-<env>.<ns>.svc.cluster.local` (in-cluster, resolves per-env, **no port**: the in-cluster Service listens on 80 and forwards to the app's port). Keys: `URL` (same as `INTERNAL_URL`), `HOST`, `PORT` (always `80`, not the app's port), `PUBLIC_HOST`, `PUBLIC_URL` (`https://<public host>`, empty when the service has no ingress). Use `URL` for SERVER-SIDE calls (a Next.js app's `API_URL`); the browser-facing `NEXT_PUBLIC_API_URL` should be `PUBLIC_URL` or the literal public https URL.

`kuso run` jobs resolve `${{ }}` aliases too (v0.18.116+ — on older servers a
`DATABASE_URI: ${{ db.DATABASE_URL }}` alias was dropped in runs; if you hit
that, map it inside the job: `sh -c 'export DATABASE_URI="${DATABASE_URI:-$DATABASE_URL}"; <cmd>'`).

### Subscriptions — least privilege (don't leak DB creds into a frontend)

Each service carries two opt-in lists: `sharedEnvKeys` (which shared-secret
keys it inherits) and `subscribedAddons` (which addon conn secrets it mounts).

- **New service:** `kuso project service add` leaves both lists unset. Unset
  means legacy mount-all: the service gets every shared key and every addon
  conn, including ones added later.
- **That lasts until the next kuso-server restart** (every upgrade is one).
  On boot kuso writes each unset list as the keys/addons that exist at that
  moment, which is `[]` if there were none. From then on, a shared key or
  addon added later reaches **no** service until you subscribe it.
- `kuso shared-secret set` reports how many services subscribe to the key.
  "no service subscribes" means the value landed but no pod sees it; run
  `kuso env share <p> <service> KEY`.

Check a service's lists with `kuso get services <p> -o json` (the
`sharedEnvKeys` and `subscribedAddons` fields). Lock a service down to only
what it needs:

```bash
# Shared-secret keys: env share/unshare. After trimming, verify with the UI
# or the service spec's sharedEnvKeys — the CLI count messages can mislead.
kuso env unshare <p> frontend JWT_SECRET TICKET_SIGNING_SECRET EPAY_SECRET ...
kuso env share   <p> frontend ENVIRONMENT          # frontend keeps only this

# Addon subscriptions — first-class CLI verbs:
kuso project addon list <p> frontend               # what's mounted now
kuso project addon unsubscribe <p> frontend db cache queue
kuso project addon subscribe <p> backoffice storage   # only S3 for this one
```

An explicitly-empty subscription list means "mount nothing" (an UNSET list is
legacy mount-all). A public Next.js frontend should end up with
`sharedEnvKeys=[ENVIRONMENT]` and no addon subscriptions — no JWT/payment
secrets, no DB/Redis/NATS conns. Previews respect subscriptions too.

### Validation gotchas (the app refuses to boot if these are wrong)

- Prod apps often reject `sslmode=disable` DSNs. kuso's managed postgres is
  **plaintext by default** — flip `--tls require` (see "Addon TLS") or point the
  app at `DATABASE_URL` as-is if it tolerates it. Prisma migrations: use
  `DIRECT_URL` for `directUrl` (a pooled URL breaks advisory locks).
- A migration release hook needs the addon ready; the release Job's
  wait-for-addons step handles that. For `kuso run` one-shots against a
  just-created addon, wrap in a retry: `sh -c 'for i in $(seq 1 30); do nc -z -w2 <addon-host> 5432 && exec ./cmd; sleep 2; done'`.
- `PORT` is reserved — kuso injects it (= the service port); you cannot
  override it via `env set`.

## Base domain & custom domains

- `kuso project create <p> --domain <base>` / `kuso project update <p> --domain <base>`
  sets the project base domain. Each service's auto-host is `<svc>.<base>`
  (the service whose short name == project gets the apex `<base>`). Changing it
  rewrites every env still on the old default host and re-mints certs (v0.17.26+).
- **Custom domains** (`tickero.bg`, `api.tickero.bg`) are added with
  `kuso domains add <p> <svc> <host>` (`--no-tls` for HTTP-only). They land as the
  env's `additionalHosts` and get their own LE cert. `--env <name>` scopes to one
  env; without it the host is mirrored onto the PRODUCTION env. DNS must already
  point at the cluster IP — kuso doesn't manage your registrar. `kuso domains add`
  prints the A record to create; `kuso api GET config/ingress` returns the same
  IPs. On older servers without that endpoint, use the IP the kuso dashboard
  domain resolves to (`dig +short <kuso-domain>`).
- A service can serve on its auto-host AND its custom hosts simultaneously.
  Make the base domain your real domain (`--domain tickero.bg`) so the primary
  host is `<svc>.tickero.bg` rather than `<svc>.<cluster-base>`.
- **Path routing.** `kuso domains add <p> api shop.com --path /api --strip-path` serves
  `/api` and everything under it (not `/apiary`) from `api`, while another service
  of the SAME project serves the rest of `shop.com`. Two projects can never share a
  host, on any path. Without `--strip-path` the app sees the full path.
- **Redirects.** `kuso domains add <p> web www.shop.com --redirect-to shop.com` keeps path
  and query; GET answers 301, other methods 308. Point both hosts' DNS at the cluster
  first: the redirecting host needs its own cert.
- **Response headers.** `--header 'X-Frame-Options: DENY'` (repeatable). `Set-Cookie`,
  `Location` and message-framing headers are refused.
- Re-adding a host with routing flags updates it; `--replace` also clears the ones you
  leave out. `--env <n>` sets them on one environment. Password, maintenance, sleep and
  request limits apply to every route. Previews and env-group clones don't copy
  custom domains, so they get no rules either.

## Alerts — service health, certs, DNS

`kuso alert create --kind <kind> [--project p --service s --env e] [--threshold N]`
adds a rule; `kuso alert list` shows each rule's threshold and whether it is firing.

| Kind | `--threshold` means | Notes |
| --- | --- | --- |
| `http_5xx_rate` | % of requests that were 5xx (default 5) | `--min-requests` (default 20) skips idle envs |
| `http_p95_latency` | p95 in ms (default 1000) | same `--min-requests` floor; from traefik metrics |
| `cert_expiry` | days before expiry (default 14) | also fires on a cert-manager Certificate not Ready for 15m+, with its reason |
| `dns_mismatch` | none | env host doesn't resolve to the cluster's ingress IPs; Cloudflare-proxied hosts are skipped |
| `crashloop` | restarts (default 3) inside `--window` | also fires on CrashLoopBackOff |
| `deploy_failed` | none | newest build or release hook failed |
| `healthcheck_failing` | minutes the uptime check has failed (default 5) | |
| `rollout_failing` | none | the new version fails while the previous one still serves |
| `log_match` / `node_cpu`, `node_mem`, `node_disk` | match count / percent | shortcuts: `kuso alert add-log-match --query …`, `kuso alert add-node-pressure <cpu/mem/disk>` |

These fire once when the condition starts and send a `✓ Resolved` card when it
clears. `--throttle` is the minimum gap between two fires, which damps flapping.
New installs get an instance-wide `cert_expiry` rule named "TLS certificates" (14 days).
If DNS goes through an external load balancer the cluster can't see, set
`KUSO_INGRESS_IPS` on kuso-server to the public IPs.

```bash
kuso alert create --kind http_5xx_rate --project shop --service web --threshold 5 --window 5m
kuso alert create --kind dns_mismatch --project shop
kuso alert edit <id> --threshold 10 --window 10m  # flags you don't pass keep their value
kuso alert test <id>                               # send a test card to every channel it reaches
kuso notifications feed --attention [--project p]  # only what needs action
```

## Uptime checks

kuso pings every production web service once a minute over its in-cluster address and
sends `uptime.down` / `uptime.recovered` notifications. Every project is checked unless
it opts out. Workers, internal services, previews and staging are never pinged.

```bash
kuso uptime status [project]                    # up / failing / down / paused / disabled per service (no project: all of them)
kuso uptime disable <project> [service]         # opt a project or one service out
kuso uptime enable <project> [service]
kuso uptime set-path <project> <service> /health   # kuso.yml: services[].uptime.path
```

- A service counts as down on a timeout (10s), a refused connection or a 5xx. A 3xx, 401
  or 404 counts as up.
- The path is `uptime.path`, else `healthcheck.path`, else `/`. Setting `uptime.path` does
  not change the pod's kube probes; setting `healthcheck.path` does.
- A "down" message needs 3 failed checks in a row, and a "recovered" message needs 3 good
  ones. Each service sends at most one "down" per 30 minutes.
- Stopped, sleeping, in-maintenance and image-less services are paused, and the pings never wake a
  sleeping service.
- A crash-looping service is reported by `pod.crashed`, not by `uptime.down`.
- `KUSO_UPTIME_DISABLED=true` on kuso-server switches the checks off for the instance.

## Vulnerability scanning

kuso scans images for known CVEs with Trivy. Service images get a scan after every
successful build and again nightly; addon and platform images are scanned nightly. New
fixable critical/high findings send a `security.vulnerabilities_found` notification.

**The deploy gate.** The instance default mode is `report`: every image is scanned and
reported, but nothing is held or blocked. In `enforce` mode (instance-wide or per service
policy) a freshly built image with a
fixable CRITICAL finding that is not ignored never goes live: the build ends `failed` with
`blocked: N fixable critical vulnerabilities (CVE-…)` and failure class `vuln-blocked`, and
the previous image keeps serving. While the scan runs, the build shows the hold
`scanning image for vulnerabilities…`. If the scanner breaks or takes over 15 minutes, the
build is promoted unscanned and `security.scan_failed` fires, so a broken scanner never
blocks deploys.

To unblock a `vuln-blocked` build, pick one:
1. Fix it: bump the base image or package to the `FIXED` version, push, and the rebuild
   goes through the gate again.
2. Accept it: `kuso vulns ignore add <p> <svc> <CVE> --reason "…" [--expires 30d]`, then
   `kuso build trigger <p> <svc>`.
3. Stop blocking this service: `kuso vulns policy <p> <svc> report` (scans and alerts,
   never blocks). `off` skips scanning the service entirely; `inherit` goes back to the
   instance mode.

```bash
kuso vulns list [project]                             # every service/addon image: status, C/H/M/L, fixable C/H (no project: all of them)
kuso vulns show <p> <svc> [--env staging] [--severity CRITICAL,HIGH] [--fixable] [--hide-ignored] [--origin app,os,image]
kuso vulns show <p> --addon <addon>
kuso vulns scan <p> <svc> [--env E] --wait            # rescan the live image; non-zero exit if the scan failed
kuso vulns scan <p> --addon <addon> --wait
kuso vulns policy <p> <svc> [inherit|enforce|report|off]   # no mode = print current + effective
kuso vulns ignore add <p> <svc> <VULN-ID>... --reason "…" [--expires 30d]   # several IDs at once; or <p> --addon <a> <ID>...; max 365d
kuso vulns ignore list <p> <svc>                      # or <p> --addon <a>
kuso vulns ignore rm <p> <svc> <id> --yes             # the finding counts toward the gate again
# admin
kuso vulns platform [--digest sha256:…]               # kuso's own images
kuso vulns scan-all                                   # run the nightly sweep now
kuso vulns settings get
kuso vulns settings set [--mode enforce|report|off] [--scan-addons=false] [--scan-platform=false] \
  [--nightly-hour 3] [--notify-min-severity critical|high|none]
```

- Counts exclude ignored findings. `show` lists ignored findings marked with their ignore ID.
- A scan with `status: failed` (image pull error, DB download error) does not mean the image
  is clean. Read the error in `show`.
- Instance mode `off` turns the whole feature off: no gate, no nightly scans.
- Every command except `ignore rm` takes `-o json` (raw API JSON; `show`'s `--fixable`/`--origin`
  filter it too). From MCP, `get_vulnerabilities` gives the same read-only view as `show`.

### Working through a service's findings ("check the vulns and fix them")

Each finding has an `origin` (and, in JSON, the `pkgPath` it was found at). The origin
decides what to do:

| origin | what it is | action |
| --- | --- | --- |
| `app` | a dependency in the app's own tree (lockfile, go.mod, requirements, …) | bump it in the repo to `fixedVersion` or later (a direct dep, or an override/resolution for a transitive one), push, let it rebuild |
| `image` | software the image carries outside the app: a package manager's bundled deps (`root/.cache/node/corepack/pnpm/…`), the npm bundled with Node, a language toolchain | bump the tool itself (`"packageManager": "pnpm@<newer>"` in package.json, the Node/Go version, the Dockerfile base); if there is no newer release or it only runs at build time, ignore with a reason and an expiry |
| `os` | a distro package of the base image | Dockerfile: bump the base image tag (or add `apt-get upgrade`/`apk upgrade`). nixpacks: kuso applies OS updates on each build (refreshed weekly), so a rebuild clears these; ignore what has no fix |
| blank | scanned before kuso recorded paths | `kuso vulns scan <p> <svc> --wait`, then read again |

```bash
kuso vulns show <p> <svc> --fixable -o json              # everything with a fix, with origin + pkgPath
kuso vulns show <p> <svc> --origin app --fixable          # what the repo itself must change
# after the fix is pushed and the build is live:
kuso vulns scan <p> <svc> --wait                          # confirm the counts dropped
kuso vulns ignore add <p> <svc> CVE-… GHSA-… --reason "pnpm's bundled tar, build-time only" --expires 30d
```

Rules for agents: fix `app` findings in code before ignoring anything. Never ignore a finding
just to make the count go down; the reason must say why it can't be exploited here or why
there is no fix yet. Give every ignore an `--expires`, so the finding comes back for review.
Don't change `kuso vulns policy` or instance settings unless the user asks.

## Preview (PR) environments

- Enable: `kuso project update <p> --previews=on --github-installation <id>`
  (find the install id with `kuso github installations`; the GitHub App must be
  installed on the repo's org). Auto-expire: `--previews-ttl <days>`.
- On PR open/reopen/sync kuso spawns `<svc>-pr-<N>` envs (+ a cloned, seeded,
  isolated preview DB `<addon>-pr-<N>` and an empty per-PR redis), builds from
  the PR branch, and tears them down on close/merge (in-flight preview builds
  are auto-cancelled). Previews are pinned to 1 replica, no autoscaling. s3 and
  other addon kinds stay shared with production.
- Only production services get previews. Env-group clones (`api-qa` from
  `kuso env-group create <p> qa`) never do.
- **Preview host base**: `kuso project update <p> --previews-domain <base>` makes
  preview hosts `<svc>-pr-N.<base>` (e.g. `frontend-pr-35.tickero.bg`) instead of
  the cluster base. Needs wildcard DNS for `*.<base>`.
- Previews respect each service's subscriptions — a no-addons frontend preview
  correctly carries no addon conns; only db-subscribers get the `<addon>-pr-N`
  clone (never production, never non-subscribers). Shared-secret keys follow
  `sharedEnvKeys` the same way production does.

## The commands you'll actually use

```bash
# Where am I? What's running?
kuso get projects [-o json]                     # all projects
kuso status <project>                           # rollup: services, URLs, replicas, latest build, open errors
#   Each env shows state=<raw> (<label>) with the dashboard's labels: Live |
#   Deploying | Building | Degraded | Rollout failing | Stuck | Failing |
#   Sleeping | Maintenance | Stopped | Not deployed, plus the plain-language reason.
#   Rollout failing = the NEW version fails (health check, crash, image pull)
#   while the PREVIOUS version keeps serving: the app is up, the change is bad
#   (undo it: `kuso revision undo`). Stuck = pods can't start (unschedulable,
#   image pull, bad config, rollout stalled >10m); the raw kube message follows.
#   A failed latest build with the last-green image serving reads Live, not an alarm.
#   Same STATUS/REASON columns on `kuso get services` and `kuso get envs`.
kuso get services <project> [-o json]           # service specs + production STATUS
kuso get addons <project> [-o json]             # addons + connection-secret names
kuso service pods <project> <service> [--env <e>]   # pods backing an env
kuso service errors <project> <service> [--since 6h|--since-deploy] [--env <e>] [--resolved]
                                                # error groups (FINGERPRINT, open/recurred/resolved)
kuso service errors show|resolve|reopen <project> <service> <fingerprint>
                                                # occurrences / hide until it recurs / un-hide
kuso service errors summary [--since 6h] [--env <e>]   # error counts of every service in every project
kuso service crash <project> <service> [--env <e>]   # why the container last died: exit, log tail, diagnosis
kuso service events <project> <service> [--env <e>]  # recent pod/deployment kube events
kuso service metrics <project> <service> [--range 24h]  # CPU/mem, traffic, pod usage history
kuso service drift <project> <service>          # spec vs live-pod drift report
kuso health [fix <resource>]                    # cluster-wide reconcile health + one-shot remediation
kuso usage                                      # node/project resource + cost rollup

# Logs
kuso logs <project> <service>                   # newest 200 lines (--lines N: each pod's last N merged by time, newest N kept)
kuso logs <project> <service> -f                # tail (^C to stop)
kuso logs <project> <service> --env <env>       # non-prod env (staging, web-pr-N, ...)
kuso logs <project> <service> --build <id>      # a build pod's logs
kuso logs search <project> [service] --q "<query>" [--since 1h] [--limit 100]
kuso requests <project> [service] [--status 5xx] [--path /x] [--method POST] [--min 500ms] [--env e] [--since 1h]
     # HTTP requests from the ingress: every error and slow one, 1 in 10 of the rest.
     # Needs Traefik's access log (opt-in, docs/REQUEST_LOG.md); the command says so when it's off.
                                                # full-text search the persisted archive
                                                # query is the --q FLAG, NOT positional

# Builds  (NB: a normal `git push`/merge to a tracked branch already deploys —
#          these are for OUT-OF-BAND rebuilds, not the normal ship flow.)
kuso build list <project> <service>             # newest first; status = pending|running|succeeded|failed|release-failed|cancelled
kuso build why <project> <service> [id]         # classified failure cause + suggested fix
kuso build trigger <project> <service>          # manual rebuild of the default branch
kuso build wait <project> <service> [id]        # block on an in-flight build (e.g. from a push); non-zero on failure (--timeout)
#   --dry-run prints what would build and creates NOTHING; --compile-only runs a
#   real build on the shared builder but skips push + promotion.
kuso redeploy <project> <service>               # alias; --branch <name>, or --ref <full 40-char sha> for one commit
kuso build rollback <project> <service> <id>    # re-point production at an older successful build (asks; --yes; --env <e>; --previous instead of <id>)
kuso build retry-release <project> <service> <id>  # re-run a RELEASE FAILED build's hook; promotes on success
kuso build cancel <project> <service> <id>      # kill an in-flight build
#   (branch deletes / force-pushes auto-cancel their in-flight builds)

# Env vars & secrets — see "Env vars & secrets" for the env-set-vs-secret-set rule.
kuso env list <project> <service>               # vars, managed secrets (masked; -r reveals, admin), addon/shared refs
kuso env set <project> <service> KEY=val KEY2=val2     # service-level; multiple K=V OK
kuso env set <project> <service> --env <name> KEY=val  # per-env override (wins over service)
kuso env unset <project> <service> KEY [KEY...]        # --env <name> to drop an override
#   Several keys in one env set/unset roll the pods ONCE (batched), not once per key.
kuso service apply-changes <project> <service> --set K=V... --unset K... [--patch-file p.json] [-m note]
                                                # vars + a spec patch in ONE rollout
kuso env example <project> <service>            # variables the repo's .env.example declares (SET column)
kuso env share <project> <service> KEY [KEY...]        # subscribe svc to shared-secret keys
kuso env unshare <project> <service> KEY [KEY...]      # unsubscribe
kuso secret list|set|unset <project> <service> ...     # same managed Secret; KEY [VALUE|-] positional, --env scopes
kuso shared-secret set <project> KEY=value      # ONE pair per call; subscribed services inherit
kuso shared-secret list|unset <project> [KEY]

# Addon subscriptions (least privilege)
kuso project addon list <project> <service>
kuso project addon subscribe|unsubscribe <project> <service> <addon> [addon...]

# Service spec edits (patch-shaped: only passed flags change)
kuso project service set <project> <service> [--port N] [--runtime rt] \
    [--domains h1,h2] [--replicas N] [--max-replicas N] [--branch b] [--path dir] \
    [--scale-up-stabilization SEC] [--scale-up-pods N] [--scale-up-percent PCT] \
    [--scale-down-stabilization SEC] \
    [--max-concurrent N] [--rate-limit RPS] [--rate-burst N] \
    [--internal on|off] [--private-egress on|off] [--auto-deploy on|off] [--tcp-liveness on|off] \
    [--cap-add CAP]... [--allow-privilege-escalation on|off] \
    [--target-cpu PCT] [--command ARG]... [--dockerfile <rel>] \
    [--release-cmd '...'] [--release-timeout SEC] [--release-clear] \
    [--snapshot-before-deploy on|off] [--previews on|off] \
    [--build-arg K=V]... [--build-args-clear] [--public-env NAME]... [--public-env-clear] \
    [--static-build-cmd '...'] [--static-output-dir dir] [--buildpacks-builder img] \
    [--image-repo X] [--image-tag Y] \
    [--healthcheck-path /healthz] [--healthcheck-port N] [--healthcheck-period SEC] \
    [--healthcheck-timeout SEC] [--healthcheck-failure-threshold N] [--healthcheck-initial-delay SEC]
#   --build-arg / --public-env / --command REPLACE the whole list.
#   --healthcheck-path '' goes back to the TCP port check. Test a path FIRST:
kuso service test-healthcheck <project> <service> --path /healthz [--env e]  # probes a running pod
kuso service image-check <project> <service> ghcr.io/acme/app:v2   # found | not_found | unknown
kuso service branches <project> <service>       # the repo's remote branches (* = default)

# Undo a bad config change (the dashboard's Revert to previous / Revert to default)
kuso revision list <project> service <service>  # CHANGED column: fields / env keys / (revert of X)
kuso revision undo <project> <service> [--dry-run]   # replays the previous value, or the default
kuso revision revert <project> <id> [--env <e>] # --env: image-only revision onto ONE env
#   --previews off opts this service out of PR previews; on follows the project.
#   Sleep (incl. wakeOn --exclude-path): `kuso project service sleep`.
kuso project service volume list|add|rm <project> <service> [name]   # persistent disks
kuso project service volume add <p> <s> data --mount /data --size 5 [--storage-class sc] [--access-mode rwx]
       # rm unmounts but KEEPS the PVC; an RWO volume makes every deploy stop-then-start
kuso project service placement show|set|clear <project> <service> [--label k=v]... [--node n]...
kuso project service deploy-hook <project> <service>   # show URL; --enable / --rotate / --disable

# Crons
kuso cron list <project> [service]
kuso cron add <project> <service> --name N --schedule '*/5 * * * *' --cmd '...'
kuso cron add-command <project> --name N --schedule '...' --image IMG --image-tag TAG --cmd '...'
kuso cron add-http <project> --name N --schedule '...' --url 'https://...'
kuso cron sync <project> <service> <name>       # re-resolve image/env from production
kuso cron edit <project> <name> [--schedule ...] [--suspend ...]   # project crons (http/command)
kuso cron edit-service <project> <service> <name> [--schedule ...] [--cmd ...] [--concurrency ...] \
       [--display-name ...] [--timeout SEC] [--starting-deadline SEC]   # service crons
kuso cron get <project> <service> <name>       # one service cron
kuso cron delete <project> <service> <name>     # kind=service
kuso cron delete-project <project> <name>       # kind=http|command

# One-shot runs (migrations, seeds, console)
kuso run <project> <service> -- sh -c 'rake db:seed'      # NOTE: -- separator, not --cmd
kuso run <project> <service> --follow -- <cmd>            # -f streams logs + blocks; exit code = the run's
kuso run <project> <service> --set-env DEBUG=1 --timeout-seconds 600 -- <cmd>  # always runs against production
kuso run <project> <service> --memory 2Gi --cpu 1 -- <cmd>  # raise the run container's limits
kuso run cancel <project> <run>                           # kill a running one-shot

# Shells + domains
kuso shell <project> <service>                  # sh -l in a pod via the server (admin role; no kubeconfig needed)
kuso domains add <project> <service> <host>     # add a custom domain (--no-tls for HTTP-only)
     [--path /api [--strip-path]] [--redirect-to host] [--header 'N: v'] [--replace]
kuso domains remove <project> <service> <host>  # alias: rm
kuso domains list <project> <service>
kuso domains status <project> <service> [--env e] [--fresh]   # per-host DNS + cert state and what to do

# Imperative resource creation
kuso project create <name> --repo <url> [--domain <d>] [--branch <b>] [--previews]
kuso project update <name> [--domain <d>] [--previews=on|off] [--previews-ttl <days>] \
       [--previews-domain <base>] [--github-installation <id>] [--always-on on|off] \
       [--max-concurrent N] [--rate-limit RPS] [--rate-burst N] \
       [--repo <url>] [--branch <b>] [--repo-path <dir>] [--repo-clear] \
       [--incident-monitoring on|off]
kuso project addon add <project> <name> --kind <kind> [--version <v>] \
       [--size small|medium|large] [--ha] [--tls disable|require] \
       [--storage-size 20Gi] [--database <name>] [--pooler [--pool-size N]]
kuso project addon pooler enable|set|disable <project> <addon> [--pool-size N] \
       [--external-backend on|off --host h --port p]
kuso project addon update <project> <addon> [--tls ...] [--version ...] [--size ...]
       # NB: version/ha/storageSize/database changes are rejected (409) on live addons,
       # and size too unless it keeps the same storage request — migrate via
       # addon-backup instead. --tls flips live (restart consumers after).
kuso project addon placement show|set|clear <project> <addon>   # pin to labeled nodes
kuso project service add <project> <name> --runtime <rt> [--port N] [--path <subdir>] \
       [--dockerfile <rel>] [--replicas N] [--max-replicas N] \
       [--from-service <svc> --command ./worker] \
       [--release-cmd '...' [--release-timeout SEC]] [--snapshot-before-deploy on|off] \
       [--build-arg K=V]... [--public-env NAME]... \
       [--static-build-cmd '...' --static-output-dir dir] [--buildpacks-builder img]
       # runtime: dockerfile | nixpacks | buildpacks | static | worker | image
       # for --runtime image: --image-repo X --image-tag Y (do NOT put X:Y in --image-repo)
kuso environment add <project> <service> <name> --branch <b> [--seed-from <env>] \
       [--addons <kinds>] [--share-addons] [--host <fqdn>]
kuso project delete <name> [--purge-data] [-y]  # cascades services/envs/addons/secrets;
       # PVCs KEPT unless --purge-data (required for a clean delete+recreate — else the
       # recreated postgres inherits the old data dir + password and crashloops on SASL)
kuso project export <name> [--out kuso.yaml]    # dump live state as kuso.yaml (-o is NOT the output file)
kuso github installations                       # find a GitHub App installation id

# Maintenance
kuso doctor                                     # pre-flight checks (incl. webhook health)
kuso version
kuso upgrade --check                            # see if a newer kuso-server is available
kuso upgrade --version vX.Y.Z                   # upgrades the SERVER, not the CLI; asks first (--yes)
kuso upgrade status --wait                      # block on a running update (started anywhere); non-zero on failure
kuso revision list <project> <kind> <name>      # kind ∈ {service, environment, addon, cron}
kuso revision revert <project> <id>             # replay an old snapshot
kuso token create --name ci --access deploy --project shop   # scoped API token (printed ONCE); --access read|deploy|full

# Admin-only (settings:admin role)
kuso db sql|tables|columns|rows <p> <addon> ... # read-only SQL browser (postgres + clickhouse)
kuso db connect <project> <addon> [--exec]      # tunnel + client from laptop
kuso db port-forward <project> <addon>          # open local TCP port
# GOTCHA — both `db` tunnels front the kube pods/portforward subresource. If the
# tunnel LISTENS locally but every connection dies with "connection terminated
# unexpectedly", the server tells you the RBAC fix since v0.18.118; when the
# tunnel is unavailable, run DB work IN-CLUSTER via `kuso run` instead.
kuso backup settings get|set / backup health    # addon-backup S3 bucket config
kuso backup state download|restore               # CRs + Secrets, sealed (the DB dump has neither); see docs/BACKUP_RESTORE.md
kuso instance-secret list                       # instance-wide shared secrets
kuso role list|create|edit|delete               # RBAC roles
kuso node add-token / pending / list / label    # cluster node bootstrap + labels
kuso instance-config podsize list               # pod-size presets
```

## Admin & inspection commands

The rest of the web UI's admin and inspection screens. Commands marked
(admin) return 403 for other users. Changes go live as soon as the command
returns, so preview them with `--dry-run` where it exists.

```bash
# Inspect
kuso service metrics <p> <s> [--env staging] [--range 24h] [-o json]  # pod CPU/mem + req/s, 5xx ratio, p95
kuso logs search <p> --q 'timeout' --since 1h     # whole project; add a service to narrow it
kuso get storageclasses | kuso get domains        # (admin) volume classes; every Ingress host
kuso github status | kuso github tree <owner/repo> [--path apps]   # app config; pick a monorepo subpath
kuso notifications event-types                    # values for --events / --mention-on
kuso health orphans                               # leftover conn Secrets / PVCs of deleted addons

# Single-row DB edits (admin). The full primary key is required, the row is
# returned, and delete prompts unless --yes. Bulk or schema changes still
# belong in a migration (see "Writing to a database").
kuso db row insert <p> <addon> --table todo --set title=x [--null col]
kuso db row update <p> <addon> --table todo --where id=7 --set done=true
kuso db row delete <p> <addon> --table todo --where id=7 --yes

kuso env-group set-branch <p> <group> <service> <branch>   # one service on another branch (not production)
kuso node remove <node> --dry-run                 # (admin) list the volumes that would be lost

# More inspection / ops
kuso audit --app <p>[/<svc>]                      # who changed what (no --app = instance-wide, admin)
kuso get events [--namespace ns] [--type Warning] # kube events, no kubectl needed
kuso env detected <p> <s>                         # env names the code/crash logs reference
kuso service restart <p> <s> [--env e]            # roll pods without a rebuild
kuso run list <p> <s>                             # past one-shot runs
kuso project grant add <p> --user u --role editor # per-project access
kuso notifications create discord|slack|webhook|… --url … [--events build.failed,…]
kuso remote select <name>                         # switch between configured instances
kuso migrate coolify --coolify-url … --coolify-token …   # dry-run unless --apply

# Access (admin)
kuso user get|set <id> [--email …] [--active=false]
kuso user profile set-password [--stdin]          # your own; revokes ALL your tokens → kuso login again
kuso user totp status|enable|disable|recovery-codes  # your own two-factor login; kuso login --code <code>
kuso user totp reset <user>                       # admin: user lost their authenticator
kuso instance-config auth-settings get            # whether password login is off
kuso group update <id> --name … | kuso group tenancy set <id> --project shop=editor
kuso token list --all | token create --user <id> | token revoke <id> --any
kuso invite accept <token> --username u --email e --password-stdin --api <url>   # no login needed

# Platform (admin)
kuso drain get|update <id> [--header K=V] [--remove-header K] [--enabled=false]
kuso incident-agent settings get | settings set --enabled[=false] [--cooldown-hours N] [--dry-run]
kuso incident-agent set-discord --bot-token-file - --channel <id> [--dry-run]
kuso incident feedback <id> --text "…"            # records a reply; never approves a fix
kuso health orphans delete --kind orphan_addon_pvc --namespace ns --name n [--dry-run]   # data is gone
```

## How a deployment actually flows

```
git push → GitHub webhook → kuso receives push event
  → matches services whose default branch OR a persistent env's tracked branch == pushed branch
  → creates a KusoBuild CR with the commit SHA
  → kuso-server's build controller renders a build Job
    → init: clone (with App-installation token if private)
    → init: env-detect (scans repo for ${process.env.X} usages)
    → buildctl client: the shared kuso-buildkitd daemon builds the image, pushes to the in-cluster registry
  → on success: build poller checks for spec.release.command
    → IF release.command set:
        → create <env>-release-<short-tag> Job with the new image + env's envVars/envFromSecrets
        → poll until Complete or Failed (or timeout)
        → on Failed/timeout: mark build release-failed, do NOT promote, fire notify event
        → on Complete: proceed to image promote
    → ELSE: skip directly to image promote
  → patches env.spec.image.tag → operator reconciles → updates Deployment template
  → kube rolls a new ReplicaSet (maxSurge:1, maxUnavailable:0 — zero downtime)
  → old pod terminates once new pod's readinessProbe passes
```

What can go wrong, in rough order of frequency (start with `kuso build why`):

1. **GitHub App not installed on the repo's owner** → clone 404s. Build clones auto-resolve the installation from the repo URL; PR PREVIEWS additionally need the install bound on the project: `kuso project update <p> --github-installation <id>`.
2. **Transient clone failure** → `Could not resolve host: github.com` is usually a momentary DNS blip in the build pod. Just re-trigger.
3. **Build OOM** → "exit code 137" / `cannot allocate memory` in the build's failure message. Dockerfile/nixpacks/static builds compile inside the shared `kuso-buildkitd` daemon, not the build pod, so raising the build memory limit (Settings → Build) does nothing for them (it only affects buildpacks builds). Node sizes its heap from the host's RAM, so cap it in the Dockerfile: `ENV NODE_OPTIONS=--max-old-space-size=3072` before the build step. `NODE_OPTIONS` set via `kuso env` is stripped from build env, so the Dockerfile is the only place it works.
4. **App reads wrong port** → kuso always sets `$PORT` to the service spec's port. Apps that hardcode `3000` while spec says `8080` fail readiness. Fix: bind to `process.env.PORT || 3000`.
5. **App redirects to wrong host on a custom domain** → kuso routes correctly; the app's `NEXTAUTH_URL` / `AUTH_URL` / `APP_URL` is hardcoded to the auto-domain. Fix: `kuso env set` then `kuso redeploy`.
6. **CrashLoopBackOff with no logs** → readiness/liveness probe failing before the app prints. Tail with `kuso logs -f`; the previous pod's last 200 lines persist in the archive even after pod GC. Also check `kuso service errors`.
7. **`release-failed` → new pods never come up** → the release hook (migration) blocked promote BY DESIGN; the env keeps its last GREEN image. `kuso build why`, then fix the migration and re-trigger — or, if the failure was transient (DB briefly unreachable), `kuso build retry-release <p> <s> <id>` re-runs just the hook and promotes on success.
8. **`InvalidImageName` / pod image `:latest`** → the env's `spec.image` is empty (never promoted). Causes: a release-failed build (see #7), or a recreated preview env whose terminal build didn't re-promote (self-heals on v0.17.25+). Fix: re-trigger the build.
9. **Exit 127 right at container start (marketplace-style images)** → image drops root itself (setpriv/gosu) but kuso strips capabilities. Fix: `--cap-add SETUID --cap-add SETGID --allow-privilege-escalation on` (see "Marketplace").
10. **Build fails/mis-builds reading a secret at BUILD time (v0.23.0+)** → secret-sourced env vars are withheld from the build (anti-leak); build log shows `secret-sourced build env vars are no longer passed as build-args`. Typical culprit: `prisma migrate deploy` in the build script (→ move to a release hook), or a Dockerfile `ARG <secret>` (→ `RUN --mount=type=secret,id=<KEY>`). See "Build-time vs runtime" under Env vars & secrets.

## Debugging a misbehaving service — the standard playbook

```bash
# 1. What does kuso think is running?
kuso status <project>
kuso service pods <project> <service>           # pods + phases for the env

# 2. Latest build — succeeded? Failed with what? Let kuso classify it.
kuso build list <project> <service>
kuso build why <project> <service>              # cause + suggested fix

# 3. Live logs.
kuso logs <project> <service> -f

# 3b. Crash-looping, Stuck or Rollout failing? Why the container died + kube events.
kuso service crash <project> <service>
kuso service events <project> <service>

# 4. Aggregated recent errors + archive search (NOTE the --q flag).
kuso service errors <project> <service> --since-deploy
kuso logs search <project> <service> --q "ECONNREFUSED" --since 24h

# 5. Env vars — is what you expect actually set? Any drift?
kuso env list <project> <service>
kuso service drift <project> <service>

# 6. Pop a shell to poke around (goes through the kuso server; needs the admin role).
kuso shell <project> <service>

# 7. Force a fresh build + roll.
kuso redeploy <project> <service>
```

## Editing safely — what's hot-swappable vs. what triggers a rollout

| Change                         | Effect                                           |
| ------------------------------ | ------------------------------------------------ |
| `env set KEY=...`              | Rolls a new pod (spec literal or managed-Secret change). |
| `env set --env <n> KEY=...`    | Rolls only that one env's pod.                   |
| `env share/unshare KEY`        | Rolls the service's pod(s) (changes mounted secrets). |
| `shared-secret set KEY=...`    | Rolls every SUBSCRIBED service in the project.   |
| `addon subscribe/unsubscribe`  | Rolls that service's pod(s).                     |
| `domains add <host>`           | Live — Ingress + LE cert mint, no pod restart.   |
| `domains remove <host>`        | Live — Ingress update only.                      |
| `service set --port/...`       | Rolls a new pod when the field is in the template.|
| `release` block change         | Takes effect at NEXT deploy. Existing pods unaffected. |
| `wakeOn.excludePaths` change   | Re-propagates to env's replicaCount on next save.  |
| `addon update --tls`           | Addon pod restarts; consumers keep stale sslmode until THEY restart. |
| Addon password rotation        | Existing pods keep old creds until they restart. |
| `command` override (v0.18+)    | Rolls a new pod with the container CMD replaced.  |

**Container command override (v0.18+):** any runtime (not just `worker`)
can override the image's default CMD via `spec.command`. Use it when an
image bundles several processes that contend for the same `PORT` — point
the command at the single process kuso should serve. Set it with
`kuso project service set <p> <s> --command node --command server.js` (replaces
the argv; `--command ''` clears it) or `--command` on `service add` (worker only).

Only edit production env-vars when you mean to. The web UI shows a **Diff Confirm** modal before applying; the CLI applies immediately. Every spec edit is snapshotted — `kuso revision list/revert` undoes a bad one.

## Best practices — the short list

Habits that prevent the failure modes this platform actually sees. If you read
nothing else in this skill, read this.

**Shipping**
- **A merge to the tracked branch IS the deploy.** Don't run `build trigger`
  as part of a normal ship — it's for out-of-band rebuilds only.
- **Put schema changes in a release hook** (`spec.release.command`), not in a
  manual step. A failed hook BLOCKS promotion, so the last green image keeps
  serving instead of half-deploying against an un-migrated DB.
- **Verify after deploying**: `kuso status <p>` for the rollup, then
  `kuso logs <p> <s>` if a service didn't go green. `kuso build why <p> <s>`
  explains a failed build in plain language with a copy-pasteable fix.

**Data**
- **Read with `kuso db sql`, write with `kuso run`.** Never hand-edit
  production rows. See "Picking a DB access path" for the full ladder.
- **Snapshot before anything destructive.** `spec.snapshotBeforeDeploy` gives
  you a one-click restore point on every deploy that runs a migration.
- **Don't leave public-TCP enabled.** It's an internet-facing port guarded only
  by the DB's own password. Open it deliberately, close it when done.
- **Configure off-cluster backups.** A PVC survives pod restarts and helm
  upgrades — it does NOT survive node failure or addon deletion.

**Secrets**
- **Never paste credentials into a command.** They're already in the pod env;
  `kuso run` inherits them and `kuso db` resolves them server-side.
- **Subscribe services to only the addons they need**
  (`kuso project addon subscribe/unsubscribe`). A new service mounts every
  addon until its list is set (see "Subscriptions"), which puts `DATABASE_URL`
  in your public frontend.
- **Use `env set` for most values** — the server keeps secrets off the spec on
  its own; reserve `secret set` for per-env values, stdin input, or when a
  project's CLAUDE.md requires it.

**Changing things safely**
- **Check blast radius before editing a running service.** The "Editing safely"
  table above says which fields hot-swap and which roll pods.
- **Every spec edit is snapshotted** — `kuso revision list <p> service <name>`
  then `kuso revision revert <p> <id>` undoes a bad change.
- **Prefer a named env (`staging`) over testing in production.** It tracks its
  own branch and gets its own addons.

## When NOT to use kuso

- You need to inspect a non-kuso pod or raw cluster state → `kubectl` is fine, but you'll need a kubeconfig pointing at the cluster (which the user typically does NOT have on their dev machine).
- You're debugging the operator itself → `ssh` to the cluster + `kubectl logs -n kuso-operator-system deploy/kuso-operator-controller-manager`.
- A feature has no CLI verb yet → set it in `kuso.yml` + `kuso apply` where the field exists there, otherwise `kuso api PATCH …` (auth handled for you). That's the sanctioned path, not a workaround.

For everything else — **reach for `kuso`**. If a CLI command fails or returns confusing output, that's a real bug; don't paper over it with raw `kubectl`.

## kuso.yml shape (reference only — prefer the imperative path)

The parser is strict: an unknown key is a hard error from `kuso apply`. Full field list: `docs/KUSO_YML.md` in the kuso repo.

```yaml
apiVersion: kuso/v1
project: my-product
baseDomain: my-product.example.com
prune: false          # true = delete services/addons/crons missing from this file

services:
  - name: web
    repo: https://github.com/me/my-product   # repo is per service; no project-level default
    branch: main
    runtime: dockerfile
    port: 3000
    domains: [{ host: my-product.com, tls: true }]
    # NO need to set DATABASE_URL etc. here — addons auto-inject.
    env:
      NODE_ENV: production
      API_URL: ${{ api.URL }}                # in-cluster URL of the api service
      SESSION_SECRET: { generate: hex32 }    # minted once, stored in the service Secret
      STRIPE_SECRET_KEY: { secret: true }    # set out-of-band; apply leaves it alone
    scale: { min: 1, max: 5, targetCPU: 70 }
    # NOTE: per-service subscriptions (subscribedAddons / sharedEnvKeys) are
    # NOT expressible in kuso.yml — use `kuso env share/unshare` and
    # `kuso project addon subscribe/unsubscribe` after apply.

  - name: api
    repo: https://github.com/me/my-product
    path: api
    runtime: dockerfile
    port: 8080
    # v0.16+ release hook — runs as a Job before image promote
    release:
      command: [./bin/migrate]
      timeoutSeconds: 600
    sleep:
      enabled: true
      afterMinutes: 30
    # sleep.wakeOn.excludePaths is NOT a kuso.yml field — set it with
    # `kuso project service sleep --exclude-path` (see "wakeOn excludePaths"); apply leaves it untouched.
    scale: { min: 0, max: 5, targetCPU: 70 }

addons:
  - name: db
    kind: postgres
    version: "16"
    size: small
    tls: require          # v0.18.123+ — postgres wire TLS (default: disable)
    backup:
      schedule: "0 3 * * *"
      retentionDays: 14
  - name: cache
    kind: redis
  - name: queue
    kind: nats
    ha: true              # v0.15+ — 3-replica clustered JetStream

  # External addon (PlanetScale / Neon / RDS / Hetzner Cloud)
  - name: prod-db
    kind: postgres
    external:
      secretName: tickero-planetscale   # user creates this with DATABASE_URL
    backup:
      schedule: "0 3 * * *"
      retentionDays: 14

# Project crons only (kind: http | command). Service crons (run on a service's
# image) are created with `kuso cron add`, not kuso.yml.
crons:
  - { name: warm-cache, kind: http, schedule: "*/10 * * * *", url: https://my-product.com/api/warm }
```

## Quick reference card

```text
get projects                  list every project
status <p>                    project rollup (services, URLs, replicas, builds)
logs <p> <s> [-f]             tail or stream pod logs (--build <id> for build logs)
logs search <p> <s> --q "..." search persisted archive (note: --q FLAG)
service errors|pods|drift     aggregated errors (show/resolve/reopen) / pod list / spec-vs-live drift
service crash|events          last container death + diagnosis / kube events
service test-healthcheck|image-check|branches   probe a path / registry has tag? / repo branches
service apply-changes         vars + spec patch in one rollout
revision undo <p> <s>         undo the newest config change (previous value or default)
# NB: push/merge to a tracked branch AUTO-deploys — the build cmds below are out-of-band.
build list <p> <s>            build history; status incl release-failed, cancelled
build why <p> <s>             classified failure cause + suggested fix
build trigger <p> <s>         MANUAL rebuild w/o a new commit (runs release hook); --dry-run = plan only
build rollback <p> <s> <id>   re-point production at older successful build
build retry-release <p> <s> <id>  re-run a RELEASE FAILED hook, promote on success
build cancel <p> <s> <id>     kill an in-flight build
redeploy <p> <s>              same as build trigger; --branch / --ref for other refs
run <p> <s> -- cmd…           one-shot Job (NOTE: -- separator); run cancel to kill
shell <p> <s>                 exec into a pod
env list/set/unset            service vars (K=V; --env <n> per-env). DEFAULT for most vars.
env share/unshare <p> <s> K   subscribe/unsubscribe service to shared-secret keys
secret list/set/unset         same managed Secret (KEY [VALUE|-] positional) — per-env / stdin values
shared-secret list/set/unset  project-level vars (ONE K=V/set; subscribed services inherit)
project addon subscribe/unsubscribe/list   per-service addon mounts (least privilege)
domains add/remove/list/status   custom hostnames (--env <n> to scope; else mirrors to production); status = DNS/TLS
get addons <p>                addons + their conn-secret names
environment add <p> <s> <n> --branch <b>   long-lived env tracking a branch
addon-backup download|list|restore|run|schedule|unschedule|pitr    addon data backups (download --key = a stored one)
cron list/get/add/add-http/add-command/sync/edit/edit-service/delete[-project]
marketplace list/info/deploy  one-click apps (gitea, n8n, obsidian-livesync, uptime-kuma, ...)
import compose <file>         convert docker-compose (dry-run by default)
project create --repo --domain
project addon add --kind [--tls require] [--pooler]
project addon pooler enable|set|disable   PgBouncer in front of postgres
project service add --runtime [image|dockerfile|nixpacks|buildpacks|static|worker]
project service set           patch port/domains/replicas/branch/caps/release/build config on a live service
project service volume|placement   persistent disks / node pinning
project service deploy-hook   show (default) / --enable / --rotate / --disable the deploy URL
project service stop|start    hard-stop (no wake-on-traffic) / resume
project delete <p>            cascades to services/envs/addons
health [fix <r>]              reconcile health + one-click remediation
doctor                        pre-flight checks
backup --file <file>          control-plane pg_dump; backup settings/health for addon S3
upgrade --check / --version vX.Y.Z   upgrades the SERVER (asks; --yes)
upgrade status [--wait]       show / block on the running server update
version
```

When in doubt: `kuso <command> --help` always works and always has examples.
