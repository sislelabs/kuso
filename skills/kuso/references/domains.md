# Base domain and custom domains

## Base domain & custom domains

- `kuso project create <p> --domain <base>` / `kuso project update <p> --domain <base>`
  sets the project base domain. Each service's auto-host is `<svc>.<base>`
  (the service whose short name == project gets the apex `<base>`). Changing it
  rewrites every env still on the old default host and re-mints certs (v0.17.26+).
- **Custom domains** (`tickero.bg`, `api.tickero.bg`) are added with
  `kuso domains add <p> <svc> <host>` (`--no-tls` for HTTP-only). They land as the
  env's `additionalHosts` and get their own LE cert. `--env <name>` scopes to one
  env; without it the host is mirrored onto the PRODUCTION env. DNS must already
  point at the cluster IP — kuso doesn't manage your registrar. `kuso domains add`
  prints the A record to create; `kuso api GET config/ingress` returns the same
  IPs. On older servers without that endpoint, use the IP the kuso dashboard
  domain resolves to (`dig +short <kuso-domain>`).
- A service can serve on its auto-host AND its custom hosts simultaneously.
  Make the base domain your real domain (`--domain tickero.bg`) so the primary
  host is `<svc>.tickero.bg` rather than `<svc>.<cluster-base>`.
