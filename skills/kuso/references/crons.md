# Cron jobs and failure webhooks

## Cron jobs & failure webhooks

```bash
kuso cron add <p> <svc> --name nightly --schedule '0 3 * * *' --cmd './bin/sweep'   # runs on the service's image
kuso cron add-command <p> --name sweep --schedule '0 * * * *' --image ghcr.io/org/api --image-tag v1.2.3 --cmd '/app/bin/sweep-refunds'
kuso cron add-http <p> --name ping --schedule '*/5 * * * *' --url 'https://...'
kuso cron run <p> [<svc>] <name> --wait   # run it now: prints the output, non-zero exit on failure (-f/--follow too)
kuso cron runs <p> [<svc>] <name>         # recent runs: phase, exit code, reason
kuso cron logs <p> [<svc>] <name> [--run <run>]   # output of the newest run, or one of them
kuso cron sync <p> <svc> <name>       # re-resolve image/env from production now
# Service crons follow the service's builds unless created/edited with --pin-image.
kuso cron edit <p> <name> --schedule '...' --suspend=false              # project crons (http / command)
kuso cron edit-service <p> <svc> <name> --schedule '...' --suspend=false  # service crons
kuso cron edit-service <p> <svc> <name> --cmd './bin/sweep --all' --concurrency Replace --display-name 'Nightly sweep'
kuso cron get <p> <svc> <name> [-o json]                                  # one service cron
# Deadlines (seconds) on every add/edit: --timeout kills a run that's still going.
# Left out on add it is one schedule interval (10m to 24h) and follows a later schedule
# change; `--timeout 0` on an edit removes it. --starting-deadline skips a missed run once it's that late (default 300).
# add-command / edit: --pull-policy Always|IfNotPresent|Never, --pull-secret <registry from 'kuso registry list'>
# --schedule: 5-field cron (`*/15 * * * *`, names OK: `0 9 * * MON-FRI`, `0 0 1 JAN *`)
# or @yearly/@annually/@monthly/@weekly/@daily/@midnight/@hourly. Rejected: @every, @reboot, `?`, seconds field.
```

`--cmd`: a plain command is split into words and run without a shell. One that uses shell syntax (pipes, `&&`, `;`, redirects, `$VAR`, `$(…)`, a leading `VAR=x`) is stored as `sh -c '<line>'`, so the image needs `sh`. `cron add` prints the stored argv. An unbalanced quote is an error.

A failed run on schedule is tried twice more, each try a fresh start of the command, so make it safe to repeat; `--timeout` covers all tries. `cron run` tries once and exits with the command's exit code. `cron runs` has the last try's exit code and `cron logs` the output of every try.

The cluster keeps the last three successful and three failed runs of a cron. Older output: `kuso logs search <p> <svc> --q …` (service crons appear under their service; project crons under the project). Two arguments name a project cron, three a service cron. A run is refused while one is going unless the cron was added with `--concurrency Allow`.

Crons can POST an HMAC-signed payload to a webhook when they fail — anything where silent cron failure is a revenue leak. Project crons (`add-http` / `add-command` / `edit`) take it as flags; in kuso.yml it is the cron's `onFailure` block:

```bash
kuso cron edit shop refund-deadline-sweep \
  --on-failure-webhook https://hooks.slack.com/services/... \
  --on-failure-secret shop-slack-conn:signing-secret     # optional signing key, <secret>:<key>
kuso cron edit shop refund-deadline-sweep --on-failure-clear
```

The signing secret must be an addon conn Secret of the project (a name ending in `-conn`); the CRD rejects anything else. Editing the webhook always needs `--on-failure-webhook`, since the URL and secret are replaced together.

The watcher polls Jobs labeled `kuso.sislelabs.com/cron` every 30s; on terminal failure it POSTs `{project, service, cron, jobName, startedAt, finishedAt, logsURL}` with `X-Kuso-Signature: sha256=<hex>` when `secretRef` is set, retrying 3x with linear backoff. It also emits `cron.failed` to notify subscribers — make sure the Discord/Slack channel subscribes to that event.

## One-off runs in another environment

```bash
kuso run <p> <s> --env staging --follow -- npm run seed
kuso logs <p> <s> --env run:<name>
```

`--env` names the environment (default production); variables are `--set-env K=V`. Their values, and credentials typed into the command, are kept in a Secret only while the run lasts; the record keeps names. A run on an environment that uses production's database is refused unless `--allow-production-data`. Output is kept after the run ends.
