# Backup & Restore

This is the canonical day-2 doc for protecting the kuso control-plane DB. If you are running kuso in production, **read this once and set up at least the daily snapshot path before you put anything important on the box**.

## What lives where

kuso has four distinct kinds of state. They have different recovery stories.

| State | Lives in | Lost if you lose it |
| --- | --- | --- |
| Control-plane data | Postgres (`kuso-postgres` CloudNativePG Cluster, or external managed Postgres pointed at by `kuso-postgres-conn`) | Users, sessions, password hashes, TOTP seeds, OAuth tokens, node SSH keys, audit log, webhooks, invites, node metrics, notifications, `LogLine` |
| Kubernetes-native state | etcd / k3s | All `KusoProject` / `KusoService` / `KusoEnvironment` / `KusoAddon` / `KusoBuild` / `KusoCron` / `KusoRun` CRs, plus every Deployment / Service / Ingress kuso ever created, and all Secrets: the GitHub App key (`kuso-github-app`), instance DSNs (`kuso-instance-shared`), the JWT key (`kuso-server-secrets`), service env values, addon passwords and backup keys |
| Addon data | Per-addon PVC inside the addon's own StatefulSet (or CNPG cluster volumes for HA Postgres) | Postgres / MySQL / Redis / Mongo data |
| Service volumes | One PVC per `volumes` entry and environment | Uploads, SQLite files, anything an app keeps on disk |

Back up all four. The database dump holds no kube objects, and a rebuilt cluster without the second row has no projects, no GitHub App and no env values. The [cluster state archive](#the-cluster-state-archive) covers that row; addons have `kuso addon-backup` and [service volumes](#service-volumes) have `kuso service volume backup`, both below. The registry's images have an [opt-in backup](#image-registry).

## Daily: snapshot the metadata DB

The `kuso` CLI ships with `backup` and `restore` verbs that pull / push a `pg_dump` snapshot via an admin-only HTTP endpoint. **Backup is enabled by default** since v0.8.3 — no extra config step. From your workstation:

```bash
kuso backup --file /backups/kuso-$(date -u +%Y%m%d).sql.gz
```

The backup and restore routes (`GET /api/admin/backup`, `POST /api/admin/restore`) are always mounted and require an admin. There is no switch to turn them off, so anyone holding an admin token can download a full `pg_dump`. If your compliance rules forbid a network-reachable dump endpoint, block `/api/admin/backup` and `/api/admin/restore` at your ingress or proxy and keep admin accounts to a minimum.

For a scheduled off-cluster copy without a workstation cron, kuso also ships the `kuso-postgres-backup` CronJob (`deploy/postgres-backup.yaml`, 23:00 UTC daily). It is opt-in: create the `kuso-postgres-backup` Secret in `kuso` with `AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY`, `KUSO_BACKUP_BUCKET`, `KUSO_BACKUP_ENDPOINT` (optional `KUSO_BACKUP_PREFIX`, `AWS_DEFAULT_REGION`). It writes rotating `daily/<DD>`, `weekly/<weekday>` and `monthly/<MM>` slots under the prefix. With no Secret the Job does nothing; a Secret missing any of the four required keys fails the Job (and backup health), and so does a missing `kuso-controlplane-backup-key`, because the Job won't upload the dump unencrypted. The dump is taken with the `pg_dump` of the server's own major version, Postgres 16 to 18, so an external control-plane database is covered too. `kuso backup health` reports whether it is actually landing. This is a separate Secret from `kuso-backup-s3`, which only feeds addon backups. The dumps are `--clean --if-exists`, so `kuso restore` loads them over a live database, and they are encrypted with the key in the `kuso-controlplane-backup-key` Secret (kuso-server creates it). `kuso backup keys export` escrows that key with the addon keys: on a rebuilt cluster, pass it with `kuso restore <dump> --key-file <file holding the key>`.

Pipe it into whatever you already use — `restic`, `borg`, S3, `cron + scp`. Concrete cron example:

```cron
# /etc/cron.d/kuso-backup — runs daily at 04:00 UTC
0 4 * * * root kuso backup --file /var/backups/kuso/kuso-$(date -u +\%Y\%m\%d).sql.gz \
  && find /var/backups/kuso -mtime +30 -delete
```

The backup file contains **hashed passwords, node SSH keys, OAuth tokens, TOTP seeds and audit logs**. Treat it as a credential: encrypt at rest, restrict read access, don't commit to git.

### The cluster state archive

With the `kuso-postgres-backup` Secret in place, kuso-server also uploads one archive a day of every project, service, environment, addon and cron, and of the Secrets in kuso's namespaces. It goes to `<prefix>/state/daily|weekly|monthly/` in the same bucket, encrypted with `kuso-controlplane-backup-key`. `kuso backup health` fails when it stops arriving. To take one by hand:

```bash
kuso backup state download --file kuso-state.json.gz.enc
```

Node SSH keys are in it too, one `kuso-ssh-key-<id>` Secret each. The database still has a second copy, for a rollback to v0.61.2 or older. A later release removes it; from then on, restoring only the dump on a new cluster brings back the list of keys without their private halves.

Export the key and keep it off the cluster (`kuso backup keys export`). Without it neither the dump nor the archive can be read. The archive contains every addon's own backup key, so this one key is enough.

Left out: builds and runs (history), image contents, Helm release records, cert-manager certificates, the registry's and BuildKit's credentials, and the control-plane database's own password. A new cluster makes its own.

For a single project, `kuso project export-archive` writes an archive you can move to another instance. `kuso backup state` is the whole-instance one.

A raw copy of the k3s datastore is still worth having if you can take it: `/var/lib/rancher/k3s/server/db` plus the token in `/var/lib/rancher/k3s/server/token`, or `k3s etcd-snapshot save` on embedded etcd. kuso does not take that copy for you.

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

`kuso restore` uploads the dump to the server, which runs a one-shot Job that pipes it through `psql -v ON_ERROR_STOP=1`. The public schema is emptied and the dump loaded in one transaction, so you get exactly the dump or no change at all, whichever release it came from. Anything of your own in that schema that the dump lacks goes too. The CLI polls the Job (`--wait`, default 10m) and, once it succeeds, the server triggers a rolling restart of `kuso-server` so every replica drops stale connection state and caches. With `--no-wait` it does the same: the server checks finished restore Jobs every 30 seconds, whether or not anyone polls. Restores are rate-limited to a burst of 5, refilling one per hour.

The recycle bin lives in this database too. Anything deleted after the dump was taken is still stopped in the cluster and marked as in the bin, but the dump has no record of it. Within five minutes kuso-server rebuilds the bin entry from the object itself and starts its retention again (48 hours by default), so `kuso trash list` shows it again and you can restore or purge it. If something was restored from the bin after the dump was taken, the dump brings its bin entry back. That entry is dropped when its time is up, and purging it answers "nothing was deleted"; the running object stays.

#### An older or newer dump

A dump from an earlier release loads into a newer one. kuso-server then starts, applies the migrations the dump lacks, and fills new tables with their defaults. Settings and rows only the newer release had are gone.

A dump from a newer release loads into an older one as well, which is how you roll back after an upgrade with data you want to keep. Migrations are additive, so the older server runs on the newer tables and ignores what it doesn't know; the server log says the database is ahead. Servers older than this one drop only what the dump names. If such a restore stops at `cannot drop constraint ... because other objects depend on it`, nothing was changed; empty the schema by hand and run it again with kuso-server stopped:

```bash
kubectl -n kuso scale deployment kuso-server --replicas=0
kubectl -n kuso exec -i kuso-postgres-1 -c postgres -- psql -U postgres -d kuso \
  -c 'DROP SCHEMA public CASCADE; CREATE SCHEMA public AUTHORIZATION kuso;'
gunzip -c dump.sql.gz | kubectl -n kuso exec -i kuso-postgres-1 -c postgres -- \
  psql -U postgres -d kuso -v ON_ERROR_STOP=1 --single-transaction -c 'SET ROLE kuso' -f -
kubectl -n kuso scale deployment kuso-server --replicas=1
```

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
3. Restore from the latest dump. Which way depends on whether Postgres still answers:
   - It answers (the `psql` query above returned rows): start kuso-server and restore through it.
     ```bash
     kubectl -n kuso scale deployment kuso-server --replicas=1
     kubectl -n kuso rollout status deployment/kuso-server
     kuso restore /backups/last-good.sql.gz
     ```
   - It doesn't: kuso-server stays unready until its database answers, so `rollout status` never finishes and `kuso login` and `kuso restore` get a 503. Follow [Rebuilding the control-plane database](#rebuilding-the-control-plane-database) instead.

If you're using external managed Postgres, point-in-time recovery from the provider is faster than a `kuso restore` — restore the cluster, then `kubectl rollout restart deployment/kuso-server`.

### Path C — the box is gone (disk failure, host loss)

You need a fresh `install.sh` run on a new box, then a `kuso restore` of the last good snapshot.

Download the newest dump, `state` archive and key bundle from the old bucket before anything else, and don't create the `kuso-postgres-backup` Secret by hand: step 4 brings it back with the rest of the state. With that Secret in place the cluster uploads its own dump and archive within an hour and overwrites today's `daily` and `weekly` slots, so it must not exist before step 3 has restored the database; a still-empty cluster would overwrite them with nothing. A different `KUSO_BACKUP_PREFIX` avoids that too.

1. Provision a new host. Point your DNS at it (or update DNS first and wait for propagation).
2. Run `install.sh` exactly as you did the first time. The installer is idempotent on a fresh box; it'll build a clean cluster.
3. Before letting any user log in, restore the database. `cp-key` is the control-plane backup key from your exported bundle. A dump over 900 KiB, which is most of them, travels through backup storage, so set that first; step 4 doesn't replace it:
   ```bash
   kuso login --api https://kuso.example.com -u admin -p '<password from install summary>'
   kuso backup settings set --bucket <bucket> --endpoint <url> --access-key-id <id> --secret-access-key <key>
   kuso restore daily-30.sql.gz --key-file cp-key
   ```
4. Restore the cluster state, before you create any project or addon by hand:
   ```bash
   kuso login --api https://kuso.example.com   # with your old account, the users are back
   kuso backup state restore daily-30.json.gz.enc --key-file cp-key --dry-run
   kuso backup state restore daily-30.json.gz.enc --key-file cp-key
   ```
   It creates what is missing and changes nothing that exists. Secrets the installer made, such as `kuso-server-secrets`, are listed as kept; replace one with `--overwrite kuso/<name>` if you want the old one. Addons come up empty, with their old passwords and backup keys. An addon that was itself a point-in-time restore comes up empty too, without running that restore again.
   Databases on the shared instance server get their role and database back, with the old password, within a minute or two of that server being ready; `kuso addon-backup list` works before that, a restore does not.
5. Restore each addon's data, databases on the shared server included:
   ```bash
   kuso addon-backup list <project> <addon>
   kuso addon-backup restore <project> <addon> <key> --confirm <addon> --skip-snapshot
   kuso addon-backup status <project> <addon>
   ```
   An addon with point-in-time recovery shows its old window; `kuso addon-backup pitr restore` brings it back into a new addon.
   Service volumes work the same way:
   ```bash
   kuso service volume backup list <project> <service> <volume>
   kuso service volume backup restore <project> <service> <volume> <key> --confirm <volume> --skip-snapshot --wait
   ```
   If the old backups are not listed (the archive was taken before kuso recorded who owns them, or the project was made by hand instead of restored), [adopt](#adopting-older-backups) them first.
   Retention does not touch the old backups until you adopt them, so nothing prunes them while an addon is still empty. Adopt once the data is back.
6. Bring back the images, which lived on the old box: `kuso registry backup restore --wait` if you [back them up](#image-registry), then `kuso registry rebuild --all --only-missing` for what is still missing.

`hack/dr-rehearsal.sh` runs steps 4 and 5 against throwaway containers.

### Adopting older backups

A re-created addon or environment of the same name is not shown what its predecessor left in the bucket, because it may belong to somebody else. kuso carries the backups over by itself when the same project reattaches a deleted addon, adds a deleted shared-server database again, or is brought back by a state restore. Otherwise an instance admin hands them over:

```bash
kuso api POST admin/backups/adopt -f project=<project> -f addon=<addon-cr-name> -f confirm=<project>/<addon-cr-name>
kuso api POST admin/backups/adopt -f project=<project> -f environment=<env-cr-name> -f confirm=<project>/<env-cr-name>
```

A database on the shared server gets the dumps of that database only. Adopting also puts the older backups under the addon's retention.

For warm-spare DR (faster than re-running install), point `kuso-postgres-conn` at managed Postgres with cross-region replication and snapshot the etcd / k3s state separately. Out of the box this isn't a one-button thing — you wire it up.

## Addon data

`kuso addon-backup` is the addon-data surface: `schedule` / `unschedule` set or drop a recurring dump to the cluster-wide S3 bucket (`kuso backup settings set` configures the bucket, i.e. the `kuso-backup-s3` Secret), `run` fires the scheduled backup now, `list` shows stored dumps, `restore` replays one, and `download` streams an on-demand dump straight to disk (postgres → `.sql.gz`, s3 → `.tar.gz`) with no S3 config needed. Scheduled dumps are encrypted with a per-addon key in the `<addon>-backup-key` Secret. The cluster state archive and `kuso backup keys export` both hold it; without it the dumps can't be decrypted. See `kuso addon-backup --help`. Snapshot the metadata DB **and** the addons on the same schedule — restoring one without the other is a guaranteed bad time.

HA Postgres addons (CNPG-backed `KusoAddon.spec.ha = true`) get the same scheduled `pg_dump` job, restore drills and point-in-time recovery, pointed at the `<addon>-rw` primary Service. See [ADDON_HA.md](ADDON_HA.md) for what a failover does to recovery.

### Each project's backups use their own key

The key in `kuso-backup-s3` can read and delete every project's dumps. Backup, restore and WAL-archive pods don't get it when kuso can mint something narrower: where the storage has an STS (AWS, MinIO), kuso asks it for a temporary key limited to the project's `<project>/` prefix, checks that it can't reach outside that prefix, writes it to `kuso-backup-s3-<project>` in the project's namespace and renews it at half its life (36 hours on AWS, 7 days elsewhere). A project switches over once its addons were re-rendered by an operator that passes the session token, which after an upgrade takes up to one reconcile (30 minutes). On AWS the key in `kuso-backup-s3` must be an IAM user allowed `sts:GetFederationToken`.

Storage without an STS (Cloudflare R2, Hetzner) keeps the bucket-wide key, and `kuso backup health` names the projects that still use it. For those, create a key limited to the prefix on the storage side and hand it to kuso: `kuso backup settings project-key policy <project>` prints the policy, `kuso backup settings project-key set <project>` stores the key. A key set this way wins over a minted one. If a minted key can't be renewed, kuso keeps it while it lasts and then puts the project back on the bucket-wide key, so backups keep running. `KUSO_BACKUP_SCOPED_KEYS=off` on kuso-server stops minting and does the same for every project.

### What an addon backup holds

| Kind | In the backup | Not in it |
| --- | --- | --- |
| Postgres | Every database on the addon (each under its own key), large objects, sequences, extra roles with their passwords, grants and settings, each database's `ALTER DATABASE ... SET` | Preload-library settings, `REVOKE`s on the database itself. External: only the database the connection string names. Without a superuser (HA, instance-shared) there are no extra roles to save, and a table with `FORCE ROW LEVEL SECURITY` fails the backup |
| MySQL | Every database on the addon (each under its own key), with routines, events, triggers, views, dumped as root | Users and grants |
| MongoDB | Every database, indexes, views, time series, users, custom roles | kuso's own user |
| Redis, Valkey | Every key in every database with its expiry, hash fields' own expiry, stream groups, functions, vector sets | `ACL` users and `CONFIG SET`, which a pod restart drops as well |
| S3 | Every bucket's current objects with their headers and `x-amz-meta-*`. Snapshots taken before this was added have no headers. Unchanged objects are stored once ([incremental](#s3-addon-snapshots-are-incremental)) | Object tags, older versions, bucket policies, lifecycle rules, MinIO users |
| ClickHouse | Every database with its tables, views and dictionaries, taken with the server's own `BACKUP`, plus users, roles, quotas, policies and functions made with SQL | Rows of `Set` and `Join` tables, data an external table engine only points at, `system` tables such as `query_log` |
| Redpanda | Every topic with its settings and records (keys, headers, timestamps), consumer groups' positions, the schema registry with its ids | Records of aborted transactions, the original offsets of a topic whose oldest records had expired, soft-deleted schemas, ACLs, broker settings |
| NATS | Every JetStream stream on disk with its messages, sequence numbers and consumers. Key-value and object buckets are streams | The messages of streams kept in memory (only their settings are saved), core NATS messages |
| RabbitMQ | Definitions: virtual hosts, users, permissions, policies, queues, exchanges, bindings | **The messages in the queues** |
| Meilisearch | Every index with its documents, vectors and settings, API keys, experimental features | The task history. Webhooks, network and chat settings are in the stored dump, but a restore doesn't apply them |
| Mailpit | Nothing. kuso has no backup for it | Everything |

A running RabbitMQ can only hand out messages by delivering them, which reorders them and marks them redelivered, and copying its files needs it stopped. So kuso saves what lets an app start again on an empty broker, and says so wherever it shows a RabbitMQ backup. Mailpit is a development inbox.

A per-database dump (`<stamp>.db-<name>.sql.gz`) goes back into the database of that name (`%`, `/`, `|`, `"` and `\` in a name are written `%25`, `%2F`, `%7C`, `%22` and `%5C`); Postgres creates it when it is missing. Roles are only made when missing, and only by a restore into the same addon: `--into` leaves the source's roles, grants and MongoDB users behind.

An editor may restore an addon's own backups into that addon when it belongs to a non-production environment (a project admin for any, see ROLES.md). Into another addon (`--into`), or into an external one, it takes a project admin: the data could be read there, and a dump can carry code that runs in the database it is restored into.

### Restoring over a database that has moved on (Postgres)

A dump drops and re-creates what it contains. If a migration has added a table, view or foreign key since, the restore can't drop the old table under it: it fails and changes nothing. If nothing depends on the old objects, the newer ones stay behind. `--replace` (a checkbox in the restore dialog) empties the database first, in the same transaction, so you get exactly the dump or no change at all. That covers large objects, publications, languages, foreign servers and the other objects outside a schema too, as long as the addon's role owns them. Extensions stay. `--into <empty addon>` is the other way out.

### Nightly restore tests

Off until an admin turns them on, with `kuso backup restore-tests on` or the switch in Settings, Backups. While they are off, `kuso needs` suggests it.

Each night between 04:00 and 08:00 UTC kuso takes the addon whose backup was tested longest ago, restores its newest backup into a throwaway copy, and deletes the copy again. Every kind with backups is covered, HA addons and databases on the shared server included. The copy takes the addon's CPU, memory and disk once more, next to the original, for as long as the restore runs. It goes on the node with the most free disk, and only where the disk stays under 80% and the CPU and memory pods reserve, and the memory in use, under 90%. If no node has that room, the addon is skipped and the next one gets the night; `kuso backup restore-tests` and the Backups page say which were skipped and why.

`kuso backup health` and Settings, Backups show the last result. A backup that can't be restored shows up in `kuso needs` and goes out as a failed backup notification. `error` means the test itself couldn't run, for example because the copy didn't start. `kuso backup restore-tests off` stops them.

`kuso needs` also says when the newest backup is under half the size of one from the last seven (and that one was over 10 MB). An emptied database makes a perfectly good small dump, and retention would go on to delete the last full one.

### Extensions and objects of another role (Postgres)

A restore runs as the addon's own user. On a newer addon, an HA one and an instance-shared one that user is no superuser, and two things need more:

- **An extension only a superuser may create** (`pg_stat_statements`, `postgres_fdw`, PostGIS). On a single-node addon kuso creates the dump's extensions as the superuser first, when the backup is signed with the addon's backup key, the extension goes into `public`, and `public` holds no functions or operators of the app yet. Otherwise the restore fails with `permission denied to create extension` and changes nothing.
- **A table or other object that belongs to another role**, such as one made with the superuser login. The restore fails with `must be owner of ...` or `must be able to SET ROLE ...` and changes nothing. With the second message the backup itself names the other role: restore it into an empty addon with `--into`, or change the owner as below and take a new backup.

A dump that uses an extension the target's Postgres image doesn't have can't be restored there at all, superuser or not. PlanetScale's `hypopg` is one: the restore fails with `extension "hypopg" is not available`. Drop the extension at the source and take a new dump, or restore into a Postgres that has it.

Fix the other two as the superuser and run the restore again:

```bash
# single node: <addon pod> is <project>-<addon>-0; HA: the primary, from `kubectl get cluster`
kubectl -n <namespace> exec -it <addon pod> -c postgres -- psql -U postgres -d <database>
CREATE EXTENSION pg_stat_statements SCHEMA public;
ALTER TABLE orders OWNER TO kuso;
```

An extension that is already there stays as it is.

### MySQL and MongoDB

A restore replaces every table or collection the dump holds and leaves the ones it doesn't. A MongoDB backup holds every database of the addon, so a restore replaces the collections of all of them; `--into` puts the source's own database under the destination's name and keeps the other names. Anything a later migration added is still there afterwards. For exactly the dump, restore into an empty addon with `--into`. Neither is atomic: a restore that dies halfway leaves part of the data, and running it again fixes it. A MySQL backup signs in as root, and so does a restore of a backup signed with the addon's backup key, so objects root defined come back with their definer (any other restore runs as the app user and makes it every definer), and the restore raises the server's `max_allowed_packet` to its 1G maximum for large rows (until the next restart). A backup with a row that could not be restored fails instead of uploading.

### Redis and Valkey

Scheduling, restoring and the pre-restore snapshot work as for the databases:

```bash
kuso addon-backup schedule <project> <addon> --schedule '0 3 * * *'
kuso addon-backup restore  <project> <addon> <key> --confirm <addon>
```

Both run with an append-only file, and that file is all they read at start, so copying an RDB into the volume does nothing. The restore loads the RDB in a private server of the same image, replays it into the addon as commands, and then rewrites the append-only file. Every key, in every database, and the functions are replaced. Stop the apps that write first. If the replay dies halfway the addon holds part of the data; run it again. The load container needs memory for the whole dataset. A backup is in the format of the engine that took it, so it doesn't restore into an addon of an older major version (a Valkey 9 backup into Valkey 8); that is refused before any key is touched. Restore drills are for Postgres only.

### ClickHouse, Redpanda, NATS, RabbitMQ and Meilisearch

These have no backup schedule until you turn one on, and `kuso backup health` shows them as unprotected until then. Scheduling, the copy saved before a restore, retention, encryption and adoption are the same as for the databases. A backup must be signed with the addon's key; an unsigned one is refused.

A restore puts back what the backup holds and leaves the rest. Stop the apps that write first. None of it is one transaction: if a restore stops halfway, its log says how far it got, and running it again finishes it.

- **ClickHouse.** Each table in the backup is dropped and loaded again. ClickHouse writes the backup to the backup pod and reads it back from there, so its own volume needs no extra room. The restore first checks that the server can reach the pod. With `--into`, users, roles, policies and functions stay behind, and the source's own database takes the destination's database name.
- **Redpanda.** Each topic in the backup is deleted, made again and filled. Stop every producer and consumer first: a producer that writes meanwhile makes the restore fail, and a running consumer keeps its group's position from being set. A restored partition starts at offset 0, so offsets differ from before where old records had already expired. Consumer groups are moved to the same record. Schemas get their old ids; if a subject already holds another schema under that version, the restore stops before it touches a topic. Redpanda's own snapshots need tiered storage and an enterprise licence, so kuso reads the topics over the Kafka protocol. A topic of very many tiny batches takes a while.
- **NATS.** Each stream in the backup is deleted and restored with the server's snapshot API, sequence numbers and consumers included. Works for an HA addon too.
- **RabbitMQ.** What is missing is made again. A queue or exchange that exists with other properties can't be changed, so the restore names it and changes nothing. The addon's own login keeps its current password. With `--into`, users and permissions stay behind.
- **Meilisearch.** Each index is built under a temporary name and swapped in when it is complete, so a search never sees half of one. The API keys come back with their old values; with `--into` they stay behind. Meilisearch writes its dump to its own volume first, so the backup pod runs on the addon's node, mounts that volume, and deletes the dump once it has a copy. A backup fails, and writes nothing, when the volume has less free space than the indexes take.

### S3

A restore copies the snapshot's objects into the bucket and overwrites those with the same name. Objects written after the snapshot stay, so the bucket ends up as the snapshot plus anything newer. For exactly the snapshot, restore into an empty s3 addon with `--into`.

### An addon deleted by mistake

A delete first puts the addon in the recycle bin for 48 hours by default: the addon stays in the cluster, stopped. Look there first:

```bash
kuso trash list <project>
kuso trash restore <project> addon/<addon>
```

While the addon is in the bin, `retained` doesn't list it and `reattach` is refused, because the addon still exists.

Once its time in the bin is up, or if it was deleted with `--now`, the addon itself is gone. Unless it was deleted with `--purge-data`, the data volume, the password and the backup key are kept. Bring the addon back over them:

```bash
kuso project addon retained <project>
kuso project addon reattach <project> <addon> --confirm <addon>
```

The Add addon dialog lists the same. kuso records the addon's settings when it is deleted, so it returns with the same engine version, size, database and backup schedule. Services have to subscribe again, public TCP stays off, and the older backups are listed again. Retention leaves those older backups alone until an instance admin [adopts](#adopting-older-backups) them, so they pile up in the bucket until then. It takes a project admin. An instance admin is needed for data left by an earlier project of the same name (deleting a project keeps its addons' data and settings the same way), and for an addon deleted before kuso recorded its settings, which also needs `--version` and comes back with the default backup schedule. An admin's reattach brings the older backups along too. With `--purge-data` there is nothing left to bring back; add the addon again, adopt its backups and restore one. The backup keys survive a purge: before kuso deletes the project's namespace it copies them into the `kuso` namespace (`kuso-archived-<key id>-backup-key`), and creating a project in that namespace again puts them back, so the re-added addon can read its old dumps.

### A connection Secret that was deleted

kuso puts it back within a minute or so with the password it had, from the addon's last deployment. To do it by hand, for any kind of addon:

```bash
kuso project addon repair-password <project> <addon>
```

If no copy of the password is left, Postgres, RabbitMQ, Redis, Valkey, ClickHouse, Meilisearch, NATS, S3 and a MySQL with its root credential get a new one, and the services using the addon restart. MongoDB, and a MySQL without its root credential, can't be opened without the old password; the command says so, and what is left is restoring a backup into another addon. A deleted addon whose Secret went too needs an instance admin and `reattach --kind … --version …`.

### Point-in-time recovery (Postgres)

Scheduled dumps bring back last night. Point-in-time recovery (PITR) brings back any second, such as the one before a bad `DELETE`. It covers Postgres 16, 17 and 18 addons that kuso runs, HA ones included ([what a failover means for it](ADDON_HA.md#operational-notes)). External and instance-shared databases are refused.

```bash
kuso addon-backup pitr enable  <project> <addon>
kuso addon-backup pitr status  <project> <addon>     # state and the restorable times
kuso addon-backup pitr restore <project> <addon> --to 2026-11-30T14:32:07Z --into db-restored --wait
kuso addon-backup pitr disable <project> <addon>
kuso addon-backup pitr purge <project> <addon>      # after disable: delete the archive
```

The same controls are on the addon's Backups tab.

**What enabling does.** kuso starts a small archiver pod (`<addon>-wal`) with a 2Gi spool volume. The database is not restarted. The archiver creates a `kuso_pitr` replication role, adds one `pg_hba.conf` line for it, and caps the WAL that a stalled archiver can pin (`max_slot_wal_keep_size`, a fifth of the volume). It streams WAL, uploads each finished segment encrypted with the addon's backup key, and takes a base backup a day. About once a minute it records how far everything is safely in the bucket; it closes the current WAL segment for that only when a transaction wrote something, so an idle database adds no segments. Backup storage must be configured first. Scheduled dumps keep running and are independent.

**Cost.** One pod, one 2Gi volume, a daily base backup (the compressed size of the database) and the WAL, kept for the addon's `retentionDays`. The newest base backup older than the cutoff is kept too, because the cutoff itself can't be restored without it.

**States.** `starting`: no base backup yet. `archiving`: working. `behind`: nothing has reached the bucket for 15 minutes while the database was up. `failed`: an error, named in the detail. `gap`: WAL was lost before it was archived. `behind`, a lasting `failed`, a new gap and an archive that can't be read three checks in a row show up in `kuso backup health` and send the backup alert. A stopped database is not an alert.

**Gaps.** If WAL is lost (the archiver was down past the cap, or an archived object disappeared from the bucket), kuso says so and starts again with a new base backup. `status` then lists two windows. Times between them can't be restored. Everything before the hole still can. Pointing the backup settings at another bucket is a gap too: a new archive starts there, and the old one is only readable while the settings point at the old bucket.

**Restoring.** A restore always creates a new addon and never writes to the source. The copy has the source's version, size, placement and database name, its own password and its own backup key, and PITR off. Its disk is the source's plus room for the archived WAL between the base backup and the target, which the restore unpacks next to the data; a restore that still runs short stops before downloading and says how much it needs. No service is subscribed to it; subscribe one, or copy rows across, after you have looked at the data. The restore checks every object's checksum and signature before Postgres sees it, and fails if a segment is missing or damaged. `status` on the new addon shows progress and the time of the last transaction it holds. Logical-replication subscriptions in the copy are disabled. When the data is in, the copy restarts once without the internet access the download needed; `status` says done after that. A copy of an HA addon is a single-node addon with the official Postgres image; indexes with an explicit language collation (`COLLATE "en_US"`) should be reindexed in it, because the two images sort text differently.

**Limits.** Times follow the database server's clock. Custom tablespaces are not supported: the base backup fails and says so. `max_slot_wal_keep_size` applies to every replication slot: while it is unset, enabling PITR sets it, which also caps WAL kept for your own logical slots, so a consumer that falls further behind than that loses its slot. Set your own value first and kuso leaves it alone, also when PITR is turned off. A restored addon keeps `spec.restoreFrom` for life; editing it by hand restarts the database. If its volume is lost it starts empty; the old restore does not run again. Export the backup keys (`kuso backup keys export`), because the archive is unreadable without them. Turning PITR off keeps what is already archived until PITR is turned on again (pruning runs in the archiver) or an admin purges the addon's backups.

### S3 addon snapshots are incremental

A run of an s3 addon copies only the objects that are new or changed since the last snapshot, by size, ETag and modification time. Unchanged ones are neither transferred nor stored again: the snapshot's index says which earlier folder holds them. Every snapshot you can see in the list restores completely. The backup bucket holds about the size of the addon's buckets plus what changed or was deleted during the retention period.

The first run after an upgrade copies everything once more, because an older full snapshot has no index to compare with. Older full snapshots still restore, and age out as before.

- **Retention** takes an expired snapshot off the list and then deletes the objects no other snapshot uses. The rest stays in that snapshot's folder for as long as a newer one lists it, so an old folder in the bucket doesn't mean retention is broken. The newest three snapshots of each bucket always stay.
- **Don't add a lifecycle rule** that deletes by age to the backup bucket: an object that never changes is stored once, on the day it was first backed up. `kuso backup health` warns about such a rule when the backup key may read the bucket's lifecycle rules (`s3:GetLifecycleConfiguration`); `expiry rule=unknown` means it may not. If something does remove stored objects, a restore says how many are missing before it touches anything, and the next run copies them again.
- **One stored copy.** An object that doesn't change isn't stored twice, so damage to it affects every snapshot that lists it. Turn on versioning at the storage provider if you want more than its own redundancy.
- The index is encrypted and signed with the addon's backup key, like a dump. Incremental snapshots are the folders named `.snap-<time>`. A kuso release from before this neither lists nor deletes those, so after a downgrade they wait, whole, for the newer release.
- Names starting with `.kuso-snapshot.` belong to kuso and are left out of a snapshot.

### How a backup or restore ended

`kuso addon-backup status <project> <addon> [job]` lists the addon's backup, restore and restore-test Jobs with their outcome, and says why one failed. A point-in-time restore is in the list of the addon it created; it is done when that database answers queries. Volumes have the same on `kuso service volume backup restore --wait`.

A restore that finishes or fails, and a manual backup or restore test that fails, also sends a notification (`backup.succeeded`, `backup.failed`). The text leaves out anything the database quoted from its rows; `status` shows the full message to those who may restore. Scheduled backups report through backup health instead, which also flags a schedule whose run is more than six hours overdue (server off at night, stalled CronJobs).

## Service volumes

```bash
kuso service volume backup enable  <project> <service> <volume>          # nightly, kept 14 days
kuso service volume backup status  <project> <service>
kuso service volume backup run     <project> <service> <volume> --wait   # now, no schedule needed
kuso service volume backup list    <project> <service> <volume>
kuso service volume backup restore <project> <service> <volume> <key> --into <new-volume> --wait
kuso service volume backup restore <project> <service> <volume> <key> --confirm <volume> --wait
```

The same controls are in the service's settings, under Volumes. Backup storage must be configured first (`kuso backup settings set`).

**What is stored.** One encrypted `.tar.gz` per run under `<project>/.volumes/<environment>/<volume>/`, streamed straight to the bucket, with owners, modes, links, sparse files, extended attributes and ACLs. Device nodes, sockets and `lost+found` are left out. A manifest beside it holds the checksum and a signature; an archive without its manifest is a run that failed, and is neither listed nor restored. Each environment has its own key, in the `<environment>-volumes-backup-key` Secret. `kuso backup keys export` and the cluster state archive both include it.

**Schedules are for production.** Previews, named environments and environment clones never inherit one. You can back up and restore any environment by hand with `--env`. A sleeping or stopped service is backed up too. Marketplace apps with volumes get a nightly schedule when the instance has backup storage; the install notes say which way it went.

**Consistency.** The copy is taken while the app runs. kuso checks whether any file changed meanwhile, tries up to three times to find a quiet moment, and otherwise marks the result `changed`. An embedded database (SQLite, LevelDB) in such a copy can be damaged. `--stop` (the `stopDuring` setting) stops the service for the copy and starts it again: a short outage each run, cut off after an hour. kuso-server does the stopping, so while it is down such a run waits, and a service it has already stopped stays stopped until it is back.

**Restoring.** Everything is verified before anything is unpacked: the checksum, and a signature that ties the archive to this volume.

- `--into <name>` makes a new volume and touches nothing in use. Mount it with `kuso service volume add <project> <service> <name> --mount <path>` once the restore is done. Run it again with the same name to overwrite an attempt.
- In place (`--confirm <volume>`) stops the service, saves the current files as a `pre-restore` backup (`--skip-snapshot` opts out), unpacks beside them and swaps. It needs free space for both copies. Until the swap, any failure leaves the volume as it was. If the swap itself is interrupted, the restored copy is in `.kuso-restore` and running the restore again finishes it. The service starts again whether the restore worked or not. If its pods don't stop within ten minutes the restore is dropped without running.

**Retention.** Each scheduled run deletes backups older than `retentionDays`, except the newest three of each kind (scheduled, manual, pre-restore). 0 keeps them forever.

**Deleting an environment** deletes its disks. The backups and their key stay. A new environment of the same name doesn't see them until an instance admin [adopts](#adopting-older-backups) them; until then `kuso api GET admin/backups/orphans` lists them as `.volumes/<environment>`.

**Health.** `kuso backup health` shows every production volume. One without a working backup is not healthy there; only a scheduled backup that fails sends the backup alert.

**Limits.** The copy needs the node that has the disk: with network storage that attaches to one node, a scheduled run that lands elsewhere waits and fails after six hours. A `ReadWriteOncePod` volume can only be backed up with the service stopped. There is no incremental copy; every run uploads the whole volume.

## Image registry

The images kuso builds live on one volume (`kuso-registry-data`). If it is lost, running pods keep going, but any restart, reschedule or wake from sleep fails with ImagePullBackOff. Back up the images that run:

```bash
kuso registry backup enable              # nightly at 02:30 UTC, kept 14 days
kuso registry backup run --wait          # now; needs no schedule
kuso registry backup status
kuso registry backup list
```

The same controls are in Settings → Backups. It is off until you turn it on, and backup storage must be configured first (`kuso backup settings set`).

**What is stored.** The images your environments and cron jobs run at that moment, plus one an environment is about to switch to. Older builds are not included, so after a restore you can roll back only to builds that were running when a backup was taken. Images from other registries are left out; they are not on this volume.

**Space and traffic.** Each layer is stored once under `.registry/<key id>/`, however many images and backups use it. A run uploads only the layers the bucket lacks. A run that is cut off keeps what it uploaded, and the next one carries on from there. An image that can't be read counts as a failed run, but the others are still backed up.

**Retention.** A run deletes backups older than `--retention-days` (0 keeps all), except the newest three. An image the registry has lost is taken over from the backup before, so the newest backup stays complete. A layer goes only when no remaining backup needs it, and never within two days of its upload. If a stored backup can't be read, nothing is deleted and the run says so.

**Encryption.** Everything is sealed with the key in the `kuso-images-backup-key` Secret. `kuso backup keys export` and the cluster state archive both include it. Without the key the backup can't be read, so export it again after you turn this on.

**Restoring.** On a rebuilt cluster, import the keys and restore the cluster state first.

```bash
kuso registry backup restore --dry-run        # what the registry has lost
kuso registry backup restore --wait -y        # the newest backup
kuso registry backup restore <snapshot> --project shop
```

A restore only adds what is missing. Every layer is checked against its digest on the way back. If a tag points at a newer build by now it stays there, and the restored image gets the tag `restored-<digest>`. Pods that couldn't pull their image start by themselves within a few minutes.

**Health.** `kuso backup health` shows it. A failed run is tried again every hour and sends the backup alert, as does a schedule that hasn't had a good run six hours after it was due. Leaving it off is not an alert.

**Load.** kuso-server copies the layers itself, one at a time, on the replica that holds the cluster lease. A first run of many images takes a while and uses that much upload bandwidth.

### Without a backup

Rebuild everything that runs from the in-cluster registry:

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
The `kuso-postgres-conn` Secret holds the password: CNPG creates the
`kuso` role from it at bootstrap (`bootstrap.initdb.secret`), and
kuso-server and the PgBouncer userlist read it. The
`kuso-postgres-dsn-stamp` Job only copies that same password into the
composed `dsn` key. It never reads anything else, so re-running it
can't fix a mismatch.

The password drifts when the Secret changes after bootstrap, for example
when it was deleted and `install.sh` minted a new one while the role
kept the old password.

Symptom: kuso-server logs `pq: password authentication failed for user "kuso"`.

Recovery: set the role's password to the one in the Secret, then restart
kuso-server. This changes neither the Cluster nor the Secret.

```bash
PASS=$(kubectl -n kuso get secret kuso-postgres-conn -o jsonpath='{.data.password}' | base64 -d)
PRIMARY=$(kubectl -n kuso get cluster kuso-postgres -o jsonpath='{.status.currentPrimary}')
kubectl -n kuso exec -i "$PRIMARY" -c postgres -- \
  psql -U postgres -v ON_ERROR_STOP=1 -v pass="$PASS" <<'SQL'
ALTER ROLE kuso PASSWORD :'pass';
SQL
kubectl -n kuso rollout restart deployment kuso-server
```

`password_encryption` is `md5` on this Cluster, so the new password is
stored the way PgBouncer expects. Don't re-apply `deploy/postgres.yaml`
from the repo to fix this: it carries `instances: 1` and a 10Gi volume,
and on an HA or resized install that drops the standbys and asks for a
smaller disk. `install.sh` rewrites both to the live values before it
applies the file.

## Rebuilding the control-plane database

If the Cluster itself is broken (failed bootstrap, data files that won't
start, primary stuck `Pending`), the fix is a fresh Cluster plus a
restore. **Deleting the Cluster deletes its data.** CNPG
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
kubectl -n kuso delete secret kuso-postgres-conn kuso-postgres-app --ignore-not-found
# 5. Re-run install.sh. It mints fresh credentials and CNPG bootstraps a
#    new, EMPTY Cluster.
# 6. The new database has no users or tokens yet: kuso-server seeds only
#    the admin account, with the password in kuso-admin-credentials.
kubectl -n kuso get secret kuso-admin-credentials -o jsonpath='{.data.password}' | base64 -d
kuso login --api https://kuso.example.com -u admin -p '<that password>'
# 7. Load the dump from step 1 (add --key-file <file> for an S3 dump):
kuso restore kuso-pre-rebuild.sql.gz
```

The control-plane backup runs daily at 23:00 UTC
(`deploy/postgres-backup.yaml`) and its bucket settings live in the
`kuso-postgres-backup` Secret, which this procedure keeps. If it runs
between steps 5 and 7, it uploads the empty database over that day's
slot. Do steps 5 to 7 in one sitting, away from 23:00 UTC.

Check the restore (log in, `kuso get projects`, spot-check row counts)
before you clean up. Only then delete the retained PVs from step 2 with
`kubectl delete pv <name>` (on local-path, also remove the directory it
names). Recovering straight from a retained PV without a dump needs a
CNPG `bootstrap.recovery` or `pg_basebackup` setup that this runbook does
not cover.

## What we don't do (and probably won't)

- **Continuous WAL streaming of the control-plane database.** Addons have it (see above); the metadata DB does not. Daily snapshots with 30-day retention are the recommended baseline, or a managed Postgres with its own point-in-time recovery.
- **Automatic restore.** Every restore is a destructive operation; we want the human in the loop.
- **Cross-region active/active control plane.** Out of scope. Point at a managed Postgres with cross-region replication if you need it; for k8s state use the cluster state archive or datastore snapshots.

## Moving a Postgres to a newer major, a bigger disk or HA

```
kuso project addon upgrade <project> <addon> --to 17 --into <new> --wait
kuso project addon upgrade <project> <addon> --into <new> --storage-size 100Gi --wait
kuso project addon upgrade <project> <addon> --into <new> --ha --wait
kuso project addon upgrade status <project> <addon>
kuso project addon upgrade switch <project> <addon> --wait
kuso project addon upgrade rollback <project> <addon> --wait
```

The same steps are on the addon's Settings tab. Covers single-node Postgres 16 to 18 that kuso runs. The new addon can be an HA cluster; [ADDON_HA.md](ADDON_HA.md) has the limits of that.

**Copy.** Creates a new addon with the source's settings (size, disk, tier, TLS, pooler, placement, backup schedule, variant, database name) and its own password, then pipes `pg_dump` into it and compares the two: exact rows per table, every sequence, and counts of tables, indexes, constraints, triggers, functions and large objects. The source keeps serving. No service mounts the copy. Run the command again to copy again.

**Switch.** Makes the source read-only and drops its connections, copies it again, compares, then moves every service and cron of the project: subscriptions and `${{ addon.KEY }}` references. Services that mounted every addon get an explicit list. Writes fail from the first step until each service has restarted, so the copy time is the outage. If the final copy fails or differs in any row, the source becomes writable again and nothing moves. If the server restarts midway it carries on; if the new addon is deleted midway the source becomes writable; if the source is deleted while services move, the rest move to the new addon and there is no rollback.

The switch is refused while an environment has its own copy of the addon (staging clones, PR previews), pins a variable to it, or shares it next to its own copies of other addons. Those environments pair with the addon by name and would end up on production's new one. Delete them, switch, create them again.

**Rollback.** Makes the source writable and moves every service back. What was written to the new addon since the switch stays there and is not copied back. Copying or switching again erases it, so both need `--confirm-replace <new>` and store a backup of it first; nothing is replaced when that backup fails. `--skip-snapshot` does without, which a new addon with no backup schedule needs. Delete the source when you no longer need this.

**Not copied:** extra roles and grants, `ALTER DATABASE`/`ALTER ROLE` settings, other databases on the same addon (the copy refuses), logical replication subscriptions, point-in-time recovery, the public TCP endpoint. `kuso.yml` still names the old addon: change it, or the next apply adds the old reference back.

## PITR archive after turning it off

Retention runs in the archiver, so disabling point-in-time recovery also stops pruning: base backups stay in the bucket. `kuso addon-backup pitr purge` deletes the addon's whole archive. Project admins only, refused while archiving is on or a restore still reads it. Scheduled dumps and a deleted same-name predecessor's archive are not touched.
