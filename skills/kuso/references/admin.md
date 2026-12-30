# Admin and inspection commands

## Admin & inspection commands

The rest of the web UI's admin and inspection screens. Commands marked
(admin) return 403 for other users. Changes go live as soon as the command
returns, so preview them with `--dry-run` where it exists.

```bash
# Inspect
kuso service metrics <p> <s> [--env staging] [--range 24h] [-o json]  # pod CPU/mem + req/s, 5xx ratio, p95
kuso logs search <p> --q 'timeout' --since 1h     # whole project; add a service to narrow it
kuso get storageclasses | kuso get domains        # (admin) volume classes; every Ingress host
kuso github status | kuso github tree <owner/repo> [--path apps]   # app config; pick a monorepo subpath
kuso notifications event-types                    # values for --events / --mention-on
kuso health orphans                               # leftover conn Secrets / PVCs of deleted addons, emptied namespaces of deleted projects

# Single-row DB edits (admin). The full primary key is required, the row is
# returned, and delete prompts unless --yes. Bulk or schema changes still
# belong in a migration (references/addons.md).
kuso db row insert <p> <addon> --table todo --set title=x [--null col]
kuso db row update <p> <addon> --table todo --where id=7 --set done=true
kuso db row delete <p> <addon> --table todo --where id=7 --yes

kuso environment set-branch <p> <env> <service> <branch>   # one service on another branch (not production)
kuso node consumers <node>                        # (admin) what uses the node's CPU, memory and disk; run before remove
kuso node remove <node> --dry-run                 # (admin) list the volumes that would be lost

# More inspection / ops
kuso audit <p> [<svc>]                            # who changed what (no project = instance-wide, admin)
kuso get events [--namespace ns] [--type Warning] # kube events, no kubectl needed
kuso env detected <p> <s>                         # env names the code/crash logs reference
kuso service restart <p> <s> [--env e]            # roll pods without a rebuild
kuso run list <p> <s>                             # past one-shot runs
kuso project grant add <p> --user u --role editor # per-project access; editors deploy production but only admins change it
kuso project member set <p> --user u --role editor --env staging   # only that environment (or non-production); --all-envs lifts it
kuso notifications create discord|slack|webhook|… --url … [--events build.failed,…]
kuso remote select <name>                         # switch between configured instances
kuso migrate coolify --coolify-url … --coolify-token -    # token on stdin (or --coolify-token-file); dry-run unless --apply
#   only a Coolify project's production environment keeps the project's name; staging etc. each become their own project (<project>-<env>); --environment production imports just that one

# Access (admin)
kuso user get|set <id> [--email …] [--active=false]
kuso user profile set-password [--stdin]          # your own; revokes ALL your tokens → kuso login again
kuso user totp status|enable|disable|recovery-codes  # your own two-factor login; kuso login --code <code>
kuso user totp reset <user>                       # admin: user lost their authenticator
kuso instance-config auth-settings get            # whether password login is off
kuso instance-config production-access get        # may editors change production, and who they are; set editorsMayEditProduction=true
kuso group update <id> --name … | kuso group tenancy set <id> --project shop=editor
kuso token list --all
kuso token create --name n --user <id>            # for someone else
kuso token revoke <id> --any
kuso invite create --role editor --expires-in 7d  # prints the link once; list doesn't repeat it
kuso invite accept <token> --username u --email e --password-stdin --api <url>   # no login needed

# Platform (admin)
kuso drain get|update <id> [--header K=V] [--remove-header K] [--enabled=false]
kuso incident-agent settings get
kuso incident-agent settings set --enabled[=false] [--cooldown-hours N] [--dry-run]
kuso incident-agent set-discord --bot-token-file - --channel <id> [--dry-run]
kuso incident-agent set-discord --operators <id>,<id>   # Discord users/roles that may approve; replaces the list, none = nobody
kuso incident feedback <id> --text "…"            # records a reply; never approves a fix
kuso health orphans delete --kind orphan_addon_pvc --namespace ns --name n [--dry-run]   # data is gone
kuso health orphans delete --kind orphan_project_namespace --namespace kuso-x --name kuso-x   # backup keys kept
```

## Environment-limited tokens

```bash
kuso token create --name agent --project shop --env staging
```

`kuso exec` and `kuso cp` (and the MCP `exec` tool) need the admin role and are audited like the shell. An admin can refuse all of them, the shell, the browser terminal and sandbox exec instance-wide with `KUSO_SHELL_DISABLED=true` or `kuso.shell.disabled: true` in the Kuso CR. They take a token with full access to the project. An environment token works with `--env <one of its environments>`, unless that environment uses a production addon, the same rule as `kuso run`. Deploy and read tokens are refused. `kuso shell` refuses every environment token.

A token never has more than its owner. An editor's environment token can deploy, set variables and read logs there, but `kuso run` and `db sql` answer 403 "requires the project admin role" in every environment. Ask a project admin to run it.

`--env non-production` is everything but production. Such a token is refused anything production shares: service settings, domains, addons, the shell, and builds of a branch production deploys.

Reads of its own environment work: `logs`, `logs search --env staging`, `service errors --env`, `requests --env`, `service metrics`, `project top --env`, `service events|crash|pods --env`, `domains status --env`, `service wake --env`. Name the environment every time; without it the read covers production and is refused. `db sql` (read-only, owner must be a project admin), `project addon logs|events` work on an addon that belongs to that environment alone: not external, not on the shared instance server, and not mounted by any other environment.

## Editors and production

A 403 `production_admin_required` is the role, not a bug: don't retry it. An editor (and their tokens) may build, roll back, promote, restart, wake production and run its crons now. Changing its variables, settings, domains, addons or crons, stop/start, `apply` and picking an image tag take a project admin. Elsewhere too, a tag production never ran can't go where production's secrets are mounted (an `environment add` env), nor be promoted into production: use an env group (`kuso environment create`), whose secrets start empty, and a project admin to promote it. A variable read from a shared secret the service doesn't subscribe needs an admin as well. Make the change in another environment (the message names the command), or ask the user to have an admin do it. New environments get empty databases; seeding or sharing production's needs an admin. Table: docs/ROLES.md.
