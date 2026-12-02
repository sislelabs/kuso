# How deploys, release hooks and CI gates work

## How a deployment actually flows

```
git push → GitHub webhook → kuso receives push event
  → matches services whose default branch OR a persistent env's tracked branch == pushed branch
  → creates a KusoBuild CR with the commit SHA
  → kuso-server's build controller renders a build Job
    → init: clone (with App-installation token if private)
    → init: env-detect (scans repo for ${process.env.X} usages)
    → buildctl client: the shared kuso-buildkitd daemon builds the image, pushes to the in-cluster registry
  → on success: build poller checks for spec.release.command
    → IF release.command set:
        → create <env>-release-<short-tag> Job with the new image + env's envVars/envFromSecrets
        → poll until Complete or Failed (or timeout)
        → on Failed/timeout: mark build release-failed, do NOT promote, fire notify event
        → on Complete: proceed to image promote
    → ELSE: skip directly to image promote
  → patches env.spec.image.tag → operator reconciles → updates Deployment template
  → kube rolls a new ReplicaSet (maxSurge:1, maxUnavailable:0 — zero downtime)
  → old pod terminates once new pod's readinessProbe passes
```

What goes wrong at each step: `references/debugging.md`.

## Release hooks — migrations the right way

The footgun this replaces: people stuff `migrate up && exec /app/api` into the API's entrypoint. With ≥2 replicas, both pods race the migration; with a long migration, the readiness probe fails before it finishes and the deploy thrashes. **Second footgun:** migrations in the *build script* (`prisma migrate deploy && next build`) now break — build-time secrets are withheld, so the migrate step gets an empty `DATABASE_URL`. The release hook is the correct home either way. Keep `prisma generate` (schema-only, no DB) in the build; move `migrate deploy` here.

`spec.release.command` runs as a **separate Job against the NEW build's image** before the image tag is promoted to the env. On non-zero exit, the build is marked `release-failed`, the image is NOT promoted, and existing pods keep running on the previous image. A `build.failed` notify event fires.

Set it with `service set` (or `service add`, or `kuso.yml`'s `services[].release` + `kuso apply`):

```bash
# --release-cmd: a plain command is split into an argv; shell syntax (&&, |, ;, $VAR) is stored as
# sh -c '<line>'. The command prints what was stored. --release-timeout is seconds (default 900).
# Passing only one of them keeps the other's current value.
kuso project service set tickero api --release-cmd 'npx prisma migrate deploy' --release-timeout 600
# Back up subscribed postgres addons right before the hook runs (one-click restore on failure):
kuso project service set tickero api --snapshot-before-deploy on

# Trigger a build — the release Job fires automatically before promote
kuso build trigger tickero api

# Inspect a failed release: build why classifies it, or read the Job logs
kuso build why tickero api
```

Job naming: `<env-name>-release-<short-image-tag>`. Re-deploying the same tag is a no-op (Job exists, already succeeded); a tag deployed with `kuso deploy image` is keyed by its digest too, so one pushed again runs the hook again. The Job runs with the env's effective envVars + envFromSecrets (so `DATABASE_URL` etc. are available) and waits for addons to be reachable first.

To clear the hook: `kuso project service set <p> <svc> --release-clear`.

## Rehearsing a release on a copy of the data

A rehearsal runs the release hook of an image that isn't deployed yet against a throwaway copy of the environment's Postgres. It records how long the hook took, its exit code, the last lines of its output, the write-blocking table locks it held (sampled once a second) and its longest transaction. Then it deletes the copy. Use it before a migration you don't trust on production-sized data.

```bash
kuso release rehearse tickero api                 # what waits to deploy: a held release or the newest build not live yet
kuso release rehearse tickero api --build <id>    # or --image <tag>; --from staging copies staging instead
kuso release list tickero api                     # newest first
kuso release get tickero api <id>                 # the evidence
# Gate production on it: each production deploy waits for a passing rehearsal of its exact image.
kuso project service set tickero api --release-rehearse on
```

- The copy is a point-in-time copy when point-in-time recovery is on and its archive is less than 6 hours behind. Otherwise it is a fresh `pg_dump` of the database. Copying a large database takes as long as a restore would, and the gate waits for it.
- With the gate on, a failed rehearsal fails the release (`release-failed`) with the evidence in the message, and production keeps serving the old image. `kuso build retry-release` forgets that failure and rehearses again.
- **Postgres only.** A service whose hook needs MySQL or an external Postgres can't be rehearsed, because kuso has no way to copy those. Redis, S3 and similar addons are left out, and the result lists them under "Ran without".
- **Isolation:** the pod gets the env's variables, but its Postgres credentials point at the copy. Production connection secrets are not mounted, and the rehearsal is refused if any remaining variable still holds production's password or host. The pod has no internet access and no kuso API access. It still shares the project's network unless the project's environment isolation is on (`kuso project isolation enable <p>`).
- Starting one needs the project admin role, because the hook's output can show production data. In the web UI, a release-failed deploy has a **Rehearse** button, and the Release hook settings have the switch.
- Each rehearsal adds one addon to the project and removes it afterwards.

## Commit statuses and wait-for-CI

Every build of a real commit on a GitHub repo posts a commit status: context `kuso/<service>`, or `kuso/<service> (<env>)` for a non-production env or PR preview. It goes `pending` (queued / waiting for CI / building), then `success` when deployed, `failure` on a build, release-hook or CI failure, and `error` when cancelled or superseded. The status links to the service's Deployments tab. This needs the GitHub App's **Commit statuses: write** and **Checks: read** permissions. Installs made before these were added must accept the new permissions on GitHub first. Until then, statuses fail quietly (server log only).

A GitLab repo gets the same statuses (as external jobs) when the service stores a project, group or personal access token with the `api` scope. A deploy token can clone but not post, so it gets none.

```bash
kuso project service set <p> <svc> --wait-for-ci on    # kuso.yml: services[].waitForCI: true
```

With `waitForCI` on, builds from a push or PR preview are created **queued** and don't start until every check run and commit status on the commit is green. kuso's own `kuso/*` statuses don't count. A red check cancels the build with `CI failed: <check>`. CI still running after 60 minutes (`KUSO_CI_GATE_TIMEOUT`) also cancels it. A commit that reports no checks within 3 minutes builds anyway. On GitLab the gate reads the commit's pipeline jobs and external statuses with the stored token; `allow_failure` jobs and manual jobs don't hold it, and a token without API access skips the gate. Manual `kuso build trigger` is never held. `kuso build list` shows a held build as queued with the message "waiting for GitHub CI checks to pass".

## Knowing a deploy is live

`succeeded` means the image was built and handed to the cluster, not that its pods run. `build trigger --follow` and `build wait` go on until the pods of every environment it deploys to are ready on the new version, and exit non-zero with the cause when they crash, fail the health check, can't pull or can't be scheduled. After any other change use `kuso rollout wait <p> <s> [--env e]` or the `--wait` flag. A sleeping service counts as done; a stopped one does not. Under `-o json` the error's `code` is the state: `rollout_failing`, `crashlooping`, `stuck`, `release_failed`, `stopped`, `apply_failed`, `not_promoted`, `timeout`.

`build list` shows in LIVE the environments whose pods run the build; `production (not serving)` is a deploy whose pods failed while the previous version kept serving.

## Preview (PR) environments

- Enable: `kuso project update <p> --previews=on --github-installation <id>`
  (find the install id with `kuso github installations`; the GitHub App must be
  installed on the repo's org). Auto-expire: `--previews-ttl <days>`.
- On PR open/reopen/sync kuso spawns `<svc>-pr-<N>` envs, builds from the PR
  branch, and tears them down on close/merge (in-flight preview builds are
  auto-cancelled). Previews are pinned to 1 replica, no autoscaling. Each gets
  its own copy of postgres (`<addon>-pr-<N>`, seeded from staging), and empty
  mysql, mongodb, redis and valkey ones; the release hook fills a database.
  Production's s3 buckets are mounted read-only. Every other addon kind and
  external addons are withheld; a service that needs one in previews names it
  in `previewEnvVars`.
- Only production services get previews. Env-group clones (`api-qa` from
  `kuso env-group create <p> qa`) never do.
- **Which services**: a service with watch paths gets a preview only when the
  PR changes a file they match (checked against the whole PR, every push).
  When the host can't list the files in full, every service gets one. A
  service without a preview keeps its staging host in the others' env vars.
- **Gates** (opt-in): `kuso project update <p> --previews-skip-drafts on` (a
  draft gets its preview when marked ready) and `--previews-require-label
  preview` (adding the label deploys one). kuso.yml: `previews: {skipDrafts,
  requireLabel}`. A preview that already exists keeps running either way.
- **GitLab, Gitea, Forgejo**: no App; use the service's deploy hook
  (`kuso service deploy-hook <p> <svc> --enable`). Add it as the repo webhook
  with push and merge/pull request events, and set the webhook's secret
  token (GitLab) or secret (Gitea, Forgejo) to the hook URL's last segment.
  kuso re-reads each request from the host API with the service's stored
  token before building, so the token needs API read access. Fork requests
  get a preview only when the author can push to the repo (GitLab Developer,
  Gitea collaborator) or the project allows fork previews. Statuses and the
  reviewer comment go back to the merge request. Gitea and Forgejo get
  previews and request statuses but no build statuses or wait-for-CI.
- **Preview host base**: `kuso project update <p> --previews-domain <base>` makes
  preview hosts `<svc>-pr-N.<base>` (e.g. `frontend-pr-35.tickero.bg`) instead of
  the cluster base. Needs wildcard DNS for `*.<base>`.
- Previews respect each service's subscriptions — a no-addons frontend preview
  correctly carries no addon conns; only db-subscribers get the `<addon>-pr-N`
  clone (never production, never non-subscribers). Shared-secret keys follow
  `sharedEnvKeys` the same way production does.
