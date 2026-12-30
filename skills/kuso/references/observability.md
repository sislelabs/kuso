# Alerts, uptime checks, log and metrics drains

## Alerts — service health, certs, DNS

`kuso alert create --kind <kind> [--project p --service s --env e] [--threshold N]`
adds a rule; `kuso alert list` shows each rule's threshold and whether it is firing.

| Kind | `--threshold` means | Notes |
| --- | --- | --- |
| `http_5xx_rate` | % of requests that were 5xx (default 5) | `--min-requests` (default 20) keeps an idle env from opening an alert |
| `http_p95_latency` | p95 in ms (default 1000) | same `--min-requests` floor; from traefik metrics |
| `cert_expiry` | days before expiry (default 14) | also fires on a cert-manager Certificate not Ready for 15m+, with its reason |
| `dns_mismatch` | none | env host doesn't resolve to the cluster's ingress IPs; Cloudflare-proxied hosts are skipped |
| `crashloop` | restarts (default 3) inside `--window` | also fires on CrashLoopBackOff |
| `deploy_failed` | none | newest build or release hook of the service failed; builds for a preview or a named env count only with `--env` naming it |
| `healthcheck_failing` | minutes the uptime check has failed (default 5) | production only: uptime checks cover nothing else |
| `rollout_failing` | none | the new version fails while the previous one still serves |
| `log_match` / `node_cpu`, `node_mem`, `node_disk` | match count / percent | shortcuts: `kuso alert add-log-match --query …`, `kuso alert add-node-pressure <cpu/mem/disk>`; `log_match` counts production's lines unless `--env` names another env |

These fire once when the condition starts and send a `✓ Resolved` card when it
clears. `--throttle` is the minimum gap between two fires, which damps flapping.
An open `http_*` alert is judged on whatever requests the env still gets, and stays open
through up to an hour without any: silence is not a recovery.
A rule that can't be evaluated, or a `healthcheck_failing` rule with no uptime check to
read (a worker, an internal service, uptime checks off), shows up as `alert.engine_degraded`.
A `webhook` channel gets the fire as type `alert.fired` and the all-clear as
`alert.resolved` (with `extra.state: "resolved"`); subscribing to `alert.fired` covers both.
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

An event leaves **Needs attention** when its problem ends: the service recovers, a later
deploy or run succeeds, the alert rule clears, or the service, environment or project it is
about is deleted. When kuso finds out only afterwards, such as after a restart, it closes
the event without sending a message. A crashed addon that is back sends `addon.recovered` to
every channel that gets `addon.crashed`.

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

## Log & metrics drains — ship to Grafana / OTLP / Loki (admin)

```bash
kuso drain add --type otlp --url https://otlp-gateway-….grafana.net/otlp --header "Authorization=Basic <b64 id:token>"
kuso drain add --type loki --url https://USER:TOKEN@logs-….grafana.net --project shop   # userinfo → Basic auth header
kuso drain add --type http --url https://logs.example.com/in --secret "$HMAC_KEY"      # HMAC headers, below
kuso drain test <id>      # one sample line; prints upstream status (401 = bad creds)
kuso drain list / delete <id>
```

Drains forward exactly what the log viewer stores (post per-service rate cap), batched (500 lines / 2s), retried 4x on 5xx/429/network errors, then dropped. A slow sink drops its own lines (`kuso_drain_lines_dropped_total{reason=buffer_full|send_failed}` on `/metrics`) and never slows log collection. Shipping runs on the leader replica only; config edits apply within ~30s. `/v1/logs` and `/loki/api/v1/push` are appended to base URLs. `service` is the short name; `env` is the env CR name.

Metrics are pull-only: scrape `GET /api/metrics/export` (Prometheus text, bearer = admin API token or `KUSO_METRICS_SCRAPE_TOKEN`) for per-env `kuso_env_http_requests_per_second`, `_5xx_per_second`, `_p95_latency_seconds`, `kuso_env_cpu_cores`, `kuso_env_memory_bytes`, `kuso_env_pods` labelled project/service/env.

Drains (`http`) and notification webhooks with a secret send `X-Kuso-Signature` (HMAC-SHA256 of the body), `X-Kuso-Timestamp`, and `X-Kuso-Signature-V2` (HMAC-SHA256 of `<timestamp>.<body>`). Check V2 and refuse an old timestamp: the first signature alone lets a captured request be replayed. Build output is not shipped to drains or log search.

## HTTP request log

```bash
kuso requests <p> web --status 5xx --since 1h
kuso requests <p> --min 500ms
```

Every error and slow request, 1 in 10 of the rest. It needs Traefik's access log, which an admin turns on once (https://github.com/sislelabs/kuso/blob/main/docs/REQUEST_LOG.md); the command says so when it is off.
