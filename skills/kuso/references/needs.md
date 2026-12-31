# What needs you, one-click fixes, cost and capacity

## `kuso needs`: is anything wrong?

One list across every project you can see, most urgent first. Each item
says what is wrong, why, what happens if nobody acts, and how to fix it.

```bash
kuso needs                       # everything you can see
kuso needs shop -o json
kuso needs dismiss <id>          # hide it until the problem starts over
kuso needs dismiss <id> --for 1d # snooze it (1h, 1d, 7d, at most 90d)
kuso needs restore <id>          # show it again
kuso needs --all                 # include dismissed items
```

MCP: the `needs` tool. Web: the top of the home page.

What it reports:

| Kind | Means | Usual fix |
|---|---|---|
| `crashing` | a service or addon has no pod that runs | `rollback`, `revert-config`, `restart` |
| `rollout-failing` | the new version can't start; the old one still serves | `rollback`, then read `kuso service crash` |
| `server-errors` | most requests to a service get a server error (5xx) | `kuso logs`, `kuso service errors` |
| `build-failing` / `cve-blocked` | the newest build failed or was held for a critical CVE, or a deployed image waits behind a release hook that failed | `kuso build why`, `kuso vulns show` |
| `backup-failing` / `backup-missing` | backups fail, or a database has none | `rerun-backup`, `kuso addon-backup schedule` |
| `backup-shrunk` | the newest backup is under half the size of a recent one | check the data; `kuso addon-backup download` the older one before it ages out |
| `restore-test-failed` | the nightly test couldn't restore the newest backup | `kuso addon-backup restore ... --into <empty addon>` and read the error |
| `restore-tests-off` | nobody checks that backups can be restored (admins only) | `kuso backup restore-tests on`, if the servers have room for a copy of an addon at night |
| `cert-failing` | a certificate failed or expires soon | check DNS, then `reissue-cert` |
| `disk-filling` / `memory-filling` | full within 30 days at the last week's growth (or 85%+ now) | `grow-disk`, a bigger size |
| `alert`, `site-down`, `node-down`, `platform` | open alerts, uptime failures, servers and kuso parts | the linked page |
| `update`, `drift` | kuso update available; platform pieces on an older setup | `kuso upgrade`; a conflict or a failed piece: `kuso upgrade resolve`; the rest of drift needs ssh |
| `token-expiring`, `sandbox-expiring` | your token or a sandbox ends soon | new token, `kuso sandbox extend` |
| `change-request` | someone asked for a change you may approve | `kuso request list --project <p> --status pending` |
| `seed-failed` | an environment's database copy (`--seed-from`, previews) failed, so it runs on an empty or partial database | delete the environment and add it again |
| `cron-failing` | a cron's last 3 runs all failed | `kuso cron runs <p> [service] <name>` |

Items close themselves once the condition clears. Admins also see kuso's own
items (no project). A note "could not check …" means a source was down and
the list may be missing items; never read an empty list as "all fine" then.

## `kuso fix`: one-click fixes

```bash
kuso fix list
kuso fix <fix> <project> <service|addon> [--env e] --dry-run   # what it would do
kuso fix rollback shop web                                      # asks first unless --yes
kuso fix restart shop web --env staging
kuso fix grow-disk shop db --size 20Gi --yes
printf %s "$VALUE" | kuso fix add-missing-var shop web --key API_KEY --value -
kuso fix reissue-cert shop web --host shop.example.com
```

| Fix | On | Safe | Does |
|---|---|---|---|
| `restart` | service | yes | replaces pods one at a time |
| `wake` | service | yes | starts a sleeping environment now |
| `rerun-backup` | addon | yes | runs the backup now |
| `rollback` | service | no | puts the previous good build of the same branch back |
| `revert-config` | service | no | undoes the newest config change (`revision undo`) |
| `add-missing-var` | service | no | sets a variable (kept as a secret unless the build needs it) |
| `reissue-cert` | service | no | discards a failing certificate so a new one is requested now |
| `grow-disk` | addon | no | grows the disk (default half again); disks never shrink |

A fix is exactly the API call it stands for (`POST /api/projects/<p>/fixes/<fix>`
makes it for you), with your own access: a token or role that can't restart
production can't `fix restart` production either. Every run is audited as
`fix.<name>`. MCP: `fix` without `confirm` is the dry run.

## `kuso cost`: what it costs

```bash
kuso cost                 # one line per project
kuso cost shop            # per service environment and addon
kuso cost rates           # the prices in use
kuso cost rates --cpu-per-month 12 --memory-per-month 4 --disk-per-month 0.1 --currency EUR   # admins
```

An estimate from what is reserved (CPU and memory requests times replicas,
plus disks), not a bill. Without rates it shows the amounts. `kuso apply
--dry-run` and the MCP `plan` show what a change adds, per line and in total
(`+€6.40/mo`). A sleeping or stopped service costs less than shown.

## `kuso capacity`: when it fills up

```bash
kuso capacity                 # database disks; admins also see each server's disk and memory
kuso capacity --project shop
```

A straight line through the last 7 days of readings. kuso sends an alert once
when a database disk is due to fill within 7 days, and the item shows in
`kuso needs` from 30 days out. A server's disk gets no date: unused images are
deleted on their own from 85%, and kuso alerts only when it stays above that
for half an hour or passes 92%. `kuso needs` also warns when a
production service's memory has climbed toward its limit over the last day.
Service volumes (not addons) are not forecast yet.
