# HA addons

`KusoAddon.spec.ha = true` switches an addon from "single-node
StatefulSet" to a replicated, failover-capable variant. As of v0.10:

| Engine | HA implementation | Replicas | Failover |
|---|---|---|---|
| postgres | CloudNativePG Cluster | 3 | automatic, ~30s |
| redis | Sentinel quorum (3 Redis + 3 Sentinel) behind `<addon>-primary` | 3 + 3 + 2 proxies | automatic, ~5s; a stopped master hands over first (see Redis below) |
| nats | Clustered JetStream | 3 | automatic; **streams must be created with `--replicas 3`** for HA writes |
| clickhouse, mailpit, meilisearch, s3 | (ignored — single-node) | — | — |
| valkey, mongodb, mysql, rabbitmq, redpanda | (rejected — `ha: true` returns 400) | — | — |

This page is about the **postgres** path. CNPG is a one-shot operator
install. `hack/install.sh` installs it (the bundled control-plane
Postgres is itself a CNPG Cluster), but kuso doesn't manage or upgrade
the CNPG operator after that.

JetStream stores up to 90% of a NATS addon's disk (`storageSize`), HA or
not, and refuses publishes past that. An addon with a 1Gi disk stores 1 GB.

## Prerequisites

`hack/install.sh` installs CNPG for you (skipped if the CRD already
exists). On a cluster set up another way, install it once:

```bash
kubectl apply --server-side -f https://raw.githubusercontent.com/cloudnative-pg/cloudnative-pg/release-1.30/releases/cnpg-1.30.1.yaml
```

That registers the `Cluster`, `Backup`, `Pooler`, etc. CRDs and
deploys the operator to `cnpg-system`. ~150 MB image, ~64 Mi steady
state, no per-namespace footprint.

Verify with:

```bash
kubectl get crd clusters.postgresql.cnpg.io
kubectl -n cnpg-system get pod
```

Both should be present + Ready.

## Enabling HA on an addon

Set `ha: true` on the addon when you create it:
`kuso project addon add <project> <name> --kind postgres --ha`, or the UI:
Add addon → "High availability (multi-replica + anti-affinity)".

A KusoAddon applied with kubectl needs the labels kuso-server would set,
or `kuso get addons` and the UI don't list it:

```yaml
apiVersion: application.kuso.sislelabs.com/v1alpha1
kind: KusoAddon
metadata:
  name: my-project-pg
  labels:
    kuso.sislelabs.com/project: my-project
    kuso.sislelabs.com/addon: pg
    kuso.sislelabs.com/addon-kind: postgres
spec:
  project: my-project
  kind: postgres
  size: medium
  ha: true
```

From the operator's side what changes:

- Single `StatefulSet` is replaced with a CNPG `Cluster` resource.
- 3 Postgres pods spin up (~60s on warm caches, ~3 min on cold).
- A `<addon>-rw` Service routes to the primary; `<addon>-ro` fans
  out to standbys.
- Our `<addon>-conn` Secret keeps the **same key set** —
  `DATABASE_URL` continues to point at the writable endpoint, so
  consumer services don't need a code change.
- The `READONLY_DATABASE_URL` key is added for apps that want to
  send read traffic to a replica.

## Operational notes

**Single-node clusters.** CNPG defaults to pod anti-affinity per
node — on a single-node cluster the 2nd and 3rd replicas will hang
in `Pending`. For dev / staging accept the SPOF with
`spec.singleNode: true` (the CR field, or `singleNode: true` on the addon in kuso.yml; no CLI flag or UI toggle):

```yaml
spec:
  ha: true
  singleNode: true   # 3 replicas may colocate on the same node
```

**Failover.** Primary loss takes ~30s to detect + promote a standby.
Apps using a long-lived connection pool see `connection reset`
during the switchover. Use a driver retry policy
(`pgx.WithReconnectOnError` / pgbouncer / your ORM's "retry on
disconnect") to ride through cleanly. Apps that already do per-
request connection acquisition won't notice.

**Backups.** The normal kuso `pg_dump` cronjob runs in HA mode too
(when `spec.backup.schedule` is set), dumping from the `<addon>-rw`
Service. For physical backups / PITR, CNPG ships its own `Backup` CRD
that uses `barman-cloud-backup` to S3 / GCS; configure it out-of-band:

```yaml
apiVersion: postgresql.cnpg.io/v1
kind: ScheduledBackup
metadata:
  name: my-project-pg-daily
  namespace: my-project
spec:
  schedule: "0 2 * * *"
  cluster:
    name: my-project-pg
```

(Native plumbing for ScheduledBackup via KusoAddon.spec.backup is
on the roadmap; not in v0.10.)

**Storage.** Each replica gets its own PVC, sized via the same
`size: tiny|small|medium|large` mapping used by single-node addons (5/5/20/100
GiB). With 3 replicas your storage cost triples — plan accordingly.

**Switching from non-HA to HA on an existing addon.** The server
**refuses** flipping `ha` on a live addon (409): the single-node
StatefulSet uses a different storage layout from CNPG's per-replica
PVCs, so the flip would bootstrap an empty DB. Recommended flow:

1. `kuso addon-backup run my-project pg` (or `kuso addon-backup list`
   for the S3-scheduled dumps; `download` for a local copy).
2. Create a new addon with `--ha`, e.g.
   `kuso project addon add my-project pg-ha --kind postgres --ha`.
3. Restore into it:
   `kuso addon-backup restore my-project pg <s3-key> --into pg-ha --confirm pg-ha`
   (or replay a downloaded dump with `psql` via `kuso db connect`).
4. Repoint dependent services at the new addon (`kuso project addon
   subscribe` / update their `${{ }}` refs) and redeploy; the host is
   now `<addon>-rw`.

We'll automate this in a future kuso version. Until then, treat the
choice as install-time.

## Redis

Three Redis pods, three Sentinels and `<addon>-primary`, an HAProxy
that sends connections only to the pod reporting `role:master`.
`REDIS_URL` and `REDIS_HOST` point at `<addon>-primary`;
`REDIS_SENTINEL_URL` is there for clients that speak Sentinel.

- **Losing the master** (node gone, pod killed): Sentinel promotes a
  replica after 5s. Writes in between fail. The proxy closes its
  connections to the old master, so clients reconnect to the new one.
  When the old pod comes back it joins the new master as a replica.
- **Stopping the master** (drain, roll, image update, pod delete):
  the pod hands over first. It pauses writes, waits for the replicas
  to catch up and asks Sentinel to fail over, so no acknowledged write
  is lost. Clients see a pause of a second or two. Sentinel prefers the
  highest-numbered pod, which a roll replaces first, so a roll fails
  over at most twice and leaves the master on an updated pod.

Addons created before `<addon>-primary` existed had `REDIS_URL` on pod 0,
which stops being the master after the first failover; writes then
fail with `READONLY`. The conn Secret moves to `<addon>-primary` once
its proxy is ready (the operator's next reconcile, within 30 minutes of
the upgrade). Services read it at start, so redeploy them once.

## When NOT to use ha

- Single-node clusters where you don't care about replication.
  Cheaper to keep `ha: false` + take a daily backup.
- Tiny apps (< 100 RPS to the DB). The 3× replica overhead isn't
  worth it.
- Cost-sensitive deployments (3 PVCs, 3 pod-CPUs, full sync
  replication overhead).

For low-traffic projects the default `ha: false` is the right call —
one StatefulSet, one PVC, one process. HA is for production
workloads where a 30-second failover is the difference between
"users noticed" and "they didn't" — and for anyone who'd otherwise
leave kuso for a managed Postgres and wants one less reason to.
