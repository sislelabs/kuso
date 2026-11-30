# Request log

kuso can record the HTTP requests your services answer, so "which URL returned
500 at 14:02?" has an answer even when the app logs nothing. `kuso requests` and
the Requests tab of a service read it.

## Turning it on

Requests come from Traefik's access log, which is off by default.

- New install: run the installer with `KUSO_ACCESS_LOG=all` (or `errors`).
- Existing install: kuso never reconfigures a running Traefik, not on upgrade and
  not when the installer is re-run. Turn the log on yourself. This rolls the
  Traefik pods once:

  ```sh
  helm list -n traefik        # note the chart version
  helm upgrade traefik traefik/traefik -n traefik --reuse-values --version <chart version> \
    --set accessLog.enabled=true --set accessLog.format=json --set accessLog.bufferingSize=1000 \
    --set accessLog.fields.defaultMode=drop --set accessLog.fields.headers.defaultMode=drop \
    --set accessLog.fields.queryParameters.defaultMode=drop \
    --set accessLog.fields.names.RequestHost=keep --set accessLog.fields.names.RequestMethod=keep \
    --set accessLog.fields.names.RequestPath=keep --set accessLog.fields.names.DownstreamStatus=keep \
    --set accessLog.fields.names.DownstreamContentSize=keep --set accessLog.fields.names.Duration=keep
  ```

  Charts before 42 use other value names. There, add the same settings as Traefik
  arguments (`--accesslog=true --accesslog.format=json
  --accesslog.fields.defaultmode=drop --accesslog.fields.headers.defaultmode=drop
  --accesslog.fields.names.RequestHost=keep` and so on). Leave out
  `--accesslog.fields.queryparameters.defaultmode` before Traefik 3.7.3: an older
  Traefik refuses to start with it. kuso drops the query string either way, but
  until then it is in the container log on the node.

`errors` adds `accessLog.filters.statusCodes=400-599` and
`accessLog.filters.minDuration=1s`: Traefik then writes only errors and slow
requests, which costs almost nothing and records no successful requests.

A k3s install that uses the bundled Traefik (namespace `kube-system`) sets the
same values in a `HelmChartConfig` named `traefik`.

To stop collecting without touching Traefik, set `KUSO_REQUEST_LOG=off` on
`kuso-server`.

## What is stored

Time, host, method, path, status, duration and response size, with the service and
environment. Requests for hosts kuso doesn't serve (the dashboard included) are
dropped.

Never stored: query strings, fragments, headers, cookies, bodies and client
addresses. Path segments that look like a credential (a JWT, a long random string,
an email address, anything after `/reset/`, `/invite/`, `/webhooks/` and the like)
are replaced with `:redacted`. A short secret in an ordinary-looking path is not
recognised, so keep secrets out of URLs.

## What is kept

- Errors (4xx, 5xx) and requests of 1 second or more.
- One in 10 of the rest, marked as sampled.

At most 600 requests per service and minute are stored. Successes can use a quarter
of that and 4xx three quarters, so a 404 scan never crowds out a 5xx. Stored requests
also count as the service's log lines, and share the log space budget: they may hold
10% of `KUSO_LOG_MAX_BYTES`, oldest removed first, and are removed with the logs
after `KUSO_LOG_RETENTION_DAYS`. Past 60,000 access-log lines a minute from one
Traefik pod, collection pauses until the minute ends. The limits are the
`KUSO_REQUEST_LOG_*` variables in [ENV_REFERENCE.md](ENV_REFERENCE.md).

So the list is a record of errors, not a traffic count. Request rates and latency
percentiles come from the service's metrics, which see every request.
