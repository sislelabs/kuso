# shellcheck shell=bash
# Shared by run.sh and the host suites: empty servers, a pretend internet,
# and releases built here.

export KUSO_SANDBOX_NAME=hosts
# On a full disk the node evicts everything, long after the run began.
export KUSO_SANDBOX_MIN_FREE_GB="${KUSO_SANDBOX_MIN_FREE_GB:-12}"
HOSTS_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
source "${HOSTS_DIR}/../lib.sh"
source "${SANDBOX_DIR}/smoke/common.sh"
GROUP_DIR="${HOSTS_DIR}/suites"

export KUSO_HOSTS_NAME="${KUSO_HOSTS_NAME:-kuso-hosts}"
export KUSO_HOSTS_NET="${KUSO_HOSTS_NET:-192.168.213}"
export KUSO_HOSTS_REGISTRY_PORT="${KUSO_HOSTS_REGISTRY_PORT:-15001}"
export KUSO_HOSTS_STATE="$STATE_DIR"
export REPO_ROOT
NODE="${KUSO_HOSTS_NAME}-host1" # what node_kubectl talks to
HOST2="${KUSO_HOSTS_NAME}-host2"
# A made-up TLD: kuso asks for no certificate under .test and other reserved ones.
DOMAIN=kuso.e2e.kusotest
PREV="${KUSO_HOSTS_PREVIOUS:-$(git -C "$REPO_ROOT" tag --list 'v*' --merged HEAD --sort=-v:refname | grep -E '^v[0-9]+\.[0-9]+\.[0-9]+$' | head -n1)}"
[[ -n "$PREV" ]] || die "no release tag found (git fetch --tags)"
CANDIDATE="$(awk -F. '{ print $1 "." $2 "." $3 + 2 }' <<<"$PREV")"
BROKEN="$(awk -F. '{ print $1 "." $2 "." $3 + 1 }' <<<"$PREV")"
DOCKER_ARCH="$(docker version -f '{{.Server.Arch}}')"

hosts_compose() { docker compose -f "${HOSTS_DIR}/compose.yaml" --profile join "$@"; }
on1() { docker exec -i "$NODE" "$@"; }
on2() { docker exec -i "$HOST2" "$@"; }
hk() { docker exec -i "$NODE" kuso "$@"; }

make_tls() {
  local d="${STATE_DIR}/tls"
  [[ -f "$d/net.crt" ]] && return 0
  mkdir -p "$d"
  openssl genpkey -algorithm ed25519 -out "$d/release.pem" 2>/dev/null
  openssl req -x509 -newkey rsa:2048 -nodes -days 30 -subj "/CN=kuso e2e CA" -keyout "$d/ca.key" -out "$d/ca.crt" \
    -addext basicConstraints=critical,CA:TRUE 2>/dev/null
  openssl req -newkey rsa:2048 -nodes -subj "/CN=internet" -keyout "$d/net.key" -out "$d/net.csr" 2>/dev/null
  openssl x509 -req -in "$d/net.csr" -CA "$d/ca.crt" -CAkey "$d/ca.key" -CAcreateserial -days 30 -out "$d/net.crt" -extfile <(
    echo "subjectAltName=DNS:github.com,DNS:api.github.com,DNS:api.ipify.org,DNS:acme-v02.api.letsencrypt.org,DNS:acme-staging-v02.api.letsencrypt.org,DNS:acme"
  ) 2>/dev/null
  chmod 644 "$d/net.key" # read by pebble's and nginx's own users
}

# need_release <version> <git ref|worktree> <ok|broken>: build it once per
# source state.
need_release() {
  local version="$1" ref="$2" kind="$3" dir="${STATE_DIR}/www/releases/$1" id
  if [[ "$ref" == worktree ]]; then
    id="$(cd "$REPO_ROOT" && { git rev-parse HEAD; git status --porcelain; git diff HEAD; } | shasum -a 256)"
  else
    id="$(git -C "$REPO_ROOT" rev-parse "$ref^{commit}")"
  fi
  id="${id} ${kind} $(shasum -a 256 < "${HOSTS_DIR}/release.sh")"
  mkdir -p "${STATE_DIR}/www/releases" "${STATE_DIR}/www/api"
  if [[ "$(cat "${dir}.built" 2>/dev/null)" != "$id" ]]; then
    bash "${HOSTS_DIR}/release.sh" "$dir" "$ref" "$version" "$kind"
    echo "$id" > "${dir}.built"
  fi
  cp "${dir}/api.json" "${STATE_DIR}/www/api/${version}"
}
# offer <version>: what api.github.com calls the latest release.
# Docker Desktop shows a changed file to its containers with a delay.
offer() {
  cp "${STATE_DIR}/www/api/$1" "${STATE_DIR}/www/api/latest.json"
  eventually 30 offered "$1" || die "the pretend GitHub does not serve $1"
}
offered() { on1 curl -fsS https://api.github.com/repos/sislelabs/kuso/releases/latest | jq -e --arg v "$1" '.tag_name == $v'; }

outside_up() {
  mkdir -p "${STATE_DIR}/www/releases" "${STATE_DIR}/www/api"
  make_tls
  hosts_compose --progress quiet up -d registry internet acme dns
}

# boot_host <1|2>: a new, empty server that trusts the pretend internet.
boot_host() {
  local n="$1" c="${KUSO_HOSTS_NAME}-host$1" i
  hosts_compose rm -sfv "host$n" >/dev/null 2>&1 || true
  docker volume rm "${KUSO_HOSTS_NAME}_host${n}-rancher" "${KUSO_HOSTS_NAME}_host${n}-kubelet" "${KUSO_HOSTS_NAME}_host${n}-kuso" >/dev/null 2>&1 || true
  hosts_compose up -d --build "host$n" >/dev/null 2>&1 || die "host$n did not start"
  for i in $(seq 1 30); do
    [[ "$(docker exec "$c" systemctl is-system-running 2>/dev/null)" =~ ^(running|degraded)$ ]] && break
    [[ "$i" == 30 ]] && { docker exec "$c" systemctl --failed >&2 || true; die "systemd on host$n did not come up"; }
    sleep 1
  done
  docker cp -q "${STATE_DIR}/tls/ca.crt" "$c:/usr/local/share/ca-certificates/e2e.crt"
  # Let's Encrypt's root, which every real machine ships.
  docker exec "$c" curl -fsSk --retry 20 --retry-all-errors --retry-delay 1 "https://${KUSO_HOSTS_NET}.11:15000/roots/0" \
    -o /usr/local/share/ca-certificates/acme-root.crt
  docker exec "$c" update-ca-certificates >/dev/null 2>&1
  # The disk is the Docker VM's, shared with everything else on it.
  docker exec -i "$c" sh -c 'd=/var/lib/rancher/k3s/agent/etc/kubelet.conf.d; mkdir -p $d && cat > $d/90-e2e-eviction.conf' <<'YAML'
apiVersion: kubelet.config.k8s.io/v1beta1
kind: KubeletConfiguration
evictionHard: { memory.available: 100Mi, nodefs.available: 1%, imagefs.available: 1% }
evictionMinimumReclaim: { nodefs.available: 1%, imagefs.available: 1% }
YAML
  docker exec -i "$c" sh -c 'mkdir -p /etc/rancher/k3s && cat > /etc/rancher/k3s/registries.yaml' <<YAML
mirrors:
  docker.io:
    endpoint:
      - "https://mirror.gcr.io"
  ghcr.io:
    endpoint:
      - "http://${KUSO_HOSTS_NET}.12:5000"
YAML
}

# cluster_dns [names...]: in-cluster answers for the pretend internet, put
# where k3s picks manifests up. Extra names also go to it.
cluster_dns() {
  local name outside="${KUSO_HOSTS_NET}.10"
  {
    printf 'apiVersion: v1\nkind: ConfigMap\nmetadata: { name: coredns-custom, namespace: kube-system }\ndata:\n  e2e.server: |\n'
    printf '    e2e.kusotest:53 {\n      hosts {\n        %s %s web.demo.%s\n        %s release.e2e.kusotest\n      }\n    }\n' \
      "${KUSO_HOSTS_NET}.21" "$DOMAIN" "$DOMAIN" "$outside"
    for name in acme-v02.api.letsencrypt.org acme-staging-v02.api.letsencrypt.org "$@"; do
      printf '    %s:53 {\n      hosts {\n        %s %s\n      }\n    }\n' "$name" "$outside" "$name"
    done
  } | on1 sh -c 'mkdir -p /var/lib/rancher/k3s/server/manifests && cat > /var/lib/rancher/k3s/server/manifests/e2e-dns.yaml'
}

# trust_acme: cert-manager can't be given a CA before it exists, so patch
# the issuers the moment the installer makes them.
trust_acme() {
  local ca
  ca="$(base64 < "${STATE_DIR}/tls/ca.crt" | tr -d '\n')"
  on1 sh -c 'for i in letsencrypt-staging letsencrypt-prod; do
      until kubectl patch clusterissuer $i --type=merge -p "{\"spec\":{\"acme\":{\"caBundle\":\"$1\"}}}" >/dev/null 2>&1; do sleep 1; done
    done' _ "$ca" &
}

# run_installer <version> [flags]: the documented command, reading the
# release's install.sh from stdin the way curl | bash does.
run_installer() {
  local version="$1" script skip=()
  shift
  script="${STATE_DIR}/www/releases/${version}/install.sh"
  if [[ ! -f "$script" ]]; then
    script="${STATE_DIR}/install-${version}.sh"
    git -C "$REPO_ROOT" show "${version}:hack/install.sh" > "$script"
  fi
  # Installers up to v0.62 refuse arm64.
  [[ "$DOCKER_ARCH" == amd64 ]] || grep -q KUSO_PLATFORM= "$script" || skip=(-e KUSO_SKIP_ARCH_CHECK=1)
  docker exec -i ${skip[@]+"${skip[@]}"} "$NODE" bash -s -- --domain "$DOMAIN" --email ops@e2e.kusotest "$@" < "$script"
}

install_cli() {
  log "building the kuso CLI for the host"
  (cd "${REPO_ROOT}/cli" && GOOS=linux GOARCH="$DOCKER_ARCH" CGO_ENABLED=0 go build -o "${STATE_DIR}/kuso-linux" ./cmd)
  docker cp -q "${STATE_DIR}/kuso-linux" "${NODE}:/usr/local/bin/kuso"
}
admin_password() { node_kubectl -n kuso get secret kuso-admin-credentials -o jsonpath='{.data.password}' | base64 -d; }
hk_login() { hk login --api "https://${DOMAIN}" -u admin -p "$1" >/dev/null; }

https_ok() { on1 curl -fsS --max-time 10 -o /dev/null "https://$1$2"; }
cert_ready() { [[ "$(node_kubectl -n "$1" get certificate "$2" -o jsonpath='{.status.conditions[?(@.type=="Ready")].status}')" == True ]]; }
# all_settled: every pod runs and is ready, or finished.
all_settled() {
  node_kubectl get pods -A -o json | jq -e '[.items[] | select(.status.phase != "Succeeded")
    | select(any(.status.conditions[]?; .type == "Ready" and .status == "True") | not)] | length == 0' >/dev/null
}
unsettled() { node_kubectl get pods -A --no-headers | grep -vE ' (Completed|Running) ' || true; }
# pod_state <namespace> <selector>: changes when a pod is replaced or a
# container restarts.
pod_state() {
  node_kubectl -n "$1" get pods -l "$2" -o jsonpath='{range .items[*]}{.metadata.uid} {.status.containerStatuses[*].restartCount}{"\n"}{end}' | sort
}
