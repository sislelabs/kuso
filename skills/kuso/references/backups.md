# Backups, restore, point-in-time recovery

## Backups — addon data and control plane

```bash
# On-demand dump straight to your disk — no S3 config needed (project admin: the dump holds secret values).
# postgres → .sql.gz, s3 → .tar.gz; other kinds not supported.
kuso addon-backup download <p> <addon> [--file dump.sql.gz] [--force]

# Scheduled dumps to the cluster-wide S3 bucket:
kuso addon-backup schedule <p> <addon> --schedule '0 3 * * *' --retention 14
kuso addon-backup list <p> <addon>                 # stored dumps
kuso addon-backup run <p> <addon> --wait           # take a scheduled-style dump now and block until it ends
kuso addon-backup download <p> <addon> --key <s3-key>   # fetch a stored dump (admin)
kuso addon-backup restore <p> <addon> <s3-key> --confirm <target> --wait   # in-place or --into <sibling>; overwrites the target
                                                   # every kind but mailpit; --replace (postgres) drops objects newer than the dump first
kuso addon-backup status <p> <addon> [job]         # recent backup/restore/drill jobs, or one with its failure reason
kuso project addon retained <p>                    # deleted addons whose data was kept
kuso project addon reattach <p> <addon> --confirm <addon>   # bring one back over its data
kuso addon-backup adopt <p> <addon> --yes          # (admin) after a reinstall: give the addon the backups an earlier one of that name left

# clickhouse, redpanda, nats, rabbitmq and meilisearch have no schedule until you set one.
# A rabbitmq backup holds definitions (queues, users, policies), NOT messages.
# Stop producers and consumers before restoring redpanda. Memory-only NATS streams come back empty.

# Point-in-time recovery: Postgres 16-18, HA too. Enabling never restarts the
# DB. Restore always creates a NEW single-node addon; nothing is subscribed to
# it. On HA a failover leaves a gap until the next base backup.
kuso addon-backup pitr enable|disable|status <p> <addon>
kuso addon-backup pitr restore <p> <addon> --to 2026-11-30T14:32:07Z --into <new> --wait

# The S3 bucket + health for all of the above (admin):
kuso backup settings get
kuso backup settings set --bucket ... --endpoint ... --access-key-id ...
kuso backup health                                  # are backups actually landing?
kuso registry backup enable|status|run --wait|list  # (admin) copy the images that run to the backup bucket
kuso registry backup restore --dry-run              # which images the registry has lost; without --dry-run it brings them back
kuso backup --file kuso-backup-$(date +%s).sql.gz # control-plane DB dump
```

## External-DB backups — PlanetScale / Neon / Supabase / RDS

When your addon is `external` (BYO managed Postgres via `spec.external.secretName`; create one with `kuso project addon connect-external <p> <name> --kind postgres --secret <secret>` or `--set DATABASE_URL=…`), kuso renders a `pg_dump` CronJob that snapshots to the cluster-wide S3 bucket:

```yaml
apiVersion: application.kuso.sislelabs.com/v1alpha1
kind: KusoAddon
spec:
  project: shop
  kind: postgres
  external:
    secretName: shop-external-db   # user creates this Secret with DATABASE_URL
  backup:
    schedule: "0 3 * * *"
    retentionDays: 14
```

The user must create the source Secret with `DATABASE_URL=postgres://...` and configure the S3 bucket (`kuso backup settings set`, or Settings → Backups in the UI). Without it, the CronJob installs but every run fails — `kuso addon-backup list` and `kuso backup health` will tell you. Uses `pg_dump --no-owner --no-acl`, which is what managed providers recommend.

## Service volumes

```bash
kuso service volume backup status <p> <s>
kuso service volume backup enable <p> <s> <vol> --schedule '30 2 * * *' --retention 14
kuso service volume backup run <p> <s> <vol> --wait
kuso service volume backup list <p> <s> <vol>
kuso service volume backup restore <p> <s> <vol> <key> --into <new-vol> --wait
```

- `--into` touches nothing in use. In place (`--confirm <vol>`) stops the service and replaces every file; only when the user asked.
- A live copy marked `changed` may hold a torn SQLite file; `--stop` gives a clean one (brief outage).
- `kuso addon-backup` does not cover service volumes.
