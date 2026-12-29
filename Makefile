.PHONY: help ship roll dry-run web typecheck test test-db

# Repository helpers. The release flow lives in hack/release.sh — the
# Makefile is just an ergonomic shim so common invocations are one
# token long.

help:
	@echo "kuso make targets:"
	@echo ""
	@echo "  RELEASE (use these — they're the supported entry points):"
	@echo ""
	@echo "  make dry-run VERSION=v0.7.12"
	@echo "      preview what 'make ship' would do — no docker push,"
	@echo "      no gh release, no git push. ALWAYS run this first."
	@echo ""
	@echo "  make ship VERSION=v0.7.12 BREAKING=no"
	@echo "      RELEASE A NEW VERSION: bump version files, build web,"
	@echo "      push kuso-server image to ghcr, detect operator/ changes"
	@echo "      (auto-build operator image), cross-build CLI binaries,"
	@echo "      regenerate CHANGELOG, cut GH release with all assets,"
	@echo "      git commit + tag + push."
	@echo "      BREAKING=yes|no is required: yes when existing users have to act"
	@echo "      or lose behaviour. Refuses to ship off main, behind origin/main,"
	@echo "      or without a green CI run for HEAD; the refusal names the"
	@echo "      FORCE=<red|running|unknown|branch|behind> that skips it."
	@echo ""
	@echo "      Does NOT roll any cluster. Each kuso install pulls"
	@echo "      itself forward via /api/system/update — instances poll"
	@echo "      GH for new releases on their own."
	@echo ""
	@echo "  Live instances upgrade themselves:"
	@echo "      kuso upgrade                    # update to latest"
	@echo "      kuso upgrade --version vX.Y.Z   # pin to a tag"
	@echo "      (or click Update in the dashboard)"
	@echo ""
	@echo "  DEV:"
	@echo "  make typecheck    # tsc on web/"
	@echo "  make web          # pnpm --dir web build"
	@echo "  make test         # go test ./... in every go.work module"
	@echo "  make test-db      # same, plus the Postgres-backed tests (-race, one DB per"
	@echo "                    # package on a throwaway postgres:16-alpine) — what CI runs"
	@echo "  make test-docker  # the *_Docker tests that run real images (CI runs them too)"
	@echo "  make test-pkg PKG=./internal/addons/... [RUN=TestX] [ARGS=-count=2]"
	@echo "  make audit        # CI's audit job: gofmt, shellcheck, govulncheck, pnpm audit, drift"
	@echo "  make test-changed # packages touched since origin/main + dependents"
	@echo "  make test-db-up / test-db-down   # keep this worktree's test DB alive"
	@echo ""
	@echo "  SANDBOX (disposable kuso in Docker, built from this tree):"
	@echo "  make sandbox-up       # build images, start k3s in docker, install kuso"
	@echo "  make sandbox-reload   # rebuild + restart server and operator"
	@echo "  make sandbox-smoke    # scripted end-to-end check (SMOKE=isolation,backup,... for more)"
	@echo "  make sandbox-doctor   # Docker disk + every sandbox instance's ports/memory"
	@echo "  make sandbox-down     # delete containers, volumes and local state"
	@echo "  make e2e-install      # hack/install.sh on an empty server, with TLS over ACME"
	@echo "  make e2e-join         # a second server joins, runs a build, is removed"
	@echo "  make e2e-upgrade      # last release -> this tree with data on it, and a rollback"
	@echo "  make e2e-failover     # HA addons on three nodes: lost pods, lost nodes"
	@echo "  make e2e-pitr         # point-in-time restore of a postgres addon"
	@echo "  make e2e-down         # delete everything the e2e targets made"
	@echo ""
	@echo "  Local-only escape hatch (you almost never want this):"
	@echo "  make local-roll VERSION=vX.Y.Z"
	@echo "      ssh into the configured KUSO_RELEASE_HOST and"
	@echo "      'kubectl set image' to that already-released tag."
	@echo "      For your dev test cluster only — production should"
	@echo "      always self-update."

VERSION ?=

# `make ship` builds artifacts + cuts a GH release. It does NOT touch
# any kuso instance; instances poll the GH releases endpoint and pull
# themselves forward via the in-built updater. That keeps the release
# flow stateless w.r.t. cluster topology — same path your dev box,
# customer A's box, and customer B's box take.
ship:
	@if [ -z "$(VERSION)" ]; then echo "usage: make ship VERSION=vX.Y.Z BREAKING=yes|no" >&2; exit 2; fi
	@case "$(BREAKING)" in yes|no) ;; *) echo "make ship needs BREAKING=yes or BREAKING=no: does this release break anything for existing users?" >&2; exit 2 ;; esac
	@KUSO_RELEASE_COMMIT=1 KUSO_RELEASE_GH=1 KUSO_RELEASE_CLI=1 ./hack/release.sh $(VERSION)

# `make dry-run` mirrors `make ship` but with --dry-run, so you can
# preview the side effects of a release before paying the docker-push
# + git-push cost. Recommended before every real release.
dry-run:
	@if [ -z "$(VERSION)" ]; then echo "usage: make dry-run VERSION=vX.Y.Z" >&2; exit 2; fi
	@KUSO_RELEASE_ALLOW_DIRTY=1 KUSO_RELEASE_COMMIT=1 KUSO_RELEASE_GH=1 KUSO_RELEASE_CLI=1 ./hack/release.sh --dry-run $(VERSION)

# `make local-roll` is the dev-only escape hatch: ssh into the test
# cluster KUSO_RELEASE_HOST=kuso.sislelabs.com and `kubectl set image`
# to a tag that's already on ghcr. Almost no one should run this —
# production clusters self-update. Useful only when iterating on the
# updater itself (where the in-cluster path is what you're debugging).
local-roll:
	@if [ -z "$(VERSION)" ]; then echo "usage: make local-roll VERSION=vX.Y.Z" >&2; exit 2; fi
	@KUSO_RELEASE_ROLL=1 KUSO_RELEASE_SKIP_BUILD=1 ./hack/release.sh $(VERSION)

# Deprecated targets — they used to ssh into a cluster as part of
# release. That's now `make local-roll` only.
.PHONY: release release-roll release-roll-commit roll
release release-roll release-roll-commit roll:
	@echo "==> 'make $@' is deprecated." >&2
	@echo "==> Releases ('make ship') no longer roll any cluster — instances self-update." >&2
	@echo "==> If you really want to ssh+kubectl from your laptop, use 'make local-roll'." >&2
	@exit 2

web:
	@cd web && pnpm build

typecheck:
	@cd web && pnpm typecheck

# Every go.work module (server-go, cli, mcp, compose, coolify, api/apiv1),
# read from go.work the same way .github/workflows/test.yml does. One go
# test over all module paths, so packages of every module build and run in
# parallel.
test:
	@go test $$(go list -m -f '{{.Path}}/...')
	@cd build/incident-bot && GOWORK=off go vet ./... && GOWORK=off go test ./...

# test-db: the CI-equivalent run (go test -race ./... in every module with
# KUSO_TEST_PG_DSN set; CI splits it into -short plus `make test-long`).
# Dozens of test files t.Skip() without the DSN, so
# `make test` alone never exercises them. The DB tests truncate tables in
# t.Cleanup, so packages must not share a database: go test -exec runs each
# package's binary under server-go/cmd/pgtestexec, which gives it its own.
#
# hack/testdb.sh gives every invocation its own database, so these targets
# can run concurrently from several worktrees (or twice in one): on this
# worktree's session container when `make test-db-up` started one, else on
# a fresh container that is removed on exit. Container name and preferred
# host port derive from the worktree path; TEST_PG_CONTAINER / TEST_PG_PORT
# override them. Output is teed to .testlogs/.
#
#   make test-db
#   make test-pkg PKG=./internal/addons/...          # module-relative: MOD=server-go
#   make test-pkg PKG="cli/pkg/... server-go/internal/db" RUN=TestFoo ARGS="-count=2 -shuffle=on"
#   make test-changed [BASE=origin/main]             # touched packages + in-module dependents
#   make test-db-up / test-db-down                   # keep one DB alive for a session
TEST_PG_PORT ?=
TEST_PG_CONTAINER ?=
PKG ?=
MOD ?= server-go
RUN ?=
ARGS ?=
BASE ?= origin/main
TESTDB = TEST_PG_PORT="$(TEST_PG_PORT)" TEST_PG_CONTAINER="$(TEST_PG_CONTAINER)" \
	MOD="$(MOD)" RUN="$(RUN)" ARGS="$(ARGS)" bash hack/testdb.sh

.PHONY: test-pkg test-changed test-db-up test-db-down test-docker test-long
test-db:
	@$(TESTDB) all
	@cd build/incident-bot && GOWORK=off go vet ./... && GOWORK=off go test -race ./...

# test-long: the packages whose tests check testing.Short(), without
# -short, against KUSO_TEST_PG_DSN (CI's "long tests" job; make test-db
# runs them too).
PGTESTEXEC_DIR ?= $(or $(TMPDIR),/tmp)
test-long:
	@test -n "$$KUSO_TEST_PG_DSN" || { echo "test-long needs KUSO_TEST_PG_DSN (make test-db runs these tests too)" >&2; exit 2; }
	@cd server-go && go build -o "$(PGTESTEXEC_DIR)/pgtestexec" ./cmd/pgtestexec && \
	pkgs="$$(grep -rl 'testing.Short()' --include='*_test.go' . | xargs -n1 dirname | sort -u)"; \
	[ -n "$$pkgs" ] || { echo "no tests check testing.Short()" >&2; exit 1; }; \
	go test -race -timeout 30m -exec "$(PGTESTEXEC_DIR)/pgtestexec" $$pkgs

# test-docker: the tests that run real images (backup prune in the backup
# image, the s3 snapshot round trip against two MinIOs). They skip unless
# KUSO_TEST_DOCKER=1 and are selected by their _Docker name suffix.
# SHARD=kube or SHARD=rest runs half of them (CI's two jobs).
SHARD ?=
test-docker:
	@cd server-go && pkgs="$$(grep -rlE 'func Test[A-Za-z0-9_]+_Docker\(' --include='*_test.go' . | xargs -n1 dirname | sort -u)"; \
	case "$(SHARD)" in \
	  kube) pkgs="$$(echo "$$pkgs" | grep -x './internal/kube')" ;; \
	  rest) pkgs="$$(echo "$$pkgs" | grep -vx './internal/kube')" ;; \
	  "") ;; \
	  *) echo "unknown SHARD=$(SHARD)" >&2; exit 2 ;; \
	esac; \
	[ -n "$$pkgs" ] || { echo "no _Docker tests found" >&2; exit 1; }; \
	KUSO_TEST_DOCKER=1 go test -race -timeout 25m -run '_Docker$$' $$pkgs

test-pkg:
	@if [ -z "$(PKG)" ]; then echo "usage: make test-pkg PKG=./internal/addons/... [RUN=TestName] [ARGS=...]" >&2; exit 2; fi
	@$(TESTDB) pkg $(PKG)

test-changed:
	@$(TESTDB) changed $(BASE)

test-db-up:
	@$(TESTDB) up

test-db-down:
	@$(TESTDB) down

# verify: lightweight CI gate. Runs typechecks + tests + a CLI/API
# parity grep that catches new HTTP routes added without a matching
# CLI command. Not airtight — it's a heuristic — but it surfaces the
# common "added an endpoint, forgot the CLI" mistake before review.
.PHONY: verify verify-parity update-goldens chart-check chart-apiserver
verify: typecheck test verify-parity audit chart-check

# audit: every step of CI's `audit` job (gofmt, shellcheck, embedded install
# scripts, sandbox drift, govulncheck, pnpm audit). audit-fast skips the two
# that need the network; the pre-push hook runs it on every push.
.PHONY: audit audit-fast
audit:
	@hack/ci/audit.sh

audit-fast:
	@hack/ci/audit.sh fast

# chart-check: the text-level chart/CRD checks from CI's `charts` job
# (operator RBAC coverage, YAML-ambiguous names, fixture coverage, CRD guard
# release-impact and release-gate fixtures), and that the web and CLI types
# generated from the server's are current.
chart-check:
	@python3 hack/chart-check.py rbac names kinds inject
	@python3 hack/crd_guard_test.py
	@python3 hack/release_key_test.py
	@python3 hack/release_impact_test.py
	@python3 hack/release_gate_test.py
	@cd server-go && go test -count=1 ./internal/wiretypes/

# chart-apiserver: CI's apiserver dry-run against a throwaway kind cluster.
chart-apiserver:
	@set -e; kind create cluster --name kuso-chart-check --wait 120s >/dev/null; \
	trap 'kind delete cluster --name kuso-chart-check >/dev/null 2>&1 || true' EXIT; \
	kubectl config use-context kind-kuso-chart-check >/dev/null; \
	bash hack/ci/apiserver-validate.sh

verify-parity:
	@bash hack/verify-parity.sh

# The sandbox applies deploy/*.yaml from its own list; this fails when a
# manifest was added to deploy/ without deciding whether the sandbox gets it.
.PHONY: verify-sandbox sandbox-up sandbox-reload sandbox-smoke sandbox-down sandbox-doctor
verify-sandbox:
	@bash hack/sandbox/check-drift.sh

# Disposable single-node kuso in Docker, built from the working tree.
# See hack/sandbox/README.md.
sandbox-up:
	@bash hack/sandbox/up.sh

sandbox-reload:
	@bash hack/sandbox/reload.sh $(TARGET)

sandbox-smoke:
	@bash hack/sandbox/smoke.sh

sandbox-down:
	@bash hack/sandbox/down.sh

sandbox-doctor:
	@bash hack/sandbox/doctor.sh

# The end-to-end suites .github/workflows/e2e.yml runs nightly. Each brings up
# what it needs; e2e-failover and e2e-pitr share a three-node sandbox named
# "e2e".
.PHONY: e2e-install e2e-join e2e-upgrade e2e-failover e2e-pitr e2e-down
e2e-install e2e-join e2e-upgrade:
	@bash hack/sandbox/hosts/run.sh $(@:e2e-%=%)

e2e-failover e2e-pitr: export KUSO_SANDBOX_NAME := e2e
e2e-failover: export KUSO_SANDBOX_AGENTS := 2
e2e-failover e2e-pitr:
	@bash hack/sandbox/up.sh
	@SMOKE=$(@:e2e-%=%) bash hack/sandbox/smoke.sh

e2e-down:
	@bash hack/sandbox/hosts/run.sh down
	@KUSO_SANDBOX_NAME=e2e bash hack/sandbox/down.sh

# hooks-install points git at hack/hooks/ for its hooks (currently just
# pre-push). The merge gate is GitHub Actions (.github/workflows/test.yml);
# the pre-push hook is a fast local pre-check. Run this once per clone.
.PHONY: hooks-install verify-ci
hooks-install:
	@git config core.hooksPath hack/hooks
	@echo "==> git core.hooksPath set to hack/hooks (pre-push validation active)."
	@echo "    Bypass a single push with 'git push --no-verify'."

# verify-ci runs the full pre-push validation across the whole tree in
# FULL mode (includes 'next build' + the kind CRD dry-run), regardless
# of which paths changed — the local equivalent of the old CI matrix.
# The hook itself only validates touched modules and skips the heavy
# steps unless KUSO_HOOK_FULL=1.
verify-ci:
	@KUSO_HOOK_FULL=1 bash hack/hooks/pre-push origin < /dev/null

update-goldens:
	@cd server-go && KUSO_UPDATE_GOLDENS=1 go test ./internal/kube/ ./internal/wiretypes/ -run 'TestCRDSchema_GoldenStable|TypesAreCurrent'

# CLI builds — writes kuso-{darwin,linux}-{amd64,arm64} into dist/.
# Used by the release flow (hack/release.sh attaches them as GitHub
# release assets so the install-cli.sh one-liner works); run locally
# with `make cli`. CLI_VERSION is injected via ldflags so `kuso version`
# reports the tag instead of v0.1.0-dev.
CLI_VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
CLI_LDFLAGS = -X kuso/cmd/kusoCli/version.ldflagsVersion=$(CLI_VERSION)

.PHONY: cli cli-darwin-arm64 cli-darwin-amd64 cli-linux-amd64 cli-linux-arm64
cli: cli-darwin-arm64 cli-darwin-amd64 cli-linux-amd64 cli-linux-arm64
cli-darwin-arm64:
	@mkdir -p dist
	@cd cli && GOOS=darwin GOARCH=arm64 go build -ldflags="$(CLI_LDFLAGS)" -o ../dist/kuso-darwin-arm64 ./cmd
cli-darwin-amd64:
	@mkdir -p dist
	@cd cli && GOOS=darwin GOARCH=amd64 go build -ldflags="$(CLI_LDFLAGS)" -o ../dist/kuso-darwin-amd64 ./cmd
cli-linux-amd64:
	@mkdir -p dist
	@cd cli && GOOS=linux GOARCH=amd64 go build -ldflags="$(CLI_LDFLAGS)" -o ../dist/kuso-linux-amd64 ./cmd
cli-linux-arm64:
	@mkdir -p dist
	@cd cli && GOOS=linux GOARCH=arm64 go build -ldflags="$(CLI_LDFLAGS)" -o ../dist/kuso-linux-arm64 ./cmd

# Sync hack/install*.sh into the embed dir consumed by server-go.
# server-go embeds these to serve them at /install.sh + /install-cli.sh,
# but Go's go:embed can't reach into ../../hack/. So this target keeps
# the embed copies in lock-step with the canonical sources. release.sh
# runs this before each server build.
.PHONY: sync-install-scripts
sync-install-scripts:
	@cp hack/install.sh server-go/internal/installscripts/scripts/install.sh
	@cp hack/install-cli.sh server-go/internal/installscripts/scripts/install-cli.sh
	@echo "synced install scripts → server-go/internal/installscripts/scripts/"

# Backup image — alpine + aws-cli + database clients. Referenced by the
# per-addon backup CronJobs and every restore/seed Job. Multi-arch: those
# pods follow the addon's placement, so an arm64 node needs its own
# variant. `make ship` builds and pushes it too (hack/release.sh 4a2a).
.PHONY: backup-image
BACKUP_VERSION ?= v0.9.0
backup-image:
	@docker buildx build --platform linux/amd64,linux/arm64 --push \
		-t ghcr.io/sislelabs/kuso-backup:$(BACKUP_VERSION) \
		-t ghcr.io/sislelabs/kuso-backup:latest \
		-f build/backup/Dockerfile build/backup

# Updater image — alpine + kubectl + curl + jq. Each release ships
# its own updater so the script that handles a v0.5.0 upgrade always
# matches the v0.5.0 manifest's expectations. The :latest tag is
# overwritten on every release so older instances upgrading to NEW
# pull the right script even when the cached :latest is stale.
.PHONY: updater-image
UPDATER_VERSION ?= v0.4.2
updater-image:
	@docker buildx build --platform linux/amd64,linux/arm64 --push \
		-t ghcr.io/sislelabs/kuso-updater:$(UPDATER_VERSION) \
		-t ghcr.io/sislelabs/kuso-updater:latest \
		-f build/updater/Dockerfile build/updater

# Incident-agent image — node20 + Claude Code CLI + kuso CLI + kubectl +
# git/gh. The investigate/implement Jobs run this. We cross-build the kuso
# CLI into the build context and bake it (KUSO_CLI_LOCAL) so the image never
# depends on a published CLI release existing yet.
.PHONY: incident-agent-image
INCIDENT_AGENT_VERSION ?= latest
incident-agent-image:
	@( cd cli && GOOS=linux GOARCH=amd64 go build -o ../build/incident-agent/kuso-linux-amd64 ./cmd )
	@docker buildx build --platform linux/amd64 --push \
		--build-arg KUSO_CLI_LOCAL=kuso-linux-amd64 \
		-t ghcr.io/sislelabs/kuso-incident-agent:$(INCIDENT_AGENT_VERSION) \
		-t ghcr.io/sislelabs/kuso-incident-agent:latest \
		-f build/incident-agent/Dockerfile build/incident-agent
	@rm -f build/incident-agent/kuso-linux-amd64

# Incident-bot image — the Discord two-way bridge (discordgo).
.PHONY: incident-bot-image
INCIDENT_BOT_VERSION ?= latest
incident-bot-image:
	@docker buildx build --platform linux/amd64 --push \
		-t ghcr.io/sislelabs/kuso-incident-bot:$(INCIDENT_BOT_VERSION) \
		-t ghcr.io/sislelabs/kuso-incident-bot:latest \
		-f build/incident-bot/Dockerfile build/incident-bot
