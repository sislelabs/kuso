# Log table partitioning

`LogLine` (the pod-log search index) is the largest write-volume
table in the kuso control-plane DB. A 10 line/sec/pod workload on
100 pods writes ~8.6M rows/day; with the default 7-day retention
(`KUSO_LOG_RETENTION_DAYS`) that's ~60M rows of working set. Routine retention prune (a chunked
`DELETE WHERE ts < ?`) keeps the table healthy, but each chunk still
holds short writer locks that contend with the logship inserter.

For installs that push past the default volume — a hundred chatty
services, a long-retention requirement, or both — declarative
partitioning by day moves prune from "delete 50k rows / repeat" to
"`DROP PARTITION`" — O(1), no lock contention.

## Size budget

Retention is by time, so it doesn't bound size. The control-plane
Postgres volume is 10Gi by default, and at ~820 bytes per stored line
(heap plus indexes) a week at ~21 lines/s cluster-wide fills it. The
log shipper also keeps the table under a byte budget:

- `KUSO_LOG_MAX_BYTES` (bytes or a quantity such as `4Gi`; `0` turns
  it off). The default is 40% of the `kuso-postgres` volume, read from
  the CNPG Cluster (`KUSO_DB_VOLUME_BYTES` overrides it), or 4Gi when
  the size can't be read.
- Every 5 minutes it estimates the bytes held by live rows. Over
  budget, it deletes the oldest lines down to 90% of the budget, at
  most 200k rows and 60s per run, in 5k-row transactions on the direct
  connection. A cluster that upgrades already over budget catches up
  over several runs.
- A DELETE frees space for reuse but doesn't shrink the files. When the
  database passes 80% of the volume it sends a `platform.unhealthy`
  notification for `control-plane-db`. Above 90%, if the log table has
  less than 10% reusable space, it stops storing logs until usage drops,
  so auth and the API keep working. To get the space back, run
  `VACUUM FULL "LogLine"` in a maintenance window (it locks the table)
  or switch to partitioning below, which frees space when a day is
  dropped.

## Sizing for a target

A stored line costs about 820 bytes: 770 measured on 3M lines, plus 52
for the per-environment index. Longer lines cost more. History is the budget divided by that and by the cluster-wide line
rate. With the defaults (10Gi volume, 4Gi budget):

| Lines/s, cluster-wide | History kept | Volume for 7 days |
| --- | --- | --- |
| 10 | 6 days | 12Gi |
| 30 | 2 days | 35Gi |
| 100 | 15 hours | 116Gi |
| 500 (the ingest cap) | 3 hours | 580Gi |

The last column is `lines/s x 604800 x 820 / 0.4`, which leaves the other
60% of the volume for the other tables, WAL and bloat. Growing the volume
raises the default budget with it. Two cheaper levers:

- `KUSO_LOG_SEARCH_INDEX=none` drops the substring index, about 310 bytes
  a line, for roughly 1.6x the history. Substring search then scans.
- `KUSO_LOG_RETENTION_WARN_HOURS` sets how little history raises the
  `log-retention` alarm (24 hours by default). If the rate only supports a
  few hours, send the logs to a drain and lower it.

The 20Gi registry volume is the other size to check before a cluster
grows. It keeps the last 5 images per service, so 500 services with 5
images each have 8 MB per image to live in. Allow
`services x 5 x new bytes per build` (layers shared between builds are
stored once), and add room for the build cache. Set it when you install,
with `KUSO_REGISTRY_STORAGE=100Gi`: both volumes need a StorageClass that
can expand to grow in place, and k3s's default local-path can't. local-path
does not enforce the size either, so past it the registry fills the node's
disk.

| Services | Unique MB per image | Registry volume |
| --- | --- | --- |
| 20 | 150 | 20Gi |
| 100 | 150 | 100Gi |
| 500 | 150 | 500Gi |

## When to turn it on

- You're writing > 10M log rows / day.
- Daily cleanup is showing up as slow in `pg_stat_statements`.
- You want > 7 day retention without your `LogLine` table climbing
  past 50 GB.

If none of these apply, leave it off. The default chunked DELETE is
the right tool for small/medium installs and avoids the migration
risk.

## How to turn it on

1. Pick a maintenance window. The migration holds an exclusive lock
   on the legacy `LogLine` table for the rename phase (sub-second);
   the copy phase runs in 100k-row batches outside the lock but does
   write enough WAL to slow concurrent writers noticeably on a busy
   install. Plan ~15-30 min for a 50 GB table on a c2 cnpg cluster.
   Until the copy is done, log search misses the lines it hasn't
   reached, the newest ones last. If the server restarts or the leader
   changes, the next leader resumes the copy where it stopped.

2. Set the env on the kuso-server Deployment:

   ```bash
   kubectl -n kuso set env deployment/kuso-server \
     KUSO_LOG_PARTITIONING=true
   ```

3. The next leader replica picks up the flag and runs
   `MigrateLogLineToPartitioned` once. Tail the logs:

   ```bash
   kubectl -n kuso logs -l app.kubernetes.io/name=kuso-server -f \
     | grep log-partition
   ```

   You should see, in order:
   - `log-partition: starting migration to partitioned LogLine`
   - `log-partition: renamed LogLine → LogLine_legacy`
   - one or more `log-partition: copy progress rows=…` lines
   - `log-partition: migration complete totalRows=N`

4. After the migration completes the daily cleanup tick takes over.
   It runs at boot and every 24h thereafter:
   - Provisions the next 3 daily partitions so writes never hit
     "no partition for row" at the midnight boundary. If this pass
     doesn't run, the log writer creates a missing day itself.
   - Drops every partition whose end-of-day is past the configured
     retention window (`KUSO_LOG_RETENTION_DAYS`, default 7 days).

## Rollback

If something goes wrong during the migration (e.g. disk fills during
the copy phase), the legacy table is renamed to `LogLine_legacy` and
still holds every row (it is only dropped once the copy finishes).
Fix the cause and restart the server to finish the copy. The server
logs a warning at every start while `LogLine_legacy` exists and
`KUSO_LOG_PARTITIONING` is off. To go back instead (this drops the lines
written since the migration started):

```sql
DROP TABLE "LogLine" CASCADE;          -- drops the partial partitioned
ALTER TABLE "LogLine_legacy" RENAME TO "LogLine";
```

…then unset `KUSO_LOG_PARTITIONING` and roll the deployment. The
chunked DELETE prune resumes immediately. The migration dropped the
legacy table's secondary indexes; the restart rebuilds them
(`schema.sql` plus the deferred-index build), which takes a while on
a large table.

## What's preserved

- `id` column stays a globally-unique BIGSERIAL across partitions.
- The error-scan watermark (`WHERE id > ?`) keeps working — partition
  boundaries don't affect id ordering for sequential reads.
- `pg_trgm` GIN index over `line` propagates to every child partition,
  so alert engine `ILIKE '%query%'` performance is unchanged.
- All current readers (search, alerts, error-scan) work against the
  partitioned parent with no code changes.

## What changes for queries

Nothing for application code. The Postgres planner fans out
`SELECT ... FROM "LogLine" WHERE …` across child partitions
transparently. The `(ts >= ? AND ts < ?)` filter in `SearchLogs`
becomes a partition-pruning win: only partitions whose range
overlaps the time window are scanned.
