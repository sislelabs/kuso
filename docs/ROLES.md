# Project roles

A person's role on a project comes from a grant (theirs or a group's). Instance
admins are admin everywhere, and whoever creates a project is its admin.

Project editors change non-production environments freely. Changing what
production runs with takes a project admin. Deploying production's tracked
branch stays open to editors.

## What counts as production

- The production environment of every service, and an environment without an
  environment label.
- What it shares with other environments: the service's own settings, variables
  and secrets, the project's settings, project shared secrets, registry
  credentials, notification mutes, alert rules and preview settings.
- Addons without an environment, addons production uses whatever they are
  labelled, external addons, databases on a shared instance server, and copies
  restored from a backup. Their backups, restores and exports too.
- Project crons, and the crons of a service that runs in production.
- `kuso apply`, environment isolation, and undoing or reverting any of the above.

A service that runs only in other environments (an env group's copy, such as
`web-staging`) is not production. A push that applies kuso.yml acts on the
repository's authority and is not affected.

## Who may do what

| On production | Viewer | Editor | Project admin |
|---|---|---|---|
| Read status, logs, metrics, errors, requests (values masked) | yes | yes | yes |
| Build, redeploy or retry the tracked branch; cancel a build | | yes | yes |
| Roll back, or go back to the config or image it served before (an image from another repository needs an admin) | | yes | yes |
| Promote an image that ran healthy elsewhere, same branch or repository (of an image service, only a tag production has run) | | yes | yes |
| Restart, wake, run an existing cron now | | yes | yes |
| Resolve errors, test a health check, rescan for vulnerabilities, test an alert | | yes | yes |
| Save a draft of a production change in the dashboard (an admin deploys it) | | yes | yes |
| Variables, secrets, settings, scale, stop and start, domains, volumes, files | | | yes |
| Add, change or delete services, addons, crons, deploy hooks; see a deploy hook's URL | | | yes |
| Deploy a picked image tag, another branch, a forced rollback or promotion | | | yes |
| Run a backup, restore, export, tunnel, SQL | | | yes |
| One-off runs, shell, reading secret values | | | yes |
| Sandboxes in production, or with production's data | | | yes |

| On another environment | Viewer | Editor | Project admin |
|---|---|---|---|
| Its variables and secrets, image deploys, password, maintenance page, IP list, domains | | yes | yes |
| A tag production hasn't run, where the environment runs with production's secrets | | | yes |
| A variable read from a project or instance shared secret that its service doesn't subscribe | | | yes |
| Settings, stop and start, domains of a service that runs only there | | yes | yes |
| Addons of its own: settings, restart, backups, restores, tunnels | | yes | yes |
| Create an environment or env group with empty databases; delete one | | yes | yes |
| Create one with a copy of another environment's data, or sharing production's addons | | | yes |
| A branch no environment deploys, commands, files, one-off runs, shell | | | yes |
| Sandboxes: create, run commands in, extend, delete | | yes | yes |

Viewers can list sandboxes. An editor's sandbox gets only the databases kuso
made for its environment; a project admin's also gets the environment's own
secrets and variables. Production's addons and shared secrets reach a sandbox
only when a project admin asks for them (`--allow-production-data`). See
`skills/kuso/references/sandboxes.md`.

An image tag is code, like a branch. An environment of the service itself
(`kuso environment add`) mounts the service's secrets, so an editor may deploy
there, or promote into production, only a tag production has run. To try a new
tag, an editor makes an env group (`kuso environment create`), whose secrets
start empty, or asks a project admin. The deploy hook deploys any tag.

An env group an editor creates gets the services' secret keys without
production's values: each one is left empty, the create response names them,
and the group doesn't inherit project shared secrets. A project admin's copy
keeps the values.

A refusal answers 403 with the code `production_admin_required`, and names the
command that makes the same change in another environment. When a request is
refused partway, the services, environments, addons and Secrets it had already
changed are put back.

API tokens follow their owner: a `deploy` or `full` token of an editor has the
editor's limits. Access limited to environments (`--env`) works the same way
with a narrower list, and can't create or delete environments.

## Upgrading, and turning it off

Before this rule editors could change production. On the first start after the
upgrade kuso sends one `access.production_rule` notification that names the
editors and projects affected. Either make them project admin, or let editors
change production again:

```bash
kuso instance-config production-access get
kuso instance-config production-access set editorsMayEditProduction=true
```

The same switch is under Settings > Production access. It applies from the next
request. With it on, editors still can't read secrets, run code of their own with
them, or send one to a host they choose.

The rule lives in `server-go/internal/auth/production.go`. The routes an editor
may call outside production are in `internal/http/handlers/production.go`; a
route listed in neither place refuses editors. `internal/secretflow/production.go`
checks the cluster writes themselves.
