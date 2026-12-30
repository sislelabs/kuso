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

The footgun this replaces: people stuff `migrate up && exec /app/api` into the API's entrypoint. With ≥2 replicas, both pods race the migration; with a long migration, the readiness probe fails before it finishes and the deploy thrashes. **Second footgun:** migrations in the *build script* (`prisma migrate deploy && next build`) break: build-time secrets are withheld, so the migrate step gets an empty `DATABASE_URL`. The release hook is the correct home either way. Keep `prisma generate` (schema-only, no DB) in the build; move `migrate deploy` here.

`spec.release.command` runs as a **separate Job against the new build's image** before the image tag is promoted to the env. On non-zero exit, the build is marked `release-failed`, the image is not promoted, and existing pods keep running on the previous image. A `build.failed` notify event fires.

Set it with `service set` (or `service add`, or `kuso.yml`'s `services[].release` + `kuso apply`):

```bash
# --release-cmd: a plain command is split into an argv; shell syntax (&&, |, ;, $VAR) is stored as
# sh -c '<line>'. The command prints what was stored. --release-timeout is seconds (default 900).
# Passing only one of them keeps the other's current value.
kuso project service set shop api --release-cmd 'npx prisma migrate deploy' --release-timeout 600
# Back up subscribed postgres addons right before the hook runs (one-click restore on failure):
kuso project service set shop api --snapshot-before-deploy on

# Trigger a build — the release Job fires automatically before promote
kuso build trigger shop api

# Inspect a failed release: build why classifies it, or read the Job logs
kuso build why shop api
```

Job naming: `<env-name>-release-<short-image-tag>`. Re-deploying the same tag is a no-op (Job exists, already succeeded); a tag deployed with `kuso deploy image` is keyed by its digest too, so one pushed again runs the hook again. The Job runs with the env's effective envVars + envFromSecrets (so `DATABASE_URL` etc. are available) and waits for addons to be reachable first.

To clear the hook: `kuso project service set <p> <svc> --release-clear`.

## Rehearsing a release on a copy of the data

A rehearsal runs the release hook of an image that isn't deployed yet against a throwaway copy of the environment's Postgres. It records how long the hook took, its exit code, the last lines of its output, the write-blocking table locks it held (sampled once a second) and its longest transaction. Then it deletes the copy. Use it before a migration you don't trust on production-sized data.

```bash
kuso release rehearse shop api                 # what waits to deploy: a held release or the newest build not live yet
kuso release rehearse shop api --build <id>    # or --image <tag>; --from staging copies staging instead
kuso release list shop api                     # newest first
kuso release get shop api <id>                 # the evidence
# Gate production on it: each production deploy waits for a passing rehearsal of its exact image.
kuso project service set shop api --release-rehearse on
```

- The copy is a point-in-time copy when point-in-time recovery is on and its archive is less than 6 hours behind. Otherwise it is a fresh `pg_dump` of the database. Copying a large database takes as long as a restore would, and the gate waits for it.
- With the gate on, a failed rehearsal fails the release (`release-failed`) with the evidence in the message, and production keeps serving the old image. `kuso build retry-release` forgets that failure and rehearses again.
- **Postgres only.** A service whose hook needs MySQL or an external Postgres can't be rehearsed, because kuso has no way to copy those. Redis, S3 and similar addons are left out, and the result lists them under "Ran without".
- **Isolation:** the pod gets the env's variables, but its Postgres credentials point at the copy. Production connection secrets are not mounted, and the rehearsal is refused if any remaining variable still holds production's password or host. The pod has no internet access and no kuso API access. It still shares the project's network unless the project's environment isolation is on (`kuso project isolation enable <p>`).
- Starting one needs the project admin role, because the hook's output can show production data. In the web UI, a release-failed deploy has a **Rehearse** button, and the Release hook settings have the switch.
- Each rehearsal adds one addon to the project and removes it afterwards.

## Commit statuses and wait-for-CI

Every build of a real commit on a GitHub repo posts a commit status: context `kuso/<service>`, or `kuso/<service> (<env>)` for a non-production env or PR preview. It goes `pending` (queued / waiting for CI / building), then `success` when deployed, `failure` on a build, release-hook or CI failure, and `error` when cancelled or superseded. The status links to the service's Deployments tab. A push that applies `kuso.yml` also gets `kuso/kuso.yml`: `failure` means the file was refused, broken or only partly applied, and the project's audit log has the reasons. This needs the GitHub App's **Commit statuses: write** and **Checks: read** permissions. Installs made before these were added must accept the new permissions on GitHub first. Until then, statuses fail quietly (server log only).

A GitLab repo gets the same statuses (as external jobs) when the service stores a project, group or personal access token with the `api` scope. A deploy token can clone but not post, so it gets none.

```bash
kuso project service set <p> <svc> --wait-for-ci on    # kuso.yml: services[].waitForCI: true
```

With `waitForCI` on, builds from a push or PR preview are created **queued** and don't start until every check run and commit status on the commit is green. kuso's own `kuso/*` statuses don't count. A red check cancels the build with `CI failed: <check>`. CI still running after 60 minutes (`KUSO_CI_GATE_TIMEOUT`) also cancels it. A commit that reports no checks within 3 minutes builds anyway. On GitLab the gate reads the commit's pipeline jobs and external statuses with the stored token; `allow_failure` jobs and manual jobs don't hold it, and a token without API access skips the gate. Manual `kuso build trigger` is never held. `kuso build list` shows a held build as queued with the message "waiting for GitHub CI checks to pass".

## Knowing a deploy is live

After a push, wait on the build of that commit instead of looping over `build list`:

```bash
git push
kuso build wait <p> <s> --commit $(git rev-parse HEAD)            # a staging branch's commit too; --env only for a `kuso environment create` copy
```

It waits up to `--appear-timeout` (3m) for the build of the commit to show up, then like `build wait <id>`. No build in that time means the branch isn't tracked or the push didn't touch the service's path; it says so and names `kuso build list`.

`succeeded` means the image was built and handed to the cluster, not that its pods run. `build trigger --follow` and `build wait` go on until the pods of every environment it deploys to are ready on the new version, and exit non-zero with the cause when they crash, fail the health check, can't pull or can't be scheduled. After any other change use `kuso rollout wait <p> <s> [--env e]` or the `--wait` flag. A sleeping service counts as done; a stopped one does not. Under `-o json` the error's `code` is the state: `rollout_failing`, `crashlooping`, `stuck`, `release_failed`, `stopped`, `apply_failed`, `not_promoted`, `timeout`.

`build list` shows in LIVE the environments whose pods run the build; `production (not serving)` is a deploy whose pods failed while the previous version kept serving.

## Knowing a deploy works (the deploy check)

Serving is not the same as working. Once a new version serves, kuso watches it for a window (2 minutes by default) and gives a verdict:

- **healthy**: no new error fingerprints, no restarts, 5xx rate and p95 latency in line with the version before.
- **regressed**: one of: an error never seen in the 7 days before the deploy (3+ times; what the replaced pods log while they stop doesn't count), a 5xx rate at least double the previous version's (and 2%+), p95 latency doubled and 200 ms+ slower, a container restart, a pod that stopped being ready, or a failed `verify` check. The evidence says which.
- **inconclusive**: under about 20 requests in the window (or no request log), or a server running the new version restarted during it: nothing proven either way. The guard does nothing. A check also ends this way when a newer change goes out before it is done. An out-of-memory kill or a crash of the app itself still counts as regressed.

`rollout wait`, `build wait` and `build trigger --follow` wait for it after the change serves and exit non-zero on `regressed` (code `regressed`, with the evidence and the command that goes back); `--no-verify` returns as soon as it serves. MCP `wait` answers `HEALTHY`, `SERVING, NOT VERIFIED` or `REGRESSED` (`skipCheck` skips it). `kuso service verdicts <p> <s> [--env e]` lists past verdicts; deployment rows in the UI show them; notifications are `deploy.verified` and `deploy.regressed`.

Settings (`kuso service set`, the Deploy check section in settings, kuso.yml `verify:`, MCP `manage_service action=check`):

```bash
kuso service set shop web --verify-window 5m                      # 30s to 30m
kuso service set shop web --guard on                               # go back automatically on a regression
kuso service set shop web --verify-check '/checkout=200#Add to cart' --verify-check /health
kuso service set shop web --verify-checks-clear
```

- **Checks** (`PATH[=STATUS][#TEXT]`, GET only, 200 when no status) run against the new pods as soon as they serve. A failed check is release-failed semantics: kuso goes back to the version before at once (guard or not), marks the build `release-failed` with "deploy check failed: ...", and the previous version serves. Keep checks side-effect free.
- **Guard** goes back to the version that served before (image and config, the same machinery as `rollout revert`) on any regression. It never goes back after a release hook ran on the new image (the migration may have changed the database): it says so and gives `kuso build rollback ... --previous`. It never reverts its own revert, and never touches a preview. Every guard revert is audited (`environment.guard_revert`).

When something regressed or failed, `kuso build why <p> <s> [--env e]` (MCP `diagnose`) ends with a **fix brief**: the last good build and the first bad one, the commits and files between them (GitHub repos behind the App), configuration changes by variable name (values never), the image change, addon images kuso updated since, the nodes, and one next action: `rollback`, `undo`, `fix-code <file>`, `set-env <KEY>`, `set-branch` (the branch the build cloned is gone) `retry-release` (the image built but its release hook failed) or `rebuild` (a server or build daemon restart cut the build off, or the git host or registry was out of reach; the code is fine), with the command. API: `GET /api/projects/{p}/services/{s}/fix-brief?env=&build=`.

For pull requests, each preview deploy keeps one **deploy report** comment on the PR up to date (preview URL, migration, vulnerability gate, verdict, new errors, p95 against the version before) and posts a `kuso/<service> deploy check` commit status (red on regressed), so `gh pr checks` sees it. A GitHub App with neither `pull_requests: write` nor `issues: write` (or a GitLab token without API scope) skips the comment; an App made from kuso's manifest has `pull_requests: write`.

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
  external addons are withheld; give a preview the values it needs with
  `kuso env set <p> <svc> KEY=value --env preview-pr-<N>`.
- Only production services get previews. An environment made with
  `kuso environment create <p> qa` never does.
- **Which services**: a service with watch paths gets a preview only when the
  PR changes a file they match (checked against the whole PR, every push).
  When the host can't list the files in full, every service gets one. A
  service without a preview keeps its staging host in the others' env vars.
- **Gates** (opt-in): `kuso project update <p> --previews-skip-drafts on` (a
  draft gets its preview when marked ready) and `--previews-require-label
  preview` (adding the label deploys one). kuso.yml: `previews: {skipDrafts,
  requireLabel}`. A preview that already exists keeps running either way.
- **Bitbucket**: the deploy hook takes its push webhook and builds the branches
  an environment deploys. No previews or branch envs.
- **GitLab, Gitea, Forgejo**: no App; use the service's deploy hook
  (`kuso service deploy-hook <p> <svc> --enable`). Add it as the repo webhook
  with push and merge/pull request events (on Gitea and Forgejo also delete
  events, which is how they report a removed branch), and set the webhook's secret
  token (GitLab) or secret (Gitea, Forgejo) to the hook's webhook secret
  (`--secret` prints it; the hook URL's last segment still works for PR
  events on webhooks set up before webhook secrets, not for branch envs).
  kuso re-reads each request from the host API with the service's stored
  token before building, so the token needs API read access. Fork requests
  get a preview only when the author can push to the repo (GitLab Developer,
  Gitea collaborator) or the project allows fork previews. Statuses and the
  reviewer comment go back to the merge request. Gitea and Forgejo get
  previews and request statuses but no build statuses or wait-for-CI.
- **Preview host base**: `kuso project update <p> --previews-domain <base>` makes
  preview hosts `<svc>-pr-N.<base>` (e.g. `frontend-pr-35.shop.example.com`) instead of
  the cluster base. Needs wildcard DNS for `*.<base>`.
- Previews respect each service's subscriptions — a no-addons frontend preview
  correctly carries no addon conns; only db-subscribers get the `<addon>-pr-N`
  clone (never production, never non-subscribers). Shared-secret keys follow
  `sharedEnvKeys` the same way production does.
- List them: `kuso project previews list <p>` (MCP `list_previews`) shows each
  preview and branch env, its addresses, last push and when it goes away.

## Branch environments (no pull request)

For coding agents and quick experiments: every push to a branch that matches
the project's pattern gets its own preview environment.

- Turn on: `kuso project update <p> --branch-envs 'agent/*'` (`*` also matches
  `/`). Optional `--branch-envs-ttl 48h` (default 72h after the last push) and
  `--branch-envs-max` (default 10 at once; a new branch past that is refused
  with a notification). `--branch-envs ''` turns it off; running ones stay
  until they expire. kuso.yml: `previews: {branchEnvs: {pattern, ttl, max}}`.
  MCP: `update_project` with `branch_envs`.
- It works like a PR preview: staging's config, its own database copies seeded
  from staging (never production), the previews password, watch paths. It
  needs a staging env too. Turning PR previews on is not required.
- Name `preview-br-<slug>`. A branch that is already a valid slug keeps its
  name (`fix-login` → `fix-login`). Any other branch is lowercased, other
  characters become `-`, and a short hash of the branch is added
  (`agent/Fix-Login` → `agent-fix-login-1a2b3c`), so `agent/fix-login` and
  `agent-fix-login` never share an env. Long names are cut before the hash.
  Branch envs made before the hash was added keep their old name. Run
  `kuso get envs <p>` for the exact name, and pass it as `--env` to logs, env
  and run. Host: `<svc>-<slug>.<previews domain or base domain>`.
- A push never takes over another branch's env, and deleting a branch removes
  only that branch's envs.
- A service whose production or named env already deploys that branch gets
  no branch env. So does a service with `previews.disabled`.
- The commit gets a `kuso/branch-env` status linking to the address. There is
  no PR comment.
- Removed with its data when the branch is deleted or the time to live runs
  out. A push restarts the clock.
- GitHub App: works from push events. GitLab, Gitea, Forgejo or a plain GitHub
  repo webhook: the service deploy hook creates and deletes them only from a
  delivery signed with the hook's webhook secret (`kuso service deploy-hook
  <p> <svc> --secret`; set it as the webhook's secret). The hook URL, or a
  signature made with the URL's token, never does. The pushed commit builds
  only if the clone finds it on the branch.
- Known gap: a worker that runs another service's image (`fromService`) gets
  no image in a branch env.

## Reviewer links

On an instance with `KUSO_REVIEW_BASE_URL`, kuso comments a reviewer link on
each new preview's PR. Whoever has it can open the preview and approve it, ask
for changes or deny it, without a kuso account. The decision is posted on the
PR (GitHub App repos; one comment, updated if they decide again) and sent as a
`preview.reviewed` notification. It gates nothing: merging is up to you. A
closed PR's link stops working, and works again when the PR is reopened.

## Idle previews are removed

On for every project: a PR preview or branch env with no push for 7 days is
deleted with its database copies. A `preview.reclaim_soon` notification goes
out a day before (it shows under Needs attention). A push in the meantime keeps
it. When it goes, a `preview.reclaimed` notification lists what went. The next
push to the PR or branch creates it again, starting from fresh staging copies.
Change it with `kuso project update <p> --previews-reclaim-days N` (0 keeps
them), kuso.yml `previews.reclaimAfterDays`, or the project settings page.
