# HA addons

`KusoAddon.spec.ha = true` switches an addon from "single-node
StatefulSet" to a replicated, failover-capable variant. As of v0.10:

| Engine | HA implementation | Replicas | Failover |
|---|---|---|---|
| postgres | CloudNativePG Cluster | 3 | automatic: ~30s after the primary's pod is lost, 70 to 90s after its node is; [synchronous replication](#synchronous-replication-postgres) is opt-in |
| redis | Sentinel quorum (3 Redis + 3 Sentinel) behind `<addon>-primary` | 3 + 3 + 2 proxies | automatic: 10 to 15s, up to 45s with errors after a lost node; a stopped master hands over first (see Redis below) |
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
kubectl apply --server-side -f https://raw.githubusercontent.com/cloudnative-pg/cloudnative-pg/release-1.30/releases/cnpg-1.30.3.yaml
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
- With `--pooler`, `POOLER_URL` uses port 5432 (CNPG's PgBouncer), not
  the 6432 of a single-node addon. Two pooler pods run, so losing a node
  doesn't take the pooler with it (one with `singleNode`). `--pool-size`
  is split between them.

### Connection pooler

`POOLER_URL` goes through PgBouncer in transaction mode, on HA and
single-node addons alike. PgBouncer ignores `search_path`,
`statement_timeout` and `idle_in_transaction_session_timeout` when they
come as startup parameters (`?options=` or driver settings). An app that
picks its schema by `search_path` therefore gets the default schema. Set
it on the role instead (`ALTER ROLE kuso SET search_path = app`), qualify
the names, or use `DATABASE_URL`.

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

**Failover.** The CNPG operator promotes a standby about 30s after the
primary's pod is lost. When the whole node goes dark it takes 70 to 90s,
because Kubernetes needs 40s of silence to declare a node dead. Both need the
operator itself to be running. It is
one pod in `cnpg-system`. If it was on the node that died, kuso moves it
to another node first and writes fail for 3 to 4 minutes; if the only
kuso-server pod was on that node as well, it takes more than 5. A second
operator pod on another node avoids the wait:

```bash
kubectl -n cnpg-system scale deploy/cnpg-controller-manager --replicas=2
```

Replication is asynchronous unless you turn on
[synchronous replication](#synchronous-replication-postgres): a commit
returns before a standby has it, so when the primary's node dies, the
commits of its last moments can be lost.

Apps using a long-lived connection pool see `connection reset`
during the switchover. Retry failed queries on a fresh connection (most
pools and ORMs have a setting for it; pgx's pool opens a new connection
by itself, but the failed query is yours to repeat). Apps that already do
per-request connection acquisition won't notice.

**Backups.** The scheduled `pg_dump`, restores and restore drills work as on a
single-node addon, against the `<addon>-rw` Service. For a drill, kuso makes the
scratch database (and any extension only a superuser may create) on the primary
first, since the addon's own user can't. The nightly
[restore test](BACKUP_RESTORE.md#nightly-restore-tests) covers HA addons too.

**Point-in-time recovery.** `kuso addon-backup pitr enable` works on an HA addon
running Postgres 16 to 18; see [BACKUP_RESTORE.md](BACKUP_RESTORE.md). The
database doesn't restart. What differs from a single node:

- The archiver streams from `<addon>-rw`, so it follows the primary. A failover
  or switchover puts the server on a new timeline, and the archiver starts a new
  archive with a new base backup. Times from up to a minute before the failover
  until the end of that base backup can't be restored; `pitr status` lists the two windows and backup
  health reports the gap. A rolling image update is a switchover, so it leaves
  such a gap too.
- A restore makes a **single-node** addon. Once you have looked at the data, move
  it into a new HA addon with `kuso project addon upgrade ... --ha`.
- While it is on, CloudNativePG keeps a password for the `postgres` superuser in
  `<addon>-superuser`. The archiver uses it to set up its replication role. No
  app gets it, and turning recovery off removes it.
- kuso does not use CloudNativePG's own object storage backups. The built-in
  ones are deprecated and end with version 1.31, and the replacement is a
  separate plugin.

**TLS.** CloudNativePG serves TLS with a certificate of its own CA, always.
`--tls require` makes the connection URLs (the pooler's and the read-only one
too) ask for it. Changing it doesn't restart the database; services pick up the
new URL when they restart. As on a single node, default node-postgres rejects the
certificate, and plaintext connections are still accepted.

**Storage.** Each replica gets its own PVC, sized via the same
`size: tiny|small|medium|large` mapping used by single-node addons (5/5/20/100
GiB). With 3 replicas your storage cost triples — plan accordingly.

**Switching from non-HA to HA on an existing addon.** The server refuses
flipping `ha` on a live addon (409): the single-node StatefulSet uses another
storage layout, so the flip would start with an empty database. Copy it into a
new HA addon instead:

```bash
kuso project addon upgrade my-project pg --into pg-ha --ha --wait
kuso project addon upgrade switch my-project pg --wait
kuso project addon upgrade rollback my-project pg --wait   # if you want to go back
```

The addon's Settings tab has the same. The copy starts once all three servers
are up, and it is compared with the original row by row. Services move only
when you switch, and the old addon stays, read-only, for a rollback. Writes
fail during the switch, for as long as the copy takes. See
[Moving a Postgres](BACKUP_RESTORE.md#moving-a-postgres-to-a-newer-major-a-bigger-disk-or-ha)
for what is not copied. Three more limits apply here:

- PostGIS isn't in CloudNativePG's image, so an addon that uses it can't move.
  pgvector is.
- CloudNativePG removes `pg_stat_statements` from its databases, so the new addon
  doesn't have it. If a view or function of yours uses it, drop that first; the
  copy is refused until then.
- A table with `FORCE ROW LEVEL SECURITY` makes the comparison fail, because the
  new addon's user is no superuser and doesn't see every row. Nothing moves then.

Going back from HA to a single node is still a backup and a restore with
`--into`.

## Synchronous replication (Postgres)

```bash
kuso project addon update my-project pg-ha --sync-replication required   # or preferred, off
```

Also in the addon's Settings tab, as `syncReplication` in kuso.yml, and as
`--sync-replication` on `addon add`. Changing it restarts nothing.

By default a commit returns as soon as the primary has it. With synchronous
replication it returns once one of the two standbys has it too, so a failover
loses no commit the app was told had succeeded.

| | Losing the primary | One standby down | Both standbys down |
| --- | --- | --- | --- |
| `off` (default) | can lose the last moments | no effect | no effect |
| `preferred` | loses nothing while a standby was up | no effect | **writes go on without a copy**; losing the primary then loses data |
| `required` | loses nothing | no effect | **writes wait** until a standby is back; reads work |

The price is a network round trip and a disk write on a standby for every commit.
It hurts apps that commit many small transactions one after another, and hardly
matters for reads or large transactions.

With `required`, a failover also happens only when the operator can tell that the
standby it promotes has every acknowledged commit. If the primary and a standby
are lost together, it may wait for one of them instead of promoting the last
server, and the database is down until then. `kubectl cnpg promote <addon>
<pod>` forces it and accepts the loss.

Take `preferred` if the app must stay up, `required` if a lost commit is worse
than an outage. An application that waits on a commit when both standbys are gone
shows it as queries that hang, not as errors. If it gives up and
cancels the commit, the primary still has it: check before you repeat the write.

## Redis

Three Redis pods, three Sentinels and `<addon>-primary`, an HAProxy
that sends connections only to the pod reporting `role:master`.
`REDIS_URL` and `REDIS_HOST` point at `<addon>-primary`;
`REDIS_SENTINEL_URL` is there for clients that speak Sentinel.

- **Losing the master** (node gone, pod killed): Sentinel promotes a
  replica after 5s and writes work again after 10 to 15s. Writes in
  between fail. The proxy closes its connections to the old master, so
  clients reconnect to the new one. When the old pod comes back it joins
  the new master as a replica.
- **When the lost node also ran one of the two proxies**, about every
  second new connection hangs until that proxy is taken out. kuso-server
  does that after about 6s without an answer, at most once per addon in
  5 minutes. If the lost node also ran
  the kuso-server that watches the proxies, it takes until Kubernetes
  declares the node dead, 40 to 45s after the loss. Set a connect timeout
  of a second or two and retry; a retry usually reaches the other proxy. Clients that speak
  Sentinel (`REDIS_SENTINEL_URL`) don't go through the proxies.
- **A second loss within about 6 minutes of the first** takes about a
  minute to recover from: until then the Sentinels still count the dead
  one, and the first vote fails.
- **Stopping the master** (drain, roll, image update, pod delete):
  the pod hands over first. It pauses writes, waits for the replicas
  to catch up and asks Sentinel to fail over, so no acknowledged write
  is lost. Clients see a pause of 3 to 10 seconds. Sentinel prefers the
  highest-numbered pod, which a roll replaces first, so a roll fails
  over at most twice and leaves the master on an updated pod.
- **A replica counts only once it has synced.** Until then it isn't
  Ready and Sentinel won't promote it, so a roll waits for each new pod
  to copy the data. The larger the dataset, the longer the roll.
- **After a full stop** all pods start at once and sync from the last
  master. If that pod doesn't come back, another one is promoted after
  about 3 minutes, since the missing disk may hold newer writes.
- **Losing two pods at once, the master among them** (easy on two
  nodes): the remaining copy is kept, but no Sentinel promotes it. Do it
  by hand, on the pod that still has the data:

  ```bash
  kubectl -n <ns> exec <addon>-2 -c redis -- sh -c \
    'redis-cli -a "$REDIS_PASSWORD" REPLICAOF NO ONE'
  kubectl -n <ns> delete pod -l app.kubernetes.io/instance=<addon>,kuso.sislelabs.com/component=sentinel
  ```

  The other two are rebuilt from it once the lost node is removed.
- **Everything went down and pod 0 came back with an empty volume**: it
  doesn't start, so it can't replace the other pods' data with nothing.
  Its log says `empty, waiting for a peer with data to be promoted`.
  Promote one of the others the same way and pod 0 copies the data from
  it.

Addons created before `<addon>-primary` existed had `REDIS_URL` on pod 0,
which stops being the master after the first failover; writes then
fail with `READONLY`. The conn Secret moves to `<addon>-primary` once
its proxy is ready (the operator's next reconcile, within 30 minutes of
the upgrade). Services read it at start, so redeploy them once.

## Losing a node for good

`kuso node remove <node> --accept-data-loss` gives up the volumes on that
node. For HA Redis, NATS and Postgres, kuso deletes the lost replica's
volume claim as soon as another copy is confirmed healthy, and the replica
is rebuilt on a node that is still there. The command lists which ones.

Add the replacement node before you remove the dead one. With only two nodes
left the replica is rebuilt next to another copy, and its volume keeps it
there after a third node joins; losing that node then takes two copies at once.
Volumes of addons without another copy are never deleted this way.

## When NOT to use ha

- Single-node clusters where you don't care about replication.
  Cheaper to keep `ha: false` + take a daily backup.
- Tiny apps (< 100 RPS to the DB). The 3× replica overhead isn't
  worth it.
- Cost-sensitive deployments (3 PVCs, 3 pod-CPUs, full sync
  replication overhead).

For low-traffic projects the default `ha: false` is the right call —
one StatefulSet, one PVC, one process. HA is for production
workloads where a failover in a minute or so is the difference between
"users noticed" and "they didn't" — and for anyone who'd otherwise
leave kuso for a managed Postgres and wants one less reason to.
