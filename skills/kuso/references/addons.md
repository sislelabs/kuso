# Addons and databases

## Addon connection secrets — auto-injected, but mind the key NAMES

Add a postgres addon `db` → kuso writes `<project>-db-conn` and mounts it. Keys land on the pod automatically; you do NOT set `DATABASE_URL: ${{ db.DATABASE_URL }}`.

| Addon kind | Keys it injects (verify per-instance: `kuso get addons <p> -o json`) |
|---|---|
| `postgres` | `DATABASE_URL` (direct; pooled only on an instance-shared DB with a pooler), `DIRECT_URL` (always direct — use for migrations), `POSTGRES_HOST/PORT/USER/PASSWORD/DB`, `POOLER_*`; `--ha` adds `READONLY_DATABASE_URL` |
| `mysql`    | `MYSQL_URL`, `DATABASE_URL`, `MYSQL_HOST/PORT/USER/PASSWORD/DB` |
| `meilisearch` | `MEILI_URL`, `MEILI_HOST/PORT/MASTER_KEY` |
| `redis`    | `REDIS_URL`, `REDIS_HOST/PORT/PASSWORD` |
| `valkey`   | `VALKEY_URL/HOST/PORT` + Redis-compatible `REDIS_URL/HOST/PORT/PASSWORD` |
| `mongodb`  | `MONGO_URL`, `MONGODB_URI`, `DATABASE_URL`, `MONGO_HOST/PORT/USER/PASSWORD/DB` |
| `rabbitmq` | `AMQP_URL`, `RABBITMQ_URL`, `RABBITMQ_HOST/PORT/USER/PASSWORD` |
| `s3`       | `S3_ENDPOINT`, `S3_ACCESS_KEY_ID`, `S3_SECRET_ACCESS_KEY`, `S3_BUCKET`, `S3_REGION`, `AWS_*` |
| `nats`     | `NATS_URL`, `NATS_HOST/PORT/TOKEN`, `NATS_MONITOR_URL` |
| `clickhouse` | `CLICKHOUSE_URL`, `CLICKHOUSE_HOST/HTTP_PORT/NATIVE_PORT/USER/PASSWORD/DATABASE`, `CLICKHOUSE_NATIVE_URL` |
| `redpanda` | `KAFKA_BROKERS` (bootstrap host:port), `KAFKA_HOST/PORT`, `REDPANDA_URL`, `REDPANDA_ADMIN/SCHEMA_REGISTRY/PROXY_URL` |
| `mailpit`  | `SMTP_HOST/PORT/FROM`, `MAIL_*`, `MAILPIT_UI_URL` |

> The canonical "connection URL" key is **per kind** — `postgres`→`DATABASE_URL`,
> `redis`→`REDIS_URL`, `clickhouse`→`CLICKHOUSE_URL`, `redpanda`→`KAFKA_BROKERS`.
> There is **no generic `.URL` key on an addon** (that's only the
> service-to-service form, `${{ api.URL }}`). Writing `${{ db.URL }}` for a
> postgres addon resolves to a non-existent secret key and the pod fails with
> `couldn't find key URL in Secret`. Always use the kind's real key name.

**Key-name mismatch is the #1 footgun.** kuso injects `S3_ACCESS_KEY_ID` but your app may read `S3_ACCESS_KEY`; kuso injects `DATABASE_URL` but you also want a read-replica `DATABASE_READ_URL`. Alias with `${{ <addon>.<KEY> }}`:

```bash
kuso env set <p> api 'S3_ACCESS_KEY=${{ storage.S3_ACCESS_KEY_ID }}'
kuso env set <p> api 'S3_SECRET_KEY=${{ storage.S3_SECRET_ACCESS_KEY }}'
kuso env set <p> api 'DATABASE_READ_URL=${{ db.DATABASE_URL }}'
```

## Picking a DB access path — decision guide

Four ways in, in order of preference. **Start at the top and stop at the first
one that works** — each step down widens the blast radius.

| # | Path | Use when | Cost / risk |
|---|------|----------|-------------|
| 1 | `kuso db sql/tables/columns/rows` | Reading data, inspecting schema, debugging | None — proxied through the API, audited, read-oriented, nothing exposed |
| 2 | `kuso run <p> <s> -- <cmd>` | Writes, migrations, backfills, seeds | Runs with the service's real prod env; one-shot pod, no open port |
| 3 | `kuso db port-forward` / `db connect` | Interactive session, a tool that needs a real socket (psql, DBeaver, `\copy`) | Local socket only, dies with the process — no public exposure |
| 4 | `kuso project addon public-tcp enable` | An **external, long-lived** consumer genuinely outside the cluster (managed BI, a SaaS ETL, a teammate's GUI) | **Internet-exposed.** Addon protocol auth is the ONLY gate |

**Agents: default to #1 for reads and #2 for writes.** Both are one command,
leave an audit trail, and require no cleanup. Reach for #3 only when a tool
needs a socket. **Do not reach for #4 to answer a question** — a query you can
run with `kuso db sql` never justifies opening a database to the internet.

**Before enabling public-TCP, confirm with the user.** It is admin-only,
internet-facing, and unauthenticated beyond the DB's own password. If you do
enable it:

```bash
kuso project addon public-tcp enable <project> <addon>   # note the port it prints
kuso get addons <project> -o json                        # → spec.publicTCP.{enabled,port}
# ... do the external work ...
kuso project addon public-tcp disable <project> <addon> --yes  # when the work is done
```

Treat it like a firewall hole: open it deliberately, say why, close it when
done. Leaving it open is the failure mode — nothing expires it for you.

## Querying an addon DB without exposing it

You don't need public-TCP (or a port-forward) just to run a query — the CLI
proxies read queries through the kuso API (postgres AND clickhouse addons):

```bash
kuso db tables <project> <addon>                       # list tables
kuso db columns <project> <addon> --table users        # schema of one table
kuso db sql <project> <addon> "SELECT count(*) FROM users"   # ad-hoc query; -o json gives numbers, booleans and null as JSON values, plus column "types"
kuso db rows <project> <addon> --table users --limit 20      # browse rows
kuso db tables <project> <addon> --env staging         # staging's copy of the addon (db-staging); every db command takes --env
```

All `kuso db` commands are **admin-gated**. `kuso db sql` is read-oriented. For
an interactive session use `kuso db connect <p> <addon>` (`--exec` launches
psql / redis-cli / mongosh; clickhouse gets a built-in HTTP shell that reads SQL
on stdin, handy for migrations; mysql has no built-in client, so use the printed
DSN); for a raw local socket use
`kuso db port-forward`. Single-row edits (`kuso db row insert|update|delete`,
same as the web data-grid) exist for fixing one record; anything bigger belongs
in a migration.

## Writing to a database — do it as a migration, not by hand

Ad-hoc `UPDATE`/`DELETE` against production is the most common way to lose data
on any PaaS. `kuso db row` edits exactly one row by primary key, which is fine for
fixing a single record; for anything broader, write a migration.

```bash
# Preferred: the change lives in the repo, runs once, is reviewable + repeatable
kuso run <project> <service> -- npx prisma migrate deploy
kuso run <project> <service> -- python manage.py migrate

# Schema changes on deploy: use a release hook so a failed migration
# BLOCKS the image promotion instead of half-deploying (references/deploys.md)
```

Rules that save you:

- **Snapshot first for anything destructive.** `snapshotBeforeDeploy` is an
  opt-in service setting: with it on, a deploy of a service with a release hook
  snapshots its subscribed Postgres addons before the hook runs. It does nothing
  without a hook. For a manual snapshot use the backup surface before you start.
- **`kuso run` carries REAL production secrets** — the same `envFromSecrets` the
  service runs with. A "quick test" here writes to live data. Without `--env` it runs
  in production. To try it first, run it in staging, which has its own databases
  (`kuso run <p> <s> --env staging -- …`), or look with a read-only `kuso db sql`.
- **Read before you write.** `kuso db sql "SELECT count(*) …"` to confirm the row
  count you expect, then make the change, then re-check.
- **Never paste credentials into a command.** They're already in the pod's env —
  `kuso run` inherits them; `kuso db …` resolves them server-side.

## Addon TLS (postgres)

- **Default is `sslmode=disable`** — the managed postgres serves plaintext and
  `DATABASE_URL`/`DIRECT_URL` say so. Apps that reject non-TLS DSNs need the
  addon flipped: `kuso project addon add ... --tls require` at create, or
  `kuso project addon update <p> <addon> --tls require` live.
- `--tls require` is **postgres-only**; serves a self-signed `<name>-tls` cert
  (node-postgres rejects it; Go pgx/libpq accept it).
- On a single-node postgres, `--tls require` and the pooler can't be turned on
  together (400): that PgBouncer takes plaintext only on :6432. Pick one, or use
  `--ha`, whose pooler serves TLS. An addon that already has both keeps working,
  with `POOLER_URL` at `sslmode=disable`. A preview or env-group copy of an
  `--ha` addon with both runs single-node: its `POOLER_URL` is the database's
  own TLS address and no PgBouncer runs (`pooler.direct`).
- A live flip is data-safe BUT consuming pods resolve `envFrom` at container
  start — they keep the stale `sslmode` until restarted. Flip the addon, then
  restart every subscribed env (`kuso service restart <p> <svc> [--env e]`).

## Connection pooler (postgres)

An opt-in PgBouncer in front of a postgres addon. Apps reach it via
`${{ <addon>.POOLER_URL }}`; `DATABASE_URL` stays direct. It ignores a
`search_path` sent at connect, so such an app gets the default schema: set it on
the role or use `DATABASE_URL`.

```bash
kuso project addon add <p> db --kind postgres --pooler [--pool-size 20]       # at create
kuso project addon pooler enable <p> <addon> [--pool-size N]
kuso project addon pooler set <p> <addon> --pool-size N                       # tune, on/off untouched
kuso project addon pooler disable <p> <addon>                                 # POOLER_URL users lose the DB
# External managed postgres that caps connections (connect-external first):
kuso project addon pooler enable <p> <addon> --external-backend on --host <provider-host> --port 5432 --pool-size 6
```

`--pool-size` is PgBouncer's `default_pool_size` (0 = 25). With an external
backend keep it below what the provider leaves you (PlanetScale's 25-slot plan:
6). Changing the host, port or external backend needs the project admin role,
since the addon's password is sent there; so does `resync-external --set` of
anything but the credentials themselves (a host, an endpoint, a port). An
external addon with keys that load code or redirect traffic (`NODE_OPTIONS`,
`HTTPS_PROXY`, `POSTGRES_HOST`, `OPENAI_BASE_URL`) needs one too. A
`DATABASE_URL` that carries its password does not.

Restoring a dump into another addon, or into an external one, needs the project
admin role: the data could be read there, and a dump can carry code. So does
`environment add --seed-from`.

## Superuser app role on older postgres addons

Addons made before kuso had a separate app role give apps the database superuser
(`kuso health` lists them). `kuso project addon harden-role <p> <addon> --dry-run`
says what the app would lose; without `--dry-run` it converts the addon in place:
same data, password and `DATABASE_URL`, one database restart. `--undo` gives the
superuser back. It refuses while another role could still become superuser or an event
trigger is enabled, and names them. Instance admin only, and only when the user asks for it: an app that
creates extensions or roles, or reads a replication slot, breaks.

## Public (external) addon access — the `:PORT` NodePort + `PUBLIC_URL`

The conn keys above are all **in-cluster** — `POSTGRES_HOST` is an in-cluster DNS
name only a pod inside kuso can reach. To connect from **outside** (laptop, CI,
migration tool), the addon must be explicitly exposed. It is **off by default**.

```bash
kuso project addon public-tcp enable <project> <addon>    # admin-only
#   → "addon <project>/<addon> exposed on public TCP port <PORT>"
kuso project addon public-tcp enable <project> <addon> --allow-cidr 203.0.113.7/32  # only these sources (repeatable)
kuso project addon public-tcp enable <project> <addon> --max-connections 20         # per-client-IP cap
kuso project addon public-tcp disable <project> <addon> --yes   # frees the port (prompts without --yes)
```

Re-running `enable` keeps the port and changes only the restrictions you pass
(`--clear-allow-cidrs` and `--max-connections 0` remove them). The allow-list
matches the source address Traefik sees. That is the real client only when the
Traefik Service keeps it (`externalTrafficPolicy: Local`); otherwise every
client shows up with an in-cluster address and a public CIDR blocks everyone.

s3 addons can't be exposed this way: MinIO speaks plain HTTP, so kuso refuses.

- **The port is server-allocated from a fixed pool** (`KUSO_TCP_PROXY_PORTS`).
  Read it back via the UI's `public · :<PORT>` badge or `kuso get addons <p> -o json`
  → `spec.publicTCP.{enabled,port}`. If the cluster has no pool configured the
  enable call fails with "public TCP proxy is not configured".
- **Connect at `<cluster-host>:<PORT>`** (e.g. `kuso.sislelabs.com:30001`), NOT
  at `POSTGRES_HOST:5432`.
- **`PUBLIC_URL` is a convenience DSN shown in the UI overview only** — the
  primary conn URL with its host rewritten to `<cluster-host>:<PORT>`. It is
  **NOT injected into pods** — no `${{ db.PUBLIC_URL }}`, no `PUBLIC_URL` in
  `process.env`. Its `?sslmode=` mirrors the addon's TLS setting (`disable`
  unless `--tls require`).
- **Auth is the addon's own protocol auth ONLY** — kuso adds no extra gate, so
  the endpoint is internet-reachable by anyone with the creds. Prefer a
  firewall/allowlist in front, and disable when done. Not every kind supports it.

## Variants, growth and major upgrades

```bash
kuso project addon add <p> db --kind postgres --version 17 --variant pgvector
kuso project addon update <p> db --storage-size 40Gi
kuso project addon upgrade <p> db --to 17 --into db17 --wait
kuso project addon upgrade status <p> db17
kuso project addon upgrade <p> db --into db-ha --ha --wait       # single node → HA (no PostGIS)
kuso project addon update <p> db-ha --sync-replication preferred # commits wait for a standby; `required` also stops writes when none is up
```

- `--variant pgvector|postgis` is fixed at create; postgres 16-18, single node; the extension is already created.
- Storage only grows, and only where the storage class can expand. A 409 says why and what to do.
- `upgrade` copies into a new addon and compares it; services are NOT moved. `upgrade switch` moves them with a write outage for the length of the copy; `upgrade rollback` loses writes made since. After a rollback, copying or switching again erases what the new addon holds and needs `--confirm-replace <new-addon>` (backs it up first unless `--skip-snapshot`). Ask the user before each.

Lost a connection Secret, or logins fail with the password in it: `kuso project addon repair-password <p> <addon>` works for every kind and says what it did. kuso also restores a deleted Secret by itself within about a minute, and has the operator put back any deleted workload.
