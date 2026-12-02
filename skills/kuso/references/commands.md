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

# Builds  (NB: a normal `git push`/merge to a tracked branch already deploys —
#          these are for OUT-OF-BAND rebuilds, not the normal ship flow.)
kuso build list <project> <service>             # newest first; status = pending|running|succeeded|failed|release-failed|cancelled
kuso build why <project> <service> [id]         # classified failure cause + suggested fix
kuso build trigger <project> <service>          # manual rebuild of the default branch
kuso build wait <project> <service> [id]        # block until it is built AND its pods serve; non-zero when either fails
#   (--no-rollout stops at the end of the build; LIVE in build list is what pods run)
kuso rollout wait <project> [service] [--env e] # block until the last change of any kind serves, or say why it doesn't
#   --dry-run prints what would build and creates NOTHING; --compile-only runs a
#   real build on the shared builder but skips push + promotion.
kuso redeploy <project> <service>               # alias; --branch <name>, or --ref <full 40-char sha> for one commit
kuso build rollback <project> <service> <id>    # re-point production at an older successful build (asks; --yes; --env <e>; --previous instead of <id>; another branch's, PR's or env's build, and archived ones from before kuso recorded that, need --force and project admin)
kuso build retry-release <project> <service> <id>  # re-run a RELEASE FAILED build's hook; promotes on success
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
    [--release-cmd '...'] [--release-timeout SEC] [--release-clear] \
    [--snapshot-before-deploy on|off] [--previews on|off] \
    [--build-arg K=V]... [--build-args-clear] [--public-env NAME]... [--public-env-clear] \
    [--static-build-cmd '...'] [--static-output-dir dir] \
    [--image-repo X] [--image-tag Y] \
    [--healthcheck-path /healthz] [--healthcheck-port N] [--healthcheck-period SEC] \
    [--healthcheck-timeout SEC] [--healthcheck-failure-threshold N] [--healthcheck-initial-delay SEC]
#   --build-arg / --public-env / --command REPLACE the whole list.
#   --healthcheck-path '' goes back to the TCP port check. Test a path FIRST:
kuso service test-healthcheck <project> <service> --path /healthz [--env e]  # probes a running pod
kuso service image-check <project> <service> ghcr.io/acme/app:v2   # found | not_found | unknown
kuso service branches <project> <service>       # the repo's remote branches (* = default)

# Undo a bad config change (the dashboard's Revert to previous / Revert to default)
kuso revision list <project> service <service>  # CHANGED column: fields / env keys / (revert of X)
kuso rollout revert <project> <service> [--env e] [--dry-run]   # failing rollout: back to exactly what still serves (image, port, files, variables, ...)
kuso revision undo <project> <service> [--dry-run]   # puts back the values the newest change replaced, the first change too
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
kuso project service deploy-hook <project> <service>   # show URL; --enable / --rotate / --disable

# Prebuilt images, staging first (runtime=image; a deploy-level or env-limited token is enough)
kuso deploy image <project> <service> --env staging --tag v2 --wait   # only staging; digest pinned; hook runs first
kuso promote <project> <service> --from staging --wait --yes          # exactly that image to production, no rebuild
kuso deploy image <project> <service> --env staging --follow-service  # back on the service's image
#   CI without the CLI: curl -X POST '<deploy-hook url>?tag=v2&env=staging'
#   An env deployed on its own keeps its image when the service's tag changes.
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

# Imperative resource creation
kuso project create <name> --repo <url> [--domain <d>] [--branch <b>] [--previews]
kuso project update <name> [--domain <d>] [--previews=on|off] [--previews-ttl <days>] \
       [--previews-domain <base>] [--previews-skip-drafts on|off] [--previews-require-label <l>] \
       [--github-installation <id>] [--always-on on|off] \
       [--max-concurrent N] [--rate-limit RPS] [--rate-burst N] \
       [--repo <url>] [--branch <b>] [--repo-path <dir>] [--repo-clear] \
       [--incident-monitoring on|off]
kuso project addon add <project> <name> --kind <kind> [--version <v>] \
       [--size small|medium|large] [--ha] [--tls disable|require] \
       [--storage-size 20Gi] [--database <name>] [--pooler [--pool-size N]]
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
kuso environment add <project> <service> <name> --branch <b> [--seed-from <env>] \
       [--addons <kinds>] [--share-addons] [--host <fqdn>]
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
kuso upgrade status --wait                      # block on a running update (started anywhere); non-zero on failure
kuso revision list <project> <kind> <name>      # kind ∈ {service, environment, addon, cron}
kuso revision revert <project> <id>             # replay an old snapshot
kuso token create --name ci --access deploy --project shop   # scoped API token (printed ONCE); --access read|deploy|full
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
kuso db sql|tables|columns|rows <p> <addon> ...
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
