# kuso.yml, kuso apply, docker-compose import

## Config-as-code caveats — `kuso apply`

`kuso apply` reads `kuso.yml` and reconciles it against the live project. Discipline:

- `--dry-run` prints the plan but doesn't write. **Always run with `--dry-run` first; eyeball every `delete` line before running without it.**
- Deletes only happen when the file sets `prune: true`. With prune on, `kuso apply` lists what it will delete and asks first; it asks the same for a destructive change (a dropped volume or domain, a cleared release hook, scale to 0). `--yes` skips the prompt (required when not on a TTY, e.g. CI). With `prune: false` (the default) would-be deletions are only reported. A pruned service or addon goes to the recycle bin (`kuso trash list <project>`, references/requests-and-trash.md); a pruned cron is gone at once.
- A service it creates from a repo starts its first build. `--no-build` leaves that to you (`kuso build trigger`), for one that needs secrets first.
- A misspelled addon name in `addons:` looks identical to "user wants the live addon deleted." Plan diffs are merciless.
- A push to the project's default branch applies the `kuso.yml` in it too. `kuso project update <p> --config-as-code off` stops that; `--config-as-code-prune on` lets a push delete what the file no longer has (ignored otherwise).
- `--rotate-secrets` re-mints `{generate:}` secrets — only when you mean it. Add `--dry-run` first to see which keys it replaces. Off a TTY it needs `--yes`.

```bash
kuso init --project myproj --runtime dockerfile --port 8080
# edit kuso.yml
kuso apply --dry-run        # always first
# Read every line. Confirm only your project's resources appear.
kuso apply                  # only after the dry-run is clean
```

## kuso.yml shape

The parser is strict: an unknown key, a second `---` document or a repeated name is a hard error from `kuso apply`. `kuso project export` starts with a comment naming the live settings the file can't hold. Full field list: https://github.com/sislelabs/kuso/blob/main/docs/KUSO_YML.md.

```yaml
apiVersion: kuso/v1
project: my-product
baseDomain: my-product.example.com
prune: false          # true = delete services/addons/crons missing from this file

services:
  - name: web
    repo: https://github.com/me/my-product   # repo is per service; no project-level default
    branch: main
    runtime: dockerfile
    port: 3000
    domains: [{ host: my-product.com, tls: true }]
    # NO need to set DATABASE_URL etc. here — addons auto-inject.
    env:
      NODE_ENV: production
      API_URL: ${{ api.URL }}                # in-cluster URL of the api service
      SESSION_SECRET: { generate: hex32 }    # minted once, stored in the service Secret
      STRIPE_SECRET_KEY: { secret: true }    # set out-of-band; apply leaves it alone
    scale: { min: 1, max: 5, targetCPU: 70 }
    # The fields below keep their live value when left out:
    addons: [db, cache]                      # mounts only these; [] = none; left out = keep
    healthcheck: { path: /healthz }          # path: "" = back to the TCP check
    snapshotBeforeDeploy: true
    crons:                                   # on this service's image; removing one needs prune
      - { name: nightly, schedule: "0 3 * * *", command: [./bin/nightly] }
    files:                                   # mounted read-only at their own path
      - { path: /etc/nginx/nginx.conf, content: "events {}\n" }
      - { path: /etc/gcp/sa.json, secretKey: GCP_SA }   # a secret of this service
    resources: { limits: { memory: 512Mi } } # {} = chart default
    sharedEnvKeys: [SENTRY_DSN]              # shared secrets it gets, by name; [] = none
    # fromService: web   (runtime: worker only, at creation)

  - name: api
    repo: https://github.com/me/my-product
    path: api
    runtime: dockerfile
    port: 8080
    # release hook — runs as a Job before image promote
    release:
      command: [./bin/migrate]
      timeoutSeconds: 600
      rehearse: true   # production waits for a passing run on a copy of the database
    sleep:
      enabled: true
      afterMinutes: 30
      wakeOn: { excludePaths: [/webhook] }   # stays awake so these always answer
    scale: { min: 0, max: 5, targetCPU: 70 }

addons:
  - name: db
    kind: postgres
    version: "16"
    size: small
    tls: require          # postgres wire TLS (default: disable)
    backup:
      schedule: "0 3 * * *"
      retentionDays: 14
  - name: cache
    kind: redis
  - name: queue
    kind: nats
    ha: true              # 3-replica clustered JetStream

  # External addon (PlanetScale / Neon / RDS / Hetzner Cloud)
  - name: prod-db
    kind: postgres
    external:
      secretName: shop-external-db   # user creates this with DATABASE_URL
    backup:
      schedule: "0 3 * * *"
      retentionDays: 14

# Project crons only (kind: http | command). A cron on a service's image goes
# under that service's `crons`.
crons:
  - { name: warm-cache, kind: http, schedule: "*/10 * * * *", url: https://my-product.com/api/warm }

# Named environments. Missing ones are created (their own copy of every service
# and, unless shared, an empty copy of every addon); apply never deletes one.
environments:
  staging:
    addons: { cache: shared }      # read at creation only
    services:
      web:
        branch: develop
        env: { LOG_LEVEL: debug }  # exactly staging's overrides; left out = keep
```

On an existing addon apply changes a larger `storageSize`, `pooler`, `backup`, `publicTCP` and `webUI`; turning the pooler off, closing the public port, stopping backups or shortening their retention is marked destructive in the plan. Every other difference is reported "not applied". For `runtime: image`, leaving `image.tag` out keeps the deployed tag (so CI can deploy tags with `kuso deploy image`).

## Importing a docker-compose project

`kuso import compose <docker-compose.yml>` converts a local compose file into kuso resources. Datastore services become managed **addons**; app services become build (`runtime=dockerfile`) or image (`runtime=image`) services; `depends_on` env refs are rewritten to `${{ addon.KEY }}`, and an env value that is another app service's address (`http://api:4000`, `API_HOST: api`) to `${{ api.URL }}` / `HOST` / `PORT`; other uses of a compose name, also inside mounted files, are flagged, since it doesn't resolve in kuso. `container_name`, `hostname`, network aliases and `links` aliases count as names. `build.dockerfile` becomes `dockerfile:`. What the server would refuse (variable names with dots, replicas on a service with a volume) and jobs compose runs once are flagged. Services behind `profiles:` are flagged, not imported. Anything kuso has no equivalent for is **reported, never silently dropped**.

```bash
kuso import compose docker-compose.yml                  # dry-run: prints the report + generated kuso.yaml
kuso import compose docker-compose.yml --file kuso.yaml  # write the kuso.yaml for review
kuso import compose docker-compose.yml --apply           # create resources (auto-creates the project first)
kuso import compose docker-compose.yml --project shop --apply
```

Caveats:
- A service with no `ports` and no `expose` gets the port other services call it on, or a known datastore's own port. If nothing calls it either, it becomes `runtime: worker`; one that builds from the same Dockerfile as another service runs that service's image (`fromService`). A build of its own is flagged, since a kuso worker can't build.
- An env URL becomes an addon reference only when the addon's URL means the same. Another scheme (`jdbc:postgresql`, `postgresql+asyncpg`), a second database on one server, a Redis index above 0 or extra URL options keep the literal and are flagged. `*_USER`, `*_PASSWORD` and `*_NAME` next to a `*_HOST` or `*_URL` that names a datastore follow that datastore.
- `configs` and single-file bind mounts become `files` (read from the compose file's own directory; a web upload has only inline `content`). `secrets`, and files that look like credentials, become secret files: the report lists the `kuso secret set` each one needs. Directory binds and host paths are reported.
- Only **implemented** addon kinds map; images with no managed addon equivalent stay as flagged image services.
- `build:` services land with a blank `repo:` — set the git repo before they'll build (the report flags this).
- It does NOT migrate data — move addon data separately (`kuso addon-backup`, or pg_dump/restore).
- `--apply` refuses risky conversions until you acknowledge them: `--allow-empty-addons` (new addons start empty), `--allow-missing-env-files` (env_file values aren't read), `--allow-unresolved-env` (`${VAR}` with no default, or a bare `- KEY`).
- A service's `command` replaces the image's ENTRYPOINT and CMD together; there is no separate args field. So a compose `command:` without `entrypoint:` drops the image ENTRYPOINT (the report flags it).
