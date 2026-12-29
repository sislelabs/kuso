#!/usr/bin/env bash
#
# kuso single-command installer.
#
# Provisions k3s (if not already present), installs traefik + cert-manager
# + Let's Encrypt issuer + kuso CRDs + operator + server + in-cluster
# registry on a single Linux host.
#
# Architecture: every kuso install is its own k8s cluster. The script
# handles the gotchas:
#
#   - k3s containerd config to trust the registry on plain HTTP
#   - /etc/hosts entry on the host so kubelet can resolve the
#     in-cluster registry's DNS name when pulling images
#   - random KUSO_SESSION_KEY / JWT_SECRET / KUSO_ADMIN_PASSWORD
#     (printed once at the end so the user can record them)
#   - DNS pre-flight: refuses to provision Let's Encrypt unless
#     <domain> already resolves to this host's public IP, since
#     ACME failures eat into the rate-limit budget
#   - Let's Encrypt PROD by default — DNS pre-flight catches most
#     misconfigs. Pass --le-staging if you're iterating on DNS and
#     want to avoid the 50 certs/week prod rate limit; staging
#     certs are not browser-trusted but cost nothing.
#   - Optional interactive GitHub App wizard for repo deploys + OAuth
#
# After this script finishes, https://<KUSO_DOMAIN>/ serves the kuso UI.
# `kuso login --api https://<KUSO_DOMAIN> -u admin -p <printed>` works
# from any workstation with reachable DNS.
#
# Usage:
#   curl -sfL https://raw.githubusercontent.com/sislelabs/kuso/main/hack/install.sh \
#     | sudo bash -s -- --domain kuso.example.com --email you@example.com
#
#   # Or via env (older shells, sudo -E):
#   curl -sfL .../install.sh | sudo \
#     KUSO_DOMAIN=kuso.example.com KUSO_EMAIL=you@example.com bash
#
# Tunable env / flags:
#   KUSO_DOMAIN / --domain      hostname for kuso UI (REQUIRED)
#   KUSO_EMAIL  / --email       email for Let's Encrypt (REQUIRED)
#   KUSO_VERSION / --operator-version    operator image tag
#   KUSO_SERVER_VERSION / --server-version  server image tag
#   KUSO_REPO   / --repo        github source for raw manifests
#   KUSO_ADMIN_PASSWORD         override the auto-generated admin password
#                               (on a re-run, changes the account's password)
#   KUSO_SKIP_K3S=1             assume k3s + traefik already installed
#   KUSO_PLATFORM_REPLICAS      replicas of traefik, the activator and the
#                               control-plane pooler (default: 1 on a
#                               single node, 2 otherwise)
#   KUSO_K3S_VERSION            pin the k3s release (e.g. v1.35.4+k3s1);
#                               default: v1.36.8+k3s1 (bump deliberately)
#   KUSO_INSECURE_SECRETS=1     reuse the well-known dev secrets (kind/dev only)
#   KUSO_SKIP_DNS_CHECK=1       skip the pre-flight DNS resolve
#   KUSO_LE_ENV=staging|prod    which Let's Encrypt environment to use
#                               (default: prod). LE prod is rate-limited
#                               to 50 certs/week per registered domain
#                               (the eTLD+1, e.g. example.com), and 5
#                               failed validations per hour. Use staging
#                               while iterating on DNS — it has 30000
#                               certs/week limits but is not browser-
#                               trusted.
#   KUSO_GITHUB_APP_ENV         path to GitHub App credentials file
#                               (one KEY=VALUE per line — APP_ID, APP_SLUG,
#                               CLIENT_ID, CLIENT_SECRET, WEBHOOK_SECRET, ORG)
#   KUSO_GITHUB_APP_PEM         path to GitHub App private key .pem
#   KUSO_GITHUB_WIZARD=1        interactive prompts for the above on stdin

set -euo pipefail

# --- defaults ---
KUSO_DOMAIN="${KUSO_DOMAIN:-}"
KUSO_EMAIL="${KUSO_EMAIL:-}"
KUSO_VERSION="${KUSO_VERSION:-v0.62.0}"
KUSO_SERVER_VERSION="${KUSO_SERVER_VERSION:-v0.62.0}"
KUSO_REPO="${KUSO_REPO:-sislelabs/kuso}"
KUSO_LE_ENV="${KUSO_LE_ENV:-prod}"
# Public-TCP entrypoint pool for addons (docs/superpowers/specs/
# 2026-05-21-tcp-proxy-design.md). Traefik entrypoints are static
# config, so the pool must be declared at traefik install time; the
# kuso server's allocator (KUSO_TCP_PROXY_PORTS env on kuso-server,
# wired below) only hands out ports from this range, and the kusoaddon
# chart renders IngressRouteTCPs bound to the matching tcp-<port>
# entrypoints. Set to "0" (or empty) to disable the feature.
KUSO_TCP_PROXY_PORTS="${KUSO_TCP_PROXY_PORTS:-30000-30019}"

# --- arg parsing ---
# Both flags and env vars are accepted. Flags win when both are
# set — call site clarity > env state.
while [[ $# -gt 0 ]]; do
  case "$1" in
    --domain)            KUSO_DOMAIN="$2"; shift 2 ;;
    --email)             KUSO_EMAIL="$2"; shift 2 ;;
    --operator-version)  KUSO_VERSION="$2"; shift 2 ;;
    --server-version)    KUSO_SERVER_VERSION="$2"; shift 2 ;;
    --repo)              KUSO_REPO="$2"; shift 2 ;;
    --le-prod)           KUSO_LE_ENV="prod"; shift ;;
    --le-staging)        KUSO_LE_ENV="staging"; shift ;;
    --no-dns-check)      KUSO_SKIP_DNS_CHECK=1; shift ;;
    --github-wizard)     KUSO_GITHUB_WIZARD=1; shift ;;
    -h|--help)
      # Heredoc, NOT `sed "$0"`: in the documented `curl … | bash -s -- -h`
      # invocation $0 is "bash", so a self-sed reads the wrong file and
      # prints garbage — exactly the pipe mode the usage advertises.
      cat <<'USAGE'
kuso single-command installer.

Provisions k3s (if absent) + traefik + cert-manager + Let's Encrypt issuer
+ kuso CRDs + operator + server + in-cluster registry on a single Linux host.
After it finishes, https://<KUSO_DOMAIN>/ serves the kuso UI.

Usage:
  curl -sfL https://raw.githubusercontent.com/sislelabs/kuso/main/hack/install.sh \
    | sudo bash -s -- --domain kuso.example.com --email you@example.com

Prerequisites:
  - a fresh root-capable Ubuntu/Debian host, at least 2 vCPU and 4 GB RAM
    (that runs kuso plus a small app, its database and one build at a time)
  - DNS: <domain> (and a *.<domain> wildcard for previews) → this host's public IP
  - inbound TCP 80 + 443 open (ACME http-01 + traefik); 6443 if you add nodes

Flags / env:
  --domain / KUSO_DOMAIN                 hostname for kuso UI (REQUIRED)
  --email  / KUSO_EMAIL                  email for Let's Encrypt (REQUIRED)
  --operator-version / KUSO_VERSION      operator image tag
  --server-version / KUSO_SERVER_VERSION server image tag
  --repo   / KUSO_REPO                   github source for raw manifests
  --le-staging (KUSO_LE_ENV=staging)     use LE staging (avoids the prod
                                         50 certs/week + 5 failed/hr limits;
                                         not browser-trusted)
  --no-dns-check (KUSO_SKIP_DNS_CHECK=1) skip the pre-flight DNS resolve
  --github-wizard (KUSO_GITHUB_WIZARD=1) interactive GitHub App setup
  KUSO_ADMIN_PASSWORD                    override the generated admin password; on a
                                         re-run, changes the admin account's password
  KUSO_BLOCK_NODE_IPS=on|off             keep app pods and builds off the nodes'
                                         public IPs (default on for fresh installs)
  KUSO_SKIP_K3S=1                        assume k3s + traefik already installed
  KUSO_PLATFORM_REPLICAS=1|2             replicas of traefik, the activator and the
                                         control-plane pooler (default 1 on a
                                         single node, 2 with more nodes)
  KUSO_K3S_VERSION                       pin the k3s release (default: v1.36.8+k3s1)
  KUSO_TCP_PROXY_PORTS                   traefik entrypoint pool for addon
                                         public-TCP endpoints (default
                                         30000-30019; 0 disables)
  KUSO_ACCESS_LOG=off|errors|all         traefik JSON access log that feeds the
                                         request log (default off; errors = 4xx,
                                         5xx and slow requests only)
  KUSO_REGISTRY_STORAGE=100Gi            size of a new registry volume (default
                                         20Gi, less on a small disk; sizing:
                                         docs/LOG_PARTITIONING.md)
  KUSO_SKIP_ARCH_CHECK=1                 skip the CPU architecture checks (only
                                         with self-built images)
  KUSO_REF                               git ref for manifests (default: the
                                         server release tag, whose signed
                                         manifest bundle is verified; any
                                         other ref is applied unverified)
  KUSO_ALLOW_UNVERIFIED_MANIFESTS=1      skip release signature verification
                                         (releases without a signed bundle)

To remove kuso: hack/uninstall.sh
USAGE
      exit 0
      ;;
    *) printf 'unknown flag: %s\n' "$1" >&2; exit 2 ;;
  esac
done

# Manifests (CRDs, deploy/*.yaml) are pulled from KUSO_REF on GitHub.
# Defaults to the server release TAG so manifests and the running image
# come from the SAME release — `make ship` runs `gh release create
# $VERSION`, which creates the git tag, so the tag is guaranteed to exist.
# Pinning to the tag (not "main") makes installs hermetic: an unrelated
# change on main can no longer break every fresh install before the next
# release. Pass KUSO_REF=main (or a sha) to override for dev installs.
KUSO_REF="${KUSO_REF:-$KUSO_SERVER_VERSION}"
KUSO_RAW="https://raw.githubusercontent.com/${KUSO_REPO}/${KUSO_REF}"

# --- styling ---
log()  { printf '\033[1;36m==>\033[0m %s\n' "$*"; }
warn() { printf '\033[1;33m==>\033[0m %s\n' "$*"; }
die()  { printf '\033[1;31m==>\033[0m %s\n' "$*" >&2; exit 1; }

# --- signed release manifests ---
# Ed25519 release-signing public keys, separated by spaces; a release signed
# by any of them is good (server-go/internal/updater/releasekey.pub;
# release.sh refuses to ship when the two differ).
KUSO_RELEASE_PUBKEY="PA/PGYRHPzk4HkFDek3poIQjFeOyMc+5Nq5zBLhnRks="
KUSO_MANIFEST_TREE=""
# Tag (or tag@digest once prepare_manifests verified release.json) the
# server/operator manifests are rewritten to.
KUSO_SERVER_IMAGE_REF="$KUSO_SERVER_VERSION"
KUSO_OPERATOR_IMAGE_REF="$KUSO_VERSION"

# prepare_manifests downloads the release's signed release.json, verifies
# it against KUSO_RELEASE_PUBKEY, then fetches install-manifests.tar.gz
# (a release asset, immutable once published) and checks it against the
# signed sha256. Every manifest below is then read from that tree rather
# than from raw.githubusercontent.com/<tag>, since a git tag can be moved.
prepare_manifests() {
  if [[ "$KUSO_REF" != "$KUSO_SERVER_VERSION" ]]; then
    warn "KUSO_REF=${KUSO_REF} is not the server release (${KUSO_SERVER_VERSION}): manifests come from that git ref UNVERIFIED — dev installs only"
    return 0
  fi
  if [[ "${KUSO_ALLOW_UNVERIFIED_MANIFESTS:-0}" == "1" ]]; then
    warn "KUSO_ALLOW_UNVERIFIED_MANIFESTS=1: applying manifests from git tag ${KUSO_REF} WITHOUT signature verification"
    return 0
  fi
  local unverified_hint="set KUSO_ALLOW_UNVERIFIED_MANIFESTS=1 to install from the git tag without verification"
  command -v openssl >/dev/null 2>&1 \
    || die "openssl is needed to verify the signed release (apt-get install openssl), or ${unverified_hint}"
  local dir base sha url got
  dir="$(mktemp -d)"
  base="https://github.com/${KUSO_REPO}/releases/download/${KUSO_SERVER_VERSION}"
  log "verifying signed release ${KUSO_SERVER_VERSION}"
  curl -fsSL --retry 3 "${base}/release.json" -o "${dir}/release.json" \
    || die "could not download ${base}/release.json — ${unverified_hint}"
  curl -fsSL --retry 3 "${base}/release.json.sig" -o "${dir}/release.json.sig" \
    || die "release ${KUSO_SERVER_VERSION} has no release.json.sig — ${unverified_hint}"
  tr -d '[:space:]' < "${dir}/release.json.sig" | openssl base64 -d -A > "${dir}/sig.raw" || true
  local key signed=0
  for key in $KUSO_RELEASE_PUBKEY; do
    # DER SubjectPublicKeyInfo for Ed25519: fixed 12-byte prefix + raw key.
    { printf '\x30\x2a\x30\x05\x06\x03\x2b\x65\x70\x03\x21\x00'
      printf '%s' "$key" | openssl base64 -d -A; } > "${dir}/pub.der"
    if openssl pkeyutl -verify -pubin -keyform DER -inkey "${dir}/pub.der" -rawin \
        -in "${dir}/release.json" -sigfile "${dir}/sig.raw" >/dev/null 2>&1; then
      signed=1
      break
    fi
  done
  [[ "$signed" == "1" ]] \
    || die "release.json signature verification FAILED for ${KUSO_SERVER_VERSION} (tampered release, or openssl older than 3.0) — refusing to install. ${unverified_hint}"
  # Releases without the field were built for linux/amd64 only.
  local platforms
  platforms="$(sed -nE 's/^ *"platforms": *\[([^]]*)\].*/\1/p' "${dir}/release.json")"
  if [[ -n "${KUSO_PLATFORM:-}" && "${platforms:-\"linux/amd64\"}" != *"\"${KUSO_PLATFORM}\""* && "${KUSO_SKIP_ARCH_CHECK:-0}" != "1" ]]; then
    die "release ${KUSO_SERVER_VERSION} has no ${KUSO_PLATFORM} images: every kuso pod on this host would fail with 'exec format error'. Install a release that has them (KUSO_SERVER_VERSION=vX.Y.Z), or use an x86_64 host."
  fi
  sha="$(awk '/"installManifests"/{f=1} f && /"sha256"/{gsub(/[^0-9a-f]/, "", $2); print $2; exit}' FS='": ' "${dir}/release.json")"
  url="$(awk '/"installManifests"/{f=1} f && /"url"/{gsub(/^ *"|",? *$/, "", $2); print $2; exit}' FS='": ' "${dir}/release.json")"
  if [[ ! "$sha" =~ ^[0-9a-f]{64}$ || "$url" != "${base}/install-manifests.tar.gz" ]]; then
    die "release ${KUSO_SERVER_VERSION} predates signed install bundles — ${unverified_hint}"
  fi
  curl -fsSL --retry 3 "$url" -o "${dir}/install-manifests.tar.gz" || die "could not download ${url}"
  if command -v sha256sum >/dev/null 2>&1; then
    got="$(sha256sum "${dir}/install-manifests.tar.gz" | awk '{print $1}')"
  else
    got="$(shasum -a 256 "${dir}/install-manifests.tar.gz" | awk '{print $1}')"
  fi
  [[ "$got" == "$sha" ]] \
    || die "install-manifests.tar.gz sha256 ${got} does not match the signed release (${sha}) — refusing to install"
  mkdir -p "${dir}/tree"
  tar -xzf "${dir}/install-manifests.tar.gz" -C "${dir}/tree"
  KUSO_MANIFEST_TREE="${dir}/tree"
  # The bundle's kuso images are tags; the signed release.json carries
  # tag@digest. Run exactly those bytes when the tags match what we install.
  local ref
  ref="$(sed -nE 's|.*"server": *\{ *"image": *"[^"]*/kuso-server-go:([^"]+)".*|\1|p' "${dir}/release.json" | head -n1)"
  got="$(sed -nE 's|^ *"version": *"([^"]+)".*|\1|p' "${dir}/release.json" | head -n1)"
  [[ "$got" == "$KUSO_SERVER_VERSION" ]] \
    || die "the signed release.json of ${KUSO_SERVER_VERSION} is for version ${got:-?} — refusing to install"
  # A tag can be moved after the release was signed; the digest can't.
  [[ "$ref" == "${KUSO_SERVER_VERSION}@sha256:"* ]] \
    || die "release ${KUSO_SERVER_VERSION} names no digest for the kuso-server image (${ref:-none}) — ${unverified_hint}"
  KUSO_SERVER_IMAGE_REF="$ref"
  ref="$(sed -nE 's|.*"operator": *\{ *"image": *"[^"]*/kuso-operator:([^"]+)".*|\1|p' "${dir}/release.json" | head -n1)"
  if [[ -n "${KUSO_VERSION:-}" && "$ref" == "${KUSO_VERSION}@sha256:"* ]]; then
    KUSO_OPERATOR_IMAGE_REF="$ref"
  else
    warn "no signed digest for kuso-operator ${KUSO_VERSION:-?}: installing it by tag"
  fi
  log "release ${KUSO_SERVER_VERSION} verified; manifests from its signed bundle (server ${KUSO_SERVER_IMAGE_REF}, operator ${KUSO_OPERATOR_IMAGE_REF:-?})"
}

# kuso_manifest <repo path>: a manifest from the verified bundle, or from
# the raw git ref when prepare_manifests allowed that.
kuso_manifest() {
  if [[ -n "$KUSO_MANIFEST_TREE" ]]; then
    cat "${KUSO_MANIFEST_TREE}/$1"
  else
    curl -fsSL "${KUSO_RAW}/$1"
  fi
}

# fetch_pinned <url> <sha256> <label>: downloads a third-party manifest,
# checks it against the pinned sha256 and prints the local path. An empty
# sha256 (a version override without its hash) is refused unless
# KUSO_ALLOW_UNVERIFIED_MANIFESTS=1.
fetch_pinned() {
  local url="$1" want="$2" label="$3" out got
  out="$(mktemp)"
  curl -fsSL --retry 3 "$url" -o "$out" || { warn "download failed: ${url}"; return 1; }
  if [[ -z "$want" ]]; then
    if [[ "${KUSO_ALLOW_UNVERIFIED_MANIFESTS:-0}" == "1" ]]; then
      warn "${label}: no pinned sha256, applying unverified (KUSO_ALLOW_UNVERIFIED_MANIFESTS=1)"
      printf '%s' "$out"
      return 0
    fi
    warn "${label}: no pinned sha256 for this version; pass its sha256 or set KUSO_ALLOW_UNVERIFIED_MANIFESTS=1"
    return 1
  fi
  if command -v sha256sum >/dev/null 2>&1; then
    got="$(sha256sum "$out" | awk '{print $1}')"
  else
    got="$(shasum -a 256 "$out" | awk '{print $1}')"
  fi
  if [[ "$got" != "$want" ]]; then
    warn "${label}: sha256 ${got} does not match the pinned ${want}; refusing to apply"
    return 1
  fi
  printf '%s' "$out"
}

random_string() {
  if command -v openssl >/dev/null 2>&1; then
    openssl rand -base64 32 | tr -dc 'A-Za-z0-9' | head -c 32
  else
    head -c 64 /dev/urandom | tr -dc 'A-Za-z0-9' | head -c 32
  fi
}

# -------- 0. pre-flight --------

# Required inputs. Hard fail with the install URL example so the user
# can re-invoke correctly from the error.
if [[ -z "$KUSO_DOMAIN" ]]; then
  die "missing --domain.  Example: curl ... | sudo bash -s -- --domain kuso.example.com --email you@example.com"
fi
if [[ -z "$KUSO_EMAIL" ]]; then
  die "missing --email (Let's Encrypt registration email)"
fi

# Must run as root because we touch /etc/rancher/k3s/, /etc/hosts,
# and run systemctl. Refusing here saves a confusing partial install.
if [[ $EUID -ne 0 ]]; then
  die "install.sh must run as root.  Re-invoke with sudo."
fi

# OS check. k3s officially supports Ubuntu 22/24 + Debian 12/13.
# Other distros may work but we don't test them — refuse loudly so
# someone running CentOS doesn't end up with a partial install they
# have to debug at midnight.
if [[ -r /etc/os-release ]]; then
  # shellcheck disable=SC1091
  . /etc/os-release
  case "${ID:-}" in
    ubuntu)
      case "${VERSION_ID:-}" in
        22.04|24.04) ;;
        *) warn "untested Ubuntu version ${VERSION_ID}; install may fail. Continuing." ;;
      esac
      ;;
    debian)
      case "${VERSION_ID:-}" in
        12|13) ;;
        *) warn "untested Debian version ${VERSION_ID}; install may fail. Continuing." ;;
      esac
      ;;
    *)
      warn "untested OS ${ID:-unknown}; install may fail. Continuing." ;;
  esac
else
  warn "/etc/os-release not found; can't verify OS. Continuing."
fi

# Architecture check: kuso's images exist for x86_64 and arm64. On any
# other CPU every kuso pod would crash with `exec format error`, which
# looks nothing like an arch problem. prepare_manifests checks that the
# release being installed really has images for this one.
ARCH="$(uname -m)"
case "$ARCH" in
  x86_64|amd64) KUSO_PLATFORM="linux/amd64" ;;
  aarch64|arm64) KUSO_PLATFORM="linux/arm64" ;;
  *)
    if [[ "${KUSO_SKIP_ARCH_CHECK:-0}" == "1" ]]; then
      warn "unsupported CPU architecture ${ARCH} — continuing because KUSO_SKIP_ARCH_CHECK=1 (you must supply your own ${ARCH} images)"
    else
      die "unsupported CPU architecture: ${ARCH}.
kuso runs on x86_64 (amd64) and arm64 servers. If you build your own
images for ${ARCH}, re-run with KUSO_SKIP_ARCH_CHECK=1."
    fi
    ;;
esac

# DNS pre-flight. Without this, Let's Encrypt http-01 challenges fail
# silently and the user thinks the install hung. The fix is always
# "you need to point a DNS A record at this box first" — so we check
# up front and tell them exactly that.
if [[ "${KUSO_SKIP_DNS_CHECK:-0}" != "1" ]]; then
  log "checking DNS for ${KUSO_DOMAIN}"
  # Public IPv4 of this host. Multiple fallbacks in case one
  # service is down or rate-limits us.
  PUBLIC_IP=""
  for url in https://api.ipify.org https://ifconfig.me/ip https://icanhazip.com; do
    PUBLIC_IP=$(curl -fsSL --max-time 5 "$url" 2>/dev/null | tr -d '\n' || true)
    [[ -n "$PUBLIC_IP" ]] && break
  done
  if [[ -z "$PUBLIC_IP" ]]; then
    warn "couldn't determine this host's public IP — skipping DNS check"
  else
    # A name with an AAAA record answers "getent hosts" with that first.
    RESOLVED=$(getent ahostsv4 "$KUSO_DOMAIN" | awk '{print $1}' | sort -u || true)
    [[ -n "$RESOLVED" ]] || RESOLVED=$(getent hosts "$KUSO_DOMAIN" | awk '{print $1}' || true)
    if [[ -z "$RESOLVED" ]]; then
      die "DNS lookup for ${KUSO_DOMAIN} returned no answer.

Add an A record pointing ${KUSO_DOMAIN} at ${PUBLIC_IP} (and a wildcard
*.${KUSO_DOMAIN} for deployed apps). Wait for propagation, then re-run.

Or pass --no-dns-check to skip this guard (Let's Encrypt will still
fail, but you'll be on your own for diagnosis)."
    fi
    if ! grep -qxF -- "$PUBLIC_IP" <<<"$RESOLVED"; then
      warn "DNS for ${KUSO_DOMAIN} resolves to ${RESOLVED//$'\n'/, } but this host is ${PUBLIC_IP}."
      warn "Let's Encrypt will fail until DNS converges."
      if [[ "$KUSO_LE_ENV" == "prod" ]]; then
        warn "You're on LE prod (default). Each failed validation eats your 5/hour budget."
        warn "If DNS is still propagating, re-run with --le-staging to avoid burning prod quota."
      fi
    else
      log "DNS check OK (${KUSO_DOMAIN} -> ${PUBLIC_IP})"
    fi
  fi
fi

# -------- 0b. host size --------
# 2 vCPU / 4 GB is the smallest host kuso is sized for: the platform
# requests about 1 core and 1.8 GiB, k3s keeps ~0.75 GiB back, and that
# leaves room for a small app, its database and one build. A 4 GB VPS reports ~3.8 GiB, hence 3500.
MIN_CPUS=2
MIN_MEM_MIB=3500
host_cpus="$(nproc 2>/dev/null || echo 0)"
host_mem_mib="$(awk '/^MemTotal:/ { printf "%d", $2 / 1024 }' /proc/meminfo 2>/dev/null || echo 0)"
if (( host_cpus < MIN_CPUS || host_mem_mib < MIN_MEM_MIB )); then
  warn "this host has ${host_cpus} vCPU / ${host_mem_mib} MiB; kuso needs at least ${MIN_CPUS} vCPU / 4 GB."
  warn "The install continues, but apps and builds may stay Pending for lack of room."
fi

# system_reserved_mib CP MIB: memory kept back from pods on a node of MIB
# MiB for the OS, k3s and containerd, none of which have a pod request.
# CP is the node's control-plane label ("true" on a server). A server runs
# the apiserver and datastore too: 512Mi + 1/16 of RAM, 768Mi to 1Gi (k3s
# server + containerd measured ~1Gi with 29 pods). An agent: 384Mi + 1/32,
# 512Mi to 768Mi. nodejoin.systemReservedCmd is the agent twin.
system_reserved_mib() {
  local base=384 div=32 lo=512 hi=768 r
  if [[ "$1" == "true" ]]; then base=512 div=16 lo=768 hi=1024; fi
  r=$(( base + $2 / div ))
  if (( r < lo )); then r=$lo; fi
  if (( r > hi )); then r=$hi; fi
  echo "$r"
}

mem_mib() {
  awk -v v="$1" 'BEGIN {
    n = v + 0; u = v; sub(/^[0-9.]+/, "", u)
    if (u == "Ki") m = n / 1024
    else if (u == "Mi") m = n
    else if (u == "Gi") m = n * 1024
    else if (u == "Ti") m = n * 1048576
    else if (u == "k") m = n * 1000 / 1048576
    else if (u == "M") m = n * 1e6 / 1048576
    else if (u == "G") m = n * 1e9 / 1048576
    else m = n / 1048576
    printf "%d\n", m
  }'
}

NODE_MEM_JSONPATH='{range .items[*]}{.metadata.labels.node-role\.kubernetes\.io/control-plane}|{.status.capacity.memory}|{.status.allocatable.memory}{"\n"}{end}'

# app_mem_mib reads "<control-plane label>|<capacity>|<allocatable>[|<x>]"
# per node and prints the MiB pods can use there ("<n>Mi[|<x>]"). Nodes
# installed before kuso reserved system memory report allocatable ==
# capacity, so the reserve comes off here as well.
app_mem_mib() {
  local cp cap alloc extra c a r
  while IFS='|' read -r cp cap alloc extra; do
    [[ -n "$cap" ]] || continue
    c="$(mem_mib "$cap")"
    a="$(mem_mib "${alloc:-$cap}")"
    r=$(( c - $(system_reserved_mib "$cp" "$c") ))
    if (( a < r )); then r=$a; fi
    printf '%sMi%s\n' "$r" "${extra:+|$extra}"
  done
}

# -------- 1. k3s --------
if [[ "${KUSO_SKIP_K3S:-0}" != "1" ]] && ! command -v k3s >/dev/null 2>&1; then
  log "installing k3s (single-node, traefik disabled — we install our own)"
  # --secrets-encryption enables AES-CBC encryption-at-rest for kube
  # Secrets in k3s's kine datastore. Without this, every Secret
  # (kuso-server-secrets, kuso-postgres-conn, kuso-github-app, every
  # addon's connection-string secret, every clone-token) sits in
  # plaintext on disk. Disk theft → full credential compromise.
  # The flag must be passed at install — adding it later requires
  # an Encryption-Provider-Config rotation procedure. Disable via
  # KUSO_SKIP_SECRETS_ENCRYPTION=1 only when integrating with an
  # external KMS that handles encryption at the storage layer.
  # --write-kubeconfig-mode=600: the kubeconfig at /etc/rancher/k3s/
  # k3s.yaml is a cluster-admin credential. 644 would let ANY local
  # user read it and own the cluster. This script runs as root (see
  # the EUID gate above) and every kubectl below runs as root too, so
  # root-only is safe. Operators who want unprivileged kubectl access
  # should copy the file to ~/.kube/config with their own perms.
  K3S_EXTRA="--disable=traefik --tls-san=${KUSO_DOMAIN} --write-kubeconfig-mode=600"
  if [[ "${KUSO_SKIP_SECRETS_ENCRYPTION:-0}" != "1" ]]; then
    K3S_EXTRA="${K3S_EXTRA} --secrets-encryption"
  fi
  # A separate agent token, so the Add Node flow (nodejoin) hands joining
  # workers a credential that can only join agents. Without it they get
  # the server token, which also unlocks the cluster CA keys. A config
  # drop-in (root-only) rather than a flag keeps it out of the systemd
  # unit, which is world-readable. Fresh installs only: k3s can't take an
  # agent token after the cluster exists.
  mkdir -p /etc/rancher/k3s/config.yaml.d
  ( umask 077; printf 'agent-token: "%s"\n' "$(random_string)$(random_string)" \
      > /etc/rancher/k3s/config.yaml.d/50-kuso-agent-token.yaml )
  # Without a reserve, allocatable == capacity: the scheduler hands the
  # ~1Gi k3s and containerd use to pods, and a build OOM-kills the node.
  # A kubelet drop-in (k3s >= v1.32), not --kubelet-arg; fresh installs
  # only, so an upgrade never restarts k3s.
  mkdir -p /var/lib/rancher/k3s/agent/etc/kubelet.conf.d
  printf 'apiVersion: kubelet.config.k8s.io/v1beta1\nkind: KubeletConfiguration\nsystemReserved:\n  memory: %sMi\n' \
    "$(system_reserved_mib true "$host_mem_mib")" \
    > /var/lib/rancher/k3s/agent/etc/kubelet.conf.d/50-kuso-system-reserved.conf
  # Node joins pin their agent to the server's version (nodejoin), so this
  # choice carries to every node added later.
  # Pinned, not "stable channel": a fresh install months from now must
  # get the k3s minor this release was tested against. Bump deliberately.
  # The installer runs as root, so it is a pinned release's script checked
  # against its sha256, not whatever get.k3s.io serves today. It installs
  # any KUSO_K3S_VERSION. Bump together with nodejoin.K3sInstallerURL.
  K3S_INSTALLER_URL="https://raw.githubusercontent.com/k3s-io/k3s/v1.36.8%2Bk3s1/install.sh"
  K3S_INSTALLER_SHA256="46177d4c99440b4c0311b67233823a8e8a2fc09693f6c89af1a7161e152fbfad"
  k3s_installer="$(fetch_pinned "$K3S_INSTALLER_URL" "$K3S_INSTALLER_SHA256" "k3s installer")" \
    || die "could not download a verified k3s installer"
  INSTALL_K3S_VERSION="${KUSO_K3S_VERSION:-v1.36.8+k3s1}" INSTALL_K3S_EXEC="${K3S_EXTRA}" sh "$k3s_installer"
  rm -f "$k3s_installer"
  K3S_FRESH=1
else
  log "k3s already present; skipping install"
fi

# -------- 1b. protect the control plane from workload CPU/IO storms --------
# The k3s server process is the apiserver, the scheduler AND the writer
# for the SQLite datastore (state.db) on local disk. It runs in
# system.slice with no resource guarantees by default, while every
# tenant pod runs in kubepods.slice with a CPU request behind it. Under
# a CPU or IO storm on this node -- a build is the usual culprit -- the
# kernel has no reason to favour k3s, so kubelet housekeeping stalls and
# EVERY tenant's health probes start timing out, not just the busy one.
#
# CPUWeight/IOWeight are relative shares, not caps: k3s still uses the
# whole box when nothing else wants it, but wins decisively under
# contention. MemoryMin is a hard reclaim floor the kernel will not take
# back. Applied as a drop-in so a k3s upgrade cannot clobber it.
log "applying k3s control-plane resource protection"
mkdir -p /etc/systemd/system/k3s.service.d
cat > /etc/systemd/system/k3s.service.d/10-resource-protection.conf <<'EOF'
[Service]
CPUWeight=10000
IOWeight=10000
MemoryMin=1G
EOF
# On Go defaults the k3s server held ~2x its live heap (2.1Gi resident
# for ~0.8Gi live on a 15Gi node). GOGC=50 plus a soft cap halves that;
# GOMEMLIMIT only makes the GC work harder near the cap, it never kills.
cat > /etc/systemd/system/k3s.service.d/20-go-memory.conf <<'EOF'
[Service]
Environment=GOGC=50
Environment=GOMEMLIMIT=1600MiB
EOF
systemctl daemon-reload 2>/dev/null || true

# -------- 2. registry trust + /etc/hosts --------
# merge_registries FILE HOST [USER PASS]: print FILE with kuso's registry
# HOST added (its old entry and marker replaced). Other mirrors and configs
# are kept. KUSO_REG_REMOVE=1 only removes the kuso entry. Non-zero when the
# file uses a layout this can't edit safely.
merge_registries() {
  local file="$1" host="$2" user="${3:-}" pass="${4:-}" marker=""
  [ -f "$file" ] || file=/dev/null
  if [ -n "$pass" ]; then
    marker=$(printf '%s' "$user:$pass" | sha256sum | cut -c1-16)
  fi
  REG_HOST="$host" REG_USER="$user" REG_PASS="$pass" REG_MARKER="$marker" \
  awk -v remove="${KUSO_REG_REMOVE:-0}" '
    function indent(l) { match(l, /^ */); return RLENGTH }
    function key(l) { sub(/^ +/, "", l); sub(/: *(#.*)?$/, "", l); gsub(/["\047]/, "", l); return l }
    function pad(n,  s) { s = ""; while (n-- > 0) s = s " "; return s }
    function entry(sec,  p) {
      p = pad(step[sec] ? step[sec] : 2)
      if (sec == "mirrors") {
        print p "\"" ENVIRON["REG_HOST"] "\":"
        print p "  endpoint:"
        print p "    - \"http://" ENVIRON["REG_HOST"] "\""
        return
      }
      print p "\"" ENVIRON["REG_HOST"] "\":"
      print p "  tls:"
      print p "    insecure_skip_verify: true"
      if (ENVIRON["REG_PASS"] != "") {
        print p "  auth:"
        print p "    username: \"" ENVIRON["REG_USER"] "\""
        print p "    password: \"" ENVIRON["REG_PASS"] "\""
      }
    }
    /\t/ { bad = 1 }
    { line[++n] = $0 }
    /^[^ #]/ {
      sec = $0; sub(/:.*/, "", sec)
      if (sec == "mirrors" || sec == "configs") {
        if ($0 !~ /^[a-z]+: *(\{\})? *(#.*)?$/) bad = 1
      } else if ($0 !~ /^---/) { sec = "" }
    }
    sec != "" && /^ +[^ #]/ && !step[sec] { step[sec] = indent($0) }
    END {
      if (bad) exit 3
      sec = ""; skip = 0
      for (i = 1; i <= n; i++) {
        l = line[i]
        if (l ~ /^# kuso-registry-auth: /) continue
        if (l ~ /^[^ #]/) {
          skip = 0
          sec = l; sub(/:.*/, "", sec)
          if (sec == "mirrors" || sec == "configs") {
            seen[sec] = 1
            sub(/: *\{\}/, ":", l)
            print l
            if (!remove) entry(sec)
            continue
          }
        } else if (l ~ /^ *[^ ]/ && (sec == "mirrors" || sec == "configs")) {
          if (indent(l) <= step[sec]) skip = (l !~ /^ *#/ && key(l) == ENVIRON["REG_HOST"])
          if (skip) continue
        }
        print l
      }
      if (!remove) {
        if (!seen["mirrors"]) { print "mirrors:"; entry("mirrors") }
        if (!seen["configs"]) { print "configs:"; entry("configs") }
        if (ENVIRON["REG_MARKER"] != "") print "# kuso-registry-auth: " ENVIRON["REG_MARKER"]
      }
    }
  ' "$file"
}
# Re-run on an existing install: keep the kuso-registry credential, or a
# registry with auth enabled would refuse this node's pulls after the
# restart below. Fresh installs have no Secret yet and skip this.
if command -v kubectl >/dev/null 2>&1 && [ -f /etc/rancher/k3s/k3s.yaml ]; then
  REG_USER=$(KUBECONFIG=/etc/rancher/k3s/k3s.yaml kubectl -n kuso get secret kuso-registry-auth -o jsonpath='{.data.username}' 2>/dev/null | base64 -d 2>/dev/null || true)
  REG_PASS=$(KUBECONFIG=/etc/rancher/k3s/k3s.yaml kubectl -n kuso get secret kuso-registry-auth -o jsonpath='{.data.password}' 2>/dev/null | base64 -d 2>/dev/null || true)
  if [ -n "$REG_USER" ] && [ -n "$REG_PASS" ]; then
    log "keeping the kuso-registry credential in registries.yaml"
  fi
fi
# Fresh installs start with registry auth ON: mint the credential here so
# this node's containerd holds it before anything is pulled; section 8
# creates kuso-registry-auth with enabled=true and kuso-server fills in
# the htpasswd hash. Only on a k3s this script just installed (or a re-run
# of such an install that stopped before section 8, via the saved file):
# an existing cluster may have other nodes without the credential, and
# turning auth on there would break their pulls. KUSO_REGISTRY_AUTH=0 opts
# out.
REG_MINT=0
REG_MINT_FILE=/etc/rancher/k3s/kuso-registry-auth.env
if [[ -z "${REG_USER:-}" && "${KUSO_REGISTRY_AUTH:-1}" != "0" ]] \
    && [[ "${K3S_FRESH:-0}" == "1" || -s "$REG_MINT_FILE" ]]; then
  if [[ -s "$REG_MINT_FILE" ]]; then
    REG_PASS=$(sed -n 's/^REG_PASS=//p' "$REG_MINT_FILE")
  fi
  if [[ -z "${REG_PASS:-}" ]]; then
    REG_PASS=$(od -An -tx1 -N24 /dev/urandom | tr -d ' \n')
  fi
  REG_USER=kuso
  ( umask 077; mkdir -p /etc/rancher/k3s; printf 'REG_PASS=%s\n' "$REG_PASS" > "$REG_MINT_FILE" )
  REG_MINT=1
  log "minted the kuso-registry credential (registry auth on)"
fi

REG_FILE=/etc/rancher/k3s/registries.yaml
log "adding the in-cluster registry to ${REG_FILE} (insecure HTTP)"
mkdir -p /etc/rancher/k3s
# No credential unless both halves are known.
if [[ -z "${REG_USER:-}" || -z "${REG_PASS:-}" ]]; then REG_USER=""; REG_PASS=""; fi
if ! ( umask 077; merge_registries "$REG_FILE" "kuso-registry.kuso.svc.cluster.local:5000" "$REG_USER" "$REG_PASS" > "${REG_FILE}.new" ); then
  rm -f "${REG_FILE}.new"
  die "${REG_FILE} has a layout the installer can't extend (inline mappings or tabs). Rewrite its mirrors: and configs: sections in block style and re-run; nothing in it was changed."
fi
if [[ -f "$REG_FILE" ]] && ! cmp -s "$REG_FILE" "${REG_FILE}.new"; then
  cp -p "$REG_FILE" "${REG_FILE}.bak.$(date +%s)"
fi
mv "${REG_FILE}.new" "$REG_FILE"
chmod 600 "$REG_FILE"

# pg_instances LIVE HA: how many control-plane Postgres instances to apply.
pg_instances() {
  local live="$1" want=1
  if [[ "$2" == "1" || "$2" == "true" ]]; then want=3; fi
  if [[ "$live" =~ ^[0-9]+$ ]] && (( live > want )); then want="$live"; fi
  echo "$want"
}

# keep_replicas DEPLOYMENT WANT: WANT, or the live count when that is higher:
# a re-run must not undo a scale-up.
keep_replicas() {
  local live
  live=$(kubectl get deployment "$1" -n kuso -o jsonpath='{.spec.replicas}' 2>/dev/null) || live=""
  if [[ "$live" =~ ^[0-9]+$ ]] && (( live > $2 )); then echo "$live"; else echo "$2"; fi
}

# platform_replicas DEPLOYMENT: replicas for the activator and the pooler.
# KUSO_PLATFORM_REPLICAS wins, and one node needs one of each.
platform_replicas() {
  if [[ -n "${KUSO_PLATFORM_REPLICAS:-}" ]] || (( PLATFORM_REPLICAS == 1 )); then
    echo "$PLATFORM_REPLICAS"
  else
    keep_replicas "$1" "$PLATFORM_REPLICAS"
  fi
}

# buildkitd_mem_limit reads the memory pods can use on the build nodes, one
# quantity per line, and prints the buildkitd memory limit: 55% of the
# smallest, between 1Gi and 6Gi. A limit above what the host can give
# never fires: the host OOM-kills something else first. No input keeps 6Gi.
buildkitd_mem_limit() {
  awk '
    function mib(v,  n, u) {
      n = v + 0; u = v; sub(/^[0-9.]+/, "", u)
      if (u == "Ki") return n / 1024
      if (u == "Mi") return n
      if (u == "Gi") return n * 1024
      if (u == "Ti") return n * 1048576
      if (u == "k") return n * 1000 / 1048576
      if (u == "M") return n * 1e6 / 1048576
      if (u == "G") return n * 1e9 / 1048576
      return n / 1048576
    }
    $1 ~ /^[0-9]/ { m = mib($1); if (min == "" || m < min) min = m }
    END {
      if (min == "") { print "6Gi"; exit }
      l = int(min * 55 / 100)
      if (l >= 6144) { print "6Gi"; exit }
      if (l < 1024) l = 1024
      printf "%dMi\n", l
    }'
}

# disk_sizes reads the free KiB of the disk kuso's data lands on and prints
# the build cache cap, the registry, control-plane database and metrics
# sizes. The defaults (48G together) apply when half the free disk holds
# them; less scales each down, to no less than a floor. No input keeps the
# defaults.
disk_sizes() {
  awk '
    $1 ~ /^[0-9]+$/ { kib = $1 }
    END {
      f = kib / 1048576 / 2 / 48
      if (kib == "" || f >= 1) { print "16GB 20Gi 10Gi 2GB"; exit }
      bk = int(16 * f); if (bk < 4) bk = 4
      reg = int(20 * f); if (reg < 5) reg = 5
      pg = int(10 * f); if (pg < 2) pg = 2
      pr = int(2048 * f); if (pr < 512) pr = 512
      printf "%dGB %dGi %dGi %dMB\n", bk, reg, pg, pr
    }'
}

ensure_registry_hosts_entry() {
  local ip="$1"
  if ! grep -q '\bkuso-registry\.kuso\.svc\.cluster\.local\b' /etc/hosts 2>/dev/null; then
    echo "$ip kuso-registry.kuso.svc.cluster.local" >> /etc/hosts
    log "added /etc/hosts: $ip -> kuso-registry.kuso.svc.cluster.local"
  else
    sed -i.bak -E "s|^.*kuso-registry\.kuso\.svc\.cluster\.local.*\$|$ip kuso-registry.kuso.svc.cluster.local|" /etc/hosts
    log "updated /etc/hosts: $ip -> kuso-registry.kuso.svc.cluster.local"
  fi
}

if systemctl is-active --quiet k3s 2>/dev/null; then
  log "restarting k3s to pick up registries.yaml"
  systemctl restart k3s
fi

export KUBECONFIG=/etc/rancher/k3s/k3s.yaml
export PATH="$PATH:/usr/local/bin"

until kubectl get nodes 2>/dev/null | grep -q ' Ready '; do
  log "waiting for k3s control-plane to be Ready..."
  sleep 3
done
log "k3s ready"

# Extra replicas of traefik, the activator and the pooler only help when
# they can run on another node. On a single node they guard against
# nothing and still reserve CPU and memory, so one node gets one of each.
# A node added later doesn't change this; scale them by hand then.
KUSO_NODE_COUNT="$(kubectl get nodes --no-headers 2>/dev/null | wc -l | tr -d ' ' || true)"
if (( ${KUSO_NODE_COUNT:-0} > 1 )); then
  PLATFORM_REPLICAS="${KUSO_PLATFORM_REPLICAS:-2}"
else
  PLATFORM_REPLICAS="${KUSO_PLATFORM_REPLICAS:-1}"
fi
[[ "$PLATFORM_REPLICAS" =~ ^[1-9]$ ]] || die "KUSO_PLATFORM_REPLICAS must be 1-9, got '${PLATFORM_REPLICAS}'"

# -------- 3. helm --------
# Pinned + checksum-verified, deliberately NOT the upstream
# `get-helm-3 | bash` one-liner.
#
# That script is fetched from the helm repo's MOVING `main` branch and
# piped straight into a root shell: whatever is at that path at the
# moment you install is what executes with full privileges. A bad day
# upstream (compromised account, bad merge, or just an unreviewed
# change) becomes root on every cluster installed that day, with no
# record of what ran. Pinning the version and verifying the published
# SHA-256 means we execute a known artifact or nothing at all.
#
# Bumping: set HELM_VERSION, then update the checksum from
# https://get.helm.sh/helm-<version>-linux-<arch>.tar.gz.sha256sum
HELM_VERSION="${KUSO_HELM_VERSION:-v3.22.2}"
declare -A HELM_SHA256=(
  ["linux-amd64"]="ceb5ab7ba9f8e973a79c23fe68b5932dbf4f943cb2de0679aaf54e68794a9ffd"
  ["linux-arm64"]="1206981b10ab2ec836a94c9b9041712baf465d58bf89841d57366d4e04c80e7d"
)

install_helm() {
  local arch platform url tgz sum want tmp
  case "$(uname -m)" in
    x86_64)  arch="amd64" ;;
    aarch64|arm64) arch="arm64" ;;
    *) die "unsupported architecture for helm install: $(uname -m). Install helm manually, then re-run." ;;
  esac
  platform="linux-${arch}"
  want="${HELM_SHA256[$platform]:-}"
  [[ -n "$want" ]] || die "no pinned helm checksum for ${platform}; install helm manually, then re-run."

  tmp="$(mktemp -d)"
  # shellcheck disable=SC2064  # expand tmp now, not at trap time
  trap "rm -rf '$tmp'" RETURN
  url="https://get.helm.sh/helm-${HELM_VERSION}-${platform}.tar.gz"
  tgz="${tmp}/helm.tar.gz"

  log "installing helm ${HELM_VERSION} (${platform})"
  curl -fsSL "$url" -o "$tgz" || die "helm download failed: $url"

  if command -v sha256sum >/dev/null 2>&1; then
    sum="$(sha256sum "$tgz" | awk '{print $1}')"
  else
    sum="$(shasum -a 256 "$tgz" | awk '{print $1}')"
  fi
  if [[ "$sum" != "$want" ]]; then
    die "helm checksum MISMATCH for ${platform}
  expected: ${want}
  actual:   ${sum}
Refusing to install. Either the download was corrupted or the artifact
changed — do not bypass this."
  fi

  tar -xzf "$tgz" -C "$tmp" || die "helm extract failed"
  install -m 0755 "${tmp}/${platform}/helm" /usr/local/bin/helm || die "helm install failed"
  log "helm ${HELM_VERSION} installed (sha256 verified)"
}

if ! command -v helm >/dev/null 2>&1; then
  install_helm
fi

# kusoenvironment's preStop sleep needs Kubernetes >= 1.30; the chart drops
# the hook below that (each rollout then loses a request or two), so this
# is a heads-up, not a failure.
kube_minor="$(kubectl get --raw /version 2>/dev/null | sed -n 's/.*"minor": *"\([0-9]*\).*/\1/p' | head -n1 || true)"
if [[ -n "$kube_minor" ]] && (( kube_minor < 30 )); then
  warn "Kubernetes 1.${kube_minor} is older than the 1.30 kuso is tested on; upgrade k3s when you can."
fi

# -------- 4. traefik --------
# Public-TCP entrypoint pool: parse KUSO_TCP_PROXY_PORTS into per-port
# --set flags. Entrypoints are STATIC traefik config, so they have to
# exist before the kusoaddon chart's IngressRouteTCP can route anything
# — otherwise the route reconciles but traffic falls through to the
# web entrypoint's HTTP redirect. The kuso-server env var is wired
# after the server deploy below, and ONLY when the entrypoints are
# verifiably present, so the allocator can never hand out unreachable
# ports.
TCP_POOL_ARGS=()
TCP_POOL_LO=""
TCP_POOL_HI=""
if [[ "$KUSO_TCP_PROXY_PORTS" =~ ^([0-9]+)-([0-9]+)$ ]]; then
  TCP_POOL_LO="${BASH_REMATCH[1]}"
  TCP_POOL_HI="${BASH_REMATCH[2]}"
  if (( TCP_POOL_LO < 1024 || TCP_POOL_HI > 65535 || TCP_POOL_LO > TCP_POOL_HI )); then
    die "KUSO_TCP_PROXY_PORTS=${KUSO_TCP_PROXY_PORTS} is not a sane range (want 1024-65535, lo<=hi)"
  fi
  if (( TCP_POOL_HI - TCP_POOL_LO >= 100 )); then
    die "KUSO_TCP_PROXY_PORTS=${KUSO_TCP_PROXY_PORTS} spans $((TCP_POOL_HI - TCP_POOL_LO + 1)) ports — each one is a traefik entrypoint + LoadBalancer port; keep it under 100"
  fi
  for p in $(seq "$TCP_POOL_LO" "$TCP_POOL_HI"); do
    TCP_POOL_ARGS+=(
      --set "ports.tcp-${p}.port=${p}"
      --set "ports.tcp-${p}.expose.default=true"
      --set "ports.tcp-${p}.protocol=TCP"
    )
  done
elif [[ -n "$KUSO_TCP_PROXY_PORTS" && "$KUSO_TCP_PROXY_PORTS" != "0" ]]; then
  die "KUSO_TCP_PROXY_PORTS must look like 30000-30019 (or 0 to disable); got: ${KUSO_TCP_PROXY_PORTS}"
fi

# Traefik carries every public route (all projects, the kuso UI/API and
# addon public-TCP), so on more than one node it runs 2 replicas spread
# across nodes behind a PDB: a node drain (pkg-update reboot) or one
# crashed pod no longer takes down all ingress. A single node runs one
# replica and no PDB, which would only block draining that node.
TRAEFIK_AFFINITY='{"podAntiAffinity":{"preferredDuringSchedulingIgnoredDuringExecution":[{"weight":100,"podAffinityTerm":{"topologyKey":"kubernetes.io/hostname","labelSelector":{"matchLabels":{"app.kubernetes.io/name":"traefik"}}}}]}}'
# Resources: guaranteed CPU and memory, a memory limit sized for several
# thousand open connections per replica, and no CPU limit (a throttled
# proxy queues requests for every host). The CPU request is what an idle
# proxy needs with headroom, not a burst reservation. kuso-server's
# platformharden keeps these as floors and adds GOMEMLIMIT and the
# kuso-platform priority class on first boot.
TRAEFIK_HA_ARGS=(
  --set deployment.replicas="${PLATFORM_REPLICAS}"
  --set resources.requests.cpu=100m
  --set resources.requests.memory=256Mi
  --set resources.limits.memory=1Gi
)
# Request headers: traefik's default is 1 MiB per request. Held and
# proxied requests keep theirs in memory (traefik's and the activator's),
# so a few hundred 1 MiB requests to one sleeping host could OOM either.
# 64 KiB matches the activator's own limit.
TRAEFIK_HEADER_ARGS=(
  --set ports.web.http.maxHeaderBytes=65536
  --set ports.websecure.http.maxHeaderBytes=65536
)
if (( PLATFORM_REPLICAS > 1 )); then
  TRAEFIK_HA_ARGS+=(
    --set podDisruptionBudget.enabled=true
    --set podDisruptionBudget.minAvailable=1
    --set-json "affinity=${TRAEFIK_AFFINITY}"
  )
fi
# Local keeps the client's address; the default (Cluster) shows traefik a
# node's, so everyone shares one login limit and IP allowlists are refused.
# But a node without a traefik pod then serves nothing, so it is only set
# where there is one node.
TRAEFIK_CLIENT_IP_ARGS=(--set service.spec.externalTrafficPolicy=Local)
traefik_client_ip_hint() {
  warn "To keep client addresses (every node your DNS points at then needs a traefik pod):"
  warn "  helm upgrade traefik traefik/traefik -n traefik --reuse-values --version <installed chart version> ${TRAEFIK_CLIENT_IP_ARGS[*]}"
}
# Request log (docs/REQUEST_LOG.md): kuso-server reads traefik's access log
# off its pods. Opt-in, because on a busy proxy every line is CPU and disk.
# Query strings, headers and client addresses are never written.
TRAEFIK_ACCESS_LOG_ARGS=()
case "${KUSO_ACCESS_LOG:-off}" in
  off) ;;
  errors|all)
    TRAEFIK_ACCESS_LOG_ARGS=(
      --set accessLog.enabled=true
      --set accessLog.format=json
      --set accessLog.bufferingSize=1000
      --set accessLog.fields.defaultMode=drop
      --set accessLog.fields.headers.defaultMode=drop
      --set accessLog.fields.queryParameters.defaultMode=drop
    )
    for f in RequestHost RequestMethod RequestPath DownstreamStatus DownstreamContentSize Duration; do
      TRAEFIK_ACCESS_LOG_ARGS+=(--set "accessLog.fields.names.${f}=keep")
    done
    if [[ "$KUSO_ACCESS_LOG" == errors ]]; then
      TRAEFIK_ACCESS_LOG_ARGS+=(--set accessLog.filters.statusCodes=400-599 --set accessLog.filters.minDuration=1s)
    fi
    ;;
  *) die "KUSO_ACCESS_LOG must be off, errors or all; got: ${KUSO_ACCESS_LOG}" ;;
esac
if ! kubectl get svc -n traefik traefik >/dev/null 2>&1; then
  log "installing traefik${TCP_POOL_LO:+ (with public-TCP entrypoints tcp-${TCP_POOL_LO}..tcp-${TCP_POOL_HI})}"
  # Only for the `helm upgrade` commands suggested below on a later run;
  # this install uses the checked file.
  helm repo add traefik https://traefik.github.io/charts >/dev/null 2>&1 || true
  # Pinned chart: past majors changed the shape/defaults of the
  # ports.*.expose, podDisruptionBudget and allowExternalNameServices
  # values below; losing ExternalName support breaks every slept or
  # stopped service (activator routing). Bump deliberately, with the
  # sha256 from https://traefik.github.io/charts/index.yaml. A
  # KUSO_TRAEFIK_CHART_VERSION override needs its own
  # KUSO_TRAEFIK_CHART_SHA256.
  TRAEFIK_CHART_VERSION="${KUSO_TRAEFIK_CHART_VERSION:-42.3.1}"
  if [[ -z "${KUSO_TRAEFIK_CHART_VERSION:-}" ]]; then
    TRAEFIK_CHART_SHA256="984969e5f6959bfc410e74e07d4062e76cbd7af0b5df1abae60e5e64d6218dcd"
  else
    TRAEFIK_CHART_SHA256="${KUSO_TRAEFIK_CHART_SHA256:-}"
  fi
  # The pinned chart's own default (v3.7.17) is built with a Go that has
  # CVE-2026-97050. Drop this once the chart pin defaults to v3.7.23 or later.
  TRAEFIK_IMAGE_ARGS=()
  if [[ -z "${KUSO_TRAEFIK_CHART_VERSION:-}" ]]; then
    TRAEFIK_IMAGE_ARGS=(--set image.tag=v3.7.23)
  fi
  TRAEFIK_CHART="$(fetch_pinned \
    "https://traefik.github.io/charts/traefik/traefik-${TRAEFIK_CHART_VERSION}.tgz" \
    "$TRAEFIK_CHART_SHA256" "traefik chart ${TRAEFIK_CHART_VERSION}")" \
    || die "could not fetch a verified traefik chart; fix outbound network (or pass KUSO_TRAEFIK_CHART_SHA256 with KUSO_TRAEFIK_CHART_VERSION) and re-run this installer"
  if (( ${KUSO_NODE_COUNT:-0} > 1 )); then
    warn "several nodes: traefik will see a node's address instead of the client's, so clients share one login limit and IP allowlists are refused."
    traefik_client_ip_hint
    TRAEFIK_CLIENT_IP_ARGS=()
  else
    log "traefik keeps client addresses (externalTrafficPolicy=Local). If you add nodes, keep DNS on the one that runs traefik, or run traefik on each node DNS points at."
  fi
  helm upgrade --install traefik "$TRAEFIK_CHART" \
    -n traefik --create-namespace \
    --set ports.web.expose.default=true \
    --set ports.websecure.expose.default=true \
    --set service.spec.type=LoadBalancer \
    --set providers.kubernetesIngress.allowExternalNameServices=true \
    "${TRAEFIK_HA_ARGS[@]}" \
    "${TRAEFIK_HEADER_ARGS[@]}" \
    ${TRAEFIK_CLIENT_IP_ARGS[@]+"${TRAEFIK_CLIENT_IP_ARGS[@]}"} \
    ${TRAEFIK_IMAGE_ARGS[@]+"${TRAEFIK_IMAGE_ARGS[@]}"} \
    ${TRAEFIK_ACCESS_LOG_ARGS[@]+"${TRAEFIK_ACCESS_LOG_ARGS[@]}"} \
    "${TCP_POOL_ARGS[@]}" \
    --wait --timeout=180s >/dev/null
else
  log "traefik already installed; skipping"
  # Pre-existing traefik (KUSO_SKIP_K3S installs, re-runs of older
  # installers): we do NOT helm-upgrade it here — --reuse-values vs a
  # chart bump has its own footguns and the user may manage traefik
  # themselves. If the pool entrypoints are missing, public-TCP simply
  # stays disabled (the env-var wiring below verifies before enabling)
  # and we print the exact command to add them.
  if [[ -n "$TCP_POOL_LO" ]] && ! kubectl get svc -n traefik traefik \
      -o jsonpath='{.spec.ports[*].name}' 2>/dev/null | tr ' ' '\n' | grep -qx "tcp-${TCP_POOL_LO}"; then
    warn "traefik has no tcp-<port> entrypoint pool — addon public-TCP endpoints will stay disabled."
    warn "To add the pool to your existing traefik install:"
    warn "  helm upgrade traefik traefik/traefik -n traefik --reuse-values \\"
    warn "    \$(for p in \$(seq ${TCP_POOL_LO} ${TCP_POOL_HI}); do printf -- '--set ports.tcp-%s.port=%s --set ports.tcp-%s.expose.default=true --set ports.tcp-%s.protocol=TCP ' \$p \$p \$p \$p; done)"
    warn "then re-run this installer to wire KUSO_TCP_PROXY_PORTS onto kuso-server."
  fi
  if (( ${#TRAEFIK_ACCESS_LOG_ARGS[@]} > 0 )) && ! kubectl get deploy -n traefik traefik \
      -o jsonpath='{.spec.template.spec.containers[*].args}' 2>/dev/null | grep -q -- '--accesslog=true'; then
    warn "traefik writes no access log, so no requests are recorded. kuso never reconfigures an existing traefik."
    warn "To turn it on (rolls traefik once, one pod at a time; chart 42+, older charts: docs/REQUEST_LOG.md):"
    warn "  helm upgrade traefik traefik/traefik -n traefik --reuse-values --version <installed chart version> ${TRAEFIK_ACCESS_LOG_ARGS[*]}"
  fi
  if ! kubectl get deploy -n traefik traefik \
      -o jsonpath='{.spec.template.spec.containers[*].args}' 2>/dev/null | grep -q -- 'websecure.http.maxHeaderBytes='; then
    warn "traefik accepts up to 1 MiB of request headers, enough for one client to run it or the activator out of memory."
    warn "To cap them at 64 KiB (rolls traefik once; chart 42+):"
    warn "  helm upgrade traefik traefik/traefik -n traefik --reuse-values --version <installed chart version> ${TRAEFIK_HEADER_ARGS[*]}"
  fi
  if [[ "$(kubectl get svc -n traefik traefik -o jsonpath='{.spec.externalTrafficPolicy}' 2>/dev/null || true)" == "Cluster" ]]; then
    warn "traefik sees a node's address instead of the client's, so clients share one login limit and IP allowlists are refused."
    traefik_client_ip_hint
  fi
  traefik_replicas="$(kubectl get deploy -n traefik traefik -o jsonpath='{.spec.replicas}' 2>/dev/null || true)"
  if [[ "$traefik_replicas" == "1" ]] && (( PLATFORM_REPLICAS > 1 )); then
    warn "traefik runs a single replica with no PDB: one pod crash or node drain takes down all ingress."
    warn "To make it highly available (rolls traefik once):"
    warn "  helm upgrade traefik traefik/traefik -n traefik --reuse-values --set deployment.replicas=2 --set podDisruptionBudget.enabled=true --set podDisruptionBudget.minAvailable=1 --set-json 'affinity=${TRAEFIK_AFFINITY}'"
  fi
fi

# -------- 5. cert-manager --------
if ! kubectl get ns cert-manager >/dev/null 2>&1; then
  log "installing cert-manager"
  CERT_MANAGER_MANIFEST="$(fetch_pinned \
    https://github.com/cert-manager/cert-manager/releases/download/v1.21.4/cert-manager.yaml \
    f991562a22be0eebbcc6d77da3cb12ae600648774a193f36233ecbeeff230e41 "cert-manager v1.21.4")" \
    || die "could not fetch a verified cert-manager manifest; fix outbound network and re-run this installer"
  kubectl apply -f "$CERT_MANAGER_MANIFEST" >/dev/null
else
  log "cert-manager already installed; skipping"
fi
# Also on a re-run, which is what the message below asks for. A cert-manager
# installed under another name has no such Deployment; section 6 covers it.
if kubectl get deployment/cert-manager-webhook -n cert-manager >/dev/null 2>&1; then
  log "waiting for cert-manager-webhook (up to 3 min)..."
  cm_deadline=$((SECONDS + 180))
  until kubectl wait --for=condition=Available --timeout=5s deployment/cert-manager-webhook -n cert-manager >/dev/null 2>&1; do
    if (( SECONDS >= cm_deadline )); then
      die "cert-manager-webhook never became Available (waited 3 min).
Check what's wrong, then re-run this installer (it's idempotent):
    kubectl get pods -n cert-manager
    kubectl describe deploy/cert-manager-webhook -n cert-manager
Most often this is a node with no outbound network (image pull stuck) or
insufficient memory on a tiny box."
    fi
    sleep 3
  done
fi

# -------- 6. ClusterIssuer --------
# Two issuers always, so the user (or the kuso UI) can flip between
# staging and prod without re-running install. Default cert points
# at the one named in KUSO_LE_ENV. Staging certs are not browser-
# trusted but use a much higher rate limit (50k/week vs 50/week
# for prod), which makes "DNS still propagating" not catastrophic.
#
# An existing issuer only gets the email: applying it whole would replace its
# solver list and drop a DNS-01 solver someone added for wildcards.
ensure_issuer() {
  local name="$1" url="$2" found
  found=$(kubectl get clusterissuer "$name" --ignore-not-found -o name) || return 1
  if [[ -n "$found" ]]; then
    kubectl patch clusterissuer "$name" --type=merge -p "{\"spec\":{\"acme\":{\"email\":\"${KUSO_EMAIL}\"}}}"
    return
  fi
  kubectl create -f - <<EOF
apiVersion: cert-manager.io/v1
kind: ClusterIssuer
metadata:
  name: ${name}
spec:
  acme:
    server: ${url}
    email: ${KUSO_EMAIL}
    privateKeySecretRef:
      name: ${name}-key
    solvers:
      - http01:
          ingress:
            class: traefik
EOF
}
log "creating Let's Encrypt ClusterIssuers (staging + prod, default=${KUSO_LE_ENV})"
for variant in staging prod; do
  if [[ "$variant" == "staging" ]]; then
    le_url="https://acme-staging-v02.api.letsencrypt.org/directory"
  else
    le_url="https://acme-v02.api.letsencrypt.org/directory"
  fi
  issuer_deadline=$((SECONDS + 120))
  until issuer_out=$(ensure_issuer "letsencrypt-${variant}" "$le_url" 2>&1); do
    if (( SECONDS >= issuer_deadline )); then
      die "could not create the ClusterIssuer letsencrypt-${variant} (tried for 2 min). The last error:
    ${issuer_out}
Check cert-manager, then re-run this installer (it's idempotent):
    kubectl get pods -n cert-manager"
    fi
    sleep 3
  done
done
DEFAULT_ISSUER="letsencrypt-${KUSO_LE_ENV}"

# -------- 7. CRDs --------
# Fatal: every CRD must apply. If any fails (404, network glitch, malformed
# yaml), the operator can't reconcile and the rest of the install builds a
# broken cluster silently. Better to die here with a clear pointer.
#
# CRITICAL: this list MUST be a superset of every `kind` in
# operator/watches.yaml. The helm-operator starts one informer per
# watched kind at boot; if a watched kind's CRD isn't registered, the
# manager's cache-sync times out and the whole process exits non-zero →
# the operator Deployment CrashLoopBackOffs forever and `kubectl wait`
# for it times out. This bit a user on v0.18.69: `kusoruns` was added to
# watches.yaml but never added here, so fresh installs never created the
# KusoRun CRD and the operator crashed on every boot. When you add a new
# watched kind, add its CRD plural here too. (kusobuilds is no longer
# watched as of v0.10 but the CRD is still applied for older clusters.)
prepare_manifests
log "applying kuso CRDs (from ${KUSO_REF})"
for crd in kusoprojects kusoservices kusoenvironments kusoaddons kusobuilds kusocrons kusoruns; do
  url="operator/config/crd/bases/application.kuso.sislelabs.com_${crd}.yaml"
  yaml="$(kuso_manifest "$url" 2>/dev/null || true)"
  if [[ -z "$yaml" ]]; then
    die "CRD ${crd} not found at ${url} — is KUSO_REF=${KUSO_REF} correct?"
  fi
  if ! printf '%s\n' "$yaml" | kubectl apply -f - >/dev/null; then
    die "CRD ${crd} failed to apply (kubectl error). yaml from ${url}"
  fi
done
# Optional legacy CRD; tolerate 404.
kuso_manifest "operator/config/crd/bases/application.kuso.dev_kusoes.yaml" 2>/dev/null \
  | kubectl apply -f - >/dev/null 2>&1 || true

# -------- 8. registry --------
log "deploying in-cluster registry"
kubectl create namespace kuso 2>/dev/null || true
if [[ "$REG_MINT" == "1" ]] && ! kubectl -n kuso get secret kuso-registry-auth >/dev/null 2>&1; then
  kubectl -n kuso create secret generic kuso-registry-auth \
    --from-literal=username="$REG_USER" \
    --from-literal=password="$REG_PASS" \
    --from-literal=enabled=true >/dev/null
  kubectl -n kuso label secret kuso-registry-auth app.kubernetes.io/name=kuso-registry --overwrite >/dev/null
fi
if [[ "$REG_MINT" == "1" ]]; then rm -f "$REG_MINT_FILE"; fi
# A fresh install sizes the build cache, registry, control-plane database
# and metrics from the free disk; a re-run keeps what is live.
read -r BK_CACHE_NEW REGISTRY_NEW PG_STORAGE_NEW PROM_TSDB_NEW < <(
  df -Pk /var/lib 2>/dev/null | awk 'NR == 2 { print $4 }' | disk_sizes
)
# An existing volume keeps its size: a claim can't shrink, and local-path
# can't grow one, so applying any other size would fail the re-run.
REGISTRY_STORAGE="$(kubectl -n kuso get pvc kuso-registry-data -o jsonpath='{.spec.resources.requests.storage}' 2>/dev/null || true)"
REGISTRY_STORAGE="${REGISTRY_STORAGE:-${KUSO_REGISTRY_STORAGE:-$REGISTRY_NEW}}"
[[ "$REGISTRY_STORAGE" =~ ^[0-9]+(\.[0-9]+)?[KMGT]i?$ ]] \
  || die "KUSO_REGISTRY_STORAGE must be a size such as 100Gi, got '${REGISTRY_STORAGE}'"
kuso_manifest "deploy/registry.yaml" \
  | sed -E "s|^( +storage:) 20Gi$|\1 ${REGISTRY_STORAGE}|" \
  | kubectl apply -f - >/dev/null
kuso_manifest "deploy/vulnscan-egress.yaml" | kubectl apply -f - >/dev/null \
  || warn "deploy/vulnscan-egress.yaml apply failed — vulnerability scans run without an egress policy"
kuso_manifest "deploy/deps-egress.yaml" | kubectl apply -f - >/dev/null \
  || warn "deploy/deps-egress.yaml apply failed — dependency updates run without an egress policy"
# With auth just minted the registry waits for kuso-server to hash the
# password (section 11), so its readiness is checked after the server.
if [[ "$REG_MINT" != "1" ]]; then
  kubectl wait --for=condition=Available --timeout=180s \
    deployment/kuso-registry -n kuso || warn "kuso-registry not yet ready"
fi
REGISTRY_IP=$(kubectl get svc kuso-registry -n kuso -o jsonpath='{.spec.clusterIP}')
ensure_registry_hosts_entry "$REGISTRY_IP"

# -------- 8a2. buildkitd --------
# Long-lived BuildKit daemon. Every kusobuild Job connects via TCP
# instead of spawning its own builder per build, so caches stay
# warm and the rootless-buildkit kernel-syscall dance is avoided
# (the daemon runs privileged once; the build Jobs are unprivileged
# thin clients).
log "deploying in-cluster buildkitd"
# Fresh installs require mutual TLS on the daemon's gRPC port from the
# start: the placeholder below says enabled=true and kuso-server mints the
# certificates (the daemon waits for them). Existing installs keep their
# mode; see server-go/internal/buildkittls for switching one over.
BK_TLS_MINT=0
if [[ "${K3S_FRESH:-0}" == "1" && "${KUSO_BUILDKIT_TLS:-1}" != "0" ]] \
    && ! kubectl -n kuso get secret kuso-buildkitd-tls >/dev/null 2>&1; then
  kubectl -n kuso create secret generic kuso-buildkitd-tls --from-literal=enabled=true >/dev/null
  kubectl -n kuso label secret kuso-buildkitd-tls app.kubernetes.io/name=kuso-buildkitd --overwrite >/dev/null
  BK_TLS_MINT=1
fi
# Build daemons run on non-control-plane nodes. With no worker yet, let
# the server build (take the label off once a worker joins).
if [[ -z "$(kubectl get nodes -l '!node-role.kubernetes.io/control-plane' -o name 2>/dev/null)" ]]; then
  kubectl label nodes -l node-role.kubernetes.io/control-plane kuso.sislelabs.com/build-daemon=on --overwrite >/dev/null
fi
# Sized from the nodes the daemon runs on today; a node added later gets
# the same limit.
BUILDKITD_MEM_LIMIT="$(
  {
    kubectl get nodes -l '!node-role.kubernetes.io/control-plane,kuso.sislelabs.com/build-daemon!=off' \
      -o jsonpath="$NODE_MEM_JSONPATH" 2>/dev/null || true
    kubectl get nodes -l 'kuso.sislelabs.com/build-daemon=on' \
      -o jsonpath="$NODE_MEM_JSONPATH" 2>/dev/null || true
  } | app_mem_mib | buildkitd_mem_limit
)" || BUILDKITD_MEM_LIMIT=6Gi
log "buildkitd memory limit: ${BUILDKITD_MEM_LIMIT}"
BK_CACHE="$(kubectl -n kuso get configmap kuso-buildkitd-config -o jsonpath='{.data.buildkitd\.toml}' 2>/dev/null \
  | sed -n 's/^ *maxUsedSpace = "\([0-9.]*[KMGT]i*B*\)"$/\1/p' || true)"
BK_CACHE="${BK_CACHE:-$BK_CACHE_NEW}"
log "build cache cap per node: ${BK_CACHE}"
kuso_manifest "deploy/buildkitd.yaml" \
  | sed "s/^              memory: 6Gi\$/              memory: ${BUILDKITD_MEM_LIMIT}/" \
  | sed 's|^      maxUsedSpace = "16GB"$|      maxUsedSpace = "'"${BK_CACHE}"'"|' \
  | kubectl apply -f - >/dev/null
if [[ "$BK_TLS_MINT" != "1" ]]; then
  kubectl -n kuso rollout status daemonset/kuso-buildkitd --timeout=180s \
    || warn "kuso-buildkitd not yet ready"
fi

# -------- 8b. prometheus --------
# Lightweight prometheus that scrapes traefik:9100 + opted-in pods.
# Required for the dashboard's Metrics tab — without it the
# Requests / Error rate / Response time cards permanently render
# "no data yet" because /api/kubernetes/envs/.../timeseries hits
# kuso-prometheus.kuso.svc.cluster.local:9090. CPU + memory still
# work without prom (they read kube metrics-server).
log "deploying in-cluster prometheus"
PROM_TSDB="$(kubectl -n kuso get deployment kuso-prometheus -o jsonpath='{.spec.template.spec.containers[0].args}' 2>/dev/null \
  | grep -o 'retention\.size=[0-9.]*[KMGTP]*B' | head -n 1 | cut -d= -f2 || true)"
PROM_TSDB="${PROM_TSDB:-$PROM_TSDB_NEW}"
log "metrics storage cap: ${PROM_TSDB}"
kuso_manifest "deploy/prometheus.yaml" \
  | sed 's|retention\.size=2GB$|retention.size='"${PROM_TSDB}"'|' \
  | kubectl apply -f - >/dev/null
kubectl wait --for=condition=Available --timeout=120s \
  deployment/kuso-prometheus -n kuso || warn "kuso-prometheus not yet ready"

# -------- 8c. postgres --------
#
# v0.9 retired SQLite. Postgres is the metadata DB now. Provisions
# a single-replica StatefulSet on the control-plane node and
# generates a unique password on first install (existing kuso-
# postgres-conn Secret values win on re-run, same as kuso-server-
# secrets — see section 9). Operators with a managed Postgres
# (RDS, Crunchy Bridge, Supabase) can pre-create kuso-postgres-conn
# with their own DSN; the install script skips the StatefulSet
# when KUSO_USE_EXTERNAL_POSTGRES=1 is set.
log "provisioning kuso-postgres"
kubectl create namespace kuso 2>/dev/null || true

# kuso-platform PriorityClass — both kuso-postgres and kuso-server
# reference it in their pod specs. The full definition lives in
# deploy/server-go.yaml's bundle, but that gets applied later in
# the script — and a missing PriorityClass at create time produces
# "no PriorityClass with name kuso-platform was found" with no
# useful retry. Eagerly create it here so subsequent applies are
# clean.
kubectl apply -f - <<'EOF' >/dev/null
apiVersion: scheduling.k8s.io/v1
kind: PriorityClass
metadata:
  name: kuso-platform
value: 100000
globalDefault: false
description: "kuso control-plane pods. Survives workload eviction."
EOF

# v0.9.38: install CloudNativePG operator. The bundled Postgres is now
# a CNPG-managed Cluster (3 instances, automatic failover, anti-
# affinity) instead of a single-replica StatefulSet pinned to the
# control-plane node. CNPG is also already required by the HA-Postgres
# *addon* path (docs/ADDON_HA.md) — we just install it eagerly now
# instead of waiting for the user to read the docs.
#
# ~150 MB image, ~64 MiB steady-state. Idempotent — re-applying the
# CNPG release manifest is a no-op when CRDs already exist.
# Fetched from the immutable release asset (not a release branch, which
# moves) and checked against a pinned sha256. A KUSO_CNPG_VERSION override
# needs its own KUSO_CNPG_SHA256.
CNPG_VERSION="${KUSO_CNPG_VERSION:-1.30.3}"
if [[ -z "${KUSO_CNPG_VERSION:-}" ]]; then
  CNPG_SHA256="31b9ff24a7e69de6d2742ffc7f3bfb0363da0a98f5f1495bc625a2ee48177251"
else
  CNPG_SHA256="${KUSO_CNPG_SHA256:-}"
fi
CNPG_URL="https://github.com/cloudnative-pg/cloudnative-pg/releases/download/v${CNPG_VERSION}/cnpg-${CNPG_VERSION}.yaml"
if kubectl get crd clusters.postgresql.cnpg.io >/dev/null 2>&1; then
  log "CloudNativePG already installed; skipping operator install"
else
  log "installing CloudNativePG operator (v${CNPG_VERSION})"
  CNPG_MANIFEST="$(fetch_pinned "$CNPG_URL" "$CNPG_SHA256" "CloudNativePG v${CNPG_VERSION}")" \
    || die "could not fetch a verified CloudNativePG manifest from ${CNPG_URL}. Fix outbound network (or a proxy), then re-run this installer."
  if ! kubectl apply --server-side -f "$CNPG_MANIFEST" >/dev/null; then
    die "CloudNativePG operator manifest failed to apply (${CNPG_URL}). Re-run this installer once the API server is healthy."
  fi
  log "waiting for CNPG operator to become ready (up to 5 min)"
  kubectl -n cnpg-system wait --for=condition=Available deploy/cnpg-controller-manager --timeout=300s \
    || warn "CNPG operator not yet Available after 5 min — proceeding anyway (the Postgres Cluster create will retry). If the kuso-server pod later stalls on 'waiting for database', check: kubectl get pods -n cnpg-system && kubectl get cluster -n kuso"
fi

if [[ "${KUSO_USE_EXTERNAL_POSTGRES:-0}" == "1" ]]; then
  # The kuso-server Deployment reads ONE key from this Secret:
  # `dsn` (deploy/server-go.yaml → KUSO_DB_DSN secretKeyRef, not
  # optional). A Secret with only component keys (username/host/...)
  # leaves the pod in CreateContainerConfigError, so the dsn key is
  # what we require + document here. The component keys are optional
  # extras for tooling parity with the bundled-Postgres Secret shape.
  EXT_PG_DSN_HELP="    kubectl create secret generic kuso-postgres-conn -n kuso \\
      --from-literal=dsn='postgres://<user>:<pass>@<host>:5432/<dbname>?sslmode=require' \\
      --from-literal=username=<user> --from-literal=password=<pass> \\
      --from-literal=host=<host> --from-literal=port=5432 --from-literal=database=<dbname>"
  if ! kubectl get secret -n kuso kuso-postgres-conn >/dev/null 2>&1; then
    die "KUSO_USE_EXTERNAL_POSTGRES=1 is set but the Secret kuso-postgres-conn is missing.
Create it first with your external DB's connection details (the dsn key
is REQUIRED — it's what kuso-server consumes), then re-run:
${EXT_PG_DSN_HELP}"
  fi
  if ! kubectl get secret -n kuso kuso-postgres-conn -o jsonpath='{.data.dsn}' 2>/dev/null | grep -q .; then
    die "KUSO_USE_EXTERNAL_POSTGRES=1: Secret kuso-postgres-conn exists but has no 'dsn' key.
kuso-server reads KUSO_DB_DSN from that key and will sit in
CreateContainerConfigError without it. Add it, then re-run:
    kubectl patch secret kuso-postgres-conn -n kuso --type=merge \\
      -p '{\"stringData\":{\"dsn\":\"postgres://<user>:<pass>@<host>:5432/<dbname>?sslmode=require\"}}'"
  fi
  log "external Postgres mode — using existing kuso-postgres-conn Secret (dsn key present)"
else
  # Reuse an existing password if one's already in the cluster (re-
  # run safety). Otherwise mint a fresh one. CNPG bootstrap also
  # reads {username, password} from kuso-postgres-conn — same Secret
  # serves both bootstrap-input + composed-output roles.
  EXISTING_PG_PASS=""
  if kubectl get secret -n kuso kuso-postgres-conn >/dev/null 2>&1; then
    EXISTING_PG_PASS=$(kubectl get secret -n kuso kuso-postgres-conn -o jsonpath='{.data.password}' 2>/dev/null | base64 -d 2>/dev/null || echo "")
  fi
  PG_PASS="${EXISTING_PG_PASS:-$(random_string)}"

  # Bootstrap shape — CNPG initdb reads {username, password} from
  # this Secret and creates the role + database. The dsn-stamp Job
  # in deploy/postgres.yaml patches the same Secret with the
  # composed {dsn, host, port, database} fields kuso-server reads.
  #
  # CNPG's bootstrap.initdb.secret expects keys {username, password}
  # (not {user, password}). We provide BOTH name shapes so kuso-server's
  # existing reads of 'user' keep working alongside CNPG's reads of
  # 'username'. The dsn-stamp Job will later add {dsn, host, port}
  # composed-field keys.
  #
  # NOTE: type=Opaque (not kubernetes.io/basic-auth) — basic-auth
  # technically only allows {username, password} keys; some kubelets
  # are lenient about extra keys, but we don't want to depend on it
  # since we add four more keys via the dsn-stamp Job.
  kubectl create secret generic kuso-postgres-conn -n kuso --dry-run=client -o yaml \
    --from-literal=username="kuso" \
    --from-literal=user="kuso" \
    --from-literal=password="$PG_PASS" \
    --from-literal=database="kuso" \
    | kubectl apply -f - >/dev/null

  # PgBouncer fronts Postgres with auth_type=md5, so the kuso role must
  # be stored as an md5 verifier (see deploy/postgres.yaml's
  # postgresql.parameters.password_encryption=md5). CNPG ≥1.29.2/1.30
  # SCRAM-encodes role passwords operator-side BEFORE issuing CREATE/
  # ALTER ROLE, which would override password_encryption and re-break
  # the md5 pooler with `wrong password type (08P01)`. This annotation
  # opts out of operator-side hashing so PostgreSQL honours
  # password_encryption=md5. Required on the CNPG 1.30 we pin: without
  # it the kuso role is stored as SCRAM and the md5 pooler breaks.
  kubectl annotate secret kuso-postgres-conn -n kuso \
    cnpg.io/passwordPassthrough=enabled --overwrite >/dev/null 2>&1 || true

  # HA mode: the default manifest ships single-instance (1 primary,
  # no standby) because kuso is single-tenant and typically deployed
  # on one node, where HA-postgres buys nothing. Operators on ≥3-node
  # production clusters who want streaming replication + automatic
  # failover set KUSO_POSTGRES_HA=1, which patches the manifest to
  # `instances: 3` + enables anti-affinity so the standbys land on
  # different nodes than the primary.
  #
  # KUSO_POSTGRES_SINGLE_NODE is honoured for back-compat with older
  # install commands but is a no-op now (single-node is the default).
  #
  # A cluster that already runs more keeps its size on a re-run, whatever
  # the flag says now: applying 1 would drop its standbys.
  # A volume can't shrink, so a re-run keeps the live size.
  PG_STORAGE="$(kubectl -n kuso get clusters.postgresql.cnpg.io kuso-postgres -o jsonpath='{.spec.storage.size}' 2>/dev/null || true)"
  [[ "$PG_STORAGE" =~ ^[0-9]+(\.[0-9]+)?[KMGT]i?$ ]] || PG_STORAGE="$PG_STORAGE_NEW"
  log "control-plane database volume: ${PG_STORAGE}"
  PG_MANIFEST=$(kuso_manifest "deploy/postgres.yaml" | sed "s/^  replicas: 2\$/  replicas: $(platform_replicas kuso-pgbouncer)/" \
    | sed "s|^    size: 10Gi\$|    size: ${PG_STORAGE}|")
  PG_INSTANCES=$(pg_instances "$(kubectl -n kuso get clusters.postgresql.cnpg.io kuso-postgres -o jsonpath='{.spec.instances}' 2>/dev/null || true)" "${KUSO_POSTGRES_HA:-0}")
  if [[ "$PG_INSTANCES" -gt 1 ]]; then
    log "kuso-postgres Cluster: ${PG_INSTANCES} instances (primary + standbys)"
    PG_MANIFEST=$(echo "$PG_MANIFEST" | sed "s/^  instances: 1\$/  instances: ${PG_INSTANCES}/" \
      | sed 's/    enablePodAntiAffinity: false/    enablePodAntiAffinity: true/')
  fi
  echo "$PG_MANIFEST" | kubectl apply -f - >/dev/null

  log "waiting for kuso-postgres Cluster primary to come up (up to 5 min)"
  # Found by role, not as kuso-postgres-1: CNPG gives a rebuilt instance the
  # next number. Wait for it to exist first, then for Ready.
  PG_PRIMARY=cnpg.io/cluster=kuso-postgres,cnpg.io/instanceRole=primary
  for i in $(seq 1 60); do
    if [[ -n "$(kubectl -n kuso get pod -l "$PG_PRIMARY" -o name 2>/dev/null)" ]]; then
      break
    fi
    sleep 5
  done
  kubectl -n kuso wait --for=condition=Ready --timeout=300s \
    pod -l "$PG_PRIMARY" || warn "the kuso-postgres primary is not Ready yet"

  # Wait for the dsn-stamp Job to complete so kuso-server can find
  # the dsn key in kuso-postgres-conn. The Job is part of the
  # manifest we applied above; if it fails the Cluster bootstrap
  # never produced kuso-postgres-app, which is its own issue.
  log "waiting for kuso-postgres-conn dsn key (up to 5 min)"
  for i in $(seq 1 60); do
    if kubectl -n kuso get secret kuso-postgres-conn -o jsonpath='{.data.dsn}' 2>/dev/null | grep -q .; then
      break
    fi
    sleep 5
  done
  if ! kubectl -n kuso get secret kuso-postgres-conn -o jsonpath='{.data.dsn}' 2>/dev/null | grep -q .; then
    warn "dsn key not yet present in kuso-postgres-conn — kuso-server may need a restart after the Job lands"
  fi

  # The role keeps the password it was created with; a kuso-postgres-conn
  # deleted or edited since holds another, and kuso-server can't sign in.
  # Asked over TCP because the pod's own socket needs no password.
  PG_PRIMARY_POD=$(kubectl -n kuso get pod -l "$PG_PRIMARY" -o jsonpath='{.items[0].metadata.name}' 2>/dev/null || true)
  if [[ -n "$PG_PRIMARY_POD" ]]; then
    PG_LOGIN=$(kubectl -n kuso get secret kuso-postgres-conn -o jsonpath='{.data.password}' 2>/dev/null | base64 -d 2>/dev/null \
      | kubectl -n kuso exec -i "$PG_PRIMARY_POD" -c postgres -- sh -c \
          'PGPASSWORD=$(cat); export PGPASSWORD; psql -h 127.0.0.1 -U kuso -d kuso -tAc "SELECT 1"' 2>&1 || true)
    if [[ "$PG_LOGIN" == *"password authentication failed"* || "$PG_LOGIN" == *"no password supplied"* ]]; then
      warn "the password in kuso-postgres-conn is not the one the database expects; kuso-server can't sign in."
      warn "  To recover, set the kuso role's password from kuso-postgres-conn: docs/BACKUP_RESTORE.md, \"CNPG password divergence\"."
    fi
  fi

  # Recovery hint for the rare case where the Cluster bootstrapped
  # but the dsn-stamp Job fully timed out. Operator can re-run the
  # Job; it's idempotent.
  if kubectl -n kuso get job kuso-postgres-dsn-stamp -o jsonpath='{.status.failed}' 2>/dev/null | grep -q '^[1-9]'; then
    warn "dsn-stamp Job has failures — to retry: kubectl -n kuso delete job kuso-postgres-dsn-stamp, then re-run this installer (it applies deploy/postgres.yaml with the live instances and volume size)"
  fi
fi

# -------- 9. server secrets --------
#
# Re-runs of install.sh must NOT regenerate secrets. Rerolling the
# admin password locks the operator out, and rerolling JWT_SECRET
# invalidates every active session. So: if kuso-server-secrets
# already exists, decode its values and reuse them. An explicit
# KUSO_ADMIN_PASSWORD still wins; kuso-server ignores it once users
# exist, so section 11c applies it to the admin account.
kubectl create namespace kuso 2>/dev/null || true

EXISTING_ADMIN=""
EXISTING_SESSION=""
EXISTING_JWT=""
EXISTING_METRICS_SCRAPE=""
EXISTING_RELEASE_PUBKEY=""
EXISTING_REQUIRE_SIGS=""
# The admin password moved out of kuso-server-secrets into a dedicated
# `kuso-admin-credentials` Secret mounted as a file. Read from there
# first; fall back to the legacy kuso-server-secrets key for installs
# that haven't been re-run since v0.9.77.
if kubectl get secret -n kuso kuso-admin-credentials >/dev/null 2>&1; then
  EXISTING_ADMIN=$(kubectl get secret -n kuso kuso-admin-credentials -o jsonpath='{.data.password}' 2>/dev/null | base64 -d 2>/dev/null || echo "")
fi
if kubectl get secret -n kuso kuso-server-secrets >/dev/null 2>&1; then
  if [[ -z "$EXISTING_ADMIN" ]]; then
    EXISTING_ADMIN=$(kubectl get secret -n kuso kuso-server-secrets -o jsonpath='{.data.KUSO_ADMIN_PASSWORD}' 2>/dev/null | base64 -d 2>/dev/null || echo "")
  fi
  EXISTING_SESSION=$(kubectl get secret -n kuso kuso-server-secrets -o jsonpath='{.data.KUSO_SESSION_KEY}' 2>/dev/null | base64 -d 2>/dev/null || echo "")
  EXISTING_JWT=$(kubectl get secret -n kuso kuso-server-secrets -o jsonpath='{.data.JWT_SECRET}' 2>/dev/null | base64 -d 2>/dev/null || echo "")
  EXISTING_METRICS_SCRAPE=$(kubectl get secret -n kuso kuso-server-secrets -o jsonpath='{.data.KUSO_METRICS_SCRAPE_TOKEN}' 2>/dev/null | base64 -d 2>/dev/null || echo "")
  # Release-signing config is operator-chosen (a fork's own key, or an
  # opt-out for unsigned self-built releases). A re-run that reset it to
  # the defaults made every later self-update fail signature checks.
  EXISTING_RELEASE_PUBKEY=$(kubectl get secret -n kuso kuso-server-secrets -o jsonpath='{.data.KUSO_RELEASE_PUBLIC_KEY}' 2>/dev/null | base64 -d 2>/dev/null || echo "")
  EXISTING_REQUIRE_SIGS=$(kubectl get secret -n kuso kuso-server-secrets -o jsonpath='{.data.KUSO_REQUIRE_SIGNATURES}' 2>/dev/null | base64 -d 2>/dev/null || echo "")
fi

if [[ "${KUSO_INSECURE_SECRETS:-0}" == "1" ]]; then
  log "using INSECURE dev secrets (admin / kuso-admin)"
  ADMIN_PASSWORD="${KUSO_ADMIN_PASSWORD:-kuso-admin}"
  SESSION_KEY="dev-session-key-do-not-use-in-prod-3232"
  JWT_SECRET="dev-jwt-secret-do-not-use-in-prod-32-chars"
  METRICS_SCRAPE_TOKEN="dev-metrics-scrape-token-do-not-use"
  # kuso-server refuses to start a fresh install on the public dev JWT
  # secret unless this is set.
  ALLOW_INSECURE_JWT="1"
else
  ALLOW_INSECURE_JWT=""
  # Precedence: explicit env-var override > existing secret > fresh random.
  ADMIN_PASSWORD="${KUSO_ADMIN_PASSWORD:-${EXISTING_ADMIN:-$(random_string)}}"
  SESSION_KEY="${EXISTING_SESSION:-$(random_string)}"
  JWT_SECRET="${EXISTING_JWT:-$(random_string)}"
  # A secret left over from an earlier KUSO_INSECURE_SECRETS=1 run (or a
  # hand-set short one) lets anyone forge admin tokens. Re-running the
  # installer is the operator's explicit rotation step.
  if [[ "$JWT_SECRET" == "dev-jwt-secret-do-not-use-in-prod-32-chars" || ${#JWT_SECRET} -lt 32 ]]; then
    warn "existing JWT_SECRET is insecure (public dev value or shorter than 32 chars): rotating it. Every session and API token stops working; log in again and re-issue tokens."
    JWT_SECRET="$(random_string)"
  fi
  METRICS_SCRAPE_TOKEN="${EXISTING_METRICS_SCRAPE:-$(random_string)}"
  if [[ -n "$EXISTING_ADMIN" && "$ADMIN_PASSWORD" == "$EXISTING_ADMIN" ]]; then
    log "reusing existing kuso-server-secrets (admin password unchanged)"
  fi
fi

log "applying kuso-server-secrets"
# KUSO_DOMAIN goes in here too so the server can build OAuth callback
# URLs without an admin re-pasting it. NewGithubOAuth() autoderives
# https://${KUSO_DOMAIN}/api/auth/github/callback when it's set.
#
# KUSO_RELEASE_PUBLIC_KEY is the Ed25519 public key (base64) used by
# the updater to verify release.json signatures. Bake it in at install
# time so a compromised GH release can't trick installs into pulling
# a malicious update. Generated with:
#   openssl genpkey -algorithm Ed25519 -out kuso-release.priv
#   openssl pkey -in kuso-release.priv -pubout -outform DER \
#     | tail -c 32 | base64
# Empty falls back to the key embedded in the server binary
# (server-go/internal/updater/releasekey.pub) — set this only to
# override for a rotation.
KUSO_RELEASE_PUBKEY="${KUSO_RELEASE_PUBLIC_KEY:-${EXISTING_RELEASE_PUBKEY}}"
#
# Signature verification is ON by default: releases are signed
# (release.sh publishes release.json.sig, signed with the project key
# whose public half is embedded in the server binary via releasekey.pub),
# so a stock install verifies out of the box. Set
# KUSO_REQUIRE_SIGNATURES=false only for self-built releases signed
# with no key at all — with a key embedded, an unsigned or wrongly-
# signed release.json is refused, which is the point.
KUSO_REQUIRE_SIGS="${KUSO_REQUIRE_SIGNATURES:-${EXISTING_REQUIRE_SIGS:-true}}"
kubectl create secret generic kuso-server-secrets -n kuso --dry-run=client -o yaml \
  --from-literal=KUSO_SESSION_KEY="$SESSION_KEY" \
  --from-literal=JWT_SECRET="$JWT_SECRET" \
  --from-literal=KUSO_DOMAIN="$KUSO_DOMAIN" \
  --from-literal=KUSO_RELEASE_PUBLIC_KEY="$KUSO_RELEASE_PUBKEY" \
  --from-literal=KUSO_REQUIRE_SIGNATURES="$KUSO_REQUIRE_SIGS" \
  --from-literal=KUSO_METRICS_SCRAPE_TOKEN="$METRICS_SCRAPE_TOKEN" \
  ${ALLOW_INSECURE_JWT:+--from-literal=KUSO_ALLOW_INSECURE_JWT="$ALLOW_INSECURE_JWT"} \
  | kubectl apply -f - >/dev/null

# Admin password lives in its OWN Secret, mounted as a file inside the
# kuso-server pod (see deploy/server-go.yaml volumes). Splitting it out
# keeps the password off `kubectl describe pod` and `env` — anyone with
# pod-exec rights on kuso-server can still cat the file, but the leak
# surface is much smaller than an env var visible to every pod inspector.
log "applying kuso-admin-credentials"
kubectl create secret generic kuso-admin-credentials -n kuso --dry-run=client -o yaml \
  --from-literal=password="$ADMIN_PASSWORD" \
  | kubectl apply -f - >/dev/null

# Mirror the metrics-scrape token into a dedicated Secret the bundled
# Prometheus mounts. Two reasons for the split: (1) we don't want to
# hand Prometheus the JWT secret + admin password just to scrape;
# (2) rotating the scrape token shouldn't bounce kuso-server, so the
# Secret with that single key is referenced from prometheus.yaml's
# bearer_token_file path. install.sh re-applies on every run so the
# two stay in sync.
#
# We snapshot the prior token (if any) so we can detect a change
# downstream and bounce the Prometheus pod — a SecretVolumeSource
# update propagates eventually, but the kubelet's mount-refresh
# cadence is up to a minute and Prometheus only rereads
# credentials_file at scrape time anyway. A rollout-restart is the
# cheap, deterministic refresh.
PREV_PROM_TOKEN=""
if kubectl get secret -n kuso kuso-prometheus-scrape >/dev/null 2>&1; then
  PREV_PROM_TOKEN=$(kubectl get secret -n kuso kuso-prometheus-scrape -o jsonpath='{.data.token}' 2>/dev/null | base64 -d 2>/dev/null || echo "")
fi
kubectl create secret generic kuso-prometheus-scrape -n kuso --dry-run=client -o yaml \
  --from-literal=token="$METRICS_SCRAPE_TOKEN" \
  | kubectl apply -f - >/dev/null
# Restart Prometheus when:
#   - the token rotated (PREV != current), OR
#   - the Secret is brand-new (PREV is empty) AND Prometheus was
#     already running (means we're upgrading from pre-v0.9.38; the
#     existing pod has no scrape-token volume and needs to mount it)
# In both cases the rollout is cheap (Recreate strategy on
# emptyDir storage; ~5s downtime on a 7-day metric retention).
if kubectl -n kuso get deployment kuso-prometheus >/dev/null 2>&1; then
  if [[ -z "$PREV_PROM_TOKEN" ]] || [[ "$PREV_PROM_TOKEN" != "$METRICS_SCRAPE_TOKEN" ]]; then
    log "kicking kuso-prometheus to mount the metrics-scrape token"
    kubectl -n kuso rollout restart deployment kuso-prometheus >/dev/null 2>&1 || true
  fi
fi

# Same logic for kuso-server: env vars are read at process start, so
# a Secret patch alone doesn't propagate to running replicas. If
# kuso-server was already running AND the scrape token changed (or
# didn't exist before), bounce the deployment so the new token
# lands in os.Getenv before the next /metrics scrape comes in.
# Skipped on brand-new installs where the deployment doesn't exist
# yet — server-go.yaml is applied later in this script and starts
# fresh with the right env.
if kubectl -n kuso get deployment kuso-server >/dev/null 2>&1; then
  if [[ -z "$EXISTING_METRICS_SCRAPE" ]] || [[ "$EXISTING_METRICS_SCRAPE" != "$METRICS_SCRAPE_TOKEN" ]]; then
    log "kicking kuso-server to pick up the rotated KUSO_METRICS_SCRAPE_TOKEN"
    kubectl -n kuso rollout restart deployment kuso-server >/dev/null 2>&1 || true
  fi
fi

# k3s node-token Secret. Required so kuso-server can issue agent-join
# commands without being pinned to the control-plane node — pre-this,
# the deploy yaml mounted /var/lib/rancher/k3s/server/node-token via
# hostPath, which broke multi-replica HA. Now the token lives in a
# kube Secret (envFrom: kuso-k3s-token) so any node's kuso-server pod
# can read it.
#
# We read the token at install time on the control-plane host where
# this script runs, write it into the Secret. Re-installs reuse the
# existing Secret if present (rotating the token would invalidate
# every joined node's k3s-agent kubelet auth).
log "applying kuso-k3s-token (Secret)"
if kubectl get secret -n kuso kuso-k3s-token >/dev/null 2>&1; then
  log "  reusing existing kuso-k3s-token (token unchanged)"
else
  K3S_NODE_TOKEN=""
  if [[ -r /var/lib/rancher/k3s/server/node-token ]]; then
    K3S_NODE_TOKEN="$(tr -d '\n' < /var/lib/rancher/k3s/server/node-token)"
  fi
  if [[ -z "$K3S_NODE_TOKEN" ]]; then
    log "  WARNING: /var/lib/rancher/k3s/server/node-token not readable — skipping kuso-k3s-token Secret. Add Node flow will fall back to the hostPath mount on the control-plane node only."
  else
    # Prefer handing joining nodes the agent token: the server token
    # also unlocks the cluster CA keys. On a k3s started without
    # --agent-token the two files hold the same value, so only store a
    # distinct one.
    K3S_AGENT_TOKEN=""
    if [[ -r /var/lib/rancher/k3s/server/agent-token ]]; then
      K3S_AGENT_TOKEN="$(tr -d '\n' < /var/lib/rancher/k3s/server/agent-token)"
    fi
    # With a distinct agent token the server token is never handed out,
    # so it isn't stored either: it would only sit in this Secret and
    # kuso-server's env.
    TOKEN_ARGS=(--from-literal=KUSO_K3S_TOKEN="$K3S_NODE_TOKEN")
    if [[ -n "$K3S_AGENT_TOKEN" && "$K3S_AGENT_TOKEN" != "$K3S_NODE_TOKEN" ]]; then
      TOKEN_ARGS=(--from-literal=KUSO_K3S_AGENT_TOKEN="$K3S_AGENT_TOKEN")
    fi
    kubectl create secret generic kuso-k3s-token -n kuso --dry-run=client -o yaml \
      "${TOKEN_ARGS[@]}" \
      | kubectl apply -f - >/dev/null
  fi
fi

# -------- 9b. GitHub App --------
# Three paths in priority order:
#   1. KUSO_GITHUB_WIZARD=1: interactive prompts. The user runs
#      install on their box, the script walks them through GH App
#      creation step-by-step, then asks them to paste the values.
#   2. KUSO_GITHUB_APP_ENV pre-set: non-interactive — read from a
#      file. Good for CI / unattended re-installs.
#   3. neither: skip entirely. kuso UI shows a CTA to wire it later.
gh_seed_from_env_file() {
  local env_file="$1"
  local pem_file="$2"
  log "seeding kuso-github-app from $env_file"
  # shellcheck disable=SC1090
  set -a; source "$env_file"; set +a
  for k in APP_ID APP_SLUG CLIENT_ID CLIENT_SECRET WEBHOOK_SECRET ORG; do
    if [[ -z "${!k:-}" ]]; then
      die "$env_file is missing $k"
    fi
  done
  kubectl create secret generic kuso-github-app -n kuso --dry-run=client -o yaml \
    --from-literal=GITHUB_APP_ID="$APP_ID" \
    --from-literal=GITHUB_APP_SLUG="$APP_SLUG" \
    --from-literal=GITHUB_APP_CLIENT_ID="$CLIENT_ID" \
    --from-literal=GITHUB_APP_CLIENT_SECRET="$CLIENT_SECRET" \
    --from-literal=GITHUB_APP_WEBHOOK_SECRET="$WEBHOOK_SECRET" \
    --from-file=GITHUB_APP_PRIVATE_KEY="$pem_file" \
    | kubectl apply -f - >/dev/null
  kubectl patch secret -n kuso kuso-server-secrets --type=merge -p "$(cat <<JSON
{"stringData":{
  "GITHUB_CLIENT_ID":"$CLIENT_ID",
  "GITHUB_CLIENT_SECRET":"$CLIENT_SECRET",
  "GITHUB_CLIENT_CALLBACKURL":"https://${KUSO_DOMAIN}/api/auth/github/callback",
  "GITHUB_CLIENT_ORG":"$ORG"
}}
JSON
)" >/dev/null
}

prompt() {
  local prompt_text="$1"
  local var_name="$2"
  local default="${3:-}"
  local val
  if [[ -n "$default" ]]; then
    read -r -p "$prompt_text [$default]: " val </dev/tty
  else
    read -r -p "$prompt_text: " val </dev/tty
  fi
  printf -v "$var_name" '%s' "${val:-$default}"
}

run_github_wizard() {
  cat <<WIZ

────────────────────────────────────────────────────────────────────
  GitHub App setup
────────────────────────────────────────────────────────────────────

  kuso uses a GitHub App for two things:
    1. listing/picking repos when you create a service
    2. receiving push + PR webhooks for automatic deploys + previews

  ────────────────────────────────────────────────────────────────
  The easiest way: skip all of this and finish setup in the dashboard
  once the install completes:

      https://${KUSO_DOMAIN}/settings/github

  Click 'Create GitHub App' — the App Manifest flow creates the App,
  keys, and webhook secret for you in one click and wires them back to
  kuso automatically. No manual field-copying, no .pem juggling.

  The manual steps below are only if you'd rather do it now, from the
  terminal, instead of in the browser after install.
  ────────────────────────────────────────────────────────────────

  Without a GitHub App you can still create services, but you'll have
  to set the repo URL manually and trigger builds with
  'kuso build trigger'.

  Manual setup steps (do this in another tab):

    1. Go to:  https://github.com/settings/apps/new
       (or for an org: https://github.com/organizations/<org>/settings/apps/new)

    2. Fill in:
         App name:           kuso-${KUSO_DOMAIN%%.*}
         Homepage URL:       https://${KUSO_DOMAIN}/
         Callback URL:       https://${KUSO_DOMAIN}/api/auth/github/callback
         Webhook URL:        https://${KUSO_DOMAIN}/api/github/webhook
         Webhook secret:     <generate one — paste it back here below>
         Permissions:        Contents: Read & write
                             Metadata: Read-only
                             Pull requests: Read & write
                             Commit statuses: Read & write
                             Checks: Read-only
                             Webhooks: Read & write
         Subscribe to:       push, pull_request, installation

    3. After creating, click 'Generate a private key' and download the
       .pem file. Save it on THIS box at /etc/kuso/github-app.pem
       (chmod 600 it).

    4. Note the App ID, Slug, Client ID, Client Secret from the App
       page. You'll paste them in next.

WIZ
  read -r -p "Press Enter when the GitHub App is created and the .pem is on this box..." </dev/tty

  prompt "GitHub App ID"           GH_APP_ID
  prompt "GitHub App slug"         GH_APP_SLUG  "kuso-${KUSO_DOMAIN%%.*}"
  prompt "Client ID"               GH_CLIENT_ID
  prompt "Client Secret"           GH_CLIENT_SECRET
  prompt "Webhook secret"          GH_WEBHOOK_SECRET
  prompt "Org / user the App is on" GH_ORG
  prompt "Path to .pem private key" GH_PEM_PATH    "/etc/kuso/github-app.pem"

  if [[ ! -r "$GH_PEM_PATH" ]]; then
    warn "private key not readable at $GH_PEM_PATH; skipping GitHub App seed"
    return
  fi

  local tmpenv
  tmpenv=$(mktemp)
  cat > "$tmpenv" <<EOF
APP_ID=$GH_APP_ID
APP_SLUG=$GH_APP_SLUG
CLIENT_ID=$GH_CLIENT_ID
CLIENT_SECRET=$GH_CLIENT_SECRET
WEBHOOK_SECRET=$GH_WEBHOOK_SECRET
ORG=$GH_ORG
EOF
  gh_seed_from_env_file "$tmpenv" "$GH_PEM_PATH"
  rm -f "$tmpenv"

  # Persist for re-runs so the next install doesn't re-prompt.
  mkdir -p /etc/kuso
  install -m 0600 "$GH_PEM_PATH" /etc/kuso/github-app.pem
  cat > /etc/kuso/github-app.env <<EOF
APP_ID=$GH_APP_ID
APP_SLUG=$GH_APP_SLUG
CLIENT_ID=$GH_CLIENT_ID
CLIENT_SECRET=$GH_CLIENT_SECRET
WEBHOOK_SECRET=$GH_WEBHOOK_SECRET
ORG=$GH_ORG
EOF
  chmod 600 /etc/kuso/github-app.env
  log "GitHub App credentials saved to /etc/kuso/github-app.{env,pem}"
}

if [[ "${KUSO_GITHUB_WIZARD:-0}" == "1" ]]; then
  run_github_wizard
elif [[ -n "${KUSO_GITHUB_APP_ENV:-}" ]]; then
  if [[ ! -r "$KUSO_GITHUB_APP_ENV" ]]; then
    die "KUSO_GITHUB_APP_ENV=$KUSO_GITHUB_APP_ENV not readable"
  fi
  if [[ -z "${KUSO_GITHUB_APP_PEM:-}" || ! -r "$KUSO_GITHUB_APP_PEM" ]]; then
    die "KUSO_GITHUB_APP_PEM must point at a readable .pem file"
  fi
  gh_seed_from_env_file "$KUSO_GITHUB_APP_ENV" "$KUSO_GITHUB_APP_PEM"
elif [[ -r /etc/kuso/github-app.env && -r /etc/kuso/github-app.pem ]]; then
  # Re-install: pick up existing credentials saved by an earlier wizard run.
  # We surface the App slug + ID so it's obvious *which* App is being used —
  # otherwise a fresh install on a recycled box silently inherits whatever
  # GitHub identity was there before, which is a surprise for both UX
  # (wrong org listed) and security (orphan creds you forgot about).
  EXISTING_SLUG="$(grep -E '^APP_SLUG=' /etc/kuso/github-app.env | cut -d= -f2- || true)"
  EXISTING_ID="$(grep -E '^APP_ID=' /etc/kuso/github-app.env | cut -d= -f2- || true)"
  warn "reusing existing GitHub App at /etc/kuso/github-app.{env,pem}"
  warn "  slug=${EXISTING_SLUG:-?}  id=${EXISTING_ID:-?}"
  warn "  to start fresh: rm /etc/kuso/github-app.{env,pem} and rerun with --github-wizard"
  gh_seed_from_env_file /etc/kuso/github-app.env /etc/kuso/github-app.pem
fi

# -------- 10. operator --------
log "applying kuso operator (image tag ${KUSO_VERSION})"
# Same image-rewrite pattern as the server: tolerant regex so the
# committed manifest's tag (vX.Y.Z OR v0.1.0-dev legacy) gets
# replaced with whatever the user asked for.
kuso_manifest "deploy/operator.yaml" \
  | sed -E "s|kuso-operator:[A-Za-z0-9._-]+|kuso-operator:${KUSO_OPERATOR_IMAGE_REF}|g" \
  | kubectl apply -f - >/dev/null
kubectl wait --for=condition=Available --timeout=180s \
  deployment/kuso-operator-controller-manager -n kuso-operator-system

# -------- 11. server --------
log "applying kuso server (host ${KUSO_DOMAIN}, image tag ${KUSO_SERVER_VERSION})"
# Clean up the pre-v0.9.4 cluster-admin binding if present. The
# narrow RBAC declared in deploy/server-go.yaml is the authoritative
# grant; the legacy `kuso-server-cluster-admin` ClusterRoleBinding
# was silently overriding that with full cluster-admin. Idempotent
# on fresh installs (NotFound is fine).
kubectl delete clusterrolebinding kuso-server-cluster-admin --ignore-not-found 2>/dev/null || true

# The fetched manifest pins a specific tag at the install ref; we
# rewrite to whatever the user requested via --server-version. The
# regex matches `kuso-server-go:vX.Y.Z` regardless of the embedded
# tag so an upgrade-via-install works without surgery on the YAML.
FRESH_SERVER=0
kubectl get deployment kuso-server -n kuso >/dev/null 2>&1 || FRESH_SERVER=1
kuso_manifest "deploy/server-go.yaml" \
  | sed -E "s|kuso-server-go:v[0-9]+\\.[0-9]+\\.[0-9]+([-A-Za-z0-9.]*)?|kuso-server-go:${KUSO_SERVER_IMAGE_REF}|g" \
  | sed "s/^  replicas: 1\$/  replicas: $(keep_replicas kuso-server 1)/" \
  | kubectl apply -f - >/dev/null

# Admission fences on kuso's own ServiceAccounts (kuso-server may only
# write RBAC in kuso-managed namespaces; the internet-facing activator
# may only flip replicas). kuso-server can't apply or remove these
# itself, so they're installed here, as cluster-admin.
kuso_manifest "deploy/kuso-admission-policy.yaml" | kubectl apply -f - >/dev/null \
  || warn "deploy/kuso-admission-policy.yaml apply failed — kuso-server's RBAC is not namespace-fenced; apply it manually"

# Node-join: the /bootstrap/register-node endpoint mints a join command
# pointing at KUSO_K3S_URL. Without it the server falls back to the
# in-cluster ClusterIP (10.43.0.1), which a NEW VM can't reach — so the
# first multi-node attempt fails opaquely on the joining host. We already
# computed this box's public IP for the DNS pre-flight; wire it in as the
# reachable API endpoint so "paste one curl command" actually works.
if [[ -n "${PUBLIC_IP:-}" ]]; then
  kubectl set env deployment/kuso-server -n kuso \
    "KUSO_K3S_URL=https://${PUBLIC_IP}:6443" >/dev/null 2>&1 \
    || warn "could not set KUSO_K3S_URL (node-join will fall back to the ClusterIP)"
fi

# Keep app pods and builds off the nodes' public IPs. Only on a fresh
# install with the k3s + Traefik set up above, where a call to an app's own
# domain is rewritten to Traefik before NetworkPolicy; an existing install
# may have pods that use a node IP, and switches it on with
#   kuso instance-config network-settings set blockNodeIPs=true
if [[ "$FRESH_SERVER" == "1" && "${KUSO_SKIP_K3S:-0}" != "1" && -z "${KUSO_BLOCK_NODE_IPS:-}" ]]; then
  KUSO_BLOCK_NODE_IPS=on
fi
if [[ -n "${KUSO_BLOCK_NODE_IPS:-}" ]]; then
  kubectl set env deployment/kuso-server -n kuso \
    "KUSO_BLOCK_NODE_IPS=${KUSO_BLOCK_NODE_IPS}" >/dev/null 2>&1 \
    || warn "could not set KUSO_BLOCK_NODE_IPS (app pods can reach the nodes' public IPs)"
fi

# Public-TCP allocator pool: only wire the env var when EVERY traefik
# entrypoint in the requested range VERIFIABLY exists (fresh install
# above added them; a pre-existing traefik may lack some or all — the
# warn in section 4 already told the user how to add them). Wiring the
# env without the full pool would let the server allocate ports in the
# gaps that route nowhere: the allocator hands out any port in
# [lo,hi], not just the lowest, so checking only tcp-<lo> would green-
# light a partial pool and produce dead public endpoints.
if [[ -n "$TCP_POOL_LO" ]]; then
  present_entrypoints="$(kubectl get svc -n traefik traefik \
    -o jsonpath='{.spec.ports[*].name}' 2>/dev/null | tr ' ' '\n' || true)"
  missing_ports=()
  for p in $(seq "$TCP_POOL_LO" "$TCP_POOL_HI"); do
    grep -qx "tcp-${p}" <<<"$present_entrypoints" || missing_ports+=("$p")
  done
  if (( ${#missing_ports[@]} == 0 )); then
    kubectl set env deployment/kuso-server -n kuso \
      "KUSO_TCP_PROXY_PORTS=${KUSO_TCP_PROXY_PORTS}" >/dev/null 2>&1 \
      || warn "could not set KUSO_TCP_PROXY_PORTS (addon public-TCP endpoints stay disabled)"
  else
    warn "traefik is missing ${#missing_ports[@]} of the requested tcp-<port> entrypoints (e.g. tcp-${missing_ports[0]}) — leaving KUSO_TCP_PROXY_PORTS unset so the allocator can't hand out ports that route nowhere (addon public-TCP disabled). Add the full pool (see the section-4 warning) and re-run."
  fi
fi

# kuso-activator: the scale-to-zero request-holding proxy (runs the same
# image in --activator mode, under its own kuso-activator
# ServiceAccount declared in the same file). Applied after server-go.yaml
# (PriorityClass) and the admission policy that fences its RBAC. The
# traefik errors-Middleware it defines is what wakes slept services.
# Best-effort: a cluster without scale-to-zero users still works, the
# activator just sits idle. Same image-tag rewrite as the server.
kuso_manifest "deploy/kuso-activator.yaml" \
  | sed "s/^  replicas: 2\$/  replicas: $(platform_replicas kuso-activator)/" \
  | sed -E "s|kuso-server-go:v[0-9]+\\.[0-9]+\\.[0-9]+([-A-Za-z0-9.]*)?|kuso-server-go:${KUSO_SERVER_IMAGE_REF}|g" \
  | kubectl apply -f - >/dev/null 2>&1 || warn "kuso-activator apply failed (scale-to-zero wake won't work until fixed)"

# -------- 11a. auxiliary platform manifests --------
# These back server features that otherwise fail or stay dark:
#
#   incident-agent-rbac.yaml   ServiceAccount + read-only RBAC the
#                              incident-agent investigate Jobs run as
#                              (internal/incidents/jobs.go hardcodes the
#                              SA name — without it every incident Job
#                              pod fails to schedule).
#   pkg-probe.yaml             per-node DaemonSet that writes the host
#                              package-update advisory annotations the
#                              nodes page + pkgupdates apply path read.
#   postgres-backup.yaml       daily control-plane pg_dump→S3 CronJob.
#                              Safe to apply unconfigured: it no-ops
#                              (exit 0) until the operator creates the
#                              kuso-postgres-backup Secret; the backup-
#                              health banner in settings nags about it.
#
# NOT applied here: incident-agent-refresher.yaml — its CronJob mounts
# the kuso-incident-agent-cc Secret (non-optional), which only exists
# after the operator uploads Claude Code credentials in settings.
# Applying it earlier just makes a failing-forever CronJob. Apply it
# when enabling the incident agent:
#   kubectl apply -f deploy/incident-agent-refresher.yaml
#
# Re-running install.sh refreshes these. After `kuso upgrade` kuso-server
# keeps the Deployments, CronJobs and ConfigMaps in namespace kuso current
# itself (internal/platformdrift) and reports the rest in Settings → Health.
for aux in incident-agent-rbac pkg-probe postgres-backup; do
  log "applying deploy/${aux}.yaml"
  kuso_manifest "deploy/${aux}.yaml" | kubectl apply -f - >/dev/null \
    || warn "deploy/${aux}.yaml apply failed — feature backed by it will be degraded; re-run installer or apply manually"
done

kubectl apply -f - <<EOF >/dev/null
# kuso-server's ServiceAccount + RBAC are owned by deploy/server-go.yaml
# (the narrow ClusterRole + ClusterRoleBinding declared at the top of
# the bundle). Pre-v0.9.4 this section silently layered a cluster-
# admin ClusterRoleBinding on top, which let any kuso-server bug
# delete arbitrary cluster resources. We delete that binding here on
# upgrade for installs that ran the pre-v0.9.4 path; new installs
# never get it.
apiVersion: v1
kind: Service
metadata:
  name: kuso-server
  namespace: kuso
  labels: { app.kubernetes.io/name: kuso-server }
spec:
  selector: { app.kubernetes.io/name: kuso-server }
  ports:
    - { name: http, port: 80, targetPort: 3000, protocol: TCP }
---
# HTTPS redirect middleware: any plain-HTTP request hitting traefik
# gets a 308 to the same path on https. Without this, the dashboard
# loads over HTTP first (no warning, no redirect), users sign in over
# plaintext until they manually retype the URL. Traefik's
# RedirectScheme is the standard way; we attach it to the Ingress via
# the traefik.ingress.kubernetes.io/router.middlewares annotation
# below.
apiVersion: traefik.io/v1alpha1
kind: Middleware
metadata:
  name: kuso-https-redirect
  namespace: kuso
spec:
  redirectScheme:
    scheme: https
    permanent: true
---
apiVersion: networking.k8s.io/v1
kind: Ingress
metadata:
  name: kuso-server
  namespace: kuso
  annotations:
    cert-manager.io/cluster-issuer: ${DEFAULT_ISSUER}
    # Apply the redirect middleware to the HTTP-facing router only.
    # Traefik names entrypoint-specific routers as <ns>-<ingress>-<host>-<idx>@kubernetes
    # but the simpler form below applies to all routers backed by
    # this ingress; the websecure (HTTPS) router won't redirect
    # since its scheme is already correct.
    traefik.ingress.kubernetes.io/router.middlewares: kuso-kuso-https-redirect@kubernetescrd
spec:
  ingressClassName: traefik
  tls:
    - { hosts: [${KUSO_DOMAIN}], secretName: kuso-server-tls }
  rules:
    - host: ${KUSO_DOMAIN}
      http:
        paths:
          - { path: /, pathType: Prefix, backend: { service: { name: kuso-server, port: { number: 80 } } } }
EOF

kubectl wait --for=condition=Available --timeout=180s \
  deployment/kuso-server -n kuso

# The registry and buildkitd wait for kuso-server to finish their freshly
# minted credentials (htpasswd, buildkitd mTLS certs); the kubelet resyncs
# the Secret volumes within a couple of minutes.
kubectl wait --for=condition=Available --timeout=300s \
  deployment/kuso-registry -n kuso >/dev/null || warn "kuso-registry not yet ready (kubectl -n kuso logs deploy/kuso-registry)"
kubectl -n kuso rollout status daemonset/kuso-buildkitd --timeout=300s >/dev/null \
  || warn "kuso-buildkitd not yet ready (kubectl -n kuso logs ds/kuso-buildkitd)"

# -------- 11b. auto-flip to LE prod --------
#
# Default is prod (line 62), so this block is normally a no-op. It
# fires only when the user explicitly passed --le-staging and didn't
# set KUSO_LE_AUTO_FLIP=0 — i.e. "iterate on staging, then auto-
# upgrade to a real cert once it works." Without the flip, every
# install that started on staging would ship with a browser warning
# until manually fixed.
if [[ "$KUSO_LE_ENV" == "staging" && "${KUSO_LE_AUTO_FLIP:-1}" == "1" ]]; then
  log "waiting for LE staging cert to validate before flipping to prod"
  STAGING_OK=0
  for i in $(seq 1 30); do
    READY=$(kubectl get certificate -n kuso kuso-server-tls \
      -o jsonpath='{.status.conditions[?(@.type=="Ready")].status}' 2>/dev/null || echo "")
    if [[ "$READY" == "True" ]]; then
      STAGING_OK=1
      break
    fi
    sleep 4
  done
  if [[ "$STAGING_OK" == "1" ]]; then
    log "staging cert valid — flipping to LE prod"
    kubectl -n kuso annotate ingress kuso-server \
      cert-manager.io/cluster-issuer=letsencrypt-prod --overwrite >/dev/null
    kubectl -n kuso delete secret kuso-server-tls --ignore-not-found >/dev/null
    # Wait for the prod cert to land. ACME http-01 + http propagation
    # is usually <30s on a healthy box; bound at 2min.
    PROD_OK=0
    for i in $(seq 1 30); do
      READY=$(kubectl get certificate -n kuso kuso-server-tls \
        -o jsonpath='{.status.conditions[?(@.type=="Ready")].status}' 2>/dev/null || echo "")
      if [[ "$READY" == "True" ]]; then
        PROD_OK=1
        break
      fi
      sleep 4
    done
    if [[ "$PROD_OK" == "1" ]]; then
      log "LE prod cert active"
      KUSO_LE_ENV="prod"   # so the summary doesn't print the staging warning
    else
      warn "prod cert hasn't validated within 2min — leaving on prod issuer; check 'kubectl describe certificate -n kuso kuso-server-tls'"
    fi
  else
    warn "staging cert didn't validate — leaving everything on staging"
  fi
fi

# -------- 11c. admin password --------
#
# The Secret only seeds the first admin. On a re-run, set the account's
# password by booting kuso-server once with the force-reset flag.
reset_admin_password() {
  local ok=0
  kubectl -n kuso set env deployment/kuso-server KUSO_ADMIN_PASSWORD_FORCE_RESET=true >/dev/null || return 1
  if kubectl -n kuso rollout status deployment/kuso-server --timeout=300s >/dev/null \
      && grep -q 'KUSO_ADMIN_PASSWORD_FORCE_RESET applied' \
        <<<"$(kubectl -n kuso logs -l app.kubernetes.io/name=kuso-server --tail=-1 2>/dev/null || true)"; then
    ok=1
  fi
  # Left set, every later boot would undo a password changed in the dashboard.
  if ! kubectl -n kuso set env deployment/kuso-server KUSO_ADMIN_PASSWORD_FORCE_RESET- >/dev/null; then
    warn "remove the reset flag by hand: kubectl -n kuso set env deployment/kuso-server KUSO_ADMIN_PASSWORD_FORCE_RESET-"
  fi
  [[ "$ok" == "1" ]]
}

# seeded: first boot uses it. unchanged: the Secret already held it.
# reset: applied just now. unapplied: the live password is something else.
ADMIN_PW_STATE=seeded
if [[ "$FRESH_SERVER" == "0" ]]; then
  if [[ -n "$EXISTING_ADMIN" && "$ADMIN_PASSWORD" == "$EXISTING_ADMIN" ]]; then
    ADMIN_PW_STATE=unchanged
  elif [[ -n "${KUSO_ADMIN_PASSWORD:-}" ]]; then
    log "setting the admin password (restarts kuso-server twice)"
    if reset_admin_password; then ADMIN_PW_STATE=reset; else ADMIN_PW_STATE=unapplied; fi
  else
    ADMIN_PW_STATE=unapplied
  fi
fi

# -------- 12. summary --------
echo
log "kuso is up"
echo
echo "  UI:        https://${KUSO_DOMAIN}/"
echo "  Admin:     admin"
if [[ "$ADMIN_PW_STATE" == "unchanged" || "$ADMIN_PW_STATE" == "unapplied" ]]; then
  if [[ "$ADMIN_PW_STATE" == "unchanged" ]]; then
    echo "  Password:  unchanged from the previous install. To print it:"
    echo "    kubectl -n kuso get secret kuso-admin-credentials -o jsonpath='{.data.password}' | base64 -d; echo"
    echo "  (If the password was changed in the dashboard since then, this value is out of date.)"
  else
    echo "  Password:  NOT CHANGED. The accounts keep the passwords they had; the value now in"
    echo "             kuso-admin-credentials applies only after a force-reset (below)."
  fi
  echo
  echo "  Lost UI access entirely? Force-reset from the configured secret:"
  echo "    kubectl -n kuso patch secret kuso-admin-credentials --type=merge \\"
  echo "      -p '{\"stringData\":{\"password\":\"<new>\"}}'"
  echo "    kubectl -n kuso set env deployment/kuso-server KUSO_ADMIN_PASSWORD_FORCE_RESET=true"
  echo "    kubectl -n kuso rollout restart deployment/kuso-server"
  echo "    # ...wait for new pod to come up, then:"
  echo "    kubectl -n kuso set env deployment/kuso-server KUSO_ADMIN_PASSWORD_FORCE_RESET-"
else
  echo "  Password:  ${ADMIN_PASSWORD}"
fi
echo
if [[ "$KUSO_LE_ENV" == "staging" ]]; then
  cat <<EOF
  ⚠  Currently using Let's Encrypt STAGING certs (browser will warn
     about untrusted cert). Once you've confirmed DNS is correct and
     the dashboard loads, flip to prod:

       kubectl -n kuso annotate ingress kuso-server \\
         cert-manager.io/cluster-issuer=letsencrypt-prod --overwrite
       kubectl -n kuso delete secret kuso-server-tls

     A fresh prod cert will be requested automatically.

EOF
fi

if [[ "${KUSO_INSECURE_SECRETS:-0}" != "1" ]]; then
  cat <<EOF
  Save the password somewhere safe. To change it later: Settings → Users
  in the dashboard, or 'kuso user list' to find the admin's id and then
  'kuso user set-password <id> --password <new>'.

EOF
  if ! kubectl get secret -n kuso kuso-github-app >/dev/null 2>&1; then
    cat <<EOF
  GitHub App: not yet configured. Two ways to fix:
    1. In the dashboard open Settings → GitHub
       (https://${KUSO_DOMAIN}/settings/github) and click
       'Create GitHub App'. GitHub creates the App and kuso stores
       the credentials; there is nothing to copy.
    2. Re-run install with --github-wizard for an interactive prompt.

  Without it, services still build via 'kuso build trigger' but the
  repo picker on the new-service page stays empty.

EOF
  fi
fi

# --- room left for apps: allocatable minus what running pods request ---
# Prints "<alloc cpu m> <alloc MiB> <requested cpu m> <requested MiB>".
cluster_headroom() {
  {
    kubectl get nodes -o jsonpath='{range .items[*]}{.metadata.labels.node-role\.kubernetes\.io/control-plane}|{.status.capacity.memory}|{.status.allocatable.memory}|{.status.allocatable.cpu}{"\n"}{end}' \
      | app_mem_mib | sed 's/^\([^|]*\)|\(.*\)$/A|\2|\1/'
    kubectl get pods -A --field-selector=status.phase!=Succeeded,status.phase!=Failed \
      -o jsonpath='{range .items[*]}{range .spec.containers[*]}R|{.resources.requests.cpu}|{.resources.requests.memory}{"\n"}{end}{end}'
  } 2>/dev/null | awk -F'|' '
    function cpu(v) { if (v == "") return 0; if (v ~ /m$/) return substr(v, 1, length(v) - 1) + 0; return v * 1000 }
    function mib(v,  n, u) {
      if (v == "") return 0
      n = v + 0; u = v; sub(/^[0-9.]+/, "", u)
      if (u == "Ki") return n / 1024
      if (u == "Mi") return n
      if (u == "Gi") return n * 1024
      if (u == "Ti") return n * 1048576
      if (u == "k") return n * 1000 / 1048576
      if (u == "M") return n * 1e6 / 1048576
      if (u == "G") return n * 1e9 / 1048576
      return n / 1048576
    }
    $1 == "A" { ac += cpu($2); am += mib($3) }
    $1 == "R" { rc += cpu($2); rm += mib($3) }
    END { printf "%d %d %d %d\n", ac, am, rc, rm }'
}
ROOM_LINE=""
if read -r alloc_cpu alloc_mib req_cpu req_mib < <(cluster_headroom) && (( alloc_cpu > 0 )); then
  free_cpu=$(( alloc_cpu - req_cpu ))
  free_mib=$(( alloc_mib - req_mib ))
  ROOM_LINE="  Room for apps: ${free_cpu}m CPU / ${free_mib} MiB (pods request ${req_cpu}m / ${req_mib} MiB of ${alloc_cpu}m / ${alloc_mib} MiB)"
  # A small app (100m / 256Mi), its database (same) and a build (50m / 64Mi).
  if (( free_cpu < 250 || free_mib < 576 )); then
    warn "only ${free_cpu}m CPU / ${free_mib} MiB is left for apps; a small app with a database and a build may not fit. Use a bigger host or add a node."
  fi
fi

# --- final at-a-glance summary of what got provisioned + how to verify ---
if kubectl get secret -n kuso kuso-github-app >/dev/null 2>&1; then
  GH_LINE="    ✓ GitHub App — configured"
else
  GH_LINE="    ⚠ GitHub App — not yet (finish in dashboard → Settings → GitHub)"
fi
if [[ "$ADMIN_PW_STATE" == "unchanged" || "$ADMIN_PW_STATE" == "unapplied" ]]; then
  PW_DISPLAY="password unchanged, see above"
else
  PW_DISPLAY="$ADMIN_PASSWORD"
fi
cat <<EOF

────────────────────────────────────────────────────────────────────
  kuso is installed
────────────────────────────────────────────────────────────────────
  Dashboard:   https://${KUSO_DOMAIN}/        (admin / ${PW_DISPLAY})
${ROOM_LINE}

  Provisioned:
    ✓ k3s + traefik + cert-manager
    ✓ kuso server + operator + CRDs
    ✓ in-cluster registry
${GH_LINE}

  CLI, on your workstation:
    curl -fsSL https://${KUSO_DOMAIN}/install-cli.sh | sh
    kuso login --api https://${KUSO_DOMAIN} -u admin   # prompts for the password
    kuso doctor                        # checks DNS, TLS, auth and the GitHub webhook

  Verify on this server:
    kubectl get pods -n kuso           # everything Running?

  Connect GitHub for repo deploys: Settings → GitHub → Create GitHub App
    https://${KUSO_DOMAIN}/settings/github

  If the dashboard 502s for a minute, cert issuance is still in flight —
  check:  kubectl get certificate -n kuso
────────────────────────────────────────────────────────────────────

EOF
echo
