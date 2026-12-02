# Sandboxes

A sandbox is a pod that sleeps until it expires, for running commands in: tests against staging's database, a quick script, an agent's scratch box. It runs as one environment (that environment's network rules, placement and databases) and is deleted at its TTL.

```bash
kuso sandbox create <p> --service web --env staging --repo --wait   # the service's staging image, repo checked out
kuso sandbox exec <p> <sandbox> -- npm test                          # one command; exit code is the command's
kuso sandbox exec <p> <sandbox> -- sh -c 'psql "$DATABASE_URL" -c "select 1"'
kuso sandbox cp <p> <sandbox> ./fixture.sql :fixture.sql             # :path is in the sandbox
kuso sandbox cp <p> <sandbox> :coverage/report.txt ./
kuso sandbox list <p> [--env staging]
kuso sandbox extend <p> <sandbox> --ttl 4h
kuso sandbox logs <p> <sandbox> --container clone                    # the checkout's output
kuso sandbox delete <p> <sandbox> --yes
```

- `create` prints the name; pass `--wait` before the first `exec`, or the pod may not run yet.
- `--repo` checks the service's repository out into `/workspace/src` at the branch the environment deploys; `--repo-ref <branch|tag|sha>` picks another. It uses the same read-only token a build would and keeps no credential in `.git`. Without a checkout the working directory is `/workspace`.
- `--image node:22` runs another image with the environment's mounts. Without `--service`, `--image` is required and only the environment's own databases are mounted.
- `--ttl` 30m to 1d (default 2h). A sandbox lives at most 24h from creation; `extend` moves the expiry, up to that limit.
- `--size` takes a pod-size preset (`kuso instance-config podsize list`), `--storage` the workspace size (default 5Gi, up to 50Gi). Everything outside `/workspace` is lost with the pod too.
- `exec` returns output when the command ends: 4 MiB per stream, 5 minutes by default (`--timeout`, up to 30m). Start longer jobs with `nohup … &` and read their log file later. There is no TTY; use `kuso shell` for an interactive one on a service.
- `cp` copies one file: up to 11 MiB up, 4 MiB down. The image needs `sh` and `cat`.

## What a sandbox can see

Production's data is never mounted by default: not production's addons, not the service's or project's shared secrets, not the instance secret. `create` lists what it withheld.

- A project admin with access to every environment gets the environment's own addons and secrets and its variables.
- Anyone else (editors, tokens of editors) gets only the databases kuso made for that environment, which they could tunnel to anyway. Set what else the code needs with `--set-env KEY=VALUE`.
- `--allow-production-data` mounts everything the environment has, production's included. Project admins with access to every environment only.

## Who may

- Viewers list sandboxes.
- Editors create, exec into, extend and delete sandboxes outside production. Production, or a sandbox holding production's data, needs a project admin.
- A token or person limited to environments works in those environments only, and `list` needs `--env`.
- A project holds at most `KUSO_SANDBOX_MAX_PER_PROJECT` live sandboxes (default 5).

## MCP

The `sandbox` tool has the same actions: `create` (then `list` until `phase=running`), `exec` (50s per call), `cp` (`content` writes `path`; without it, reads `path`), `extend`, `delete` (needs `confirm: true`).
