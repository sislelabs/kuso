# kuso.yml reference

`kuso.yml` (or `kuso.yaml`) is kuso's config-as-code file. `kuso apply` sends it to the server, which plans the changes and applies them to one project. `kuso project export <project>` writes the live state out in this format, and that is the quickest way to start a file. An export begins with a comment naming the live settings the file can't hold. Apply never touches those, but a project recreated from the file needs them set again.

Source of truth: `server-go/internal/spec/spec.go` (schema and parser) and `apply.go` (what apply does with each field). If this page and the code disagree, the code wins. Please fix this page.

## Rules that apply to the whole file

- **Strict parsing.** Unknown keys are an error, not a no-op, and so are unknown keys inside an `env` mapping. A typo fails `kuso apply` instead of being silently ignored.
- **The file wins.** Every apply resets each service to exactly what the file says. If you leave a field out, the live value goes back to its default rather than keeping its old value. Edits made in the UI get overwritten on the next apply. The exceptions, which keep their live value when left out, say "left out = keep" below.
- **One project per file.** `project` has to match the project you apply to. A second YAML document (`---`) is an error, and so are two services, addons or crons with the same name.
- **Deletes are opt-in.** Services, addons and project crons that exist live but are missing from the file are deleted only when `prune: true`. Without it they are listed as "not pruned". With prune on, the CLI shows what it will delete and asks first. `--yes` skips the question, and you need it when not running on a TTY. A deleted service also goes from its environments (staging and the like), unless one of them would lose its databases with it: then apply keeps the service and says so. A pruned service or addon goes to the recycle bin like any other delete: it stops, keeps its name, and `kuso trash restore` brings it back until the bin's time is up (48 hours by default). A file that names something in the bin is refused until it is restored or purged. Pruned crons are deleted at once. With the bin turned off (`KUSO_TRASH_RETENTION=0`) everything is.
- **A new service that has something to build starts its first build**, unless you pass `kuso apply --no-build` (set its secrets first, then `kuso build trigger`). `--wait` waits for that build too.
- `kuso apply --dry-run` prints the plan and writes nothing. Run it first.

## Applying on push

A push to the project's default branch also applies the file. This stays on for every project, including ones that never set it, so existing setups keep working. A project admin turns it off with `kuso project update <project> --config-as-code off`.

A push is held to tighter rules than `kuso apply`, because whoever can push to the repo may have no kuso account:

- **Repos must already be bound.** A service's `repo` has to be the project's default repo, a repo one of its services already builds from, or the pushed repo. Otherwise the whole file is refused and builds still run. Add the repo from the dashboard or with `kuso apply` first.
- **A push changes only the services its repo builds.** When the project has services built from another repo (or from an image), the whole file is refused if it changes any of them, takes a host or a path of a host that one of them serves, changes an addon one of them uses, changes a project setting, creates an environment, or adds or changes a project cron. A project admin makes those changes with `kuso apply`.
- **A push gives no service new shared secrets.** `sharedEnvKeys` may drop keys, or name ones the service already gets. Adding a key, or listing any on a new service, refuses the whole file; use `kuso apply`. A new service that leaves `sharedEnvKeys` out gets none.
- **A push gives no service an addon that was already there.** Naming one under `addons` or in a `${{ }}` reference, on a service that doesn't use it yet, refuses the whole file. A new service that leaves `addons` out mounts only the addons created by the same push. Its lists are then set, so later pushes add nothing to them. The audit entry and the server log name what the service was not given. Grant it with `kuso env share` and `kuso project addon subscribe`, or list it in the file and run `kuso apply`.
- **An environment created by a push gets none of production's secrets.** Shared keys are not inherited and copied secrets are left empty. Set them with `kuso secret set --env`. An addon marked `shared` is still shared.
- **`prune` is ignored** unless a project admin runs `kuso project update <project> --config-as-code-prune on`. The rest of the file still applies.
- **Addon changes that lose something are ignored** under the same setting: stopping backups, shortening their retention, turning a pooler off, closing a public port. So is a different `baseDomain`: apply used to ignore that field, and an old file must not move every generated host.
- **A push can't do what needs an instance admin.** Changing `quota` or an addon's `publicTCP` refuses the whole file.
- **An old commit never replaces a newer file.** If the branch has moved on and its `kuso.yml` is different, the push's file is skipped. The newer push applies its own.
- **The commit shows the result.** kuso posts a `kuso/kuso.yml` status on the commit: success, or failure with a short reason when the file was refused, broken or only partly applied. The builds run either way.
- **Every apply is audited** as `project.configAsCode.push`, naming the GitHub pusher and the commit. A failed one is audited too, with the full reason for each change that failed.

## Top level

| Field | Type | Notes |
|---|---|---|
| `apiVersion` | string | `kuso/v1`, or leave it out (legacy). Any other value is rejected. |
| `project` | string | Required. |
| `description` | string | Left out = keep. |
| `baseDomain` | string | The domain generated hosts are under. Changing it moves every one of them and requests new certificates, so the plan marks it destructive. Left out = keep. |
| `dependencyUpdates` | `{enabled, automerge}` | Project default for dependency update PRs. `automerge` is `minor`, `all` or `off`. Written whole; `{}` goes back to the kuso default. Left out = keep. |
| `alwaysOn` | bool | Keeps every service awake, whatever its own `sleep` says. Left out = keep. |
| `incidentMonitoring` | bool | Lets the incident agent look at this project. Left out = keep. |
| `placement` | `{labels: map, nodes: list}` | Node pinning for services without their own. `{}` clears it. Left out = keep. |
| `quota` | `{enabled, cpu, memory, pods, pvcs, services, defaultPodCPURequest, defaultPodMemoryRequest, defaultPodCPULimit, defaultPodMemoryLimit}` | What a project with its own namespace may use, as quantities (`cpu: "8"`). Written whole; `{}` goes back to the kuso defaults. Only an instance admin can change it. Left out = keep. |
| `prune` | bool | Default `false`. See above. |
| `requestLimits` | `{maxConcurrent, ratePerSecond, burst}` | Project default for its services' [ingress limits](#ingress-limits). Leave the block out to keep whatever is set in the UI or CLI. |
| `uptime` | `{disabled}` | `disabled: true` turns uptime checks off for the whole project. Leave the block out to keep whatever is set in the UI or CLI. |
| `previews` | `{skipDrafts, requireLabel}` | Pull request preview gates. `skipDrafts: true` gives a draft no preview until it is marked ready; `requireLabel: <label>` previews only pull requests with that label. `branchEnvs: {pattern: agent/*, ttl: 72h, max: 10}` gives every push to a matching branch its own preview environment, with no pull request needed (`pattern: ""` turns it off). `reclaimAfterDays: 7` removes previews and branch environments that got no push for that many days (0 keeps them). Each of these two is left alone when it is missing from the block. Turning previews on stays a UI/CLI setting. Leave the block out to keep whatever is set in the UI or CLI. |
| `services` | list | See [Services](#services). |
| `addons` | list | See [Addons](#addons). |
| `crons` | list | Project crons only. See [Crons](#crons). |
| `environments` | map | Staging and other named environments. Left out = keep. See [Environments](#environments). |

## Services

| Field | Type | Notes |
|---|---|---|
| `name` | string | Required. Short name (the CR is `<project>-<name>`). |
| `repo` | string | Git URL. A `#subdir` suffix sets `path`. There is no project-level default repo in this file. |
| `branch` | string | Branch production tracks. |
| `path` | string | Subdirectory inside the repo (monorepos). |
| `runtime` | string | `dockerfile`, `nixpacks`, `static`, `image` or `worker`. A .NET project needs a Dockerfile. |
| `port` | int | The port the app listens on. kuso sets `$PORT` to this. |
| `internal` | bool | No public ingress. |
| `privateEgress` | bool | Cut the pods off from the public internet: they reach only the cluster. |
| `files` | list | [Files](#files) mounted into the containers. `[]` mounts none. Left out = keep. |
| `fromService` | string | `runtime: worker` only, which needs this or `image`: the service whose image it runs. Set at creation; it can't change on an existing service. |
| `addons` | list of strings | The addons the service mounts. `[]` mounts none. Left out = keep (a new service mounts the addons that exist when it is created; on a push, see [above](#applying-on-push)). |
| `healthcheck` | object | `{path, port, initialDelaySeconds, periodSeconds, timeoutSeconds, failureThreshold, livenessPath, livenessFailureThreshold}`, written whole. `path: ""` goes back to the TCP check. Left out = keep. `livenessPath` is the path whose failure restarts the pod (`path` when left out): point it at a route that doesn't ask the database, so an outage there doesn't restart every replica. `livenessFailureThreshold` is how many failures that takes; left out it keeps the saved one, and a service's first health check gets two minutes' worth. |
| `stopGraceSeconds` | number | How long a pod may finish its work after SIGTERM on a deploy or a node drain, up to 600. `0` is the default (30). Left out = keep. |
| `snapshotBeforeDeploy` | bool | Back up the service's Postgres addons before its release hook runs. Left out = keep. |
| `displayName` | string | The label the UI shows. Left out = keep. |
| `dockerfile` | string | Dockerfile to build, relative to `path`. Left out = keep (`Dockerfile` for a new service). |
| `resources` | `{requests, limits}` | CPU and memory of each pod, e.g. `{requests: {cpu: 100m}, limits: {memory: 512Mi}}`. Written whole; `{}` goes back to the chart default. Left out = keep. A request above its limit is refused; a device such as `nvidia.com/gpu` needs a limit equal to its request. |
| `strictBuildSecrets` | bool | Variables that look like credentials reach a Dockerfile build only as BuildKit secrets, never as build args. No build fails over it, but a Dockerfile that reads one through `ARG` gets no value. Left out = keep (on for a new service). |
| `sharedEnvKeys` | list of strings | Names of the project's shared secrets the service gets (`kuso env share`). `[]` gets none. Left out = keep (a new service gets every one there is; none on a push). |
| `crons` | list | [Service crons](#service-crons). Left out = keep. |
| `previews` | `{disabled, seed}` | `disabled: true` keeps the service out of pull request previews. `seed` is a shell command run once in each new preview; setting it needs the project admin role. Written whole. Left out = keep. |
| `dependencyUpdates` | `{enabled, automerge}` | Overrides the project's, one key at a time. Written whole; `{}` inherits both. Left out = keep. |
| `platformApiEgress` | bool | Let pods call the kuso API over in-cluster DNS. |
| `waitForCI` | bool | Hold push/preview builds until the commit's GitHub checks (or, for a GitLab repo with a stored API token, its pipeline jobs) are green. |
| `uptime` | object | Uptime check settings: `disabled` (bool) opts the service out, `path` (string) is the path the check requests. Leave the block out to keep whatever is set in the UI or CLI. |
| `verify` | `{window, guard, checks}` | The deploy check. `window` (30s to 30m, default 2m) is how long a new version is watched; `guard: true` goes back to the version before on a regression (never after a release hook ran); `checks` is a list of `{path, status, contains, timeoutSeconds}` GETs the new version must answer (`status` 200 when left out, `contains` searched in the first 64 KiB). A failed check takes the deploy back. Written whole; leave the block out to keep whatever is set in the UI or CLI. |
| `command` | list of strings | Replaces the image's ENTRYPOINT (it becomes the container `command`); the image's CMD is dropped too. To keep an entrypoint wrapper, put it first in the list. |
| `domains` | list | `{host, tls, tlsSecret, path, stripPath, redirectTo, headers}`. Public hosts are always served over HTTPS; `tls: false` only means something for a name that can't get a certificate. `tlsSecret` is only for wildcard hosts (`*.example.com`) and is required there. The rest need an exact host: `path` (`/api`) serves only that path and everything under it, so another service of the same project can serve the rest of the host; `stripPath` hides it from the app; `redirectTo` sends every request to another hostname; `headers` is a map of response headers. A listed domain is written whole: rules left out are cleared. |
| `env` | map | See [Env values](#env-values). |
| `scale` | `{min, max, targetCPU, scaleUpStabilizationSeconds, scaleUpPods, scaleUpPercent, scaleDownStabilizationSeconds}` | A key you leave out (or the whole block) gets its default: min 1, max 5 (or `min`, if that is higher), targetCPU 70. `targetCPU` is a percentage of the CPU each pod reserves (1-1000); a service that reserves little may need one above 100, and lowering `resources.requests.cpu` makes it add pods at less use. With a ReadWriteOnce volume `max` defaults to `min`, because one pod can use the disk. `min: 0` means scale to zero. The last four set how fast the autoscaler moves; see [Autoscaling speed](#autoscaling-speed). |
| `requestLimits` | `{maxConcurrent, ratePerSecond, burst}` | This service's [ingress limits](#ingress-limits). Leave the block out to keep whatever is set in the UI or CLI. |
| `sleep` | `{enabled, afterMinutes, nonProduction, serveStale, wakeOn}` | If you leave it out, it resets to enabled false, afterMinutes 30. `nonProduction: off` keeps non-production envs awake. `serveStale` answers from the last cached page while the service wakes; left out = keep. `wakeOn: {excludePaths: [/webhook]}` keeps the service awake so those paths always answer; `[]` clears it, left out = keep. |
| `placement` | `{labels: map, nodes: list}` | If you leave it out, the project default applies. `{}` means any node, whatever the project default is. |
| `volumes` | list | `{name, mountPath, sizeGi, backup}`. `backup` is `{enabled, schedule, retentionDays, stopDuring}`: [scheduled backups](./BACKUP_RESTORE.md#service-volumes) of the volume in production. Leave it out to keep whatever is set in the UI or CLI; `enabled: false` turns it off. |
| `static` | `{buildCmd, outputDir}` | For `runtime: static`. |
| `image` | `{repository, tag, pullSecret}` | For `runtime: image`. `repository` has no tag. `tag` left out keeps the deployed one (`latest` for a new service), so CI can deploy tags while the file holds the rest; a tag in the file is applied every time. `pullSecret` names a registry login (`kuso registry login`). |
| `release` | `{command, timeoutSeconds, rehearse}` | Pre-deploy hook (migrations). It runs once per build, before promotion, and a failure blocks the rollout. If you leave it out, or leave `command` empty, the hook is cleared. The timeout is 900s unless set, 7200s (2 hours) at most. `rehearse: true` makes production deploys wait for the hook to pass on a copy of production's Postgres first ([EDIT_SAFETY](./EDIT_SAFETY.md)). The block is written whole: leaving `rehearse` out turns the rehearsal off, and the plan marks that destructive. |
| `buildArgs` | map | `--build-arg KEY=VAL`, the same in every environment. Don't put secrets here. |
| `publicEnv` | list of strings | Env vars inlined into the build output (for example `NEXT_PUBLIC_*`) that still differ per environment. The value is substituted at pod start. |
| `securityContext` | `{capabilities: {add: [...]}, allowPrivilegeEscalation, hostUsers}` | Opt-in. If you leave it out, the container drops all capabilities and can't escalate. `hostUsers: false` runs the pods in a user namespace. |
| `size` | string | Pod-size preset (`small`/`medium`/`large` or an admin-defined one). Used **only when the service is created**. Later applies ignore it; use `resources` to change a live service. |
| `watchPaths` | list of globs | Repo-root globs that gate push builds (GitHub App and deploy hooks) and pull request previews (matched against every file the pull request changes). Not set: every push builds. When the git host doesn't give the full file list the push builds; Bitbucket never gives one. GitLab and Gitea don't mark a force push, so before skipping one of their pushes kuso asks the host whether it only added commits, and builds when the host can't say (no API access with the service's token). |

Per-environment overrides and named environments go under [`environments`](#environments).

### Autoscaling speed

A service autoscales when `scale.max` is greater than `scale.min`. Four optional keys under `scale` control how fast it adds and removes pods. Leaving one out of the file resets it to its default.

| Key | Range | Default | Notes |
|---|---|---|---|
| `scaleUpStabilizationSeconds` | 0-3600 | 120 | How long CPU has to stay over `targetCPU` before pods are added. `0` adds them on the first reading. |
| `scaleUpPods` | 1-100 | 1 | Pods added per 60 seconds. |
| `scaleUpPercent` | 1-1000 | off | Also allows adding this percent of the current pods per 60 seconds. The autoscaler uses whichever of the two allows more. |
| `scaleDownStabilizationSeconds` | 0-3600 | 300 | How long load has to stay low before pods are removed. Removal is always 1 pod per 60 seconds. |

With the defaults, a service at min 2, max 8 takes roughly 8 minutes of sustained load to reach 8 pods: a 120 second wait, then one pod a minute. The defaults are slow on purpose. During a deploy, new pods report no CPU metrics for up to a minute, and a short scale-up window lets that gap add pods the service doesn't need.

For traffic that arrives all at once (a ticket on-sale), ask for a faster ramp:

```yaml
scale:
  min: 2
  max: 8
  targetCPU: 70
  scaleUpStabilizationSeconds: 0
  scaleUpPods: 4
```

Under enough load this goes from 2 to 8 pods in about two minutes, plus the time the pods take to start. If the spike is scheduled, raising `min` beforehand is faster still.

A faster ramp is only accepted on a service whose pods have a memory limit. That means `scaleUpPods` above 1, any `scaleUpPercent`, or a `scaleUpStabilizationSeconds` under 60. Without a limit, each new pod could grow until its node runs out of memory, and the autoscaler would be adding several a minute. With one, the most the service can use is `max` times the limit. Set it first with a pod size (`kuso project service set <project> <service> --size medium`, or Settings → Scale); apply fails with an error naming this rule otherwise. A service that was already scaling fast without a limit keeps running, and gets the error the next time its `scale` or resources are edited.

CPU is not capped per pod: pod sizes set a CPU request and no CPU limit. Under contention each pod gets CPU in proportion to its request, so an autoscaled service competes with `max` times its request, not with every core on the node.

The same keys are accepted by the service PATCH API, by `kuso project service set` (`--scale-up-stabilization`, `--scale-up-pods`, `--scale-up-percent`, `--scale-down-stabilization`) and in the web UI under Settings → Scale. In a PATCH or CLI call, `-1` resets a stabilization window to its default and `0` resets `scaleUpPods` or `scaleUpPercent`.

### Ingress limits

Every public service on a cluster is served by the same Traefik pods. `requestLimits` caps what one service can ask of them, so a flood against one hostname is answered with `429 Too Many Requests` for that service while the others keep being served.

| Key | Default | Notes |
|---|---|---|
| `maxConcurrent` | 1000 | Requests in flight at once. Past it, new requests get 429 until others finish. `-1` removes the cap. A websocket or SSE stream holds a slot for as long as it is open, so raise this for a service with more than a thousand long-lived connections per ingress replica. |
| `ratePerSecond` | none | Requests per second. `-1` removes a limit inherited from the project. |
| `burst` | `ratePerSecond` | Requests allowed above the rate in one burst. |

The numbers are counted per hostname and per Traefik replica. A standard install runs two replicas, so the cluster-wide ceiling for a service is twice the number.

A service's block overrides the project's top-level `requestLimits` one key at a time, and the project's overrides the defaults above. Preview and staging environments get the same limits as production.

```yaml
project: shop
requestLimits: { maxConcurrent: 500 }        # default for every service
services:
  - name: api
    requestLimits: { maxConcurrent: 2000, ratePerSecond: 300, burst: 600 }
  - name: stream
    requestLimits: { maxConcurrent: -1 }     # long-lived connections, no cap
```

The same settings are in the service PATCH API (`{"requestLimits":{"maxConcurrent":2000}}`), the project PATCH API, `kuso project service set` and `kuso project update` (`--max-concurrent`, `--rate-limit`, `--rate-burst`), and the web UI under service Settings → Networking and Project Settings. In a PATCH or CLI call, `0` clears a key so it is inherited again.

The limits are enforced by Traefik and need the operator to be allowed to create Traefik Middlewares. Installs made before this feature get it when `deploy/operator.yaml` from the new release is applied; until then no limits are rendered and kuso-server logs a warning at boot.

### Env values

```yaml
env:
  LOG_LEVEL: info                      # literal
  API_URL: ${{ api.URL }}              # reference, still a literal string here
  DATABASE_URI: ${{ db.DATABASE_URL }} # addon key alias
  SESSION_SECRET: { generate: hex32 }  # minted once, stored in the service Secret
  STRIPE_SECRET_KEY: { secret: true }  # value set out-of-band; apply never touches it
  OTHER: { value: "x" }                # same as a plain literal
```

- `env` replaces the whole list. Leaving it out clears every literal env var on the service.
- An empty value (`DEBUG: ''` or a bare `DEBUG:`) leaves the variable unset, and the plan warns about it: kuso doesn't store empty variables. Under `environments` it is refused.
- `generate` accepts `hex16`, `hex32` or `hex64` (N random bytes, hex-encoded). The value is created on the first apply and stored in the per-service Secret, not in the CR. Later applies don't rotate it unless you pass `kuso apply --rotate-secrets`. With it, the plan (and `--dry-run`) names the keys it will replace, and apply asks first; `--yes` skips the question and is needed off a TTY.
- `{secret: true}` records that a key exists in the managed Secret (set with `kuso secret set` or `kuso env set --secret`). Export emits this form so the key doesn't get lost on a round trip.
- If a value is the mask placeholder `••••••••` (an export made without `secrets:read`), apply keeps the stored value for that key. On a new service there is nothing stored, so the create is refused.
- `${{ }}` must be the whole value. Service keys: `URL`/`INTERNAL_URL` (`http://<svc>-<env>.<ns>.svc.cluster.local`, no port), `HOST`, `PORT` (always `80`), `PUBLIC_HOST`, `PUBLIC_URL`.

### Files

```yaml
files:
  - path: /etc/nginx/nginx.conf
    content: |
      events {}
  - { path: /etc/gcp/sa.json, secretKey: GCP_SA, mode: "0440" }   # set with kuso secret set
```

Each file is mounted read-only at `path`; the directory around it stays as the image has it. `content` is text (64 KiB each, 256 KiB together, 32 files). `secretKey` names a secret of this service, and an environment with its own value for it mounts its own; the value is never in the file. `mode` is octal, `"0444"` when left out. System paths, paths on a volume and overlapping paths are refused. `${{ }}` is not expanded in `content`. Files are mounted in the service and its release hook, not in crons and runs. Changing the list needs the project admin role.

## Addons

| Field | Type | Notes |
|---|---|---|
| `name` | string | Required. |
| `kind` | string | Required. `postgres`, `redis`, `valkey`, `mongodb`, `mysql`, `rabbitmq`, `s3`, `mailpit`, `nats`, `meilisearch`, `clickhouse` or `redpanda`. |
| `version` | string | For example `"16"`. Quote it. |
| `size` | string | `tiny`, `small`, `medium` or `large`. `tiny` (96Mi reserved, 1Gi limit) is for `postgres`, `redis`, `valkey`, `nats`, `mailpit` and `meilisearch` only; the other kinds use more than that when idle. Omitted: those kinds get `tiny`, the rest `small`. Existing addons keep the size they were created with. |
| `ha` | bool | Replicated or clustered, where the kind supports it. |
| `storageSize` | string | For example `10Gi`. |
| `database` | string | Database name, where it applies. |
| `variant` | string | Postgres only, create-time: `pgvector` or `postgis`. Needs version 16, 17 or 18 and no `ha`. |
| `pooler` | `{enabled, externalBackend, host, port, poolSize}` | PgBouncer in front of postgres. `externalBackend: true` pools the external database at `host` and `port`; changing where it points needs the project admin role. All but `enabled`: left out = keep. |
| `backup` | `{schedule, retentionDays, exempt}` | 5-field cron plus retention. `exempt: true` says the addon needs no backups. |
| `publicTCP` | `{enabled, sourceRanges, maxConnections}` | A port on the cluster's public address, picked by kuso. `sourceRanges` lists the client CIDRs let in (none = everyone), `maxConnections` caps one client address. Written whole. Only an instance admin can change it. Left out = keep. |
| `webUI` | bool | Opens the addon's own console through kuso, for kinds that have one. Left out = keep. |
| `resources` | `{requests, limits}` | Replaces what `size` gives. Set at creation. |
| `singleNode` | bool | Lets the replicas of an `ha` postgres share one node. Set at creation. |
| `placement` | `{labels, nodes}` | Node pinning. |
| `external` | `{secretName, secretKeys}` | Use an existing Secret (PlanetScale, Neon, RDS…) instead of running a datastore. `secretKeys` limits which of its keys are copied. Can't be combined with `useInstanceAddon`. |
| `useInstanceAddon` | string | Attach to an instance-shared addon. |
| `tls` | string | Postgres only: `disable` (default) or `require`. |
| `syncReplication` | string | HA Postgres only: `off` (default), `preferred` or `required`. Makes a commit wait for a standby, see [ADDON_HA.md](ADDON_HA.md#synchronous-replication-postgres). Left out = keep. |

**On an existing addon, apply changes these:** a larger `storageSize` (where the storage class can expand), `pooler`, `backup`, `publicTCP`, `webUI` and `syncReplication`. Turning the pooler off, closing the public port, stopping backups or shortening their retention is marked destructive in the plan. Every other difference is reported as "not applied": `size`, `tls`, `placement`, `resources` and `singleNode` restart the database. Change the first two with `kuso project addon update` and placement with `kuso project addon placement set`; `version`, `ha`, `database` and `variant` can't be changed on a live addon. `kuso project addon upgrade` moves a Postgres to a newer major.

## Crons

The top-level list holds project crons (`kind: http` or `kind: command`). A cron that runs on a service's image goes under that service's own `crons`; the parser rejects `kind: service` here.

| Field | Type | Notes |
|---|---|---|
| `name` | string | Required. |
| `kind` | string | `http` or `command`. |
| `schedule` | string | Required. A 5-field cron expression (month and day-of-week accept names like `JAN`, `MON-FRI`). The macros `@yearly`, `@annually`, `@monthly`, `@weekly`, `@daily`, `@midnight` and `@hourly` also work. `@every`, `@reboot`, `?` and a seconds field are rejected, and so are out-of-range values like hour `25`. |
| `url` | string | Required for `http`. |
| `image` | string | `repo:tag`. Required for `command`. The tag defaults to `latest`. |
| `command` | list of strings | Required for `command`. |
| `suspend` | bool | |
| `pinImage` | bool | |
| `displayName` | string | Left out = keep. |
| `concurrencyPolicy` | string | `Forbid` (default), `Allow` or `Replace`. Left out = keep. |
| `activeDeadlineSeconds` | int | How long a run may take. Left out = keep (a new cron gets one from its schedule). |
| `startingDeadlineSeconds` | int | How late a run may still start. Left out = keep (300 for a new cron). |
| `onFailure` | `{webhookURL, secretRef: {name, key}}` | Calls the URL when a run fails, signed with the key at `secretRef`. `{}` stops it. An export made without `secrets:read` holds a mask for the URL, which keeps the stored one. Left out = keep. |

### Service crons

```yaml
services:
  - name: web
    crons:
      - { name: nightly, schedule: "0 3 * * *", command: [./bin/nightly] }
```

Fields: `name`, `schedule`, `command` (required), `suspend`, `pinImage`, `concurrencyPolicy` (`Forbid`, `Allow`, `Replace`), `activeDeadlineSeconds` and `startingDeadlineSeconds`; the last three keep their live value when left out. Leave `crons` out and the service's crons are kept. With the list present, a cron missing from it is deleted only with `prune: true`. Plans call them `cron:web/nightly`. Adding one or changing its command needs the project admin role.

## Environments

```yaml
environments:
  staging:
    addons: { files: shared }   # everything else gets its own empty copy
    sharedKeys: none
    services:
      web:
        branch: develop
        env:
          LOG_LEVEL: debug
          DATABASE_URL: ${{ db.DATABASE_URL }}   # staging's copy of db
```

An environment that doesn't exist is created the way `kuso environment create` does it: a copy of every service and, unless `addons` says `shared`, an empty copy of every addon. An external addon can't be copied, so it has to be `shared`.

In such an environment `web` is a service of its own, `web-staging`. Commands given `web --env staging` reach it; changes to `web` itself (variables, files, crons, scale) do not.

| Field | Type | Notes |
|---|---|---|
| `addons` | map | `fresh` (default) or `shared` per addon. Read at creation only. |
| `sharedKeys` | string | `inherit` (default) or `none`. Read at creation only. |
| `services` | map | Settings of single services in this environment. |
| `services.<name>.branch` | string | Branch this environment deploys. Left out = keep. Needs the project admin role to change. |
| `services.<name>.env` | map | Exactly the variables this environment overrides; one that isn't listed is removed (marked destructive). Left out = keep. Plain values and addon references. Secrets: `kuso secret set --env staging`. |

Apply never deletes an environment, with or without `prune`, and leaves alone the ones the file doesn't list. `production` and pull request previews can't be declared here. Export writes `addons` only where an addon is shared, and does not write `sharedKeys`.

## What the file leaves out

Export names these when they are set, and apply never touches them:

- What kuso or an operator switches at run time: a stopped service or addon, paused auto-deploys, and the image digest the addon updater pinned (`imagePin`). Applying an old file must not restart something stopped or undo an update.
- `configAsCode`, the default repo and the GitHub installation, because they decide what a push may do. The network policy, because turning it on has a readiness check first.
- Turning previews on, with their triggers and host settings. That needs a staging environment first.
- An addon's `backup.bucket` (an instance admin setting, checked against the S3 account), point-in-time recovery, and `passwordSecret`, which would lock kuso out of an existing database.
- A volume's storage class and access mode, which can't change once it exists.
- What one environment keeps as its own (`kuso environment override`): its settings, the variables it doesn't get and its build args. Variables set for one environment are in the file.

## Example

```yaml
apiVersion: kuso/v1
project: shop
prune: false
services:
  - name: api
    repo: https://github.com/me/shop#api
    runtime: dockerfile
    port: 8080
    env:
      LOG_LEVEL: info
      SESSION_SECRET: { generate: hex32 }
    release:
      command: [./bin/migrate]
    volumes:
      - { name: data, mountPath: /var/lib/api, sizeGi: 5 }
addons:
  - { name: db, kind: postgres, version: "16" }
crons:
  - { name: ping, kind: http, schedule: "*/5 * * * *", url: https://shop.example.com/health }
```
