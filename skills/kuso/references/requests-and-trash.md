# Change requests and the recycle bin

## Change requests

Changing production needs a project admin. An editor, or someone whose access covers only some environments, gets `production_admin_required` instead. They can send that change to the project's admins as a change request:

```bash
kuso env set shop web LOG_LEVEL=debug --propose --propose-reason "chasing a bug in checkout"
kuso request list                  # yours, and those you can decide
kuso request show <id>             # what it changes, who asked, why
kuso request approve <id> --note "ok"
kuso request reject <id>           # an admin declines; the requester withdraws their own
```

- `--propose` works on any command. It does something only when production refuses the change. A change production allows is made as usual.
- Approving replays the stored request as the approving admin, so every check runs again. If the service, environment, addon or plain variable it changes was changed after the request was made, the request is out of date (`stale`) and nothing is applied. Ask for it again.
- A request never stores a secret value. A plain variable (`LOG_LEVEL=debug`) can be proposed; one whose name or value looks like a credential (`API_KEY`, `*_SECRET`, a URL or DSN with a password, a webhook URL), a `--secret` value, a password or a file is refused. Propose a reference such as `${{ db.DATABASE_URL }}` instead, or ask an admin to set the value.
- A change kuso refused while applying it, after part of it was made, can't be proposed either.
- Requests expire after 7 days. Both sides get a notification (`access.change_request`) on every decision, and each one is in the audit log.
- MCP: `change_requests` with `action: propose`, `tool` and `arguments` (the writing tool and its arguments), then `list`, `show`, `approve` and `reject`.
- `kuso requests` (plural) is a different command: the HTTP requests a service served.

## Recycle bin

Deleting a service, environment, addon or project moves it to its project's recycle bin. While it is there:

- it is stopped: no pods, its crons paused. An addon's scheduled backups pause too; backup health shows it as in the bin, not as failing. A service's volume backups keep running on their schedule. Its data, volumes and credentials stay.
- its name stays taken. It is hidden from lists, and changing it is refused until it is restored: `kuso secret set --env` and `kuso build trigger --env` on a binned environment too.
- domains stay with it. They are released only when it is purged.

```bash
kuso trash list [project]
kuso trash restore shop service/web     # or addon/db, environment/staging (a whole environment; envgroup/staging also works), project/shop
kuso trash purge shop addon/db          # delete for good now, asks for the name
kuso service delete shop web --now      # skip the bin; on something already in the bin, deletes it for good and drops the item
kuso service delete shop web --with-environments   # web is in staging too
```

- A service that an environment (staging and the like) has a copy of is only deleted with `--with-environments`: the copies go with it, and so do the databases of an environment that has no service left. Without the flag the delete is refused and names them.
- After 48 hours (the server's `KUSO_TRASH_RETENTION`; `0` turns the bin off) the item is deleted the way the delete asked, with `--purge-data` too if it was given. A later `delete --now` without `--purge-data` calls that purge off and says so: the data stays until you delete with `--purge-data --now`.
- A delete that was cut short (the server restarted) is finished by deleting again, or undone with a restore. A purge then answers 409, "nothing was deleted", and leaves the item in the bin.
- A pull request's preview is never kept.
- Under `-o json` the answer has `"deferred": "recycle_bin"`, and `"deferred": "change_request"` when the change waits for an admin. The exit code is 0 for both, so test the field.
- An addon that variables still reference (`${{ db.KEY }}`) is refused, by delete and by purge, and the error names them. Change those variables first. `--force` overrides, and then the next pod using one fails to start.
- Restoring or purging what production runs needs a project admin, as does a whole project or an item deleted with `--purge-data`.
- MCP: `trash` with `list`, `restore` and `purge` (`item` is `kind:name`).
