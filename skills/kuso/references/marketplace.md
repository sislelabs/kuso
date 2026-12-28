# Marketplace apps

## Marketplace — one-click self-hosted apps

```bash
kuso marketplace list                     # catalog (~45 apps): gitea, grafana, metabase, n8n,
kuso marketplace info uptime-kuma         #   obsidian-livesync, plausible, umami, uptime-kuma, vaultwarden, …
kuso marketplace deploy uptime-kuma --project tools --set host=status.example.com   # prompt keys: `info`
kuso marketplace deploy n8n --set host=n8n.example.com --dry-run   # render without applying
```

Deploy renders the app's kuso.yaml server-side (prompts filled via `--set`), ensures the project exists, and applies it through the normal apply flow — so the result is ordinary kuso services/addons you manage like any other.

After a deploy the command warns on stderr when the app's first visitor creates the admin account or it ships with a default login. Pass that on to the user at once: the hostname is public.

**Images that drop root themselves (setpriv/gosu) crash with exit 127** because kuso drops ALL capabilities by default. Fix is the opt-in per-service securityContext:

```bash
kuso project service set tools uptime-kuma \
  --cap-add SETUID --cap-add SETGID --allow-privilege-escalation on
```

Capabilities pass a server-side allowlist (escape-equivalent caps like `SYS_ADMIN` are rejected).

`--user-namespace on` runs a service's pods in a Kubernetes user namespace, so root in the container isn't root on the node (`default` turns it off; it rolls every env).

**`obsidian-livesync`** is CouchDB set up for the Obsidian Self-hosted LiveSync plugin; there's no init script to run.

- Password: `kuso shell <project> couchdb`, then `echo $COUCHDB_PASSWORD` (`secret list` never shows values). The username is the `admin_user` prompt, `admin` by default.
- First device: configure CouchDB by hand in the plugin (URL `https://<host>`, username, password, a database name) and set an end-to-end encryption passphrase. The plugin creates the database.
- Other devices: on the first one, run "Copy settings as a new Setup URI" and paste it on each new device.
- Changing `COUCHDB_PASSWORD` later, including `kuso apply --rotate-secrets`, does nothing: the admin is stored in the `local.d` volume on first start and the entrypoint never overwrites it. Change it through CouchDB's `_config` API instead.
- `kuso addon-backup` doesn't cover service volumes, so the vault isn't backed up by kuso.
