---
name: smoke-tests
description: Use before opening a PR that touches server-go/, operator/, cli/, mcp/ or web/, or when something looks broken after a refactor. Lists the test layers (unit, MCP integration, kind CRD dry-run, sandbox e2e, install/join/upgrade/failover suites) in cost order and what each catches.
---

# kuso smoke tests

There are five layers of smoke tests, in increasing order of cost and coverage. Run the cheapest one first.

## Level 1: per-subproject unit tests

Fast (sub-second to a few seconds). No external dependencies.

```bash
make verify                # web typecheck + every go.work module's tests + CLI/API parity + sandbox manifest drift + chart/RBAC/CRD-guard checks
make test-db               # Go tests incl. the Postgres-backed ones, then the concurrent packages with -race, = the CI gate
make test-docker           # the *_Docker tests that run real images (KUSO_TEST_DOCKER=1); CI splits them over several jobs
# Or per-subproject:
cd server-go && go test ./...
cd cli && go test ./...
cd mcp && go test ./...
cd web && pnpm typecheck && pnpm test   # tsc + vitest unit tests
cd operator && for c in helm-charts/*/; do helm lint "$c"; done
```

What they catch: pure logic bugs, type errors, helm template syntax, broken imports, and (via `verify-parity`) new HTTP routes added without a matching CLI command.

The repo's pre-push hook (`make hooks-install` once per clone) runs the same validation on touched modules; `make verify-ci` runs the full matrix locally (includes `next build` + the kind CRD dry-run).

## Level 2: MCP integration test (3a)

Builds the `kuso-mcp` binary, spawns it as a child process pointed at a fake kuso server, drives it via the MCP SDK over stdio.

```bash
cd mcp && go test -tags=integration ./...
```

What it catches: tool registration regressions, JSON args/results shape bugs, transport wiring issues, env var handling, `--read-only` flag plumbing. Around 7s wall time.

## Level 3: CRD dry-run on kind (3b)

Brings up a kind cluster, applies every CRD, server-side-dry-runs every sample CR.

```bash
hack/smoke/crd-dryrun.sh                  # creates and tears down kuso-smoke cluster
KEEP_CLUSTER=1 hack/smoke/crd-dryrun.sh   # leave cluster running for inspection
```

What it catches: CRD schema regressions, group/kind/plural mismatches, rebrand artifacts in operator manifests. Around 30-60s wall time.

Required tools: `kind`, `kubectl`, Docker.

## Level 4: sandbox end-to-end

A disposable single-node kuso (k3s in Docker) built from the working tree. See `hack/sandbox/README.md`.

```bash
make sandbox-up       # build images, start k3s, install kuso, log the CLI in
make sandbox-smoke    # project → dockerfile + nixpacks builds → live HTTP → postgres addon → rebuild → rollback → delete
SMOKE=isolation,backup,preview,sleep,registry make sandbox-smoke   # opt-in scenario groups (or SMOKE=all)
make sandbox-down
```

Parallel agents: `KUSO_SANDBOX_NAME=<lane> make sandbox-up` gives each its own instance on free ports; later commands in that checkout target it. Check `make sandbox-doctor` first: ~1.6 GB RAM and ~8.5 GB disk per instance.

What it catches: real operator + server install, the full deploy lifecycle, backups/restore against a bundled S3, PR previews from signed webhooks (`hack/sandbox/gh-event`), scale-to-zero, network isolation, registry auth. Minutes, not seconds. Required tools: Docker, `curl`, `jq`, `openssl`.

## Level 5: install, join, upgrade, failover, restore

Five suites that need whole machines, 10 to 40 minutes each. GitHub Actions runs them every night (`.github/workflows/e2e.yml`, also by hand from the Actions tab); they don't gate merges or releases.

```bash
make e2e-install     # hack/install.sh on an empty server, TLS over ACME, a second run
make e2e-join        # a second server joins with `kuso node add-token`'s command, builds, is removed
make e2e-upgrade     # the last release with data on it -> this tree through the real updater, and a rollback
make e2e-failover    # HA postgres/redis/nats on three nodes: lost pods, a lost node, `kuso node remove`
make e2e-pitr        # point-in-time restore of a postgres addon
make e2e-down
```

Run one before you open a PR that touches what it covers:

| You changed | Run |
| --- | --- |
| `hack/install.sh`, `deploy/`, image pins, cert-manager or Traefik settings | `e2e-install` |
| `internal/nodejoin`, `node_bootstrap.go`, `node_prep.sh`, `merge_registries` | `e2e-join` |
| `build/updater/`, `internal/updater`, DB migrations, chart templates (a changed pod template restarts apps) | `e2e-upgrade` |
| HA templates, `heal_ha.go`, `nodewatch`, `kuso node remove`, the CloudNativePG pin | `e2e-failover` |
| `files/pitr-*.sh`, `internal/backup` restore paths | `e2e-pitr` |

They need PyYAML and about 8 GB of RAM in Docker with nothing else running, so run one at a time. `hack/sandbox/README.md` lists what they fake (public DNS, Let's Encrypt, GitHub releases).

When you've shipped a change and want to know what's covered, the order is: run Level 1 first (cheap, broad). If it passes, run Level 2 if you touched `mcp/`. Run Level 3 if you touched `operator/`. Run Level 4 for anything that changes deploy behaviour, and the Level 5 suite that covers what you touched. Don't skip Level 3 on operator changes — CRD bugs are how you spend a Saturday afternoon hunting a typo.
