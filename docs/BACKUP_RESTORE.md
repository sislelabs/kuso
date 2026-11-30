# Backup & Restore

This is the canonical day-2 doc for protecting the kuso control-plane DB. If you are running kuso in production, **read this once and set up at least the daily snapshot path before you put anything important on the box**.

## What lives where

kuso has three distinct kinds of state. They have different recovery stories.

| State | Lives in | Lost if you lose it |
| --- | --- | --- |
| Control-plane data | Postgres (`kuso-postgres` CloudNativePG Cluster, or external managed Postgres pointed at by `kuso-postgres-conn`) | Users, sessions, audit log, webhooks, invites, SSH keys, node metrics, notifications, GitHub App config, instance secrets, `LogLine` |
| Kubernetes-native state | etcd / k3s | All `KusoProject` / `KusoService` / `KusoEnvironment` / `KusoAddon` / `KusoBuild` / `KusoCron` / `KusoRun` CRs, plus every Deployment / Service / Ingress / Secret kuso ever created |
| Addon data | Per-addon PVC inside the addon's own StatefulSet (or CNPG cluster volumes for HA Postgres) | Postgres / MySQL / Redis / Mongo data |

**The Postgres metadata DB is the highest-leverage thing to back up.** The CRDs are recreatable from your repo + GitHub App config (which itself is in Postgres). The addon PVCs need their own backup story (see `kuso addon-backup` below).

## Daily: snapshot the metadata DB

The `kuso` CLI ships with `backup` and `restore` verbs that pull / push a `pg_dump` snapshot via an admin-only HTTP endpoint. **Backup is enabled by default** since v0.8.3 — no extra config step. From your workstation:

```bash
kuso backup --file /backups/kuso-$(date -u +%Y%m%d).sql.gz
```

The backup and restore routes (`GET /api/admin/backup`, `POST /api/admin/restore`) are always mounted and require an admin. There is no switch to turn them off, so anyone holding an admin token can download a full `pg_dump`. If your compliance rules forbid a network-reachable dump endpoint, block `/api/admin/backup` and `/api/admin/restore` at your ingress or proxy and keep admin accounts to a minimum.

For a scheduled off-cluster copy without a workstation cron, kuso also ships the `kuso-postgres-backup` CronJob (`deploy/postgres-backup.yaml`, 23:00 UTC daily). It is opt-in: create the `kuso-postgres-backup` Secret in `kuso` with `AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY`, `KUSO_BACKUP_BUCKET`, `KUSO_BACKUP_ENDPOINT` (optional `KUSO_BACKUP_PREFIX`, `AWS_DEFAULT_REGION`). It writes rotating `daily/<DD>`, `weekly/<weekday>` and `monthly/<MM>` slots under the prefix. With no Secret the Job does nothing; a Secret missing any of the four required keys fails the Job (and backup health), and so does a missing `kuso-controlplane-backup-key`, because the Job won't upload the dump unencrypted. `kuso backup health` reports whether it is actually landing. This is a separate Secret from `kuso-backup-s3`, which only feeds addon backups. The dumps are `--clean --if-exists`, so `kuso restore` loads them over a live database, and they are encrypted with the key in the `kuso-controlplane-backup-key` Secret (kuso-server creates it). `kuso backup keys export` escrows that key with the addon keys: on a rebuilt cluster, pass it with `kuso restore <dump> --key-file <file holding the key>`.

Pipe it into whatever you already use — `restic`, `borg`, S3, `cron + scp`. Concrete cron example:

```cron
# /etc/cron.d/kuso-backup — runs daily at 04:00 UTC
0 4 * * * root kuso backup --file /var/backups/kuso/kuso-$(date -u +\%Y\%m\%d).sql.gz \
  && find /var/backups/kuso -mtime +30 -delete
```

The backup file contains **JWT secrets, hashed passwords, GitHub App private keys, and audit logs**. Treat it as a credential — encrypt at rest, restrict read access, don't commit to git.

### Off-host: ship the snapshot somewhere else

A backup on the same disk as the server doesn't survive a disk failure. Bare minimum: `rsync` / `aws s3 cp` / `restic backup` the snapshot to a different machine.

```bash
kuso backup --file /tmp/kuso.sql.gz
aws s3 cp /tmp/kuso.sql.gz s3://your-backups/kuso/$(date -u +%Y%m%dT%H%M).sql.gz
shred -u /tmp/kuso.sql.gz
```

### Why go through the CLI instead of `pg_dump`?

You can run `pg_dump` directly — see "manual fallback" below. The CLI path is preferred because it goes through the running server, which knows the canonical DSN and applies the right flags for a logically-consistent dump (`--no-owner --no-acl --clean --if-exists`).

## Recovery paths

### Path A — the DB is fine, you just want to roll back to yesterday

```bash
kuso restore /backups/kuso-20260504.sql.gz
```

`kuso restore` uploads the dump to the server, which runs a one-shot Job that pipes it through `psql -v ON_ERROR_STOP=1`; the dump's `--clean --if-exists` shape drops + recreates tables. The CLI polls the Job (`--wait`, default 10m) and, once it succeeds, the server triggers a rolling restart of `kuso-server` so every replica drops stale connection state and caches. With `--no-wait`, the restart fires the first time `kuso restore status <job>` sees the Job succeed. Restores are rate-limited to a burst of 5, refilling one per hour.

### Path B — the DB is corrupted

Symptom: `kuso-server` pod failing with Postgres errors that don't match the schema, `kuso-postgres` pod CrashLoopBackOff, or a Postgres `data corruption` log line. Rare on a kernel that doesn't lose power, but it happens.

1. Stop `kuso-server` so nothing is writing while you work:
   ```bash
   kubectl -n kuso scale deployment kuso-server --replicas=0
   ```
2. Investigate the Postgres pod:
   ```bash
   # CNPG pods are kuso-postgres-1, -2, …; `kubectl -n kuso get cluster kuso-postgres` names the primary.
   kubectl -n kuso logs kuso-postgres-1
   kubectl -n kuso exec -it kuso-postgres-1 -- psql -U postgres -d kuso \
     -c "SELECT datname, pg_database_size(datname) FROM pg_database;"
   ```
   If it's a recoverable error (e.g. a single index needs `REINDEX`), do that. If the data files are bad, restore.
3. Restore from the latest dump:
   ```bash
   kubectl -n kuso scale deployment kuso-server --replicas=1
   kubectl -n kuso rollout status deployment/kuso-server
   kuso restore /backups/last-good.sql.gz
   ```

If you're using external managed Postgres, point-in-time recovery from the provider is faster than a `kuso restore` — restore the cluster, then `kubectl rollout restart deployment/kuso-server`.

### Path C — the box is gone (disk failure, host loss)

You need a fresh `install.sh` run on a new box, then a `kuso restore` of the last good snapshot.

1. Provision a new host. Point your DNS at it (or update DNS first and wait for propagation).
2. Run `install.sh` exactly as you did the first time. The installer is idempotent on a fresh box; it'll build a clean cluster.
3. Before letting any user log in, restore the snapshot:
   ```bash
   kuso login --api https://kuso.example.com -u admin -p '<password from install summary>'
   kuso restore /backups/last-good.sql.gz
   ```
4. Wait for kuso to reconcile. The CRDs in your old cluster are gone; they need to be recreated. The fastest path is to re-import each project from its repo via the UI / CLI, then restore addon data from your addon backups (see below). A re-created addon only lists dumps taken after it was created. To restore older ones, an instance admin first hands them to it: `kuso api POST admin/backups/adopt -f project=<project> -f addon=<addon-cr-name> -f confirm=<project>/<addon-cr-name>`. The same step recovers the dumps of an addon deleted by mistake and re-added.

For warm-spare DR (faster than re-running install), point `kuso-postgres-conn` at managed Postgres with cross-region replication and snapshot the etcd / k3s state separately. Out of the box this isn't a one-button thing — you wire it up.

## Addon data

`kuso addon-backup` is the addon-data surface: `schedule` / `unschedule` set or drop a recurring dump to the cluster-wide S3 bucket (`kuso backup settings set` configures the bucket, i.e. the `kuso-backup-s3` Secret), `run` fires the scheduled backup now, `list` shows stored dumps, `restore` replays one, and `download` streams an on-demand dump straight to disk (postgres → `.sql.gz`, s3 → `.tar.gz`) with no S3 config needed. Scheduled dumps are encrypted with a per-addon key in the `<addon>-backup-key` Secret — back that Secret up with the metadata DB, or the dumps can't be decrypted. See `kuso addon-backup --help`. Snapshot the metadata DB **and** the addons on the same schedule — restoring one without the other is a guaranteed bad time.

HA Postgres addons (CNPG-backed `KusoAddon.spec.ha = true`) get the same scheduled `pg_dump` job, pointed at the `<addon>-rw` primary Service. No CNPG/barman backup is configured for them; see `docs/ADDON_HA.md`.

### Point-in-time recovery (Postgres)

Scheduled dumps bring back last night. Point-in-time recovery (PITR) brings back any second, such as the one before a bad `DELETE`. It covers single-node Postgres 16, 17 and 18 addons that kuso runs. HA, external and instance-shared databases are refused.

```bash
kuso addon-backup pitr enable  <project> <addon>
kuso addon-backup pitr status  <project> <addon>     # state and the restorable times
kuso addon-backup pitr restore <project> <addon> --to 2026-11-30T14:32:07Z --into db-restored --wait
kuso addon-backup pitr disable <project> <addon>
```

The same controls are on the addon's Backups tab.

**What enabling does.** kuso starts a small archiver pod (`<addon>-wal`) with a 2Gi spool volume. The database is not restarted. The archiver creates a `kuso_pitr` replication role, adds one `pg_hba.conf` line for it, and caps the WAL that a stalled archiver can pin (`max_slot_wal_keep_size`, a fifth of the volume). It streams WAL, uploads each finished segment encrypted with the addon's backup key, and takes a base backup a day. About once a minute it records how far everything is safely in the bucket. Backup storage must be configured first. Scheduled dumps keep running and are independent.

**Cost.** One pod, one 2Gi volume, a daily base backup (the compressed size of the database) and the WAL, kept for the addon's `retentionDays`. The newest base backup older than the cutoff is kept too, because the cutoff itself can't be restored without it.

**States.** `starting`: no base backup yet. `archiving`: working. `behind`: nothing has reached the bucket for 15 minutes while the database was up. `failed`: an error, named in the detail. `gap`: WAL was lost before it was archived. `behind`, a lasting `failed` and a new gap show up in `kuso backup health` and send the backup alert. A stopped database is not an alert.

**Gaps.** If WAL is lost (the archiver was down past the cap, or an archived object disappeared from the bucket), kuso says so and starts again with a new base backup. `status` then lists two windows. Times between them can't be restored.

**Restoring.** A restore always creates a new addon and never writes to the source. The copy has the source's version, size, storage, placement and database name, its own password and its own backup key, and PITR off. No service is subscribed to it; subscribe one, or copy rows across, after you have looked at the data. The restore checks every object's checksum and signature before Postgres sees it, and fails if a segment is missing or damaged. `status` on the new addon shows progress and the time of the last transaction it holds. Logical-replication subscriptions in the copy are disabled.

**Limits.** Times follow the database server's clock. Custom tablespaces are not supported: the base backup fails and says so. The copy's pod keeps public egress, which it needs for the download. A restored addon keeps `spec.restoreFrom` for life; editing it by hand restarts the database. Export the backup keys (`kuso backup keys export`), because the archive is unreadable without them. Turning PITR off keeps what is already archived until PITR is turned on again (pruning runs in the archiver) or an admin purges the addon's backups.

### S3 addon snapshots are full copies

Each scheduled run of an s3 addon copies the whole bucket into a new `<project>/<addon>/<timestamp>/` prefix. Nothing is shared between snapshots, so the backup bucket holds about bucket size × number of kept snapshots, and every run transfers the whole bucket again. A 50 GiB upload bucket with the default 14-day retention takes roughly 700 GiB, and `retentionDays: 0` (keep forever) grows without limit. Size retention to the bucket, or use a backup provider whose bucket versioning or lifecycle rules you already pay for. Incremental snapshots would need a new snapshot layout that restore understands, which kuso does not have yet.

## Image registry

Built images live on one volume (`kuso-registry-data`) with no backup. If it is lost, running pods keep going, but any restart, reschedule or wake from sleep fails with ImagePullBackOff. Rebuild everything that runs from the in-cluster registry:

```bash
kuso registry rebuild --all --only-missing --dry-run   # review the plan
kuso registry rebuild --all --only-missing -y
```

Each env is rebuilt from the commit it was deployed from. When kuso no longer has that build's record it uses the env's branch head and says so. Release hooks run again on promotion. To keep images off the node altogether, see the header of `deploy/registry.yaml` for the S3 storage settings.

## Manual fallback (no CLI access)

If `kuso` itself is broken and you need to grab the metadata DB by hand:

```bash
# On any host with kubectl + the kuso kubeconfig.
# CNPG creates pods named kuso-postgres-1, kuso-postgres-2, ...
# kuso-postgres-1 is typically the primary; kuso-postgres-rw
# Service always points at the current primary regardless.
#
# Easiest path: port-forward the rw Service, run pg_dump locally
# (postgresql-client must be installed):
kubectl -n kuso port-forward svc/kuso-postgres-rw 5432:5432 &
PGPASSWORD=$(kubectl -n kuso get secret kuso-postgres-conn -o jsonpath='{.data.password}' | base64 -d) \
  pg_dump -h localhost -U kuso --no-owner --no-privileges --clean --if-exists kuso \
  | gzip > kuso-snapshot.sql.gz
```

`pg_dump` is online-safe and produces a logically consistent snapshot.

## CNPG password divergence (rare)

In v0.9.38+ the bundled metadata DB is a CloudNativePG-managed Cluster.
The `kuso-postgres-conn` Secret holds the credentials kuso-server reads
to connect; the password authoritatively comes from CNPG's own
`kuso-postgres-app` Secret (created during `bootstrap.initdb`). The
`kuso-postgres-dsn-stamp` Job runs after every Cluster apply and copies
the CNPG-managed password into `kuso-postgres-conn` — so if anything
ever drifts, re-running the Job reconciles it.

Symptoms of divergence:
- kuso-server logs `pq: password authentication failed for user "kuso"`
- `install.sh` warns `kuso-postgres-conn.password diverges from kuso-postgres-app.password`

Recovery:

```bash
# Re-run the dsn-stamp Job — it overwrites kuso-postgres-conn with
# whatever CNPG actually has in kuso-postgres-app.
kubectl -n kuso delete job kuso-postgres-dsn-stamp
curl -sfL https://raw.githubusercontent.com/sislelabs/kuso/main/deploy/postgres.yaml | kubectl apply -f -
kubectl -n kuso wait --for=condition=Complete job/kuso-postgres-dsn-stamp --timeout=300s
kubectl -n kuso rollout restart deployment kuso-server
```

If the Cluster itself is broken (failed bootstrap, missing
`kuso-postgres-app` Secret, primary stuck `Pending`), the fix is a fresh
Cluster plus a restore. **Deleting the Cluster deletes its data.** CNPG
sets an ownerReference from every `kuso-postgres-N` PVC to the
`Cluster/kuso-postgres` object, so a plain `kubectl delete cluster`
garbage-collects the PVCs with it. A new Cluster bootstraps with
`initdb`, which always creates an **empty** database; it does not
re-attach to old data.

Check the ownership yourself before you start:

```bash
kubectl -n kuso get pvc -l cnpg.io/cluster=kuso-postgres \
  -o custom-columns=PVC:.metadata.name,PV:.spec.volumeName,OWNER:.metadata.ownerReferences[0].kind
```

Steps 1 and 2 are safe. Step 3 onwards is destructive.

```bash
# 1. Get a restorable dump BEFORE touching anything.
#    a) If Postgres still answers: kuso backup --file kuso-pre-rebuild.sql.gz
#       (or the "Manual fallback" pg_dump above).
#    b) If it doesn't: take the newest kuso-postgres/daily/<DD>.sql.gz from
#       the backup bucket, and make sure you hold the exported
#       kuso-controlplane-backup-key (kuso backup keys export). Those dumps
#       are encrypted; without the key they are useless.
#    No dump and no key: STOP. Repair the Cluster in place instead.

# 2. Keep the old volume as a last-resort copy: switch every PV behind the
#    Cluster's PVCs to Retain, so deleting the PVC leaves the data on disk.
for pv in $(kubectl -n kuso get pvc -l cnpg.io/cluster=kuso-postgres -o jsonpath='{.items[*].spec.volumeName}'); do
  kubectl patch pv "$pv" -p '{"spec":{"persistentVolumeReclaimPolicy":"Retain"}}'
done

# 3. DESTRUCTIVE: delete the Cluster. Its PVCs go with it; the PVs from
#    step 2 stay behind as Released.
kubectl -n kuso delete cluster kuso-postgres
# 4. DESTRUCTIVE: delete the now-stale credentials Secrets.
kubectl -n kuso delete secret kuso-postgres-conn kuso-postgres-app
# 5. Re-run install.sh. It mints fresh credentials and CNPG bootstraps a
#    new, EMPTY Cluster.
# 6. Load the dump from step 1 (add --key-file <file> for an S3 dump):
kuso restore kuso-pre-rebuild.sql.gz
```

Check the restore (log in, `kuso get projects`, spot-check row counts)
before you clean up. Only then delete the retained PVs from step 2 with
`kubectl delete pv <name>` (on local-path, also remove the directory it
names). Recovering straight from a retained PV without a dump needs a
CNPG `bootstrap.recovery` or `pg_basebackup` setup that this runbook does
not cover.

## What we don't do (and probably won't)

- **Continuous WAL streaming of the control-plane database.** Addons have it (see above); the metadata DB does not. Daily snapshots with 30-day retention are the recommended baseline, or a managed Postgres with its own point-in-time recovery.
- **Automatic restore.** Every restore is a destructive operation; we want the human in the loop.
- **Cross-region active/active control plane.** Out of scope — point at a managed Postgres with cross-region replication if you need it; for k8s state you're on etcd snapshots + a runbook.
