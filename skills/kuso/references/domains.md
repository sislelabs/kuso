# Base domain and custom domains

## Base domain & custom domains

- `kuso project create <p> --domain <base>` / `kuso project update <p> --domain <base>`
  sets the project base domain. Each service's auto-host is `<svc>.<base>`
  (the service whose short name == project gets the apex `<base>`). Changing it
  rewrites every env still on the old default host and re-mints certs.
- **Custom domains** (`shop.example.com`, `api.shop.example.com`) are added with
  `kuso domains add <p> <svc> <host>` (a public host is always HTTPS; `--no-tls` is for a name that can't get a certificate). They land as the
  env's `additionalHosts` and get their own LE cert. `--env <name>` scopes to one
  env; without it the host is mirrored onto the PRODUCTION env. DNS must already
  point at the cluster IP — kuso doesn't manage your registrar. `kuso domains add`
  prints the A record to create; `kuso api GET config/ingress` returns the same
  IPs. On older servers without that endpoint, use the IP the kuso dashboard
  domain resolves to (`dig +short <kuso-domain>`).
- A service can serve on its auto-host AND its custom hosts simultaneously.
  Make the base domain your real domain (`--domain shop.example.com`) so the primary
  host is `<svc>.shop.example.com` rather than `<svc>.<cluster-base>`.

## Path routing, redirects, headers

```bash
kuso domains add <p> api shop.com --path /api --strip-path
kuso domains add <p> web www.shop.com --redirect-to shop.com
kuso domains add <p> web shop.com --header 'X-Frame-Options: DENY'
```

- A path serves itself and everything under it (`/api`, not `/apiary`); without `--strip-path` the app sees the full path. Two services of ONE project may split a host; two projects never can.
- Redirects keep path and query (GET 301, others 308). The redirecting host needs DNS and its own certificate.
- Re-adding a host updates its rules; `--replace` clears the ones left out; `--env <n>` sets them on one environment. Previews and env-group clones get no rules.
