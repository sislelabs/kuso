# Running a service on your machine

`kuso dev` runs a local command with the variables one environment runs with.
Addon hosts in those variables become local ports that tunnel to the addon:

```bash
kuso dev shop web --env staging -- pnpm dev
kuso dev shop api -- go run ./cmd/api
```

`kuso env pull` writes the same variables to a file, or prints them:

```bash
kuso env pull shop web --env staging                # .env.local, mode 0600
kuso env pull shop web --env staging -o json        # or shell, dotenv
eval "$(kuso env pull shop web --env staging -o shell)"
```

A pulled file keeps the in-cluster addon hosts, which your machine can't reach.
Use `kuso dev` when the app needs its database.

## Which environment

- `--env <name>` takes any environment of the service, previews included.
- Without it, kuso uses the service's only named environment, or `staging` when
  there are several. It never picks production or a preview.
- Production needs `--production` and a confirmation (`--yes` in scripts).
- So does an environment that shares an addon with production. Its database is
  the production database. Env groups and `environment add --seed-from` give an
  environment its own.

kuso can't tell that an external database URL set on the service is the
production one. Give staging its own value with `kuso env set --env staging`.

## Access

| Needs | For |
|---|---|
| `secrets:read` on the project (project admin) | reading the values |
| `settings:admin` | tunnels; `--no-tunnels` runs without them |

Scoped API tokens are refused for both. Every read of the values and every
tunnel is in the audit log (`environment.values.read`, `addon.portforward`).
Audit rows never hold values, and the response is marked `no-store`.

## Tunnels

- Each connection your app opens is its own stream through kuso-server. One user
  can hold 64 per kuso-server replica, so keep local pools small.
- The local ports stay up as long as the command runs. After a network drop or
  a kuso-server restart, the app's next connection dials again for about 8s.
- Listeners bind to 127.0.0.1 only.
- Postgres (HA and pooler included), MySQL, MongoDB, Redis, Valkey, S3,
  ClickHouse (HTTP and native), NATS, RabbitMQ, Meilisearch, Mailpit and the
  shared instance Postgres work. Both URLs and separate host and port variables
  are rewritten.
- External addons keep their own host.

Some things don't work from outside the cluster. kuso prints a note for each:

- Kafka clients follow the broker's in-cluster address. Redpanda's HTTP APIs work.
- Redis Sentinel answers with in-cluster addresses, so those variables are left
  alone. `REDIS_URL` of an HA Redis goes to one fixed pod, which may be a replica.
- URLs of other services that end in `.svc` or `.svc.cluster.local`. A bare
  in-cluster name gets no note.

S3 presigned URLs made locally contain the local port.

## What the command gets

Remote values win over your shell's, except:

- `PORT` keeps your value when you have one set.
- Variables that make programs load code (`NODE_OPTIONS`, `LD_PRELOAD`, `PATH`
  and the rest of `kuso api GET config/exec-env-names`) are skipped, because
  anyone who can edit the environment would run code on your machine.
  `--exec-vars` passes them.
- `HOME`, `USER`, `SHELL`, `TMPDIR`, `DYLD_*`, `KUSO_*` and similar are never taken.

Ctrl-C, SIGTERM and SIGHUP reach the command. It gets 10s to stop after SIGTERM
or SIGHUP, then it is killed. kuso exits with its exit code.

## Files from env pull

- Written in one step with mode 0600.
- In a git repository the file must be ignored, or the command refuses before it
  reads any value. `--force` skips the check.
- A file kuso did not write is kept unless you pass `--force`.
- Tools that expand variables in env files (Next.js) change values that contain
  `$`. The command names those variables.

## Why there is no `kuso up`

Deploying an uncommitted directory needs a way to get source to a build, and kuso
has none: a build clones a commit from a git remote. Adding it would mean:

- an upload endpoint past the 1 MiB body cap, and storage both replicas and
  the build Job can read, with quotas and cleanup. An S3 bucket is optional in
  kuso, so it can't be assumed;
- a second source type in the build Job, where the clone step, the Dockerfile
  path checks and the env-var detection all expect a git checkout;
- a replacement for the commit SHA, which names the image tag and is what
  rollback, build reuse, commit statuses and "what is live" compare;
- a new permission rule. Only a project admin may deploy a new branch, because
  its code runs with the service's secrets. An upload is the same capability.

Push a branch and point an environment at it instead:

```bash
git push origin HEAD:try-it
kuso environment add shop web try-it --branch try-it
```
