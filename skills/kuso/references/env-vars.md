# Env vars, secrets, references, subscriptions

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
for admins). `env set --secret` forces the managed-Secret path. Setting a name
the service already gets from an addon (`DATABASE_URL` from `db`) or from `env
share` answers 409 `shadowed`, because your value would replace the addon's in
the pods; add `--force` only when that is what you want.

**`secret set` writes that same Secret** (its keys show in `kuso secret list <p>
<svc>`, which never returns values, and in `env list`). Use it when you need what
`env set` lacks: `--env <name>` scoping to a per-env Secret, VALUE `-`/`--from-file`
to keep the value out of shell history, or `--force` to shadow a project-shared
key (409 otherwise). Some project scaffolds' CLAUDE.md mandate `secret set` for
provider secrets (`STRIPE_SECRET_KEY`, `RESEND_API_KEY`, webhook signing
secrets); follow that when it says so.

**`secret generate` for values that only have to be random** (JWT_SECRET,
SESSION_KEY, APP_KEY): the server makes the value and stores it, and you only
ever see a fingerprint, so it never lands in a transcript, shell history or log.

```bash
kuso secret generate shop api JWT_SECRET                     # 32 hex characters
kuso secret generate shop api SESSION_KEY --format base64 --length 48
kuso secret generate shop api APP_KEY --if-missing --env staging   # safe to repeat
```

Formats: `hex` (default), `base64`, `alnum`, `uuid`; `--length` is characters
(at least 16). Without `--if-missing` it makes a new value each time, and the
app sees it after its pods restart. In kuso.yml, `KEY: {generate: hex32}` does
the same once per key. MCP: `set_secret` with `generate`.

## Staged edits from the web UI

Edits made in the web UI wait in its "Review and deploy" bar. They are kept on the server per person (`GET/DELETE /api/projects/{p}/staged`, `PUT …/staged/{service}`), so a closed tab doesn't lose them and teammates see them. Secret-looking values are never stored: they come back blank and marked "value needed". `kuso staged list <p>` shows everyone's; `kuso staged discard <p> [service]` drops your own. Staged edits are not live config: `kuso env list` shows only what is deployed.

## Build-time vs runtime: secrets are NOT available during the build

**The rule:** a `secret set` / addon-conn / any `secretKeyRef`-sourced value is
available to your app **at runtime only**, never during the image build. kuso deliberately **withholds** secret-sourced env vars from the build so
they can't be baked into published image layers (where anyone with registry read
could recover them via `docker history`). A build step that reads a secret gets
an **empty value**.

Such a build fails, or silently bakes wrong config, and the only pointer to the
cause is a WARNING line in the build log: `secret-sourced build env vars are no longer passed as build-args`.

**What breaks, and the fix:**

- **`prisma migrate deploy` (or any DB-connecting step) in the build script.**
  It needs a live `DATABASE_URL`, which is empty at build time. Fix: move it to a
  **release hook** (`kuso.yml` `release: { command: [...] }`, or `service set --release-cmd`)
  — it then runs post-build, pre-promote, WITH runtime secrets and last-green
  semantics (a failed migration blocks promotion instead of half-deploying). See
  `references/deploys.md`. Keep schema-only steps like `prisma generate` in the build —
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
(`publicEnv` sentinels — see https://github.com/sislelabs/kuso/blob/main/docs/FRONTEND_BUILD_TIME_ENVS.md; set the names with
`service set --public-env NEXT_PUBLIC_API_URL`, repeatable, `--public-env-clear` to drop). Only
`secretKeyRef`-sourced values are withheld.

**Dedicated non-secret build-time channel: `buildArgs`.** When you want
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

**When a build fails for no visible reason,** check the build log for the
`secret-sourced build env vars` WARNING; if present, the app relies on a
build-time secret. Move the offending step to a release hook (DB/migration
work) or a `--mount=type=secret` RUN (dockerfile build-time need), then re-trigger.

## `${{ ... }}` reference syntax

The `${{ ... }}` must be the ENTIRE value (no `prefix-${{ ... }}-suffix`).

1. **Addon key (rename/alias)** — `${{ <addon-name>.<KEY> }}` → a `secretKeyRef` into `<project>-<addon>-conn`.
2. **Service-to-service URL** — `${{ api.URL }}` → `http://<project>-api-<env>.<ns>.svc.cluster.local` (in-cluster, resolves per-env, **no port**: the in-cluster Service listens on 80 and forwards to the app's port). Keys: `URL` (same as `INTERNAL_URL`), `HOST`, `PORT` (always `80`, not the app's port), `PUBLIC_HOST`, `PUBLIC_URL` (`https://<public host>`, empty when the service has no ingress). Use `URL` for SERVER-SIDE calls (a Next.js app's `API_URL`); the browser-facing `NEXT_PUBLIC_API_URL` should be `PUBLIC_URL` or the literal public https URL.

`kuso run` jobs resolve `${{ }}` aliases too.

A service ref follows the environment it is read in: in staging `${{ api.URL }}` is staging's `api`. If `api` has no staging environment, nothing answers there; `environment add` warns, and you set the variable for that environment.

Renaming a service (`kuso service rename`) points these variables at its new address in every service and environment, and lists what it changed. Values stored as secrets that hold the old address are only listed; set those again.

## Subscriptions — least privilege (don't leak DB creds into a frontend)

Each service carries two opt-in lists: `sharedEnvKeys` (which shared-secret
keys it inherits) and `subscribedAddons` (which addon conn secrets it mounts).

- **New service:** `sharedEnvKeys` starts as the shared keys that exist then
  (`[]` if none), so a key added later reaches it only after `kuso env share`.
  `subscribedAddons` starts as the addons that exist then, unless you name
  them. A service created by a **push** of `kuso.yml` instead gets no shared
  key and only the addons that push creates; grant the rest with
  `kuso env share` and `kuso project addon subscribe`.
- **An addon added later reaches no service until you subscribe it**
  (`kuso project addon subscribe`; `addon add` prints the command per service).
  A service from an older kuso that never got a list has one written from what
  it mounts when kuso-server next starts.
- **A new addon never takes over variables a service has.** A second postgres,
  a mongodb next to a postgres (both publish `DATABASE_URL`), a valkey next to
  a redis, or an addon whose variable you set yourself is mounted nowhere:
  `addon add` says why and prints the subscribe command. Once subscribed, the
  addon mounted last wins, and `kuso env list` names the one a variable comes
  from. A value set with `kuso env set` beats every addon, except that a staging
  or preview environment's own copy of an addon keeps its variables.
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

An explicitly-empty subscription list means "mount nothing". A public Next.js frontend should end up with
`sharedEnvKeys=[ENVIRONMENT]` and no addon subscriptions — no JWT/payment
secrets, no DB/Redis/NATS conns. Previews respect subscriptions too.

## Validation gotchas (the app refuses to boot if these are wrong)

- Prod apps often reject `sslmode=disable` DSNs. kuso's managed postgres is
  **plaintext by default** — flip `--tls require` (`references/addons.md`) or point the
  app at `DATABASE_URL` as-is if it tolerates it. Prisma migrations: use
  `DIRECT_URL` for `directUrl` (a pooled URL breaks advisory locks).
- A migration release hook needs the addon ready; the release Job's
  wait-for-addons step handles that. An environment's first deploy also waits
  until a just-created addon is up, 10 minutes at most (`build wait` shows
  `waiting for <addon> to start`). For `kuso run` one-shots against a
  just-created addon, wrap in a retry: `sh -c 'for i in $(seq 1 30); do nc -z -w2 <addon-host> 5432 && exec ./cmd; sleep 2; done'`.
- `PORT` is reserved — kuso injects it (= the service port); you cannot
  override it via `env set`.

## Values that need the project admin role

Editors set variables without being able to read secrets, so the server answers 403 (naming the variable) when one of them:

- sets a name that loads code or redirects traffic: `NODE_OPTIONS`, `LD_PRELOAD`, `HTTPS_PROXY`, `NODE_EXTRA_CA_CERTS` and the rest of `kuso api GET config/exec-env-names`
- stores a literal with `$(NAME)`, which Kubernetes replaces with that variable's value. Write `$$(` for a plain `$(`. Values that go to the service's Secret (the `kuso env set` default) are never expanded, so they are fine
- points a browser-visible variable (`NEXT_PUBLIC_*`, `VITE_*`, anything in `publicEnv`) at a credential such as `${{ db.DATABASE_URL }}`
- adds a name without a public prefix (`NEXT_PUBLIC_`, `NUXT_PUBLIC_`, `VITE_`, `REACT_APP_`, `EXPO_PUBLIC_`, `GATSBY_`, `PUBLIC_`) to `publicEnv`, or stores a value containing `__KUSO_RUNTIME_`
- sets a host or base URL that a stored credential goes to: `POSTGRES_HOST`, `REDIS_HOST`, `OPENAI_BASE_URL` and the like always, any other (`SMTP_HOST`, `ACME_API_URL`) when the service already has the credential that goes with it (`SMTP_PASS`, `ACME_API_TOKEN`). A reference to a kuso addon or to a service's `URL`/`HOST` is fine; one to a shared key, an external addon or `PUBLIC_URL` is not. Setting the credential after the host, or with it, is fine too
- adds a stored credential (a shared key, a `${{ }}` reference) next to such a host that isn't the project's own
- changes the content of a secret that a mounted file, or one of the names above, is read from

The same holds for a shared secret's value and for an external addon's keys, since they become variables. It is judged by the result, so it also applies to `kuso apply`, subscriptions and undo.
