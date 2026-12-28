# Sleep, stop, maintenance, scaling, ingress limits

## Sleep, wake, and hard-stop

Three distinct states — don't conflate them:

- **Sleep (scale-to-zero):** an env idle for `sleep.afterMinutes` (default 30) scales to zero; a window under 6 minutes still takes 5 to 7. A deploy, or turning sleep on, starts a new window; the activator wakes it on the next request (hold-and-proxy: the request waits for the cold start, it is not replayed). `kuso status` shows it as `state=sleeping`.
  - **Production** sleeps only when the service opts in (`sleep.enabled`, or `scale.min=0`).
  - **Every other env** (named envs like staging, env-group clones, PR previews) sleeps **by default**. Opt a service out with `sleep.nonProduction: off`.
  - Autoscaled services (`scale.max > scale.min`) sleep too. The HPA pauses at 0 replicas and resumes on wake.
  - Never sleeps: workers, `internal` services, services with `wakeOn.excludePaths`, stopped services, and every service in a project with `alwaysOn`.
  - Toggle: `kuso project service sleep <p> <s> on|off [--after 30m] [--non-production on|off]`. With no state, it prints the current settings. The web UI has the same controls as one switch under Settings → Scale and sleep.
  - Sleep and `scale.min >= 2` contradict each other (sleep scales to zero, the floor says "always run 2"); the server refuses a change that creates the pair. Set the minimum to 1 (the count it wakes with) or turn sleep off.
  - `--serve-stale on` (`sleep.serveStale`, off by default): while an env wakes, anonymous GET/HEAD requests get the last cacheable 200 the activator proxied for that URL at once (`X-Kuso-Stale: 1`, `Cache-Control: no-store`). Cookie/Authorization requests, POSTs and URLs with no stored copy still wait. Per activator replica, in memory: the copy is lost on restart.
- **Wake:** `kuso project service wake <p> <s>` forces a sleeping production env up now. Any request to a sleeping env's URL also wakes it.
- **Hard-stop:** `kuso project service stop <p> <s>` (or `kuso project stop <p>` for everything) pins 0 replicas and does NOT wake on traffic — visitors get a "service stopped" page until `... start`.

## Password, IP allowlist and maintenance mode (per environment)

```bash
kuso environment protect <p> <svc> --env staging                    # generates a password, printed once
... | kuso environment protect <p> <svc> --env staging --username team --password-stdin
kuso environment unprotect <p> <svc> --env staging
kuso environment allow-ips <p> <svc> --env staging --ip 203.0.113.7 --ip 198.51.100.0/24   # replaces the list; --clear removes it
kuso environment maintenance on <p> <svc> --env production --message "Back at 14:00 UTC" --retry-after 30m
kuso environment maintenance off <p> <svc> --env production
kuso environment access <p> <svc> [--env X] [-o json]               # current state, never the password
```

- All apply to ONE environment (`--env`, default production) and never restart pods. They are not in `kuso.yml`, and `kuso apply` leaves them alone. Clones start with none.
- `protect` uses HTTP basic auth at the ingress. The `Authorization` header is consumed and removed before the app, so a bearer-token API or a webhook on that env stops working. In-cluster calls skip it. Traefik must have middlewares on (same requirement as ingress limits below), else 409.
- `maintenance on` answers visitors with a 503 page (JSON for JSON clients) while pods keep running. It doesn't wake a sleeping env and pauses uptime checks. Service status reads `Maintenance`. Use it instead of `service stop` when background work must go on.
- `allow-ips` answers 403 to other addresses and leaves `Authorization` alone: use it where `protect` would break an API. It is refused (409, with the reason) where Traefik doesn't see real client addresses: the Traefik Service needs `externalTrafficPolicy: Local`, and behind a proxy `--behind-proxy` needs `forwardedHeaders.trustedIPs` on both entrypoints that don't cover the pod network. `environment access` says whether the ingress carries the rule yet.
- Preview envs: 409 for all three. `kuso project previews protect <p>` puts one password in front of every preview, live ones included; `previews unprotect`, `previews access`.

## Settings one environment keeps (overrides)

A non-production environment takes its settings from the service, so `service set` changes reach staging too. To keep some of them as its own:

```bash
kuso environment overrides <p> <svc> --env staging [-o json]            # each setting: follows production, or kept by this env
kuso environment override <p> <svc> --env staging --set replicaCount=1 --keep sleep
kuso environment override <p> <svc> --env staging --unset-vars STRIPE_LIVE_KEY   # service variables it doesn't get; replaces the list
kuso environment reset <p> <svc> --env staging scale sleep             # follow production again; --all resets everything
```

- The settings are files, scale, resources, requestLimits, securityContext, sleep, stopped, placement, command, port, healthcheck, release, snapshot, volumes, egress, internal and subscriptions. `--keep` holds one at its current value; `--set` gives a field a new value (replicaCount, autoscaling, port, command, resources, sleep, stopped, internal, privateEgress, platformApiEgress, release, snapshotBeforeDeploy, healthcheck, tcpLiveness).
- `--unset-vars` keeps a variable out of the environment's pods, crons, runs and release hook, whether it comes from the service, a shared secret or an addon. A value set for that environment alone (`env set --env`) still applies. `PORT` can't be unset. It can't remove a variable the image itself sets (Dockerfile `ENV`).
- `override` restarts pods only if a `--set` value or the unset list differs. `reset` restamps the env from the service, so pods restart if the values differ.
- Production (it is the service) is refused with 400 and previews with 409: a preview takes its base environment's overrides on every push, except scale, sleep, stopped, placement, volumes and files.
- Overrides follow the same rules as `service set`. Setting `command`, `release` or build args needs the project admin role, because the env runs with the service's secrets. A token limited to environments can't set or reset `stopped`, `internal`, `privateEgress`, `platformApiEgress` or `snapshotBeforeDeploy`. Both answer 403.
- MCP: `manage_environment` with `action: override` and `keep` / `set` / `reset`.

## wakeOn excludePaths — keep callback paths warm

ePay.bg / Stripe / GitHub webhooks have short retry timeouts; a cold-start can exceed the sender's window. `spec.sleep.wakeOn.excludePaths` is the "this deployment MUST stay reachable" signal: when set, no env of the service sleeps, even with `scale.min=0`. In kuso.yml it is `sleep.wakeOn.excludePaths`; from the CLI, the sleep command sets it:

```bash
kuso project service sleep shop api --exclude-path /api/v1/payments/notify   # repeatable; replaces the list
kuso project service sleep shop api --exclude-paths-clear                    # envs can sleep again
```

**Semantic:** whole-deployment, not per-path routing. If any path matters, the whole deployment stays warm. For per-path isolation, split into two services.

## Replicas

`kuso project service set <p> <s> --replicas N --max-replicas M` sets the minimum and maximum; N must be at least 1 and not above M (raise both in one call). Equal values mean no autoscaling. For zero use sleep or stop, above.

## Autoscaling speed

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

## Ingress limits — one service can't take the shared ingress down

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

**Logs under load:** a service is stored at up to 6000 log lines a minute (`KUSO_LOG_MAX_LINES_PER_MIN`), and the whole cluster at up to 30000 (`KUSO_LOG_MAX_LINES_PER_MIN_TOTAL`; past it, services above their fair share are cut first). Past a cap kuso stops reading the service's logs until the minute ends, so the lines in between are not in `kuso logs`. Use a log drain for a service that needs every line. Stored logs also have a size budget (`KUSO_LOG_MAX_BYTES`, default 40% of the control-plane Postgres volume): past it the oldest lines are deleted first, before the 7-day retention would remove them. Stored requests and errors take up to 10% of it each. If that volume is over 90% full with no reusable space in the log table, kuso stops storing logs (drains included), sends a `platform.unhealthy` notification for `control-plane-db`, deletes the oldest quarter of the stored lines and resumes into that space.
