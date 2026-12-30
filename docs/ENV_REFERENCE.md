# Server environment variables

Every `KUSO_*` variable that kuso-server reads. All are optional unless noted.

Set one on the Deployment; the pod restarts:

```sh
kubectl -n kuso set env deploy/kuso-server KUSO_HEARTBEAT_URL=https://hc-ping.com/<uuid>
```

`kuso upgrade` keeps values set this way. Put secrets in the `kuso-server-secrets` Secret instead, which the Deployment loads with `envFrom`.
Activator variables go on `deploy/kuso-activator`. Durations use Go syntax (`90s`, `45m`, `2h`; there is no day unit).

## Upgrades

| Variable | Default | Effect |
|---|---|---|
| `KUSO_UPDATE_KILL_SWITCH` | off | `true` refuses to start any update, from the dashboard or the CLI. |
| `KUSO_PLATFORM_DELIVERY_DISABLED` | off | `true` stops kuso-server from updating its own Deployments, CronJobs and ConfigMaps after an upgrade; they are then listed to apply by hand. An update that was already half done is still finished or put back. |
| `KUSO_UPDATE_MIN_AGE_HOURS` | `24` | A release younger than this has no Update button yet; the Updates page says when it appears. `0` removes the wait. |
| `KUSO_UPDATE_CHANNEL` | stable | `canary` skips the age wait. |
| `KUSO_FORCE_LOCAL_LOGIN` | off | `true` allows password login even when it was turned off (break-glass). |
| `KUSO_RESET_TOTP_USER` | none | Username whose two-factor login is removed at boot (break-glass). Unset it afterwards. |
| `KUSO_SHARED_IMAGE_PROJECTS` | none | Comma-separated projects whose in-cluster images every build may use as a base. |
| `KUSO_UPDATER_DISABLED` | off | `true` stops the release check and the update endpoints. |
| `KUSO_REQUIRE_SIGNATURES` | `true` | `false` accepts releases without a valid signature. |
| `KUSO_RELEASE_PUBLIC_KEY` | embedded key | Base64 Ed25519 key. Only used when the build embeds none, or with the next variable. |
| `KUSO_RELEASE_PUBLIC_KEY_ROTATION` | off | `true` trusts `KUSO_RELEASE_PUBLIC_KEY` in addition to the embedded key. |
| `KUSO_RELEASES_REPO` | `sislelabs/kuso` | GitHub repository to poll. |
| `KUSO_REQUIRE_CRDS` | off | `true` refuses to start while a kuso CRD is missing. |
| `KUSO_ALLOW_STALE_CRDS` | off | `true` serves writes although a CRD lacks fields this build writes. Those fields are dropped. |

## Alerts and health

| Variable | Default | Effect |
|---|---|---|
| `KUSO_HEARTBEAT_URL` | unset | Pinged while the control plane is healthy, so an external dead-man's switch notices when kuso itself is down. |
| `KUSO_HEARTBEAT_INTERVAL` | `1m` | Ping interval, at least `10s`. |
| `KUSO_PROMETHEUS_URL` | bundled Prometheus | Base URL for the HTTP alert rules and charts. |
| `KUSO_INGRESS_IPS` | discovered | Comma-separated public ingress IPs for the DNS check. Set it behind an external load balancer or NAT. |
| `KUSO_UPTIME_DISABLED` | off | `true` stops uptime checks. |
| `KUSO_DEPLOY_CHECK_DISABLED` | off | `true` stops deploy checks: no verdicts, no guard, no PR deploy report. |
| `KUSO_UPTIME_EXTERNAL_URL` | unset | Public URL to probe from inside the cluster. Leave unset where a pod can't reach its own public address. |
| `KUSO_UPTIME_INGRESS_URL` | discovered | Traefik base URL for the ingress probe. |
| `KUSO_HEALTH_DISABLED` | off | `true` stops crash, disk and platform alerts. |
| `KUSO_AUTO_REMEDIATE` | off | `true` applies reconcile fixes that keep data and cause no downtime. It stops after three attempts at one problem and sends a notification. |
| `KUSO_PLATFORM_HARDEN_DISABLED` | off | `true` leaves probe and resource floors of Traefik, cert-manager and the operator alone. |
| `KUSO_NODEWATCH_EVICT_AFTER` | `60s` | How long a node may be unreachable before its stateless service pods are moved. Waits for Kubernetes when most nodes are unreachable or no other node can take them. `off` leaves it to Kubernetes. |
| `KUSO_VULNSCAN_DISABLED` | off | `true` stops vulnerability scanning and addon image updates. |
| `KUSO_DEPS_IMAGE` | pinned Renovate release | Image for dependency-update Jobs. |
| `KUSO_VULN_GATE_FAIL_CLOSED` | off | `true` blocks a gated deploy when its scan fails or times out. |
| `KUSO_VULN_GATE_ON_TIMEOUT` | allow | `block` stops a gated deploy whose scan did not finish in time. |

## Database

| Variable | Default | Effect |
|---|---|---|
| `KUSO_DB_DSN` | bundled Postgres | Required in practice: the Postgres DSN, set from the `kuso-postgres-conn` Secret. |
| `KUSO_DB_DIRECT_DSN` | derived | DSN of the primary behind the pooler, for migrations and index builds. |
| `KUSO_DB_MAX_CONNS` | `25` | Connection pool size per replica. |
| `KUSO_DB_STATEMENT_TIMEOUT` | `60s` | Statement timeout on the request path. |
| `KUSO_DB_IDLE_TX_TIMEOUT` | `5m` | Idle-in-transaction timeout. |
| `KUSO_DB_VOLUME_BYTES` | from CloudNativePG | Size of the database volume, for the log budget. |

## Sign-in and access

| Variable | Default | Effect |
|---|---|---|
| `KUSO_ADMIN_USERNAME` | `admin` | Username of the seeded admin. |
| `KUSO_ADMIN_EMAIL` | unset | Email of the seeded admin. |
| `KUSO_ADMIN_PASSWORD_FILE` | unset | File holding the admin password. Seeds the account once. |
| `KUSO_ADMIN_PASSWORD` | unset | The same from the environment; the file wins. |
| `KUSO_ADMIN_PASSWORD_FORCE_RESET` | off | `true` re-applies the configured password at boot and ends that admin's sessions. Remove it afterwards. |
| `KUSO_PROMOTE_USER` | unset | Adds this user to the admin group at every boot. Remove it afterwards. |
| `KUSO_OAUTH_BOOTSTRAP_ADMIN` | automatic | `true` or `false` decides whether the first OAuth login becomes admin. Unset allows it only when no password admin exists. |
| `KUSO_JWT_PREVIOUS_SECRETS` | unset | Comma-separated old signing secrets that stay valid during a rotation. |
| `KUSO_ALLOW_INSECURE_JWT` | off | `1` lets a fresh install start with a weak `JWT_SECRET`. Development only. |
| `KUSO_TRUSTED_PROXIES` | Traefik pods | Comma-separated CIDRs whose `X-Forwarded-For` is believed. |
| `KUSO_TRUSTED_ORIGINS` | own origin | Comma-separated extra origins allowed to open WebSockets. |
| `KUSO_BLOCK_ANON_WS` | off | `true` refuses WebSockets without an Origin. This breaks `kuso shell`, `exec`, `cp` and `logs -f`. |
| `KUSO_WS_PER_USER` | `8` | Open log and shell streams per user and replica. |
| `KUSO_DEV_CORS` | off | `1` allows any localhost origin. Development only. |
| `KUSO_CONSOLE_CONFINE` | on | `off` drops the content security policy around addon consoles. |
| `KUSO_CONSOLE_ENABLED` | off | Feature flag reported to the dashboard. |
| `KUSO_SHELL_DISABLED` | off | `true` refuses every command run in a pod: `kuso shell`, `exec` and `cp`, the browser terminal, MCP `exec` and sandbox exec. The Kuso CR's `kuso.shell.disabled` does the same without a restart. |
| `KUSO_ADMIN_DISABLED` | off | Feature flag reported to the dashboard. |

## Network

| Variable | Default | Effect |
|---|---|---|
| `KUSO_DOMAIN` | from install | Public hostname of the dashboard, used in links. |
| `KUSO_PUBLIC_URL` | unset | Public base URL, where a full URL is needed. |
| `KUSO_HTTP_ADDR` | `:3000` | Listen address. |
| `KUSO_NAMESPACE` | `kuso` | Home namespace. |
| `KUSO_TCP_PROXY_PORTS` | unset | Port range for public addon endpoints, such as `30100-30120`. Each needs a Traefik `tcp-<port>` entrypoint. |
| `KUSO_BLOCK_NODE_IPS` | off (fresh installs set it on) | `true` blocks project pods from node public IPs. Check that pods can still call their own public URLs. |
| `KUSO_ALLOW_PRIVATE_OUTBOUND` | off | `true` lets webhooks and other server-side requests reach private addresses. |
| `KUSO_BLOCK_CIDRS` | unset | Extra comma-separated CIDRs that server-side requests may not reach. |
| `KUSO_REVIEW_BASE_URL` | unset | Neutral host for reviewer links, such as `https://review.example.com/r`. Unset posts no link. A decision made there is posted on the PR (GitHub App repos) and sent as a `preview.reviewed` notification. |
| `KUSO_MCP_HTTP` | on | `off` removes the instance's own MCP endpoint at `/mcp`. |
| `KUSO_METRICS_PUBLIC` | off | `true` serves `/metrics` without authentication. |
| `KUSO_METRICS_SCRAPE_TOKEN` | from install | Bearer token the bundled Prometheus uses. |
| `KUSO_INGRESS_LIMITS` | automatic | Set on the **operator** by kuso-server once the operator may create Traefik middlewares. `false` there keeps per-service ingress limits off. |

## Builds

| Variable | Default | Effect |
|---|---|---|
| `KUSO_RESTORE_TESTS` | unset | `anytime`: a [nightly restore test](BACKUP_RESTORE.md#nightly-restore-tests) doesn't wait for the night. Whether they run at all is a setting: `kuso backup restore-tests on`. |
| `KUSO_BACKUP_MAX_CONCURRENT` | 8 | Scheduled addon and volume backups that run at a time. Later ones wait their turn. `0` lets them all run. |
| `KUSO_BACKUP_SCOPED_KEYS` | on | Each project's backup pods get a temporary key limited to the project's `<project>/` prefix, minted from the storage's STS (AWS, MinIO) and renewed by kuso. `off` puts every project back on the bucket-wide key. |
| `KUSO_BUILD_MAX_CONCURRENT` | from node CPU | Concurrent builds. Settings overrides it. |
| `KUSO_BUILD_ADMIT_TIMEOUT_SECONDS` | `60` | How long an API build request waits for a slot. |
| `KUSO_BUILDKITD_MAX_PARALLELISM` | `3` | Must match `max-parallelism` in the buildkitd ConfigMap. |
| `KUSO_BUILD_START_TIMEOUT` | `10m` | A build pod that can't pull or start within this fails. |
| `KUSO_BUILD_STUCK_TIMEOUT` | `30m` | A build with no Job to observe for this long fails. |
| `KUSO_BUILD_REUSE` | on | `off` always rebuilds instead of reusing an image of the same commit and settings. |
| `KUSO_BUILD_IMAGE_RETENTION` | `5` | Images kept per service. |
| `KUSO_BUILD_RETENTION_PER_SERVICE` | `15` | Build objects kept per service. |
| `KUSO_BUILD_RETENTION_HOURS` | `24` | Age at which finished build Jobs are cleaned up. |
| `KUSO_BUILD_RECORD_RETENTION_DAYS` | `90` | Age at which build history rows are removed. |
| `KUSO_BUILD_RECORD_KEEP_PER_SERVICE` | `50` | Newest build history rows kept regardless of age. |
| `KUSO_BUILD_LOG_RETENTION_DAYS` | `30` | Age at which archived build logs are removed. |
| `KUSO_CI_GATE_TIMEOUT` | `60m` | How long a build waits for CI when "wait for CI" is on. |
| `KUSO_CI_GATE_NO_CHECKS_GRACE` | `3m` | How long to wait for the first check to appear. |
| `KUSO_REGISTRY_ORPHAN_SWEEP` | `on` | `dryrun` only logs registry repositories of deleted services; `off` skips them. |
| `KUSO_BUILD_REGISTRY` | unset | Feature flag reported to the dashboard. |
| `KUSO_BUILD_CONTROLLER_DISABLED` | off | `true` renders no build Jobs. |
| `KUSO_BUILD_POLLER_DISABLED` | off | `true` stops watching builds. |
| `KUSO_BACKUP_IMAGE` | pinned | Image for backup, restore and seed Jobs. |

## Logs, audit and retention

| Variable | Default | Effect |
|---|---|---|
| `KUSO_LOG_LEVEL` | `info` | kuso-server's own log level. |
| `KUSO_LOG_MAX_BYTES` | 40% of the volume, else 4 GiB | Space stored app logs, requests and errors may use (`4Gi` style). `0` removes the cap. |
| `KUSO_LOG_RETENTION_DAYS` | `7` | Age at which app log lines are removed. |
| `KUSO_LOG_RETENTION_WARN_HOURS` | `24` | Warn when the space cap leaves less history than this. |
| `KUSO_TRASH_RETENTION` | `48h` | How long a deleted service, environment, addon or project waits in the recycle bin, stopped with its data, before it is deleted for good. A duration (`36h`) or days (`3d`). `0` turns the bin off: deletes act at once, as before it existed. |
| `KUSO_LOG_MAX_LINES_PER_MIN` | `6000` | Lines stored per service and minute. |
| `KUSO_LOG_MAX_LINES_PER_MIN_TOTAL` | `30000` | Lines stored per minute in total. |
| `KUSO_LOG_SEARCH_INDEX` | on | `none` drops the substring index: slower search, about 1.7 times more history and less than half the disk writes per log line. |
| `KUSO_LOG_PARTITIONING` | off | `true` converts the log table to daily partitions once. See [LOG_PARTITIONING.md](LOG_PARTITIONING.md). |
| `KUSO_REQUEST_LOG` | on | `off` stores no HTTP requests. Requests are only collected while Traefik writes a JSON access log. See [REQUEST_LOG.md](REQUEST_LOG.md). |
| `KUSO_REQUEST_LOG_SLOW_MS` | `1000` | A request at least this long is always stored, whatever its status. |
| `KUSO_REQUEST_LOG_SAMPLE_EVERY` | `10` | One in this many successful requests is stored. |
| `KUSO_REQUEST_LOG_MAX_PER_MIN` | `600` | Requests stored per service and minute. They also count as log lines. |
| `KUSO_LOGSHIP_DISABLED` | off | `true` stores no app logs. |
| `KUSO_AUDIT` | on | `false` writes no audit log. |
| `KUSO_AUDIT_LIMIT` | `200000` | Routine audit rows kept. |
| `KUSO_AUDIT_RETENTION_DAYS` | `90` | Age limit for routine audit rows. |
| `KUSO_AUDIT_SECURITY_RETENTION_DAYS` | `365` | Age limit for warnings and above. `0` keeps them forever. |
| `KUSO_AUDIT_TRIM_TIMEOUT` | `60s` | Time limit for one trim. |
| `KUSO_AUDIT_CHECKPOINT_INTERVAL` | `1h` | Shortest gap between audit chain checkpoints. |
| `KUSO_AUDIT_CHECKPOINT_DISABLED` | off | `true` sends no checkpoints. |
| `KUSO_NOTIFY_RETENTION_DAYS` | `7` | Age at which delivered notifications and feed entries are removed. A problem nothing has closed yet (a crash with no recovery, an unresolved alert) stays in the feed for up to 90 days. Each project keeps at most its newest 200 activity and 500 problem entries. |
| `KUSO_NOTIFY_DEADLETTER_RETENTION_DAYS` | `30` | Age at which undeliverable notifications are removed. |
| `KUSO_RUN_RETENTION_DAYS` | `7` | Age at which finished runs are removed. |
| `KUSO_SANDBOX_MAX_PER_PROJECT` | `5` | Live sandboxes a project may have at once. |
| `KUSO_SANDBOX_USERNS` | off | `true` runs every sandbox in a Kubernetes user namespace (`hostUsers: false`); the nodes must support them. |
| `KUSO_HELM_HISTORY_PRUNE` | off | `dryrun` or `on` prunes old helm release Secrets. |
| `KUSO_HELM_HISTORY_MAX` | `3` | Helm revisions kept per release. |
| `KUSO_DAILY_CLEANUP_DISABLED` | off | `true` stops the daily retention pass. |
| `KUSO_DRIFT_REPAIR` | on | `off` stops kuso from having the operator put back deployed objects that were deleted; the operator's own resync (30 min) still does. |
| `KUSO_PLATFORM_ABSENT` | none | Platform components removed on purpose (`registry,activator,prometheus`, ...). Their absence is not reported. |

## Nodes

| Variable | Default | Effect |
|---|---|---|
| `KUSO_K3S_URL` | from install | API address a joining node uses. |
| `KUSO_K3S_AGENT_TOKEN` | from install | Agent token for joins. |
| `KUSO_K3S_TOKEN` | unset | Server token. Only used when there is no agent token; it also unlocks the cluster CA, so remove it. |
| `KUSO_NODE_JOIN_REQUIRE_AGENT_TOKEN` | off | `true` refuses joins that would use the server token. |
| `KUSO_NODEJOIN_KNOWN_HOSTS` | per user | Host key file used when the Secret store is not available. |
| `KUSO_NODEJOIN_INSECURE_HOSTKEY` | off | `1` accepts any SSH host key. |

## Shared Postgres

| Variable | Default | Effect |
|---|---|---|
| `KUSO_INSTANCEPG_DISABLED` | off | `true` stops managing the shared instance Postgres. |
| `KUSO_INSTANCEPG_LOCK_SHARED_DBS` | on | `off` leaves the server's `postgres` and `template1` databases open to every role. |
| `KUSO_PREVIEW_DB_DISABLED` | off | `true` creates no preview databases. |

## Incident agent

| Variable | Default | Effect |
|---|---|---|
| `KUSO_INCIDENT_AGENT` | off | `true` enables the agent on first boot. Settings overrides it. |
| `KUSO_INCIDENT_AGENT_IMAGE` | published image | Agent image. |
| `KUSO_INCIDENT_API_URL` | `http://kuso-server.kuso:80` | API address the agent uses. |
| `KUSO_INCIDENT_CLONE_ONLY` | off | Test mode: the agent clones and branches but opens no pull request. |
| `KUSO_INCIDENT_AGENT_RUN_REPO_CODE` | off | `true` lets the agent run code from the repository. |

## Activator (scale to zero)

| Variable | Default | Effect |
|---|---|---|
| `KUSO_ACTIVATOR_HOLD_SECONDS` | `60` | How long a request waits for a sleeping service, 5 to 300. |
| `KUSO_ACTIVATOR_MAX_HELD` | `1000` | Requests held at once. |
| `KUSO_ACTIVATOR_MAX_HELD_PER_ENV` | `100` | Requests held per environment. |
| `KUSO_ACTIVATOR_MAX_PROXY` | `2500` | Requests proxied at once. |
| `KUSO_ACTIVATOR_MAX_PROXY_PER_ENV` | `500` | Requests proxied per environment. |
| `KUSO_ACTIVATOR_BIG_HEADER_BUDGET_MB` | `32` | Header memory for requests with more than 16 KiB of headers, shared by all of them; past it they get a 503. |
| `KUSO_ACTIVATOR_RESPONSE_HEADER_SECONDS` | `300` | How long to wait for the app's response headers. |
| `KUSO_ACTIVATOR_DRAIN_SECONDS` | `20` | Time for in-flight requests at shutdown, 1 to 300. |
| `KUSO_ACTIVATOR_STALE_CACHE_MB` | `64` | Memory for pages served while a service wakes. |
| `KUSO_ACTIVATOR_STALE_CACHE_PER_ENV_MB` | `8` | The same per environment. |
| `KUSO_ACTIVATOR_STALE_INFLIGHT_MB` | `16` | Memory for pages being captured. |
| `KUSO_ACTIVATOR_STALE_TTL_HOURS` | `24` | How long a cached page may be served. |
| `KUSO_ACTIVATOR_PEER_ADDR` | `:3001` | Listen address for other activator replicas. `off` disables sharing. |
| `KUSO_ACTIVATOR` | off | `true` runs the binary as the activator. |

## Turning a background job off

Each of these stops one leader-only job when `true`. They exist for debugging.

| Variable | Job |
|---|---|
| `KUSO_DISABLE_LEADER_ELECTION` | Runs all jobs without a lease. Only safe with one replica. |
| `KUSO_ERRORSCAN_DISABLED` | Error grouping from logs. |
| `KUSO_FINALIZER_SWEEP_DISABLED` | Clearing stuck finalizers. |
| `KUSO_PREVIEW_CLEANUP_DISABLED` | Removing expired previews. |
| `KUSO_RUNS_POLLER_DISABLED` | Watching one-off runs. |
| `KUSO_SCALEDOWN_DISABLED` | Putting idle services to sleep. |
| `KUSO_SHARED_ENV_KEYS_MIGRATION_DISABLED` | Boot migration of shared secret subscriptions. |
| `KUSO_SUBSCRIBED_ADDONS_MIGRATION_DISABLED` | Boot migration of addon subscriptions. |
