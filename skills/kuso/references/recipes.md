# Recipes for everyday jobs

Each one is the shortest correct path. `kuso <command> --help` has every flag.

## Query production data

```bash
kuso get addons <p>                                   # addon names
kuso db tables <p> <addon>                            # user tables
kuso db columns <p> <addon> <table>                   # columns, types, primary key
kuso db sql <p> <addon> "SELECT id, email FROM users ORDER BY id DESC" --limit 20
kuso db sql <p> <addon> "SELECT count(*) FROM orders" -o json
kuso db sql <p> <addon> "SELECT count(*) FROM orders" --env staging   # staging's copy (db-staging); every db command takes --env
```

`db sql` runs one statement in a read-only transaction and needs the project admin role. On a kuso-run Postgres addon it connects as a SELECT-only role; on an instance-shared or external database it uses the app's own role, so the transaction is the only barrier there. Writes go through a migration (release hook) or `kuso run`, never `db sql`.

## Run code in a live pod

```bash
kuso exec <p> <s> -- ls -la /app                      # one command, its exit code, no terminal
kuso exec <p> <s> -- sh -c 'env | sort'               # a shell pipeline needs sh -c
kuso exec <p> <s> -i -- sh -c 'cat > /tmp/in.csv' < in.csv   # stdin goes in with -i
kuso cp <p> <s> ./seed.sql :/tmp/seed.sql             # copy a file in
kuso cp <p> <s> :/data/report.csv ./report.csv        # and out
```

Never pipe into `kuso shell`: it is an interactive terminal for people. Scripts use `kuso exec`.

## Run a local script once

```bash
kuso exec <p> <s> -i -- node - < scripts/backfill.js  # in a running pod, script on stdin
kuso run <p> <s> -f -- node -e "$(cat scripts/backfill.js)"   # in a fresh pod of the service's image
```

`kuso exec` exiting 255 means the connection dropped (often a kuso-server restart) while the command kept running in the pod: check with `kuso exec <p> <s> --pod <pod> -- ps` before running it again. A migration or backfill that must survive a server restart belongs in `kuso run`. `kuso run` has no stdin, so a small script goes in as an argument; a big one goes in with `kuso cp` and then `kuso exec`. Both run with production's variables unless you pass `--env`. `run -f` waits and exits with the script's exit code.

## Run local tools against a remote database

```bash
kuso dev <p> <s> --env staging -- pnpm drizzle-kit push   # the env's variables, addon hosts tunnelled to localhost
kuso db connect <p> <addon>                           # prints a localhost DSN; tunnel open until Ctrl-C
kuso db connect <p> <addon> --exec                    # psql / redis-cli / mongosh on the tunnel
kuso db pf <p> <addon> --port 5433                    # plain port-forward for TablePlus, pg_dump, ...
kuso env pull <p> <s> --env staging -o .env.local     # values to a git-ignored file
```

`env pull` writes hosts that only resolve inside the cluster; to run against them use `kuso dev`. Production needs `--production` on `dev` and `env pull`.

## Wait for a deploy

```bash
git push
kuso build wait <p> <s> --commit $(git rev-parse HEAD)
```

It exits 0 once the commit is built and serving, non-zero with the reason otherwise. Never loop over `kuso build list`.

## Production is down: why

```bash
kuso status <p>                                       # every env's state and reason
kuso service crash <p> <s>                            # last container death: exit, log tail, diagnosis
kuso service errors <p> <s> --since-deploy            # error groups since the live deploy
kuso logs <p> <s> --tail 200
kuso logs search <p> <s> -q ECONNREFUSED -q OOMKilled --since 1h
kuso build why <p> <s>                                # the latest build failed: cause and next step
kuso revision undo <p> <s> --dry-run                  # the last config change broke it
```

`Rollout failing` means the new version fails while the old one serves: undo or roll back (`kuso build rollback <p> <s> --previous`). More in `references/debugging.md`.
