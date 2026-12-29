# Kuso server: HTTP workflows reference

> **Not a complete endpoint list.** This page covers the main workflows and
> was last fully updated in July 2026. Later routes (rollback, env groups,
> invites, runs, crons, revisions, backups, placement and others) are missing.
> For the full, current set of routes read `server-go/internal/http/router.go`
> and the `Mount` function of each handler in `server-go/internal/http/handlers/`.
> Any route can be called with `kuso api <METHOD> <path>`.

Catalogue of the main endpoints the kuso-server exposes,
the request/response shape, and the web-UI page or CLI command that
triggers it. `AGENT_SMOKE_TEST.md` is the end-to-end walkthrough
against a live cluster.

Conventions:

- Every authenticated route requires `Authorization: Bearer <jwt>` from
  `POST /api/auth/login` (or the OAuth flows below). The session cookie
  (`__Host-kuso_jwt` over HTTPS, `kuso.JWT_TOKEN` on plain-HTTP dev hosts)
  is also accepted on browser-driven endpoints.
- Path params in `{curlies}` mirror chi syntax.
- `body` blocks describe the JSON request body.
- "Trigger" calls out the web-UI page or CLI command that fires the route
  in production usage. (The UI is the Next.js app under `web/`, embedded
  in the server binary.)
- ✅ marks routes that are implemented in `server-go/`.

---

## 0. Health + status

### `GET /healthz` ✅
- Auth: none.
- Response: `{ "status": "ok", "version": "<embedded>" }`.
- Trigger: kuberprobes, uptime monitors.

### `GET /api/openapi.json` ✅
- Auth: bearer, scoped tokens included.
- Response: OpenAPI 3 document of every route, with the access a scoped token
  needs in `x-kuso-scoped-token`. Bodies and query parameters are not described.
- Trigger: `kuso api --spec`.

### `GET /api/status` ✅
- Auth: none (public; the web UI footer reads it pre-login).
- Response: `{ status, version, kubernetesVersion, operatorVersion }`.
- Trigger: web UI footer.

---

## 1. Authentication

### `POST /api/auth/login` ✅
- Auth: none.
- Body: `{ "username": "...", "password": "...", "code"?: "..." }`.
- Response: `{ "access_token": "<jwt>" }`.
- 401 on bad creds (constant-time, no enumeration).
- 401 with code `totp_required` when the password was right and the account
  has two-factor login: send the same body again with `code` (an authenticator
  or recovery code). A wrong or used code is `totp_invalid`.
- 403 with code `local_login_disabled` when password login is off.
- 429 past the caps: per address (an IPv6 /64 counts as one), per address and
  username, per account (except from the network it last signed in from), and
  per account for two-factor codes.
- Trigger: login page; `kuso login` CLI.

### `GET /api/auth/methods` ✅
- Auth: none.
- Response: `{ "local": bool, "github": bool, "oauth2": bool }`.
- Trigger: login page (deciding which buttons to show).

### `GET /api/auth/session` ✅
- Auth: bearer.
- Response: `{ isAuthenticated, userId, username, role, userGroups, permissions, adminDisabled, templatesEnabled, consoleEnabled, shellEnabled, metricsEnabled, sleepEnabled, auditEnabled, buildPipeline }`.
- Trigger: every web-UI page on first paint; CLI `kuso user profile`.

### `GET /api/auth/github` ✅ (only when `GITHUB_CLIENT_*` are set)
- Auth: none. Sets `kuso_oauth_state` cookie (`__Host-` prefixed over HTTPS), redirects to GitHub.

### `GET /api/auth/github/callback` ✅
- Auth: none. Validates state cookie, exchanges code, upserts the
  kuso User row, sets the session cookie, persists
  `GithubUserLink`, redirects to `/`.

### `GET /api/auth/oauth2` ✅ (only when `OAUTH2_CLIENT_*` are set)
- Same pattern as github start.

### `GET /api/auth/oauth2/callback` ✅
- Same pattern; uses `OAUTH2_CLIENT_USER_INFO_URL` for profile.
- That answer must hold `sub` or `id`. Without either the sign-in is refused:
  a username can be given to someone else later.

### Two-factor login ✅
- `GET /api/users/profile/totp`, `POST .../enroll` (password), `.../confirm`
  (code), `.../recovery-codes` (code), `.../disable` (password and code).
- `DELETE /api/users/id/{id}/totp`: admin reset of another user.
- Trigger: Settings, Profile; `kuso user totp`.
- Password logins only. API tokens and GitHub or OAuth2 sign-in don't ask.
- The last admin lost their authenticator and recovery codes: set
  `KUSO_RESET_TOTP_USER=<username>` on the kuso-server deployment, let it
  restart, sign in, then remove it. It removes the factor on every boot while
  it is set.

### `GET|PUT /api/admin/settings/auth` ✅
- Auth: instance admin. Body: `{ "localLoginDisabled": bool }`.
- Turning password login off takes a session that signed in through GitHub or
  OAuth2, and is refused when neither is configured. API tokens keep working.
- The switch is ignored while no provider is configured.
- The provider broke: set `KUSO_FORCE_LOCAL_LOGIN=true` on the kuso-server
  deployment. Password login works until it is removed.
- Trigger: Settings, Sessions; `kuso instance-config auth-settings`.

---

## 2. Users

### `GET /api/users` ✅
- Auth: bearer.
- Response: array of `{ id, username, email, firstName, lastName, isActive, role }`.
- Trigger: admin Users page.

### `GET /api/users/count` ✅
- Response: `{ "count": N }`.

### `GET /api/users/profile` ✅
- Response: `{ id, username, email, firstName, lastName, role, userGroups, permissions }`.

### `PUT /api/users/profile` ✅
- Body: partial `{ firstName?, lastName?, email? }`. Strips role/active.
- 204 on success.

### `PUT /api/users/profile/password` ✅
- Body: `{ currentPassword, newPassword }`. newPassword must be 8 characters to 72 bytes long.
- 204 on success; 403 on wrong current password.

### `POST /api/users/profile/avatar` ✅
- Multipart `avatar` field. Cap 1 MiB.
- Stored as `data:` URL in `User.image`.

### `POST /api/users` ✅
- Body: `{ username, email, password, firstName?, lastName?, roleId?, isActive? }`.
- 201 with summary.

### `GET /api/users/username/{username}` ✅
- 200 with full user shape (no password); 404 on miss.

### `GET /api/users/id/{id}` ✅
- Same as above by id.

### `PUT /api/users/id/{id}` ✅
- Body: partial `{ firstName?, lastName?, email?, roleId?, isActive? }`.

### `DELETE /api/users/id/{id}` ✅
- 204 on success.

### `PUT /api/users/id/{id}/password` ✅ (admin)
- Body: `{ password }`. No current-password check.

---

## 3. Roles + groups + permissions

### `GET /api/roles` ✅
- Slim list `[{ id, name, description }]`.

### `GET /api/roles/full` ✅
- With permissions inlined: `[{ id, name, description, permissions: [{id, resource, action}] }]`.

### `POST /api/roles` ✅
- Body: `{ name, description, permissions: [{ resource, action }] }`.

### `PUT /api/roles/{id}` ✅
- Body same as POST. Replaces permission set wholesale.

### `DELETE /api/roles/{id}` ✅

### `GET /api/groups` ✅
- `[{ id, name, description }]`.

### `POST /api/groups` ✅
- Body: `{ name, description }`.

### `PUT /api/groups/{id}` ✅
- Body same.

### `DELETE /api/groups/{id}` ✅
- Cascades the `_UserToUserGroup` pivot.

---

## 4. Tokens

### `GET /api/tokens/my` ✅
- The current user's tokens.
- Response: `[{ id, name, access, projects, environments, createdAt, expiresAt, isActive }]`.

### `POST /api/tokens/my` ✅
- Body: `{ name, expiresAt, access?, projects?, environments? }` (`expiresAt` is RFC 3339).
  - `access`: `read`, `deploy` or `full` (default).
  - `projects`: names the token is limited to; empty means every project the
    owner can reach.
  - `environments`: names such as `staging` or `preview-pr-7`, or
    `non-production` for all but production. Empty means every environment.
    `production` is refused. A custom environment someone named `live` counts
    as non-production.
- Response: `{ name, token, expiresAt, access, projects, environments }`. The JWT is only
  returned here; the row stores metadata, never the secret.
- The scope is in the signed token and can't be changed after issue. A token
  gets its scope or its owner's current permissions, whichever is less.

| Access   | Allows                                                                 |
| -------- | ---------------------------------------------------------------------- |
| `read`   | Status, builds, logs, errors and metrics. No env values, secrets, exports, crons, runs, shell or SQL. |
| `deploy` | `read`, plus build, cancel, retry release, rollback and restart.        |
| `full`   | Everything the owner can do, or everything in `projects` if set.        |

- A token with `read` or `deploy` access, or with `projects`, can't manage
  tokens, users, groups, grants or the instance, whoever owns it. Addon
  consoles and the `/api/kubernetes` routes are closed to it too, except
  one environment's metrics (`/api/kubernetes/envs/{env}/metrics`, `/timeseries`).
- Other calls answer 403 with the scope they need. The route table is
  `server-go/internal/auth/scope_routes.go`; a route missing from it is refused.
- Logs are readable at every access level, so anything an app prints is too.
- Servers older than this feature reject scoped tokens with 401, and servers
  without environments reject tokens that have them.

A token with `environments` is refused unless the request acts only on those
environments:

- Allowed there, within its access: build, cancel, retry release, restart,
  roll back to a build of the same branch, run commands, set override and
  secret values, password, IP allowlist, maintenance, wake, logs and log search, error
  groups, requests, metrics, pods, events, crash reports, domain status. Name
  the environment (`?env=`) on every read: the server filters by it, and a
  read without it would cover production and is refused.
- Allowed on an addon that is one of those environments' own: read-only SQL,
  logs, pods and events, its connection values, and a tunnel to it
  (`kuso db connect`). Not when the addon is external, is a database on the
  shared instance server, or is mounted by any environment or cron outside
  the token's list.
- `GET .../envs/{env}/resolved` (`kuso dev`, `env pull`) answers with the values
  that belong to the environment alone and lists the names of the rest under
  `withheld`.
- Allowed as a viewer: project, service, environment, addon and build lists,
  with every env value masked.
- Refused: service and project settings, service-wide variables and secrets
  of a service production uses, changing domains or addons, writing SQL rows,
  backups, crons, shared secrets, revisions, fleet-wide and whole-project reads,
  creating or deleting environments, the shell, and
  removing an override or secret (production's value would take its place).
  Overrides take plain values only, not `${{ }}` or Secret references.
- A build is refused when its branch is one production deploys, for the
  service or a `fromService` worker, or the default branch of a service that
  isn't an env-group clone (its crons follow that branch).
- A run is refused in an environment that uses a production addon, a
  read-only bucket included.
- Environments without a `kuso.sislelabs.com/env` label count as production.
- A value production shares with the environment (a project shared secret, an
  inherited service variable) is readable by code running there. Give the
  environment its own value first if the token must not see it.

Each route's rule is in `server-go/internal/auth/scope_env_routes.go`; a route
missing from it is refused.

### Production and project editors

See [ROLES.md](ROLES.md): a changing request of a project editor answers 403
`production_admin_required` unless it acts only on non-production environments or
deploys what production is set up to run. `GET /api/auth/session` has
`editorsMayEditProduction`.

### `GET/PUT /api/admin/settings/production-access` ✅ (admin)
- `{ editorsMayEditProduction, editors: [{ userId, username, projects }] }`; PUT takes the first field.

### People limited to environments

A project grant (and a project on an invite) takes `environments` with the same
names and the same rules. The grant's role then applies only to what acts on
those environments, and the project is otherwise readable as a viewer with
values masked. The holder's API tokens and WebSockets are limited with them,
and a change applies to open sessions.

- A grant without a limit still counts: someone who is a viewer of the project
  and an editor of staging reads production as a viewer.
- Answers for every project at once (errors, uptime, vulnerabilities, the
  notification feed) leave out a project held only on some environments.
- Instance admins are never limited.
- `POST /api/projects/{project}/grants` takes `{ userId | groupId, role?,
  environments? }`. Leaving `environments` out of a re-grant keeps the limit;
  `[]` lifts it. A server from before this feature reads a limited grant as no
  access.

### `DELETE /api/tokens/my/{id}` ✅

### `GET /api/tokens` ✅ (admin)
- All tokens with `{ user: {id, username, email} }` join and the scope fields.

### `POST /api/tokens/user/{userId}` ✅ (admin)
- Body same as `/my`. Mints for an arbitrary user.

### `DELETE /api/tokens/{id}` ✅ (admin)

---

## 5. Audit

### `GET /api/audit?limit=N` ✅
- Limit defaults to 100, clamped to [1, 1000].
- Response: `{ audit: [...], count, limit }`.

### `GET /api/audit/app/{pipeline}/{phase}/{app}?limit=N` ✅

---

## 6. Notifications

Wire envelope: `{ success: bool, data?: ..., message?: string }`.

### `GET /api/notifications` ✅
### `GET /api/notifications/{id}` ✅
### `POST /api/notifications` ✅
- Body: `{ name, enabled, type, pipelines: [], events: [], config: {...} }`.
- `type` ∈ {slack, webhook, discord, mattermost, telegram, pushover, email}.
  URL channels (slack, webhook, discord, mattermost) need `config.url`;
  telegram needs `config.botToken` + `config.chatId`, pushover
  `config.token` + `config.user`, email `config.host`/`from`/`to`.
### `PUT /api/notifications/{id}` ✅
### `DELETE /api/notifications/{id}` ✅

---

## 7. Config

### `GET /api/config` ✅
- Returns `{ settings, secrets }`. `settings` is the Kuso CR spec map
  (not the typed config); `secrets` is currently `{}` (TS server returns
  a list of optional integration env keys but we don't surface them).

### `POST /api/config` ✅
- Body: `{ settings: {...} }`. Replaces the Kuso CR spec wholesale.

### `GET /api/config/banner` ✅
- `{ show, text, bgcolor, fontcolor }` from `kuso.banner` or defaults.

### `GET /api/config/registry` ✅
- The `registry` block from the Kuso CR spec.

### `GET /api/config/clusterissuer` ✅
- `{ clusterissuer: "letsencrypt-prod" }`, the issuer every environment uses. It is not a setting.

### `GET /api/config/templates` ✅
- `{ enabled, catalogs }`.

### `GET /api/config/podsizes` ✅
### `POST /api/config/podsizes` ✅
- Body: `{ id?, name, cpuLimit, memoryLimit, cpuRequest, memoryRequest, description? }`.
### `PUT /api/config/podsizes/{id}` ✅
### `DELETE /api/config/podsizes/{id}` ✅

> **Deferred from TS** (rare admin paths): `GET /api/config/setup/check/{component}`, `POST /api/config/setup/kubeconfig/validate`, `POST /api/config/setup/save`. These are install-flow only and the kubeconfig + namespace handling is done by `hack/install.sh` outside the server.

---

## 8. Projects

### `GET /api/projects` ✅
- All `KusoProject` CRs in the namespace.

### `POST /api/projects` ✅
- Body: `{ name, description?, baseDomain?, defaultRepo: { url, defaultBranch? }, github?: { installationId }, previews?: { enabled, ttlDays? } }`.
- 409 on duplicate name; 400 on missing fields.

### `GET /api/projects/{project}` ✅
- Rolled-up describe: `{ project, services, environments }`.
- *(Addon list is fetched separately; the TS Describe also bundled
  addons but the web UI calls them via /addons anyway.)*

### `DELETE /api/projects/{project}` ✅
- Puts the project in the recycle bin (48 hours by default), stopped;
  `kuso trash restore <project> project/<project>` brings it back. When
  that time is up, or with `?now=true` (`kuso project delete --now`), it
  cascade-deletes envs, services, addons and builds. Addon PVCs are kept
  unless `?purgeData=true` is set (`kuso project delete --purge-data`).

### `GET /api/projects/{project}/services` ✅
### `POST /api/projects/{project}/services` ✅
- Body: `{ name, repo?: { url, path }, runtime?, port?, domains?, envVars?, scale?, sleep? }`.
- Auto-creates the production env on success.

### `GET /api/projects/{project}/services/{service}` ✅
### `DELETE /api/projects/{project}/services/{service}` ✅
- Cascades to every env in this service.

### `GET /api/projects/{project}/services/{service}/env` ✅
- `{ envVars: [{ name, value, valueFrom }] }`. Secret-backed entries
  redact the value.

### `GET /api/projects/{project}/services/{service}/envs/{env}/resolved` ✅
- Auth: `secrets:read` on the project. Scoped tokens are refused. Audited, `no-store`.
- Response: `{ environment, name, production, vars: [{name, value, source, exec?}], unresolved, addons: [{project, name, kind, host, namespace, ha?, inCluster, mounted, usedByProduction}] }`,
  every variable the environment's app sees, in plaintext.
- Trigger: `kuso env pull`, `kuso dev` (see `docs/LOCAL_DEV.md`).

### `POST /api/projects/{project}/services/{service}/env` ✅
- Body: `{ envVars: [...] }`. Replaces the service's env list wholesale.

### `GET /api/projects/{project}/envs` ✅
### `GET /api/projects/{project}/previews` ✅
- PR previews and branch envs, one entry each: `{ name, kind: "pull-request"|"branch", pullRequest?, branch?, services: [{ service, env, url }], lastPushAt?, expiresAt?, reclaimAt? }`. Viewer access.
### `GET /api/projects/{project}/envs/{env}` ✅ (rejects cross-project guesses)
### `DELETE /api/projects/{project}/envs/{env}` ✅
- Refuses production envs.

### `GET /api/projects/{project}/addons` ✅
### `POST /api/projects/{project}/addons` ✅
- Body: `{ name, kind, version?, size?, ha?, storageSize?, database? }`.
- After create, the project's envs get their `envFromSecrets` refreshed to
  include the new addon's `<cr-name>-conn` secret (services with an addon
  subscription list only get it once they subscribe). An addon whose variables
  a service already gets elsewhere is mounted nowhere
  (`kuso.sislelabs.com/mount-on-request` says why); `X-Kuso-Warning` repeats it.
### `DELETE /api/projects/{project}/addons/{addon}` ✅
- Same envFromSecrets refresh after delete.

---

## 9. Secrets (per-service)

### `GET /api/projects/{project}/services/{service}/secrets?env=X` ✅
- `{ keys: [...], env: null|X }`. Values are NEVER returned; only keys.

### `POST /api/projects/{project}/services/{service}/secrets` ✅
- Body: `{ key, value, env? }`.
- Race-free merge-patch (§6.4): two parallel POSTs for distinct keys
  cannot lose updates.
- Bumps `spec.secretsRev` on affected env(s) so helm-operator rolls the
  Deployment (§6.2).

### `DELETE /api/projects/{project}/services/{service}/secrets/{key}?env=X` ✅
- 404 when the key wasn't present (or got concurrent-removed).
- Last-key removal also deletes the Secret CR + detaches it from
  envFromSecrets.

---

## 10. Builds

### `GET /api/projects/{project}/services/{service}/builds` ✅
- Newest first.

### `POST /api/projects/{project}/services/{service}/builds` ✅
- Body: `{ branch?, ref? }`. Empty body is legal.
- Image tag = the resolved commit SHA; manual rebuilds of an
  already-built commit get `<first 12 chars of SHA>-<base36 ms timestamp>`.
- Branch → SHA resolution via GitHub App requires `installationId` on
  the project's spec.github (Phase 6).

### Background poller
- Every 5s by default (disable with `KUSO_BUILD_POLLER_DISABLED=true`).
- Reads the build Job for each build whose status.phase isn't
  succeeded/failed. JobComplete=True → run the release hook (if any),
  then mark succeeded + patch the target env's spec.image with the new
  tag. JobFailed=True → mark failed.

---

## 11. Logs

### `GET /api/projects/{project}/services/{service}/logs?env=X&lines=N` ✅
- Returns `{ project, service, env, lines: [{pod, line}] }`.
- Default 200 lines, capped 2000. env defaults to "production".
- One-shot tail. Live streaming is the WebSocket route
  `GET /ws/projects/{project}/services/{service}/logs` (`kuso logs -f`).

---

## 12. Kubernetes admin

### `GET /api/kubernetes/events?namespace=X` ✅
- Newest first by lastTimestamp, capped at 200.

### `GET /api/kubernetes/storageclasses` ✅
### `GET /api/kubernetes/domains` ✅
- Union of every Ingress host across the cluster.

> **Deferred from TS**: `/api/kubernetes/contexts`. Kuso server-go is
> always single-context (in-cluster ServiceAccount or KUBECONFIG with
> a specific current-context).

---

## 13. GitHub App

### `POST /api/webhooks/github` ✅
- Auth: HMAC sha256 against `X-Hub-Signature-256` using
  `GITHUB_APP_WEBHOOK_SECRET`. No bearer.
- Events handled:
  - `push` → trigger build for every service in the project whose
    repo URL matches and whose default branch matches.
  - `pull_request` opened/reopened/synchronize → ensure preview
    KusoEnvironment per service + trigger a build.
  - `pull_request` closed → delete preview env.
  - `installation` (created / new_permissions_accepted / suspend /
    unsuspend / deleted) → refresh or delete the
    `GithubInstallation` cache row.
  - `installation_repositories` → refresh that installation's repo
    list.

### `GET /api/github/setup-callback` ✅
- Public. Refreshes the installation cache + redirects to
  `/projects/new?github=installed`.

### `GET /api/github/install-url` ✅ (auth)
- `{ configured: bool, url: "https://github.com/apps/<slug>/installations/new" }`.

### `GET /api/github/installations` ✅
- Cached list with repos inlined.

### `GET /api/github/installations/{id}/repos` ✅
- Cached repo list for one installation.

### `POST /api/github/installations/refresh` ✅
- Forces a refresh from GitHub.

### `GET /api/github/installations/{id}/repos/{owner}/{repo}/tree?branch=X&path=Y` ✅
- Recursive git tree at HEAD of branch. Optional path-prefix filter.

### `POST /api/github/detect-runtime` ✅
- Body: `{ installationId, owner, repo, branch, path? }`.
- Response: `{ runtime, port, reason }`.
- Rules: Dockerfile → port from EXPOSE; index.html-only → static port
  80; package.json → nixpacks with a port guessed from the package
  (framework defaults); go.mod / Cargo.toml / Python → nixpacks 8080;
  fallback nixpacks 8080.

---

## 14. SPA (catch-all)

Any GET that doesn't match an `/api/*` or `/healthz` or
`/api/webhooks/*` route returns the page from the embedded Next.js
static export (`internal/web/dist`). The client-side router takes over
from there.

---

## Triggers index

| Web-UI page / CLI command        | Endpoints exercised                                                                                                                                        |
| -------------------------------- | ---------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Login page                       | `GET /api/auth/methods`, `POST /api/auth/login`, `GET /api/auth/github` (start), `GET /api/auth/oauth2` (start)                                            |
| Every authenticated page         | `GET /api/auth/session`, `GET /api/status`                                                                                                                  |
| Dashboard                        | `GET /api/users/count`, `GET /api/audit?limit=20`, `GET /api/projects`                                                                                     |
| Projects list                    | `GET /api/projects`                                                                                                                                          |
| Project detail                   | `GET /api/projects/{p}`, `GET /api/projects/{p}/services`, `GET /api/projects/{p}/envs`, `GET /api/projects/{p}/addons`                                    |
| Project create                   | `GET /api/github/install-url`, `GET /api/github/installations`, `GET /api/github/installations/{id}/repos`, `POST /api/github/detect-runtime`, `POST /api/projects` |
| Service detail                   | `GET /api/projects/{p}/services/{s}`, `GET /api/projects/{p}/services/{s}/env`, `GET /api/projects/{p}/services/{s}/secrets`, `GET /api/projects/{p}/services/{s}/builds`, `GET /api/projects/{p}/services/{s}/logs` |
| Build trigger                    | `POST /api/projects/{p}/services/{s}/builds`                                                                                                                 |
| Secret edit                      | `POST /api/projects/{p}/services/{s}/secrets`, `DELETE /api/projects/{p}/services/{s}/secrets/{k}`                                                          |
| Settings → Users                 | `GET /api/users`, `POST /api/users`, `PUT /api/users/id/{id}`, `DELETE /api/users/id/{id}`                                                                   |
| Settings → Roles                 | `GET /api/roles/full`, `POST /api/roles`, `PUT /api/roles/{id}`, `DELETE /api/roles/{id}`                                                                    |
| Settings → Groups                | `GET /api/groups`, `POST /api/groups`, `PUT /api/groups/{id}`, `DELETE /api/groups/{id}`                                                                     |
| Settings → Notifications         | full `/api/notifications` CRUD                                                                                                                                |
| Settings → Config                | `GET /api/config`, `POST /api/config`, podsizes CRUD                                                                                                   |
| Settings → Tokens (My / Admin)   | `/api/tokens/my*` and `/api/tokens*`                                                                                                                          |
| GitHub webhooks (server-side)    | `POST /api/webhooks/github`                                                                                                                                   |
| GitHub install redirect          | `GET /api/github/setup-callback`                                                                                                                              |
| `kuso login`                     | `POST /api/auth/login`                                                                                                                                        |
| `kuso get projects`              | `GET /api/projects`                                                                                                                                           |
| `kuso project create`            | `POST /api/projects`                                                                                                                                          |
| `kuso project service add`       | `POST /api/projects/{p}/services`                                                                                                                             |
| `kuso build trigger`             | `POST /api/projects/{p}/services/{s}/builds`                                                                                                                  |
| `kuso secret set` / `unset`      | `POST` / `DELETE` `/api/projects/{p}/services/{s}/secrets[/{k}]`                                                                                              |
| `kuso logs`                      | `GET /api/projects/{p}/services/{s}/logs`                                                                                                                     |
| `kuso token create` / `list` / `revoke` | `/api/tokens/my*`                                                                                                                                      |

---

## Known parity deferrals

These TS endpoints are intentionally not ported in the initial cut.
None are load-bearing for the cutover.

| Endpoint                                          | Reason                                                                                  |
| ------------------------------------------------- | --------------------------------------------------------------------------------------- |
| `GET /api/config/setup/check/{component}`         | Install-flow only; `hack/install.sh` covers it.                                         |
| `POST /api/config/setup/kubeconfig/validate`      | Same.                                                                                   |
| `POST /api/config/setup/save`                     | Same.                                                                                   |
| `GET /api/kubernetes/contexts`                    | Go server is single-context.                                                             |
| WebSocket gateway (events.gateway.ts)             | Replaced by per-feature `/ws/...` routes (logs, shell, port-forward).                    |
| Templates module                                  | Out of scope per project decision (you create from custom repos).                       |
