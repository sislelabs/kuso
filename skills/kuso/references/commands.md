# Command reference

`kuso <command> --help` is the authority on flags; this is the everyday subset by task.

## Everyday commands

```bash
# Where am I? What's running?
kuso get projects [-o json]                     # all projects
kuso status <project>                           # rollup: services, URLs, replicas, latest build, open errors
#   Each env shows state=<raw> (<label>) with the dashboard's labels: Live |
#   Deploying | Building | Degraded | Rollout failing | Stuck | Failing |
#   Sleeping | Maintenance | Stopped | Not deployed, plus the plain-language reason.
#   Rollout failing = the NEW version fails (health check, crash, image pull)
#   while the PREVIOUS version keeps serving: the app is up, the change is bad
#   (undo it: `kuso revision undo`). Stuck = pods can't start (unschedulable,
#   image pull, bad config, rollout stalled >10m); the raw kube message follows.
#   A failed latest build with the last-green image serving reads Live, not an alarm.
#   Same STATUS/REASON columns on `kuso get services` and `kuso get envs`.
kuso get services <project> [-o json]           # service specs + production STATUS
kuso get addons <project> [-o json]             # addons + connection-secret names
kuso service pods <project> <service> [--env <e>]   # pods backing an env
kuso service errors <project> <service> [--since 6h|--since-deploy] [--env <e>] [--resolved]
                                                # error groups (FINGERPRINT, open/recurred/resolved)
kuso service errors show|resolve|reopen <project> <service> <fingerprint>
                                                # occurrences / hide until it recurs / un-hide
kuso service errors summary [--since 6h] [--env <e>]   # error counts of every service in every project
kuso service crash <project> <service> [--env <e>]   # why the container last died: exit, log tail, diagnosis
kuso service events <project> <service> [--env <e>]  # recent pod/deployment kube events
kuso service metrics <project> <service> [--range 24h]  # CPU/mem, traffic, pod usage history
kuso service drift <project> <service>          # spec vs live-pod drift report
kuso health [fix <resource>]                    # cluster-wide reconcile health + one-shot remediation
kuso usage                                      # node/project resource + cost rollup

# Logs
kuso logs <project> <service>                   # newest 200 lines (--lines N: each pod's last N merged by time, newest N kept)
kuso logs <project> <service> -f                # tail (^C to stop)
kuso logs <project> <service> --env <env>       # non-prod env (staging, web-pr-N, ...)
kuso logs <project> <service> --build <id>      # a build pod's logs
kuso logs search <project> [service] --q "<query>" [--since 1h] [--limit 100]
                                                # full-text search the persisted archive
                                                # query is the --q FLAG, NOT positional
                                                # repeat -q for lines with ANY of them: -q OOMKilled -q ECONNRESET
                                                # build output is not in it: read that with kuso logs --build <id>

# Builds  (NB: a normal `git push`/merge to a tracked branch already deploys —
#          these are for OUT-OF-BAND rebuilds, not the normal ship flow.)
kuso build list <project> <service>             # newest first; status = pending|running|succeeded|failed|release-failed|cancelled
kuso build why <project> <service> [id]         # classified failure cause + fix brief (what changed since the last good build, next action)
kuso build trigger <project> <service>          # manual rebuild of the default branch
kuso build wait <project> <service> [id]        # block until it is built AND its pods serve; non-zero when either fails
kuso build wait <p> <s> --commit $(git rev-parse HEAD)   # after git push: the build of that commit
#   (--no-rollout stops at the end of the build; LIVE in build list is what pods run)
kuso rollout wait <project> [service] [--env e] # block until the last change serves and passes the deploy check (--no-verify: serving is enough)
kuso service verdicts <project> <service>       # deploy check verdicts: healthy / regressed / inconclusive, and what the guard did
#   --dry-run prints what would build and creates NOTHING; --compile-only runs a
#   real build on the shared builder but skips push + promotion.
kuso redeploy <project> <service>               # alias; --branch <name>, or --ref <full 40-char sha> for one commit
kuso build rollback <project> <service> <id>    # re-point production at an older successful build (asks; --yes; --env <e>; --previous instead of <id>; another branch's, PR's or env's build, and archived ones from before kuso recorded that, need --force and project admin)
kuso build retry-release <project> <service> <id>  # re-run a RELEASE FAILED build's hook; promotes on success
kuso release rehearse <project> <service>         # run a new image's release hook on a throwaway copy of the database (--build <id> | --image <tag>, --from <env>, --no-wait); see references/deploys.md
kuso release list|get <project> <service> [id]   # rehearsals and their evidence: duration, exit code, locks, output
kuso build cancel <project> <service> <id>      # kill an in-flight build
#   (branch deletes / force-pushes auto-cancel their in-flight builds)

# Env vars & secrets: references/env-vars.md
kuso env list <project> <service>               # vars, managed secrets (masked; -r reveals, admin), addon/shared refs
#   Several keys in one env set/unset roll the pods ONCE (batched), not once per key.
kuso service apply-changes <project> <service> --set K=V... --unset K... [--patch-file p.json] [-m note]
                                                # vars + a spec patch in ONE rollout
kuso env example <project> <service>            # variables the repo's .env.example declares (SET column)
kuso env share <project> <service> KEY [KEY...]        # subscribe svc to shared-secret keys
kuso env unshare <project> <service> KEY [KEY...]      # unsubscribe
kuso secret list|set|unset <project> <service> ...     # same managed Secret; KEY [VALUE|-] positional, --env scopes
kuso shared-secret set <project> KEY=value      # ONE pair per call; subscribed services inherit
kuso shared-secret list|unset <project> [KEY]

# Addon subscriptions (least privilege)
kuso project addon list <project> <service>
kuso project addon subscribe|unsubscribe <project> <service> <addon> [addon...]

# Service spec edits (patch-shaped: only passed flags change)
kuso project service set <project> <service> [--port N] [--runtime rt] \
    [--domains h1,h2] [--replicas N] [--max-replicas N] [--branch b] [--path dir] \
    [--scale-up-stabilization SEC] [--scale-up-pods N] [--scale-up-percent PCT] \
    [--scale-down-stabilization SEC] \
    [--max-concurrent N] [--rate-limit RPS] [--rate-burst N] \
    [--internal on|off] [--private-egress on|off] [--auto-deploy on|off] [--tcp-liveness on|off] \
    [--cap-add CAP]... [--allow-privilege-escalation on|off] \
    [--target-cpu PCT] [--command ARG]... [--dockerfile <rel>] \
    [--release-cmd '...'] [--release-timeout SEC] [--release-clear] [--release-rehearse on|off] \
    [--snapshot-before-deploy on|off] [--previews on|off] \
    [--build-arg K=V]... [--build-args-clear] [--public-env NAME]... [--public-env-clear] \
    [--static-build-cmd '...'] [--static-output-dir dir] \
    [--image-repo X] [--image-tag Y] \
    [--healthcheck-path /healthz] [--healthcheck-port N] [--healthcheck-period SEC] \
    [--healthcheck-timeout SEC] [--healthcheck-failure-threshold N] [--healthcheck-initial-delay SEC] \
    [--healthcheck-liveness-path /livez] [--healthcheck-liveness-failure-threshold N] [--stop-grace SEC] \
    [--private-submodule owner/name]... [--private-submodules-clear]
#   --build-arg / --public-env / --command REPLACE the whole list.
#   --healthcheck-path '' goes back to the TCP port check. Test a path FIRST:
kuso service test-healthcheck <project> <service> --path /healthz [--env e]  # probes a running pod
kuso service image-check <project> <service> ghcr.io/acme/app:v2   # found | not_found | unknown
kuso service branches <project> <service>       # the repo's remote branches (* = default)

# Undo a bad config change (the dashboard's Revert to previous / Revert to default)
kuso revision list <project> service <service>  # CHANGED column: fields / env keys / (revert of X)
kuso rollout revert <project> <service> [--env e] [--dry-run]   # failing rollout: back to exactly what still serves (image, port, files, variables, ...)
kuso revision undo <project> <service> [--dry-run]   # puts back the values the newest change replaced, the first change too
#   Undo only reaches the newest change: right after an undo it re-applies what that undo took back.
#   To go further back, pick the revision in `revision list` and `kuso revision revert <project> <id>`.
kuso revision revert <project> <id> [--env <e>] # --env: image-only revision onto ONE env
#   --previews off opts this service out of PR previews; on follows the project.
#   Sleep (incl. wakeOn --exclude-path): `kuso project service sleep`.
kuso project service volume list|add|rm <project> <service> [name]   # persistent disks
kuso project service volume add <p> <s> data --mount /data --size 5 [--storage-class sc] [--access-mode rwx]
       # rm unmounts but KEEPS the PVC; an RWO volume makes every deploy stop-then-start
kuso service file list|show|set|rm <project> <service> [path]   # single config/secret files, mounted read-only
kuso service file set <p> <s> /etc/nginx/nginx.conf --from-file ./nginx.conf   # project admin; redeploys
kuso service file set <p> <s> /etc/gcp/sa.json --secret GCP_SA   # a secret set with `kuso secret set`; per-env values follow
kuso project service placement show|set|clear <project> <service> [--label k=v]... [--node n]...
kuso project service deploy-hook <project> <service>   # show URL; --enable / --rotate / --disable; --secret prints the webhook secret

# Prebuilt images, staging first (runtime=image; a deploy-level or env-limited token is enough)
kuso deploy image <project> <service> --env staging --tag v2 --wait   # only staging; digest pinned; hook runs first (no --env = production)
kuso promote <project> <service> --from staging --wait --yes          # exactly that image to production, no rebuild
kuso deploy image <project> <service> --env staging --follow-service  # back on the service's image
#   CI without the CLI: curl -X POST '<deploy-hook url>?tag=v2&env=staging'
#   An env deployed on its own keeps its image when the service's tag changes.
#   Without the project admin role: into production, or an env that mounts production's
#   secrets (`environment add` envs do), only a tag production has run; try new tags in an
#   env group (`kuso environment create`), whose secrets start empty.
#   promote also works for built services: never a pull request's build, not when build-time
#   values differ between the envs, and across branches only for a project admin.

# Crons: references/crons.md
kuso cron list <project> [service]
kuso cron delete <project> <service> <name>     # kind=service
kuso cron delete-project <project> <name>       # kind=http|command

# One-shot runs (migrations, seeds, console)
kuso run <project> <service> -- sh -c 'rake db:seed'      # NOTE: -- separator, not --cmd
kuso run <project> <service> --follow -- <cmd>            # -f streams logs + blocks; non-zero exit when the run fails
kuso run <project> <service> --set-env DEBUG=1 --timeout-seconds 600 -- <cmd>  # production
kuso run <project> <service> --env staging -- <cmd>       # in another environment: its image, variables and databases
#   the service's volumes are not mounted in a run; use 'kuso exec' to work on them
kuso run <project> <service> --memory 2Gi --cpu 1 -- <cmd>  # raise the run container's limits
kuso run cancel <project> <run>                           # kill a running one-shot
kuso logs <project> <service> --env run:<run>             # output of an earlier run

# Sandboxes: a disposable pod to exec into, as one environment (references/sandboxes.md)
kuso sandbox create <project> --service <svc> --env staging --repo --wait
kuso sandbox exec <project> <sandbox> -- <cmd>            # its exit code; output when it ends
kuso sandbox cp|logs|extend|list|delete …

# Shells + domains
kuso shell <project> <service>                  # sh -l in a pod via the server (admin role; no kubeconfig needed)
kuso exec <project> <service> [--env E] [-i] -- <cmd>   # one command in the running pod; separate stdout/stderr, its exit code
kuso cp <project> <service> :/in/pod ./here      # copy out; './here :/in/pod' copies in (needs tar in the image; 1 GiB; no links)
kuso domains add <project> <service> <host>     # add a custom domain (--no-tls for a name that can't get a certificate)
kuso domains remove <project> <service> <host>  # alias: rm
kuso domains list <project> <service>
kuso domains status <project> <service> [--env e] [--fresh]   # per-host DNS + cert state and what to do
kuso domains status                             # the same for every project's production domains

# Imperative resource creation
kuso project create <name> --repo <url> [--domain <d>] [--branch <b>] [--previews]
kuso project update <name> [--domain <d>] [--previews=on|off] [--previews-ttl <days>] \
       [--previews-domain <base>] [--previews-skip-drafts on|off] [--previews-require-label <l>] \
       [--github-installation <id>] [--always-on on|off] \
       [--max-concurrent N] [--rate-limit RPS] [--rate-burst N] \
       [--repo <url>] [--branch <b>] [--repo-path <dir>] [--repo-clear] \
       [--incident-monitoring on|off] \
       [--config-as-code on|off] [--config-as-code-prune on|off]   # kuso.yml on push
kuso project addon add <project> <name> --kind <kind> [--version <v>] \
       [--size tiny|small|medium|large] [--ha] [--tls disable|require] \
       [--storage-size 20Gi] [--database <name>] [--pooler [--pool-size N]] \
       [--node <node>]... [--label k=v]...   # pin it now: its disk stays on the first node
       # --size default: tiny for postgres/redis/valkey/nats/mailpit/meilisearch, small for the rest
kuso project addon pooler enable|set|disable <project> <addon> [--pool-size N] \
       [--external-backend on|off --host h --port p]
kuso project addon update <project> <addon> [--tls ...] [--version ...] [--size ...]
       # NB: version/ha/database changes are rejected (409) on live addons; storageSize can grow where the storage allows it,
       # and size too unless it keeps the same storage request — migrate via
       # addon-backup instead. --tls flips live (restart consumers after).
kuso project addon placement show|set|clear <project> <addon>   # pin to labeled nodes
kuso project service add <project> <name> --runtime <rt> [--port N] [--path <subdir>] \
       [--dockerfile <rel>] [--replicas N] [--max-replicas N] \
       [--from-service <svc> --command ./worker] \
       [--release-cmd '...' [--release-timeout SEC]] [--snapshot-before-deploy on|off] \
       [--build-arg K=V]... [--public-env NAME]... \
       [--static-build-cmd '...' --static-output-dir dir]
       # runtime: dockerfile | nixpacks | static | worker | image
       # for --runtime image: --image-repo X --image-tag Y (X:Y in --image-repo works too)
       # a process that serves no port: --runtime worker with --from-service or --image-repo
       #   (no port checks, no address; --tcp-liveness off is not enough)
kuso environment add <project> <service> <name> --branch <b> [--seed-from <env> [--wait]] \
       [--addons <kinds>] [--share-addons] [--host <fqdn>]   # no --branch for an image service
kuso project delete <name> [--purge-data] [-y]  # cascades services/envs/addons/secrets;
       # PVCs KEPT unless --purge-data (required for a clean delete+recreate — else the
       # recreated postgres inherits the old data dir + password and crashloops on SASL)
kuso project export <name> [--out kuso.yaml]    # dump live state as kuso.yaml (-o is NOT the output file)
kuso github installations                       # find a GitHub App installation id

# Maintenance
kuso doctor                                     # pre-flight checks (incl. webhook health)
kuso version
kuso upgrade --check                            # see if a newer kuso-server is available
kuso upgrade --version vX.Y.Z                   # upgrades the SERVER, not the CLI; asks first (--yes)
kuso upgrade                                    # also finishes an update that failed or was interrupted after the server roll
kuso upgrade status --wait                      # block on a running update (started anywhere); non-zero on failure
kuso upgrade resolve <kind/name> --keep-mine | --take-release | --retry   # a platform piece changed on both sides, or that failed to update
kuso revision list <project> <kind> <name>      # kind ∈ {service, environment, addon, cron}
kuso revision revert <project> <id>             # replay an old snapshot
kuso token create --name ci --access deploy --project shop   # scoped API token (printed ONCE); --access read|deploy|full; --data lets a read token run db sql and see plain values
kuso setup agent --project shop                 # skill + MCP config + a narrow expiring token for a coding agent (setup.md)
kuso session list                               # agent sessions; then: kuso session show <id>
kuso session undo <id> --dry-run                # take a session's changes back, newest first (--yes to run)
kuso launch [path|repo-url] [--project p] [--yes]       # plan from the code, apply on one yes, wait until it serves (create.md)
kuso secret generate <p> <s> KEY [--format hex|base64|alnum|uuid] [--length 32] [--if-missing]   # value made and kept on the server

# Wait instead of polling
#   build trigger --follow | build wait | rollout wait | cron run --wait | addon-backup run|restore --wait |
#   addon-backup pitr restore --wait | run --follow | upgrade status --wait
#   --wait on env|secret set/unset, env share/unshare, service set/restart/apply-changes,
#   addon subscribe/unsubscribe, build rollback, revision undo and apply waits for the pods too

# Project admin: read-only SQL browser (postgres + clickhouse)
kuso db sql|tables|columns|rows <p> <addon> ...  # --env staging: that environment's copy of the addon
# Project admin: any addon. Editor: a non-production environment's own addons. Limited to an env: that env's own
kuso db connect <project> <addon> [--exec]      # tunnel + client from laptop
kuso db port-forward <project> <addon>          # open local TCP port
# GOTCHA — both `db` tunnels front the kube pods/portforward subresource. If the
# tunnel LISTENS locally but every connection dies with "connection terminated
# unexpectedly", the server tells you the RBAC fix; when the
# tunnel is unavailable, run DB work IN-CLUSTER via `kuso run` instead.
kuso backup settings get|set / backup health    # addon-backup S3 bucket config
kuso backup state download|restore               # CRs + Secrets, sealed (the DB dump has neither); see https://github.com/sislelabs/kuso/blob/main/docs/BACKUP_RESTORE.md
kuso instance-secret list                       # instance-wide shared secrets
kuso role list|create|edit|delete               # RBAC roles
kuso node add-token / pending / list / label    # cluster node bootstrap + labels
kuso instance-config podsize list               # pod-size presets
```

## Every command

Generated from the CLI (`kuso commands` prints the same list). Run `kuso <command> --help` for its flags.

<!-- BEGIN generated by `kuso commands --markdown`; do not edit by hand -->

### addon-backup

- `kuso addon-backup`: List addon S3 backups + restore
- `kuso addon-backup adopt <project> <addon>`: Give an addon the backups an earlier addon of the same name left (instance admin)
- `kuso addon-backup download <project> <addon>`: Download an on-demand dump of the addon to a local file
- `kuso addon-backup drill <project> <addon>`: Prove a backup restores: replay it into a scratch database and count it
- `kuso addon-backup exempt <project> <addon>`: Mark an addon as not needing backups, so backup health stops listing it
- `kuso addon-backup list <project> <addon>`: List S3 backup objects for an addon
- `kuso addon-backup pitr`: Point-in-time recovery for a Postgres addon
- `kuso addon-backup pitr disable <project> <addon>`: Stop archiving WAL (already archived times stay restorable)
- `kuso addon-backup pitr enable <project> <addon>`: Start archiving WAL (does not restart the database)
- `kuso addon-backup pitr purge <project> <addon>`: Delete the archive left behind after 'pitr disable'
- `kuso addon-backup pitr restore <project> <addon> --to <time> --into <new-addon>`: Create a new addon with the data as it was at a time
- `kuso addon-backup pitr status <project> <addon>`: Show archiving state and the restorable times
- `kuso addon-backup restore <project> <addon> <key>`: Restore an S3 backup. Default = in-place (DESTRUCTIVE)
- `kuso addon-backup run <project> <addon>`: Run the addon's scheduled backup now
- `kuso addon-backup schedule <project> <addon>`: Set a recurring backup schedule for an addon
- `kuso addon-backup status <project> <addon> [job]`: Show an addon's recent backup, restore and drill jobs, or one of them
- `kuso addon-backup unschedule <project> <addon>`: Disable scheduled backups for an addon (keeps existing S3 objects)

### alert

- `kuso alert`: Manage alert rules (log matches, node pressure, HTTP errors/latency, certs, DNS)
- `kuso alert add-log-match`: Add a log-match alert rule
- `kuso alert add-node-pressure <kind>`: Add a node pressure alert (kind = cpu \| mem \| disk)
- `kuso alert create`: Create an alert rule of any kind
- `kuso alert delete <id>`: Delete an alert rule
- `kuso alert disable <id>`: Disable an alert rule
- `kuso alert edit <id>`: Change an alert rule's name, scope, threshold, window or severity
- `kuso alert enable <id>`: Enable an alert rule
- `kuso alert list`: List alert rules
- `kuso alert test <id>`: Send a test notification for an alert rule

### api

- `kuso api <METHOD> <path>`: Call any kuso API endpoint directly (gh-api style).

### apply

- `kuso apply [file]`: Apply kuso.yml to the connected kuso instance.

### audit

- `kuso audit [project] [service]`: Show the audit log (instance-wide, per-project, or per-service).
- `kuso audit verify`: Check the audit log's hash chains for edited or deleted rows (admin only).

### backup

- `kuso backup`: Download a gzipped pg_dump of the kuso server DB
- `kuso backup db-stats`: Show control-plane Postgres pool + migration stats (admin)
- `kuso backup health`: Show whether the control-plane DB is actually being backed up off-cluster (admin)
- `kuso backup keys`: Export/import the backup encryption keys (admin)
- `kuso backup keys decrypt <sealed-file>`: Open a sealed export into a plaintext bundle (0600)
- `kuso backup keys export`: Write every backup encryption key to a file (0600)
- `kuso backup keys import <file>`: Recreate missing backup key Secrets from an export (disaster recovery)
- `kuso backup keys keygen`: Create a recipient key pair for sealed exports
- `kuso backup orphans`: List backups no live addon owns: deleted addons, or a re-created addon's predecessor (admin)
- `kuso backup purge <project> <addon>`: Permanently delete the orphaned backups under <project>/<addon>/ (admin, audited)
- `kuso backup restore-tests`: Show, or turn on or off, the nightly restore tests (admin)
- `kuso backup restore-tests off`: Start no more tests; one that runs is finished
- `kuso backup restore-tests on`: Test one backup a night
- `kuso backup settings`: Read/write the off-cluster S3 backup settings (admin)
- `kuso backup settings get`: Show the S3 backup settings (secret access key is never returned)
- `kuso backup settings project-key`: Give a project its own backup key, limited to its prefix (admin)
- `kuso backup settings project-key list`: List projects with their own backup key
- `kuso backup settings project-key policy <project>`: Print an S3 policy limiting a key to the project's backup prefix
- `kuso backup settings project-key set <project>`: Register a project's own backup key (verified against the bucket first)
- `kuso backup settings project-key unset <project>`: Put a project back on the shared backup key
- `kuso backup settings set`: Update S3 backup settings (read-modify-write; only changed flags are overwritten)
- `kuso backup state`: Download or restore the cluster state: CRs and Secrets (admin)
- `kuso backup state download`: Download the sealed cluster state archive
- `kuso backup state restore <file>`: Re-create the CRs and Secrets of an archive that are missing here

### build

- `kuso build`: Trigger and inspect builds
- `kuso build cancel <project> <service> [build]`: Stop an in-flight build (default: the newest one running)
- `kuso build latest <project>`: Show the latest build per service in a project
- `kuso build list <project> <service>`: List recent builds for a service (newest first)
- `kuso build retry-release <project> <service> <build>`: Re-run a release-failed build's release hook and promote it on success
- `kuso build rollback <project> <service> [build]`: Re-point an environment at a previous successful build's image
- `kuso build trigger <project> <service>`: Trigger a build for a service (defaults to the project's default branch)
- `kuso build wait <project> <service> [build-id]`: Block until a build is deployed and serving (default: the service's in-flight build)
- `kuso build why <project> <service> [buildId]`: Explain why a build failed (classified failure + remediation)

### capacity

- `kuso capacity`: When database disks and servers fill up at the current growth

### commands

- `kuso commands`: List every command with what it does

### cost

- `kuso cost [project]`: Monthly cost estimate per project, or per service and addon of one
- `kuso cost rates`: Show or set the prices cost estimates use

### cp

- `kuso cp <project> <service> <source> <destination>`: Copy a file or directory to or from a service's running pod

### cron

- `kuso cron`: Schedule recurring jobs against a service
- `kuso cron add <project> <service>`: Schedule a new cron
- `kuso cron add-command <project>`: Schedule a recurring command run (user-supplied image + argv)
- `kuso cron add-http <project>`: Schedule a recurring HTTP probe (curl <url>; fail on non-2xx)
- `kuso cron delete <project> <service> <name>`: Delete a cron
- `kuso cron delete-project <project> <name>`: Delete a project-scoped cron
- `kuso cron edit <project> <name>`: Edit a project-scoped cron (kind=http or kind=command)
- `kuso cron edit-service <project> <service> <name>`: Edit a service-attached cron (schedule, command, suspend, deadlines, ...)
- `kuso cron get <project> <service> <name>`: Show one service-attached cron
- `kuso cron list <project> [service]`: List crons in a project (optionally filtered by service)
- `kuso cron logs <project> [service] <name>`: Show the output of a cron run (the newest, or --run)
- `kuso cron run <project> [service] <name>`: Run a cron now, outside its schedule
- `kuso cron runs <project> [service] <name>`: List a cron's recent runs, newest first
- `kuso cron sync <project> <service> <name>`: Re-resolve image + envFromSecrets from the production env

### db

- `kuso db`: Connect to an addon database from your local environment
- `kuso db columns <project> <addon> <table> [--schema <schema>]`: Show a table's columns, types, and primary key
- `kuso db connect <project> <addon>`: Open a tunnel and print (or exec) a localhost connection string
- `kuso db databases <project> <addon>`: List the logical databases on a postgres addon's server
- `kuso db port-forward <project> <addon>`: Open a local TCP listener tunnelled to an addon pod
- `kuso db row`: Insert, update or delete single rows (DB browser editor)
- `kuso db row delete <project> <addon>`: Delete one row, addressed by its full primary key
- `kuso db row insert <project> <addon>`: Insert one row into a table
- `kuso db row update <project> <addon>`: Update one row, addressed by its full primary key
- `kuso db rows <project> <addon> <table> [--schema <schema>] [--limit N]`: Page rows from a single table
- `kuso db sql <project> <addon> <query> [--limit N]`: Run a read-only SELECT against an addon database
- `kuso db tables <project> <addon>`: List the addon database's user tables

### deploy

- `kuso deploy`: Deploy a prebuilt image to one environment
- `kuso deploy image <project> <service>`: Deploy one tag of a runtime=image service to one environment

### deps

- `kuso deps`: Dependency bump PRs opened by Renovate
- `kuso deps list [project]`: List open dependency bump PRs and where their checks stand
- `kuso deps run [project] [service]`: Bump dependencies now: every project, one project, or one service
- `kuso deps settings`: Show or change the instance switch and the daily run hour

### dev

- `kuso dev <project> <service> -- <command> [args...]`: Run a local command with a service's environment and tunnels to its addons

### doctor

- `kuso doctor`: Run pre-flight checks against the configured kuso server.

### domains

- `kuso domains`: Manage custom hostnames on a service
- `kuso domains add <project> <service> <host>`: Bind a custom hostname to a service
- `kuso domains list <project> <service>`: List custom domains on a service (or one env with --env)
- `kuso domains remove <project> <service> <host>`: Unbind a custom hostname from a service
- `kuso domains status [<project> <service>]`: Check each domain's DNS and TLS certificate state

### drain

- `kuso drain`: Forward app logs to an external sink (HTTP JSON, OTLP, Loki)
- `kuso drain add`: Add a log drain
- `kuso drain delete <id>`: Delete a log drain
- `kuso drain get <id>`: Show one log drain (header values and secret are masked)
- `kuso drain list`: List log drains
- `kuso drain test <id>`: Send one sample log line to a drain and show the upstream response
- `kuso drain update <id>`: Change a log drain's URL, name, scope, headers, secret or enabled state

### env

- `kuso env`: Manage plain environment variables on a service
- `kuso env detected <project> <service>`: List env-var names kuso detected as referenced by a service
- `kuso env example <project> <service>`: List the variables in the service repo's .env.example
- `kuso env list <project> [service]`: List a service's env vars, managed secrets, and addon/shared refs
- `kuso env pull <project> <service>`: Write one environment's values to a local env file
- `kuso env set <project> <service> KEY=VALUE [KEY=VALUE ...]`: Set or replace plain env vars on a service
- `kuso env share <project> <service> KEY [KEY ...]`: Subscribe a service to keys from project/instance shared secrets
- `kuso env unset <project> <service> KEY [KEY ...]`: Remove plain env var(s) from a service
- `kuso env unshare <project> <service> KEY [KEY ...]`: Remove keys from a service's shared-secret subscription

### environment

- `kuso environment`: Create and manage environments (staging, qa, a client demo)
- `kuso environment access <project> <service>`: Show an environment's password, IP allowlist and maintenance mode
- `kuso environment add <project> <service> <name>`: Create a new environment for a service (e.g. staging)
- `kuso environment allow-ips <project> <service>`: Let only some addresses reach one environment
- `kuso environment create <project> <name>`: Create an environment for every service, with its own databases
- `kuso environment delete <project> <env>`: Delete an environment (production cannot be deleted)
- `kuso environment domain`: Manage an environment's additional hostnames (per-env routing)
- `kuso environment domain add <project> <service> <env> <host>`: Add one hostname to an environment's additionalHosts
- `kuso environment domain rm <project> <service> <env> <host>`: Remove one hostname from an environment's additionalHosts
- `kuso environment domain set <project> <service> <env> [host...]`: Replace an environment's additionalHosts list (no hosts = clear all)
- `kuso environment get <project> <name>`: Show an environment's services and databases
- `kuso environment list <project>`: List environments in a project
- `kuso environment maintenance`: Turn an environment's maintenance page on or off
- `kuso environment maintenance off <project> <service>`: Serve the app again
- `kuso environment maintenance on <project> <service>`: Answer visitors with a 503 maintenance page; pods keep running
- `kuso environment override <project> <service>`: Keep settings of one environment when production changes
- `kuso environment overrides <project> <service>`: Show which settings an environment takes from production and which it keeps
- `kuso environment protect <project> <service>`: Put a password in front of one environment
- `kuso environment reset <project> <service> [setting...]`: Make settings of one environment follow production again
- `kuso environment set-branch <project> <group> <service> <branch>`: Build one service of an environment from another branch
- `kuso environment unprotect <project> <service>`: Remove an environment's password

### exec

- `kuso exec <project> <service> -- <command> [args...]`: Run one command in a service's running pod and exit with its code

### fix

- `kuso fix <fix> <project> <service|addon>`: Run a one-click fix: restart, roll back, undo a config change, grow a disk, …
- `kuso fix list`: List the fixes kuso can run

### get

- `kuso get`: Read kuso resources non-interactively
- `kuso get addons <project>`: List addons in a project
- `kuso get crons <project> [service]`: List crons in a project (optionally filtered by service)
- `kuso get domains`: List every hostname routed by an Ingress in the cluster (admin)
- `kuso get envs <project>`: List environments in a project
- `kuso get events`: Show recent Kubernetes events (admin), newest first
- `kuso get pods <project> <service>`: List the pods backing a service's environment
- `kuso get projects`: List projects the caller has access to
- `kuso get roles`: List roles (alias for `kuso role list`)
- `kuso get services <project> [service]`: List services in a project, or show one
- `kuso get storageclasses`: List the cluster's storage classes (admin)

### github

- `kuso github`: Inspect GitHub App state
- `kuso github check-repo`: Check whether the GitHub App can access a repo
- `kuso github configure`: Set or update the GitHub App credentials on this kuso instance
- `kuso github detect-runtime`: Auto-detect runtime + port from a repo
- `kuso github installations`: List orgs/users with the kuso GitHub App installed
- `kuso github oauth-app`: Register a per-project GitHub OAuth App for 'Sign in with GitHub'
- `kuso github oauth-app prepare <project> [<service>]`: Walk through creating an OAuth App for one service
- `kuso github oauth-app set <project> <service>`: Store an existing OAuth App's creds on a service (non-interactive)
- `kuso github refresh`: Refresh the cached installation list from GitHub
- `kuso github repos <installation-id>`: List repos accessible via an installation
- `kuso github scan-addons`: Suggest addon kinds from a repo's env/compose hints
- `kuso github status`: Show whether the GitHub App is configured, its slug/id and install URL
- `kuso github tree <owner/repo>`: List a repo's files at a branch (pick a monorepo subpath)

### group

- `kuso group`: Manage groups and RBAC (admin)
- `kuso group create`: Create a new group
- `kuso group delete <id>`: Delete a group
- `kuso group list`: List groups
- `kuso group member`: Manage group membership
- `kuso group member add <id> <username|userId>`: Add a user to a group
- `kuso group member list <id>`: List members of a group
- `kuso group member rm <id> <username|userId>`: Remove a user from a group
- `kuso group role <id>`: Set a group's instance role (admin\|editor\|viewer, or empty to clear)
- `kuso group tenancy <id>`: Show a group's tenancy (instance role + project memberships)
- `kuso group tenancy set <id>`: Replace a group's per-project roles (and optionally its instance role)
- `kuso group update <id>`: Rename a group or change its description

### health

- `kuso health`: Run the platform-trust reconcile scan over cluster resources
- `kuso health fix <resource>`: Apply the reconcile remediation for a single flagged resource
- `kuso health orphans`: List leftovers of deleted addons and projects
- `kuso health orphans delete`: Delete one orphaned addon Secret, data volume or project namespace

### import

- `kuso import`: Import resources into kuso from other formats
- `kuso import compose <docker-compose.yml>`: Convert a local docker-compose.yml to kuso (dry-run by default)

### incident

- `kuso incident`: Inspect and resolve incident-agent incidents
- `kuso incident feedback <id>`: Reply to an incident's findings (recorded on the incident)
- `kuso incident list`: List incidents (newest first)
- `kuso incident resolve <id>`: Resolve (close) an incident
- `kuso incident show <id>`: Show an incident's findings, feedback, and PR

### incident-agent

- `kuso incident-agent`: Helpers for the incident-response agent
- `kuso incident-agent set-credentials`: Upload your Claude Code credentials to the incident agent
- `kuso incident-agent set-discord`: Configure the incident agent's Discord bot (token, kuso API token, channel)
- `kuso incident-agent settings`: Show or change the incident agent's configuration (admin)
- `kuso incident-agent settings get`: Show the incident agent's config and wiring status
- `kuso incident-agent settings set`: Change incident-agent config knobs (applies within seconds)

### init

- `kuso init`: Write a starter kuso.yml in the current directory.

### instance-addon

- `kuso instance-addon`: Manage instance-wide shared database servers (admin only)
- `kuso instance-addon list`: List registered instance addons
- `kuso instance-addon register <name> [<dsn>|-]`: Register a shared database server (admin only)
- `kuso instance-addon unregister <name>`: Unregister a shared database server

### instance-config

- `kuso instance-config`: Read/write the instance config (Kuso CR settings)
- `kuso instance-config auth-settings`: Read/write the instance login settings (admin)
- `kuso instance-config auth-settings get`: Show login settings (whether password login is off)
- `kuso instance-config auth-settings set localLoginDisabled=<true|false>`: Turn password login off or on
- `kuso instance-config banner`: Show instance banner
- `kuso instance-config build-settings`: Read/write the instance build settings (admin)
- `kuso instance-config build-settings get`: Show build settings (concurrency + build resources + registry override)
- `kuso instance-config build-settings set <key>=<value> [<key>=<value> ...]`: Set build-settings keys (only the keys you name are sent)
- `kuso instance-config clusterissuer`: Show cert-manager cluster issuer
- `kuso instance-config get`: Show the instance config settings
- `kuso instance-config network-settings`: Read/write the instance network settings (admin)
- `kuso instance-config network-settings get`: Show whether app pods and builds are kept off the nodes' public IPs
- `kuso instance-config network-settings set blockNodeIPs=true|false`: Keep app pods and builds off the nodes' public IPs
- `kuso instance-config podsize`: Manage pod-size presets (admin)
- `kuso instance-config podsize create`: Create a pod-size preset
- `kuso instance-config podsize default [<name>|none]`: Show or set the pod size new services get
- `kuso instance-config podsize delete <id>`: Delete a pod-size preset (instance-wide)
- `kuso instance-config podsize edit <id>`: Update a pod-size preset (replaces all fields)
- `kuso instance-config podsize list`: List pod-size presets
- `kuso instance-config production-access`: Read/write whether project editors may change production (admin)
- `kuso instance-config production-access get`: Show whether editors may change production, and who they are
- `kuso instance-config production-access set editorsMayEditProduction=true|false`: Let project editors change production, or only deploy it
- `kuso instance-config registry`: Show image-registry config
- `kuso instance-config session-settings`: Read/write the instance session settings (admin)
- `kuso instance-config session-settings get`: Show session settings (how long an unused login lasts + never-expire toggle)
- `kuso instance-config session-settings set <key>=<value> [<key>=<value> ...]`: Set session-settings keys (read-modify-write)
- `kuso instance-config set <key>=<value> [<key>=<value> ...]`: Set top-level instance config keys (read-modify-write)
- `kuso instance-config templates`: Show service templates

### instance-pg

- `kuso instance-pg`: Manage the cluster-shared Postgres (admin only)
- `kuso instance-pg disable`: Disable the cluster Postgres (refuses while consumers exist)
- `kuso instance-pg external [<DSN>|-]`: Register an external Postgres by DSN
- `kuso instance-pg provision`: Provision an on-cluster Postgres via the kusoaddon chart
- `kuso instance-pg status`: Show cluster Postgres status (mode, phase, consumers)

### instance-secret

- `kuso instance-secret`: Manage instance-wide shared secrets (admin only)
- `kuso instance-secret list`: List instance secret keys (values are write-only)
- `kuso instance-secret set <KEY=VALUE|KEY=-|KEY>`: Upsert an instance secret
- `kuso instance-secret unset <KEY>`: Remove an instance secret

### invite

- `kuso invite`: Manage invite links (admin)
- `kuso invite accept <token>`: Accept an invite by creating a local username/password account
- `kuso invite create`: Mint a fresh invite link
- `kuso invite list`: List invites (newest-first)
- `kuso invite lookup <token>`: Resolve an invite token to its details (public read)
- `kuso invite revoke <id>`: Revoke an invite

### launch

- `kuso launch [path | repo-url]`: Run a repo on kuso: look at the code, propose one plan, apply it, wait until it serves

### login

- `kuso login [instance-url]`: Login to a kuso instance

### logout

- `kuso logout [instance]`: Remove the stored token for a kuso instance

### logs

- `kuso logs <project> <service>`: Print recent log lines from a service's pods
- `kuso logs search <project> [service]`: Search the persisted log archive (case-insensitive substring)

### marketplace

- `kuso marketplace`: Browse and deploy curated one-click apps
- `kuso marketplace deploy <app>`: Deploy a marketplace app
- `kuso marketplace info <app>`: Show an app's details and required prompts
- `kuso marketplace list`: List available marketplace apps

### mcp

- `kuso mcp`: Run the kuso MCP server (installs it on first use)
- `kuso mcp config`: Print the client config for this instance's own MCP endpoint
- `kuso mcp install`: Download the kuso-mcp of this CLI's release to ~/.kuso/bin
- `kuso mcp token --agent <name>`: Print an agent's API token (for MCP clients that read it from the environment)

### migrate

- `kuso migrate`: Migrate resources from another platform into kuso
- `kuso migrate coolify`: Migrate a Coolify v4 instance to kuso (dry-run by default)

### needs

- `kuso needs [project]`: What needs you now, most urgent first, with the fix for each
- `kuso needs dismiss <id>`: Hide an item until it starts over, or snooze it with --for
- `kuso needs restore <id>`: Show a dismissed or snoozed item again

### node

- `kuso node`: Manage cluster nodes (add-token / pending / revoke)
- `kuso node add-token`: Mint a single-use bootstrap token; print the curl one-liner.
- `kuso node apply-updates <name>`: Apply pending host package updates on a node (privileged Job).
- `kuso node cleanup`: Delete completed pods + finished Jobs cluster-wide (admin only).
- `kuso node consumers <node>`: What uses a node's CPU, memory and disk right now (instance admin)
- `kuso node history <name>`: Show up-to-7-days of CPU/RAM/disk samples for a node.
- `kuso node join`: SSH into a remote VM and join it to the cluster as a k3s agent.
- `kuso node label`: Set or remove kuso-managed labels on a node.
- `kuso node label rm <name> <key> [key...]`: Remove kuso labels from a node.
- `kuso node label set <name> <key[=value]> [key[=value]...]`: Add or update kuso labels on a node (merges with existing).
- `kuso node list`: List cluster nodes with status, roles, and live usage.
- `kuso node pending`: List bootstrap tokens that haven't been consumed yet.
- `kuso node remove <name>`: Cordon, drain, and remove a node from the cluster.
- `kuso node revoke <jti-hash>`: Revoke a pending bootstrap token by its jti hash (or a unique prefix).
- `kuso node uncordon <name>`: Make a node schedulable again (admin)
- `kuso node updates`: Show pending host package updates per node.
- `kuso node validate`: Pre-flight check a remote VM over SSH before joining (Coolify-style).

### notifications

- `kuso notifications`: Manage notification channels (Discord, Slack, Mattermost, Telegram, Pushover, email, webhook)
- `kuso notifications create <type>`: Create a notification channel (type: discord, webhook, slack, mattermost, telegram, pushover, email)
- `kuso notifications delete <id>`: Delete a notification channel
- `kuso notifications deliveries`: Show the last delivery of each event type (and alert rule) to each channel
- `kuso notifications disable <id>`: Disable a notification channel without deleting it
- `kuso notifications enable <id>`: Enable a notification channel
- `kuso notifications event-types`: List the event names a channel's --events and --mention-on accept
- `kuso notifications feed`: Show the in-app notification feed (the bell-icon view).
- `kuso notifications get <id>`: Show one notification channel (full config; --output json for machine-readable)
- `kuso notifications list`: List notification channels
- `kuso notifications my-feed`: Show the notification feed scoped to your projects (read-only).
- `kuso notifications outbox-stats`: Show webhook delivery queue health (pending + dead-letter counts).
- `kuso notifications test <id>`: Send a synthetic test event so you can verify the channel works
- `kuso notifications test-event <event-type>`: Send a test of a built-in alert (build.failed, pod.crashed, …) through its routing
- `kuso notifications update <id>`: Update an existing notification channel (only the flags you pass are changed)

### project

- `kuso project`: Manage projects (create, delete, describe)
- `kuso project addon`: Manage addons within a project
- `kuso project addon add <project> <name>`: Add an addon to a project
- `kuso project addon connect-external <project> <name>`: Register an external (managed) datastore as an addon — mirrors an existing kube Secret as <name>-conn
- `kuso project addon connect-instance <project> <name>`: Provision a per-project database on an instance-shared server (admin must register the server via instance secrets first)
- `kuso project addon delete <project> <name>`: Delete an addon (its data volume and credentials are kept unless --purge-data)
- `kuso project addon events <project> <name>`: List recent kube events for an addon's pods, workload and volume
- `kuso project addon harden-role <project> <name>`: Take the superuser away from the role apps use on an older postgres addon
- `kuso project addon list <project> [service]`: List a project's addons, or which ones a service is subscribed to
- `kuso project addon logs <project> <name>`: Show an addon's recent log lines, including the run before a restart
- `kuso project addon placement`: Pin an addon to specific nodes (editor)
- `kuso project addon placement clear <project> <addon>`: Remove an addon's node placement (schedules anywhere)
- `kuso project addon placement set <project> <addon>`: Set an addon's node placement (replaces existing)
- `kuso project addon placement show <project> <addon>`: Show an addon's current node placement
- `kuso project addon pods <project> <name>`: List the pods backing an addon and why any of them isn't serving
- `kuso project addon pooler`: Manage the PgBouncer pooler in front of a postgres addon
- `kuso project addon pooler disable <project> <addon>`: Turn the pooler off (services using POOLER_URL lose their connection)
- `kuso project addon pooler enable <project> <addon>`: Turn the pooler on (optionally setting its options)
- `kuso project addon pooler set <project> <addon>`: Change pooler options without turning it on or off
- `kuso project addon public-tcp`: Expose (or hide) an addon on a raw public TCP port
- `kuso project addon public-tcp disable <project> <addon>`: Free the addon's public TCP port and remove the route (admin only)
- `kuso project addon public-tcp enable <project> <addon>`: Allocate a public TCP port for the addon, or change its restrictions (admin only)
- `kuso project addon reattach <project> <name>`: Bring a deleted addon back over the data its delete kept
- `kuso project addon repair-password <project> <name>`: Put back an addon's lost Secrets and make its datastore accept them
- `kuso project addon restart <project> <name>`: Restart an addon's pods; its data stays
- `kuso project addon resync-external <project> <name>`: Re-mirror an external addon's source Secret into its <name>-conn; --set rotates credentials first
- `kuso project addon resync-instance <project> <name>`: Re-provision the per-project DB on a shared instance addon and rotate the password
- `kuso project addon retained <project>`: List deleted addons whose data was kept
- `kuso project addon rotate-password <project> <name>`: Give a postgres/mysql addon's app user a new password
- `kuso project addon s3`: S3 (MinIO) addon credentials
- `kuso project addon s3 revoke-previous <project> <addon>`: Remove the MinIO user a rotation replaced
- `kuso project addon s3 rotate-credentials <project> <addon>`: Give the addon's conn Secret a new app key
- `kuso project addon secret <project> <addon>`: Show an addon's connection details (keys masked unless --reveal)
- `kuso project addon subscribe <project> <service> <addon> [addon ...]`: Subscribe a service to project addons (inject their connection secrets)
- `kuso project addon unsubscribe <project> <service> <addon> [addon ...]`: Unsubscribe a service from project addons (stop injecting their secrets)
- `kuso project addon update <project> <addon>`: Update a live addon's spec (version, size, HA, storage, database, tls, sync replication)
- `kuso project addon upgrade <project> <addon> --into <new-addon>`: Copy a Postgres addon into a new one (newer major, bigger disk, other variant, HA)
- `kuso project addon upgrade rollback <project> <addon>`: Move every service back to the old addon
- `kuso project addon upgrade status <project> <addon>`: Show an addon's upgrade (either addon's name)
- `kuso project addon upgrade switch <project> <addon>`: Move every service to the upgraded addon (brief write outage)
- `kuso project create <name>`: Create a new project
- `kuso project delete <name>`: Delete a project (cascades to services, envs, addons; PVCs are KEPT unless --purge-data)
- `kuso project describe <name>`: Show a project with its services, environments, and addons
- `kuso project env`: Old name for 'kuso environment' (still works)
- `kuso project env add <project> <service> <name>`: Create a new environment for a service (alias for `kuso environment add`)
- `kuso project env delete <project> <env>`: Delete a preview environment (production cannot be deleted)
- `kuso project export <project>`: Export a project's current state as kuso.yaml
- `kuso project export-archive <project>`: Download a project's full spec as a tar.gz
- `kuso project grant`: Manage per-project access grants (user/group → admin\|editor\|viewer)
- `kuso project grant add <project>`: Grant a user or group access to a project, or change their grant
- `kuso project grant list <project>`: List access grants on a project
- `kuso project grant remove <project> <grant-id>`: Remove an access grant (grant-id from `grant list`)
- `kuso project import`: Restore a project from a tar.gz produced by `kuso project export-archive`
- `kuso project isolation`: Show or switch network isolation between a project's environments
- `kuso project isolation disable <project>`: Turn env isolation off (every project pod can reach every other again)
- `kuso project isolation enable <project>`: Stamp env labels, wait for pods to roll, then turn env isolation on
- `kuso project isolation status <project>`: Show whether env isolation is on and what blocks turning it on
- `kuso project metrics <project>`: Show a project's current CPU, memory and pod count
- `kuso project mute <project>`: Silence external notifications (Discord/Slack/webhook) for a project
- `kuso project mute-status <project>`: Show whether a project's notifications are muted
- `kuso project mutes`: List projects with muted notifications (admin)
- `kuso project previews`: A project's PR previews and branch environments: list them, put a password in front
- `kuso project previews access <project>`: Show whether previews ask for a password
- `kuso project previews list <project>`: List a project's PR previews and branch environments
- `kuso project previews protect <project>`: Put a password in front of every PR preview
- `kuso project previews unprotect <project>`: Make the project's previews public
- `kuso project service`: Manage services within a project
- `kuso project service add <project> <name>`: Add a service to a project (creates production env automatically)
- `kuso project service apply-changes <project> <service>`: Apply several variable and spec edits with a single rollout
- `kuso project service branches <project> <service>`: List the branches of a service's git repo
- `kuso project service crash <project> <service>`: Show why a service's container last died or cannot start: exit, log tail and diagnosis
- `kuso project service delete <project> <name>`: Delete a service
- `kuso project service deploy-hook <project> <service>`: Show or manage a service's deploy hook URL (deploy on push without a GitHub App)
- `kuso project service drift <project> <service>`: Show whether a service's running pods match its saved spec
- `kuso project service errors <project> <service>`: Show aggregated error groups for a service (last 24h by default)
- `kuso project service errors reopen <project> <service> <fingerprint>`: Reopen a resolved error group
- `kuso project service errors resolve <project> <service> <fingerprint>`: Mark an error group resolved (hidden until it recurs)
- `kuso project service errors show <project> <service> <fingerprint>`: Show one error group: occurrence histogram and newest raw lines
- `kuso project service errors summary`: Error counts of every service in every project you can see
- `kuso project service events <project> <service>`: Show recent Kubernetes events for a service env's pods and deployment
- `kuso project service file`: Mount config and secret files into a service
- `kuso project service file list <project> <service>`: List a service's mounted files
- `kuso project service file rm <project> <service> <path>`: Unmount a file from a service (redeploys it)
- `kuso project service file set <project> <service> <path> [-]`: Mount a file, or replace the one at that path (redeploys the service)
- `kuso project service file show <project> <service> <path>`: Print a file's content (secret files are never printed)
- `kuso project service image-check <project> <service> <image[:tag]>`: Check that a registry has an image tag before deploying it
- `kuso project service metrics <project> <service>`: Show a service's pod CPU/memory and request rate, error rate and p95 latency
- `kuso project service placement`: Pin a service's pods to specific nodes
- `kuso project service placement clear <project> <service>`: Drop the service's placement override (falls back to the project default)
- `kuso project service placement set <project> <service>`: Set a service's node placement (replaces the existing one; pods reschedule)
- `kuso project service placement show <project> <service>`: Show a service's node placement override
- `kuso project service pods <project> <service>`: List the pods backing a service's environment
- `kuso project service rename <project> <old> <new>`: Rename a service (clone-then-delete; brief downtime)
- `kuso project service restart <project> <service>`: Roll a service's pods on their current image, without building
- `kuso project service set <project> <service>`: Edit a service's spec (display name / port / runtime / domains / visibility)
- `kuso project service sleep <project> <service> [on|off]`: Show or toggle scale-to-zero (sleep when idle) for a service
- `kuso project service start <project> <service>`: Clear a hard-stop, restoring the service to its configured replicas
- `kuso project service stop <project> <service>`: Hard-stop a service: pin it to 0 replicas and disable wake-on-traffic
- `kuso project service test-healthcheck <project> <service>`: Probe a health-check path on one of the service's running pods
- `kuso project service verdicts <project> <service>`: Deploy check verdicts of a service's recent deploys
- `kuso project service volume`: Manage a service's persistent volumes
- `kuso project service volume add <project> <service> <name>`: Add a persistent volume to a service (redeploys it)
- `kuso project service volume backup`: Back up a service's volumes and restore them
- `kuso project service volume backup disable <project> <service> <volume>`: Stop scheduled backups of a volume (stored ones are kept)
- `kuso project service volume backup download <project> <service> <volume> <key>`: Download a stored volume backup, decrypted (.tar.gz)
- `kuso project service volume backup enable <project> <service> <volume>`: Back up a volume on a schedule
- `kuso project service volume backup job <project> <service> <volume> <job>`: Show the state of a backup or restore job
- `kuso project service volume backup list <project> <service> <volume>`: List a volume's stored backups, newest first
- `kuso project service volume backup restore <project> <service> <volume> <key>`: Restore a volume backup into a new volume, or in place (DESTRUCTIVE)
- `kuso project service volume backup run <project> <service> <volume>`: Back up a volume now
- `kuso project service volume backup status <project> <service>`: Show which volumes are backed up, and whether it works
- `kuso project service volume list <project> <service>`: List a service's volumes
- `kuso project service volume rm <project> <service> <name>`: Unmount a volume from a service (the PVC and its data are kept)
- `kuso project service wake <project> <service>`: Wake a slept (scale-to-zero) service back to its minimum replicas
- `kuso project start <project>`: Clear the hard-stop on every service in a project, restoring configured replicas
- `kuso project stop <project>`: Hard-stop every service in a project: pin all to 0 replicas, disable wake-on-traffic
- `kuso project top [project]`: Per-container CPU/memory used vs requests and limits
- `kuso project unmute <project>`: Re-enable external notifications for a project
- `kuso project update <name>`: Patch a project's spec (defaults left alone unless flagged)

### promote

- `kuso promote <project> <service>`: Deploy exactly the image one environment runs to another

### redeploy

- `kuso redeploy <project> <service>`: Trigger a fresh build + deploy of a service

### registry

- `kuso registry`: Private registry logins, and backup and rebuild of kuso's own registry
- `kuso registry backup`: Back up the images environments run, and restore them (admin)
- `kuso registry backup disable`: Stop the schedule; what is stored stays
- `kuso registry backup enable`: Back up on a schedule
- `kuso registry backup list`: List stored backups, newest first
- `kuso registry backup restore [snapshot]`: Put images the registry has lost back into it
- `kuso registry backup run`: Back up now; needs no schedule
- `kuso registry backup status`: Show the schedule and how the last runs went
- `kuso registry list <project>`: List a project's registry credentials (passwords are never shown)
- `kuso registry login <project> <registry>`: Store (or replace) a registry credential; the password is read from stdin
- `kuso registry logout <project> <registry>`: Delete a registry credential
- `kuso registry rebuild [project...]`: Rebuild the live images of every environment (recovery after losing the in-cluster registry)

### release

- `kuso release`: Rehearse a service's release hook (migration) on a copy of its data
- `kuso release get <project> <service> <id>`: Show what a rehearsal found: duration, exit code, locks, output
- `kuso release list <project> <service>`: List a service's rehearsals, newest first
- `kuso release rehearse <project> <service>`: Run the release hook of a new image on a throwaway copy of the database

### remote

- `kuso remote`: Manage configured kuso instances
- `kuso remote create`: Add a new kuso instance to the local config
- `kuso remote delete [name]`: Remove an instance from the local config
- `kuso remote select [name]`: Switch the active kuso instance

### request

- `kuso request`: Production changes waiting for a project admin
- `kuso request approve <id>`: Make the requested change, as you
- `kuso request list`: List your requests and those you can decide
- `kuso request reject <id>`: Turn a request down (or withdraw your own)
- `kuso request show <id>`: Show a request: what it changes, who asked and why

### requests

- `kuso requests <project> [service]`: Show the HTTP requests a service answered (errors, slow ones and a sample of the rest)

### restore

- `kuso restore <file>`: Upload a pg_dump backup to the kuso server (auto-rolls kuso-server)
- `kuso restore status <jobName>`: Poll a running restore Job

### revision

- `kuso revision`: List and replay stored snapshots of a resource
- `kuso revision list <project> <kind> <name>`: List recent revisions for a resource (newest first)
- `kuso revision revert <project> <id>`: Replay a revision's snapshot back through the matching update path
- `kuso revision show <project> <id>`: Show a revision's full snapshot
- `kuso revision undo <project> <service>`: Undo a service's newest config change (Revert to previous / Revert to default)

### role

- `kuso role`: Manage RBAC roles (admin)
- `kuso role create`: Create a role
- `kuso role delete <id>`: Delete a role
- `kuso role edit <id>`: Replace a role's name/description/permissions
- `kuso role get <id>`: Show one role with its permissions
- `kuso role list`: List roles

### rollout

- `kuso rollout [project] [service]`: Wait for a deploy to be serving (same as rollout wait)
- `kuso rollout revert <project> <service>`: Take a failing rollout back to the config that is still serving
- `kuso rollout wait <project> [service]`: Block until the last change is serving, or say why it isn't

### run

- `kuso run <project> <service> -- <command…>`: Run a one-shot task in a service's image (migrations, seeds, scripts)
- `kuso run cancel <project> [service] <run>`: Cancel an in-flight run
- `kuso run delete <project> <run>`: Delete a run (record + pod)
- `kuso run list <project> <service>`: List a service's runs, newest first

### sandbox

- `kuso sandbox`: Disposable pods to exec into: a service's image, an environment's databases, a TTL
- `kuso sandbox cp <project> <sandbox> <source> <destination>`: Copy one file to or from a sandbox
- `kuso sandbox create <project>`: Create a sandbox
- `kuso sandbox delete <project> <sandbox>`: Delete a sandbox and its workspace
- `kuso sandbox exec <project> <sandbox> -- <command…>`: Run one command in a sandbox and print its output
- `kuso sandbox extend <project> <sandbox>`: Move a sandbox's expiry to --ttl from now (at most 24h after it was created)
- `kuso sandbox list <project>`: List a project's sandboxes, newest first
- `kuso sandbox logs <project> <sandbox>`: Print a sandbox container's log (clone shows the checkout)

### secret

- `kuso secret`: Manage secret-typed env vars (Kubernetes Secret-backed)
- `kuso secret generate <project> <service> KEY`: Make a random secret on the server and store it; the value is never shown
- `kuso secret list <project> <service>`: List secret keys on a service (values are never returned)
- `kuso secret set <project> <service> KEY [VALUE|-]`: Set or replace a secret value (default scope: shared; --env to scope to one env)
- `kuso secret unset <project> <service> KEY`: Remove a secret key from a service (--env to scope to one env)

### self-update

- `kuso self-update`: Update this kuso CLI (and kuso-mcp next to it) to a newer release

### service

- `kuso service`: Manage services (alias for `kuso project service`)
- `kuso service add <project> <name>`: Add a service to a project (alias for `kuso project service add`)
- `kuso service apply-changes <project> <service>`: Apply several variable and spec edits with a single rollout
- `kuso service branches <project> <service>`: List the branches of a service's git repo
- `kuso service crash <project> <service>`: Show why a service's container last died or cannot start: exit, log tail and diagnosis
- `kuso service delete <project> <name>`: Delete a service
- `kuso service deploy-hook <project> <service>`: Show or manage a service's deploy hook URL (deploy on push without a GitHub App)
- `kuso service drift <project> <service>`: Show whether a service's running pods match its saved spec
- `kuso service errors <project> <service>`: Show aggregated error groups for a service (last 24h by default)
- `kuso service errors reopen <project> <service> <fingerprint>`: Reopen a resolved error group
- `kuso service errors resolve <project> <service> <fingerprint>`: Mark an error group resolved (hidden until it recurs)
- `kuso service errors show <project> <service> <fingerprint>`: Show one error group: occurrence histogram and newest raw lines
- `kuso service errors summary`: Error counts of every service in every project you can see
- `kuso service events <project> <service>`: Show recent Kubernetes events for a service env's pods and deployment
- `kuso service file`: Mount config and secret files into a service
- `kuso service file list <project> <service>`: List a service's mounted files
- `kuso service file rm <project> <service> <path>`: Unmount a file from a service (redeploys it)
- `kuso service file set <project> <service> <path> [-]`: Mount a file, or replace the one at that path (redeploys the service)
- `kuso service file show <project> <service> <path>`: Print a file's content (secret files are never printed)
- `kuso service image-check <project> <service> <image[:tag]>`: Check that a registry has an image tag before deploying it
- `kuso service metrics <project> <service>`: Show a service's pod CPU/memory and request rate, error rate and p95 latency
- `kuso service placement`: Pin a service's pods to specific nodes
- `kuso service placement clear <project> <service>`: Drop the service's placement override (falls back to the project default)
- `kuso service placement set <project> <service>`: Set a service's node placement (replaces the existing one; pods reschedule)
- `kuso service placement show <project> <service>`: Show a service's node placement override
- `kuso service pods <project> <service>`: List the pods backing a service's environment
- `kuso service rename <project> <old> <new>`: Rename a service (clone-then-delete; brief downtime)
- `kuso service restart <project> <service>`: Roll a service's pods on their current image, without building
- `kuso service set <project> <service>`: Edit a service's spec (alias for `kuso project service set`)
- `kuso service sleep <project> <service> [on|off]`: Show or toggle scale-to-zero (sleep when idle) for a service
- `kuso service start <project> <service>`: Clear a hard-stop, restoring the service to its configured replicas
- `kuso service stop <project> <service>`: Hard-stop a service: pin it to 0 replicas and disable wake-on-traffic
- `kuso service test-healthcheck <project> <service>`: Probe a health-check path on one of the service's running pods
- `kuso service verdicts <project> <service>`: Deploy check verdicts of a service's recent deploys
- `kuso service volume`: Manage a service's persistent volumes
- `kuso service volume add <project> <service> <name>`: Add a persistent volume to a service (redeploys it)
- `kuso service volume backup`: Back up a service's volumes and restore them
- `kuso service volume backup disable <project> <service> <volume>`: Stop scheduled backups of a volume (stored ones are kept)
- `kuso service volume backup download <project> <service> <volume> <key>`: Download a stored volume backup, decrypted (.tar.gz)
- `kuso service volume backup enable <project> <service> <volume>`: Back up a volume on a schedule
- `kuso service volume backup job <project> <service> <volume> <job>`: Show the state of a backup or restore job
- `kuso service volume backup list <project> <service> <volume>`: List a volume's stored backups, newest first
- `kuso service volume backup restore <project> <service> <volume> <key>`: Restore a volume backup into a new volume, or in place (DESTRUCTIVE)
- `kuso service volume backup run <project> <service> <volume>`: Back up a volume now
- `kuso service volume backup status <project> <service>`: Show which volumes are backed up, and whether it works
- `kuso service volume list <project> <service>`: List a service's volumes
- `kuso service volume rm <project> <service> <name>`: Unmount a volume from a service (the PVC and its data are kept)
- `kuso service wake <project> <service>`: Wake a slept (scale-to-zero) service back to its minimum replicas

### session

- `kuso session`: See what an agent session changed, and undo it as a unit
- `kuso session list`: List agent sessions, newest first
- `kuso session show <session>`: Show what a session changed and what undo would do
- `kuso session undo <session>`: Undo every change of a session that can be undone, newest first

### setup

- `kuso setup`: Set kuso up for a tool, such as a coding agent
- `kuso setup agent`: Give a coding agent kuso in this repo: skill, MCP config and its own narrow token

### shared-secret

- `kuso shared-secret`: Manage project-level shared secrets (env vars services subscribe to per key)
- `kuso shared-secret list <project>`: List shared secret keys (values are write-only and never returned)
- `kuso shared-secret set <project> <KEY=VALUE|KEY=-|KEY>`: Upsert a shared secret
- `kuso shared-secret unset <project> <KEY>`: Remove a shared secret

### shell

- `kuso shell <project> <service>`: Open a shell in a service's pod

### ssh-key

- `kuso ssh-key`: Manage the SSH key library (used by node validate/join).
- `kuso ssh-key add <name>`: Add an SSH key (server-generated with --generate, or imported).
- `kuso ssh-key list`: List stored SSH keys (private bytes are never shown).
- `kuso ssh-key rm <id>`: Delete a stored SSH key by id.

### staged

- `kuso staged`: See or drop edits staged in the web UI but not deployed
- `kuso staged discard <project> [service]`: Drop your own staged edits (one service, or the whole project)
- `kuso staged list <project>`: List everyone's staged edits in a project

### status

- `kuso status [project]`: Show the project rollup: services, URLs, replicas, last build, addons.

### token

- `kuso token`: Create and manage long-lived API tokens
- `kuso token create`: Create a new API token. Prints the token ONCE — save it.
- `kuso token list`: List your API tokens (without the token values)
- `kuso token revoke <id>`: Revoke an API token

### trash

- `kuso trash`: Deleted services, environments, addons and projects, kept for a while
- `kuso trash list [project]`: List what is in the recycle bin
- `kuso trash purge <project> <kind/name | id>`: Delete something in the recycle bin for good, now
- `kuso trash restore <project> <kind/name | id>`: Bring something back from the recycle bin

### upgrade

- `kuso upgrade`: Upgrade the kuso SERVER (control plane) to the latest release
- `kuso upgrade resolve <kind/name>`: Decide about a platform piece an update couldn't change on its own
- `kuso upgrade status`: Show the server's update job state; --wait blocks until it finishes

### uptime

- `kuso uptime`: Uptime checks for a project's production services
- `kuso uptime disable <project> [service]`: Stop uptime checks for a project, or for one service
- `kuso uptime enable <project> [service]`: Resume uptime checks for a project, or for one service
- `kuso uptime set-path <project> <service> <path>`: Set the path the uptime check requests on a service
- `kuso uptime status [project]`: Show the uptime state of every service in a project, or in all of them

### usage

- `kuso usage`: Show cluster/per-node (or per-project) resource usage + cost rollup.

### user

- `kuso user`: Manage users (admin)
- `kuso user access <username|id>`: Show what a user can access and where each grant comes from (admin)
- `kuso user create`: Create a new user
- `kuso user delete <username|id>`: Delete a user
- `kuso user get <id>`: Show one user (admin)
- `kuso user list`: List users
- `kuso user profile`: Show your own profile (the authenticated user)
- `kuso user profile set`: Update your own first name, last name, and/or email
- `kuso user profile set-password`: Change your own password (logs you out everywhere)
- `kuso user role <username|id>`: Set a user's instance role (admin\|editor\|viewer, or empty to clear)
- `kuso user set <id>`: Edit a user's email, name, active flag or legacy role (admin)
- `kuso user set-password <username|id>`: Set a user's password (admin; logs the user out of all sessions)
- `kuso user totp`: Two-factor login (authenticator app codes)
- `kuso user totp disable`: Turn off two-factor login for your account
- `kuso user totp enable`: Turn on two-factor login for your account
- `kuso user totp recovery-codes`: Replace your recovery codes
- `kuso user totp reset <username|id>`: Remove another user's two-factor login (admin)
- `kuso user totp status`: Show whether your account has two-factor login

### vulns

- `kuso vulns`: Image vulnerability scanning (CVE findings, deploy gate, ignores)
- `kuso vulns ignore`: Accept specific CVEs on a service or addon (excluded from the gate and alerts)
- `kuso vulns ignore add <project> <service|--addon addon> <VULN-ID>...`: Ignore vulnerability IDs with a reason and optional expiry
- `kuso vulns ignore list <project> <service|--addon addon>`: List ignores on a service or addon (expired ones included)
- `kuso vulns ignore rm <project> <service|--addon addon> <id>`: Remove an ignore by its ID
- `kuso vulns list [project]`: Scan state of every service and addon image in a project, or in all of them
- `kuso vulns platform`: Scan state of kuso's own platform images (admin)
- `kuso vulns policy <project> <service> [inherit|enforce|report|off]`: Print or set a service's vulnerability gate policy
- `kuso vulns scan <project> <service|--addon addon>`: Force a rescan of a service's or addon's live image
- `kuso vulns scan-all`: Run the nightly sweep now: rescan every live image (admin)
- `kuso vulns settings`: Read/write instance vulnerability-scanning settings (admin)
- `kuso vulns settings get`: Show instance vulnerability-scanning settings
- `kuso vulns settings set`: Change instance vulnerability-scanning settings
- `kuso vulns show <project> <service|--addon addon>`: Findings for a service's or addon's live image
- `kuso vulns update-image <project> <addon>`: Move an addon onto the newest image of its tag now (restarts it)

### whoami

- `kuso whoami`: Say whose credentials kuso sends (the Identity line of 'kuso version')

<!-- END generated -->
