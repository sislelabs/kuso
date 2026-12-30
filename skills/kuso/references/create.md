# Creating a project, service and environment

## Quickest: `kuso launch` from the code

```bash
kuso launch                                  # in the repo (or a monorepo app's directory)
kuso launch ./apps/web --project shop
kuso launch https://github.com/acme/todo --yes -o json   # public github.com repo, no checkout
```

It reads the code and shows one plan: the service (runtime and port, from the Dockerfile or the framework), a health check when the source has a `/healthz`-style route (found only in a local checkout, not from a repo URL: add it afterwards with `kuso project service set --healthcheck-path`), a release hook for the migrations it finds (prisma migrations, a `migrate` package script, Django, Rails, alembic), the addons the dependencies point at (pg or a prisma postgres schema → Postgres, redis/ioredis/bullmq → Valkey, an S3 SDK → S3, mongoose → MongoDB, amqplib → RabbitMQ, nats, kafkajs → Redpanda), and the variables `.env.example` lists: addon references for differently named URLs, generated secrets for keys like `SESSION_SECRET`, and the ones you still set yourself (third-party keys). The addons' own variables (`DATABASE_URL`, `REDIS_URL`) arrive by themselves.

One yes (or `--yes`) writes `kuso.yml`, creates the project if needed, applies it, starts the first build and waits until it serves, then prints the URL. Nothing changes before that. A repo that already has `kuso.yml` is refused: use `kuso apply`. The plan runs one service; for a compose file with several, `kuso import compose`. Set the listed unset keys afterwards with `kuso secret set <p> <s> KEY -`.

## Imperative path (recommended) — create everything via subcommands

```bash
# 1. Project. Leave --repo out for image services only. --domain sets the base domain.
kuso project create shop \
  --repo https://github.com/acme/shop \
  --domain shop.example.com

# 2. Addons. A service created after them mounts their conn secrets
#    (references/env-vars.md; tighten in step 5b). One that already exists
#    needs `kuso project addon subscribe`.
#    --wait blocks until it is up.
kuso project addon add shop db --kind postgres --version 16
kuso project addon add shop storage --kind s3
kuso project addon add shop cache --kind redis
# All IMPLEMENTED kinds (chart renders a real workload + conn secret):
#   postgres, redis, valkey, mongodb, mysql, rabbitmq, s3, mailpit,
#   nats, meilisearch, clickhouse, redpanda (Kafka API).
# RESERVED-but-not-implemented (creating one renders only a "pending"
# marker — DON'T use as if it works): memcached, elasticsearch,
# kafka (use redpanda), cockroachdb, couchdb.
# Postgres wire TLS (off by default): --tls require  (references/addons.md).

# 3. Service from a repo (default: build via dockerfile)
kuso project service add shop web \
  --runtime dockerfile --port 3000
# 3a. Monorepo with a non-standard Dockerfile name/path:
#     --dockerfile is RELATIVE to --path; default is "Dockerfile".
kuso project service add shop web \
  --runtime dockerfile --path . --dockerfile apps/web/Dockerfile.dev --port 3000

# 3b. OR: service from a pre-built registry image (no build)
#     kuso asks the registry first; a tag that doesn't exist is refused (--skip-image-check)
kuso project service add shop web \
  --runtime image \
  --image-repo ghcr.io/acme/shop \
  --image-tag v1.2.3 \
  --port 3000
#     Private registry? Store a login, then attach it to the service.
#     The password is read from stdin and never returned.
echo "$GHCR_TOKEN" | kuso registry login shop ghcr.io --username octo --password-stdin
kuso project service set shop web --image-pull-secret ghcr.io   # '' detaches
kuso registry list shop        # logout refuses while a service uses it

# 4. Domains
kuso domains add shop web shop.example.com

# 5. Env vars — default `kuso env set` (the server stores most values in the
#    service's managed Secret). `kuso secret set` writes the same Secret; use it
#    for --env scoping, stdin input, or when the project's CLAUDE.md requires it.
kuso env set shop web NODE_ENV=production NEXT_TELEMETRY_DISABLED=1
pbpaste | kuso secret set shop web STRIPE_SECRET_KEY -   # value on stdin, never in the command
# Values shared across services → project-level shared secret (one key/call):
pbpaste | kuso shared-secret set shop JWT_SECRET=-       # subscribed services inherit it
# Addon-conn key whose NAME differs from what your app reads → ${{ }} alias:
kuso env set shop web 'S3_ACCESS_KEY=${{ storage.S3_ACCESS_KEY_ID }}'

# 5b. Least privilege: trim a public frontend to no addons + no secrets.
kuso env share shop web ENVIRONMENT                # only this shared key
kuso project addon unsubscribe shop web db cache   # drop DB/redis conns
kuso project addon list shop web                   # verify what's mounted

# 6. The first build starts on its own: `service add` triggers it for
#    repo-based runtimes and prints whether it started (`--no-build` skips it, so
#    you can set env vars first). After that, every push
#    to the tracked branch auto-builds+deploys. Run `kuso build trigger` only if
#    the add output says the first build did not start.
#    Monorepo: every push builds every service of the repo unless the service
#    sets watch paths; then a push builds it only if a changed file matches.
#    List shared code the service depends on too:
#      kuso project service set shop web --watch-paths 'apps/web/**,packages/ui/**'
#    ('' clears them; kuso.yml: `watchPaths: [...]`). A push whose file
#    list the git host truncated builds anyway. `[skip ci]`, `[ci skip]` or
#    `[skip kuso]` in the head commit message makes kuso ignore the push
#    entirely (no builds, no kuso.yml apply). Both also hold for deploy
#    hooks on GitLab, Gitea and Forgejo; Bitbucket sends no file list, so
#    there watch paths don't stop a build. A PR preview follows the
#    same watch paths against every file the PR changes (all services when
#    the host can't list them); skip directives don't apply to previews.
kuso build list shop web

# Watch it
kuso logs shop web -f
kuso status shop
```

This imperative path is **the safe one**. Use it unless you have a specific reason to prefer config-as-code.

## Persistent environments & branch tracking

Long-lived non-production envs (`staging`, `qa`, `client-demo`) are first-class:

```bash
# Create a staging env for one service, tracking the develop branch.
kuso environment add shop web staging --branch develop   # a branch the service doesn't deploy yet needs project admin

# Options:
#   --host <fqdn>       custom host for the env (else auto <svc>-staging.<base>)
#   --seed-from <env>   copy a DB snapshot from another env (e.g. production); the
#                       copy runs in the background (DB empty until it lands):
#                       add --wait to block, or watch `kuso environment get shop staging`
#   --addons <kinds>    which stateful kinds get their OWN per-env instance
#   --share-addons      legacy: share production's addons instead (no isolation;
#                       s3 buckets are mounted read-only unless --s3-read-write)
kuso environment list shop
kuso environment delete shop shop-web-staging   # full env name from `environment list`; production can't be deleted

# Per-env extra hostnames:
kuso environment domain add shop web staging staging.shop.example.com
```

- **A new env starts with production's secret values** (the service's managed secrets and shared secrets), unless it has its own: the command lists them. Override with `kuso env set --env <name>` or `kuso secret set --env <name>` before you point it at anything live.
- **By default a new env gets its own isolated addons** (postgres, mysql, mongodb, redis, valkey, s3), same machinery as PR-preview clones. `--share-addons` opts back into sharing production's. An addon added or subscribed later gets a copy there too; any other kind stays out of it. `addon add` names an older environment that shares it with production instead.
- **Pushes to the tracked branch auto-build that env** — same webhook flow as production. The first build after creation may need `kuso build trigger <p> <svc> --env <name>`. Pass `--env`, not `--branch`: that builds for this environment only.
- **Config-as-code stays production-safe:** a push to a non-default branch deploys its **image only**; `kuso.yml` changes are applied from the default branch alone, so a staging branch can't rewrite production-shared settings.
- Per-env env-var overrides: `kuso env set <p> <svc> --env staging KEY=val`. `kuso env list --env staging` shows the overrides only; the env also gets every service-level variable.
- `kuso environment create <p> <name>`, and `environments:` in kuso.yml, copy every service+addon into a whole new environment at once (project-wide staging). For such an environment, every command that takes a service takes `--env <name>`: `kuso build trigger <p> web --env staging --follow`, `kuso service set <p> web --env staging --replicas 2`, `kuso logs <p> web --env staging`. Changes to `web` made without `--env` (variables, files, crons, scale) don't reach it. kuso stores it as a service called `web-staging`; you never need that name, but it works too and acts in staging. `kuso status` and `kuso get services` show it as web's staging environment. A big one finishes in the background: the command waits for it, and `kuso environment get <p> <name> -o json` shows its `operation` (a raw API call gets 202 and follows that). `kuso env-group ...` is the old name and still works.
- A new environment follows production's branch, so one push deploys both until you give each service its own: `kuso environment set-branch <p> <name> <service> <branch>`.
- A service added to the project after `kuso environment create` made an environment has no copy there; `environment create` again answers "already exists". Give it one with `kuso environment add <p> <service> <name> --branch <branch>` (an image service needs no `--branch`).
- An environment made by `kuso environment add` is not a copy. There, `--env` works only on commands whose `--help` lists it (`env set`, `secret set`, `build trigger`, `logs`, `run`, `exec`, `service restart`, ...). `kuso service set <p> web --env staging` sets only the image (`--image-tag`); for its other settings use `kuso environment override <p> web --env staging --set replicaCount=2` (`references/runtime.md`).
