# Agent smoke test

An end-to-end protocol for verifying kuso against a running instance:
project, build, addon, env refs, runs, rollback, cron, logs, plan, audit.
An agent can run all of it except step 15.

Takes about 15 minutes on a warm cluster.

---

## When to run

- After a release (`make ship`) that touches server-go, operator,
  helm-charts, deploy/ or cli/.
- Before calling a feature done end to end.
- After fixing an incident.

Skip it when the change is only docs, comments, tests or `mcp/`, or `web/`
without API changes.

## Where to run

Use a sandbox. It is built from the working tree and is yours to break:

```sh
make sandbox-up
CLI=hack/sandbox/kuso
CURL=hack/sandbox/curl
KUBECTL=hack/sandbox/kubectl
API=http://api.smoke.kuso.localhost
```

`make sandbox-smoke` scripts much of this protocol. Work through the steps
below for what it doesn't cover, or to look at each result.

On an instance that runs real apps, ask first: every step below changes it,
the disposable project included. Host, SSH key and CLI path are in
`agent-target.local.json`:

```sh
CLI=dist/kuso-darwin-arm64
CURL=curl
KUBECTL='ssh -i <key> root@<host> kubectl'
API=https://api.smoke.<base-domain>
```

Then check the CLI:

```sh
$CLI doctor             # a sandbox has no public DNS or real GitHub App; elsewhere every check passes
$CLI upgrade --check    # the CLI should match the server version
```

If the CLI is older, rebuild it: `cd cli && go build -o /tmp/kuso ./cmd`.

The project is called `smoke` and its resources live in the namespace
`kuso-smoke`. The repo is a small Go and Postgres backend,
`https://github.com/ivo9999/kuso-demo-todo-api`, with `/healthz` and
`/api/todos`. Any service like it works.

## Protocol

Each step has a **pass criterion**. If one fails, stop and report the step,
the command and its output. Don't retry past it: the failure is the result.

Wait with the CLI's own flags (`--wait`, `--follow`, `build wait`,
`rollout wait`). They exit non-zero with the reason, which a sleep loop
hides. The CLI is what is being tested, so use `kubectl` only where a step
says so.

### 1. Create the project

```sh
$CLI project create smoke \
  --repo https://github.com/ivo9999/kuso-demo-todo-api \
  --branch main
```

On a real instance add `--domain smoke.<base-domain>`.

**Pass**: stdout shows `project smoke created`. `$CLI get projects`
lists smoke with the correct repo and branch.

### 2. Add a service

```sh
$CLI service add smoke api --port 8080 --runtime nixpacks
```

**Pass**: stdout shows `service smoke/api added` (adding the service
also starts its first build).
`$CLI project describe smoke` reports `services (1), environments (1), addons (0)`.

### 3. Add a Postgres addon

```sh
$CLI project addon add smoke db --kind postgres --version 16 --size small --wait
```

**Pass**: exit 0, and stdout shows `addon smoke/db (postgres) added`.

### 4. Wire an env-var ref and a plain marker

```sh
$CLI env set smoke api 'DATABASE_URL=${{ db.DATABASE_URL }}' 'SMOKE_TAG=baseline'
$CLI env list smoke api
```

If `env set` answers 409 `shadowed`, the addon already provides
`DATABASE_URL`. Set `SMOKE_TAG` alone and alias the ref instead:
`'DB_URL=${{ db.DATABASE_URL }}'`.

**Pass**: the ref is listed as type `ref` and `SMOKE_TAG` is listed.

### 4a. Parallel secret writes

Six concurrent writes to distinct keys must all land. This guards the
race-free Secret patch; a lost key here is a regression.

```sh
seq 1 6 | xargs -P 6 -I {} $CLI secret set smoke api K{} V{}
$CLI secret list smoke api
```

**Pass**: all six commands succeed and the list shows `K1`..`K6`.
Repeat with one key (`... secret set smoke api K1 V{}`): all six succeed
and one value wins. Then remove them:

```sh
for i in 1 2 3 4 5 6; do $CLI secret unset smoke api K$i; done
```

### 5. Build and deploy

```sh
$CLI build trigger smoke api --follow
```

**Pass**: exit 0. That covers the build, the rollout and the deploy check.
A cold nixpacks build can take 5 minutes.

### 6. Verify the live API

```sh
$CURL -fsS $API/healthz -w '\nstatus=%{http_code}\n'
```

**Pass**: HTTP 200 with `{"ok":true}` (or whatever the service's healthz
returns). On a 502, look at the project's NetworkPolicies:
`$KUBECTL -n kuso-smoke get networkpolicy` should list
`smoke-allow-platform`, which lets traefik and cert-manager in.

### 7. Round-trip the database

```sh
$CURL -fsS -X POST $API/api/todos \
    -H 'Content-Type: application/json' \
    -d '{"title":"smoke-test"}' \
    -w '\nstatus=%{http_code}\n'
$CURL -fsS $API/api/todos
$CLI db tables smoke db
```

**Pass**: POST returns 201 with a created row, GET returns a list
containing it, and `db tables` lists the app's table. This proves the
addon, env-ref and pod chain.

### 8. Fire a one-shot run

```sh
$CLI run smoke api --timeout-seconds 60 --follow -- sh -c 'echo "from-run"; echo $SMOKE_TAG'
```

**Pass**: exit 0, and the output has `from-run` and `baseline`: the pod
inherits the service's env.

### 9. Cancel a long-running run

```sh
$CLI run smoke api --timeout-seconds 300 -- sleep 120   # prints the run's name
$CLI run list smoke api                                  # PHASE is running
$CLI run cancel smoke <run>
$CLI run list smoke api
```

**Pass**: cancel succeeds, and the list then shows the run as `cancelled`.

### 10. Second build, then roll back

```sh
$CLI build trigger smoke api --follow
$CLI build list smoke api        # LIVE: production is on the new build
$CLI build rollback smoke api --previous --yes --wait
$CLI build list smoke api
```

**Pass**: the second build succeeds, and after the rollback the
`LIVE` column shows `production` on the first build again (`--previous`
picks the newest succeeded build of the same branch older than the live
one).

### 11. Schedule a cron

```sh
$CLI cron add smoke api --name tick --schedule '*/5 * * * *' --cmd 'echo tick'
$CLI cron list smoke api
$CLI cron run smoke api tick --wait
```

**Pass**: the list shows the schedule, and the run exits 0 and prints
`tick`.

### 12. Logs and log search

```sh
$CLI logs smoke api --lines 5
$CLI logs search smoke api --q listening --since 1h -o json
```

**Pass**: recent lines are present, and the search returns lines that
match the query.

### 13. Plan

`apply --dry-run` and the MCP `plan` tool share one endpoint,
`POST /api/projects/{p}/apply?dryRun=1`.

```sh
cat > /tmp/smoke-plan.yml <<'YAML'
project: smoke
services:
  - name: api
    repo: https://github.com/ivo9999/kuso-demo-todo-api
    runtime: nixpacks
    port: 8080
  - name: api2
    repo: https://github.com/ivo9999/kuso-demo-todo-api
    runtime: nixpacks
    port: 8080
addons:
  - name: db
    kind: postgres
YAML
$CLI apply /tmp/smoke-plan.yml --dry-run -o json
```

**Pass**: `servicesToCreate` is `["api2"]` and `servicesToUpdate` has
`api`. `db` lands in `addonsUnchanged`, or in `changes` with
`notApplied: true` if it drifted from the file. `$CLI get services smoke`
still shows only `api`.

### 14. Audit and notifications

```sh
$CLI audit smoke --limit 100
$CLI notifications feed --project smoke
```

**Pass**: the audit log has at least `addon.create`, `service.setEnv`,
`run.create` and `run.cancel`. The feed has at least `build.succeeded`,
`run.started` and `run.succeeded`.

### 15. UI check (for a person)

Don't do this step yourself. List it in your report as "please verify in
the browser":

- Open `/projects/smoke` on the instance.
- Every overlay tab renders: Deployments, Variables, Logs, Metrics,
  Errors, Shell, Settings, plus Vulnerabilities, Crons and Runs under More.
- The Runs tab shows the runs from steps 8 and 9 with their phase pills.
  The composer (command and env overlay) accepts a fresh run.
- The Variables tab shows the addon reference and SMOKE_TAG.

### 16. Clean up

A plain delete keeps the project in the recycle bin for 48 hours, with its
name taken. This one removes it and its data now, so check the name:

```sh
$CLI project delete smoke --now --purge-data --yes
$KUBECTL -n kuso wait --for=delete kusoproject/smoke --timeout=5m
$KUBECTL -n kuso-smoke get kusoservices,kusoaddons,kusoruns,networkpolicies \
    -l kuso.sislelabs.com/project=smoke
$CLI health orphans
```

**Pass**: the delete finishes (typically about 60s), the query finds
nothing (or the namespace is gone), and `health orphans` lists nothing of
smoke's. If the wait times out, a finalizer is stuck:
`$KUBECTL -n kuso describe kusoproject smoke` shows why.

---

## Resilience sweeps (optional)

These restart control-plane components. On the live instance that
interrupts real apps' builds and deploys: run them on a sandbox
(`make sandbox-up`), or ask first. There is no CLI verb for restarting
the platform itself, so use `$KUBECTL`.
Run them while the `smoke` project still exists (before step 16).

| Restart | Command | Pass |
| --- | --- | --- |
| kuso-server | `$KUBECTL -n kuso rollout restart deploy/kuso-server` | `$CLI doctor` passes again within ~30s; a build running at the time still reaches `succeeded`/`failed` in `$CLI build list`. |
| operator | `$KUBECTL -n kuso-operator-system rollout restart deploy/kuso-operator-controller-manager` | API unaffected; `$CLI status smoke` stays healthy. |
| registry | `$KUBECTL -n kuso rollout restart deploy/kuso-registry` | A build pushing at that moment fails cleanly (status `failed`, push error in the reason). The next `$CLI build trigger` succeeds. |
| app pods | `$CLI service restart smoke api` | Pods roll on the same image; no new build appears in `$CLI build list`. |

Webhook signature check (no restart, safe anywhere):

```sh
curl -s -o /dev/null -w '%{http_code}\n' -X POST https://HOST/api/webhooks/github \
    -d '{}' -H 'X-GitHub-Event: push' -H 'X-Hub-Signature-256: sha256=deadbeef'
curl -s -o /dev/null -w '%{http_code}\n' -X POST https://HOST/api/webhooks/github -d '{}'
```

**Pass**: both return 400 (503 means the GitHub App isn't configured on that instance).

---

## Marketplace one-click deploy

The marketplace ships curated app templates (embedded kuso.yaml + a
prompt manifest). A template renders to kuso.yaml server-side and is
created through the same `POST /api/projects/{p}/apply` config-as-code
path as `kuso import compose`, so this smoke exercises render →
project-create → apply → cert → rollout end to end. Uptime Kuma is the
zero-addon showcase (single `runtime: image` service + a volume), so it
reaches Ready without waiting on a datastore.

1. **Catalog lists.** `kuso marketplace list` → prints the catalogue
   (45 templates today, including uptime-kuma, umami, n8n, vaultwarden,
   gitea, metabase, plausible and obsidian-livesync). `kuso marketplace info uptime-kuma` → shows its one
   required `host` (domain) prompt.

2. **Dry-run render writes nothing.**
   `kuso marketplace deploy uptime-kuma --project mkt-smoke --set host=mkt-smoke.<baseDomain> --dry-run`
   → prints a kuso.yaml with `project: mkt-smoke` and the `host`
   substituted into the service domain, preceded by a `## Plan` list of
   render notes (`- [<kind>] …`) on stderr. `kuso get projects -o json` still shows no `mkt-smoke`.

3. **Real deploy.** Drop `--dry-run`. The command creates project
   `mkt-smoke` (409-tolerant), applies, and reports success. Watch the
   rollout: `kuso status mkt-smoke` then `kuso get services mkt-smoke -o json`
   → the service reaches Ready. (A partial apply returns per-step
   errors, not a hard failure — the CLI prints them; the web dialog
   surfaces `result.errors` instead of a false success.)

4. **Live URL + cert.** `curl -I https://mkt-smoke.<baseDomain>` → 200
   (allow ~1 min for the ACME cert + first rollout). Browser shows a
   real Let's Encrypt cert.

5. **Web parity (optional).** `/marketplace` in the dashboard shows the
   card grid; deploying Uptime Kuma via the dialog lands on the project
   canvas.

6. **Cleanup.** `kuso project delete mkt-smoke --now --purge-data --yes`,
   then confirm it drains as in step 16.

Multi-addon path (deeper check, optional): `plausible` provisions a
postgres **and** a clickhouse addon and wires both via
`${{ plausible-db.DATABASE_URL }}` / `${{ plausible-ch.CLICKHOUSE_URL }}`.
Use it to confirm addon conn-secret keys resolve; it takes longer to
reach Ready than uptime-kuma.

---

## Symptoms and where to look

Each of these was a real bug once. A repeat is a regression.

| Symptom | Look at |
| --- | --- |
| Marketplace app crash-loops, `setpriv: setgroups failed: Operation not permitted`, exit 127 | The image drops root itself and needs SETUID/SETGID. kuso drops all capabilities, so the template needs `securityContext` with `capabilities.add` and `allowPrivilegeEscalation`. |
| Build pod gets 503s waiting for buildkitd | The build pod's egress to `kuso-buildkitd:1234` in the project's NetworkPolicies. |
| HTTP 502 from the service | Ingress from the `traefik` namespace in `smoke-allow-platform`. |
| `secret "X-shared" not found` on a run pod | `optional: true` on `envFromSecrets` in the kusorun chart. |
| `kusoruns is forbidden` on POST /runs | The kusoruns verbs in the kuso-server ClusterRole. |
| Run pods `CreateContainerConfigError` with a named-user image | A pod-level `runAsNonRoot` in the kusorun chart. |

For a new bug, report the step and its output, fix it in the repo, and run
the protocol again from step 1. Shipping the fix is the user's call.

---

## What this doesn't cover

By design the smoke test stays inside one project. The following
surfaces need their own runbooks:

- Cluster-level admin (instance-pg, instance-secrets, instance-addons,
  node management, OAuth provider config).
- Settings UI (users, roles, groups, audit log explorer, backups,
  GitHub App config).
- Multi-project preview environments (the `/previews` flow).
- Disaster recovery (backup → restore round-trip).

`SMOKE=backup,preview make sandbox-smoke` covers backup and restore, and PR
previews, on a sandbox.
