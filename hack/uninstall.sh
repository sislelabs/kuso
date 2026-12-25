#!/usr/bin/env bash
#
# kuso uninstaller — reverses hack/install.sh on a single-host install.
#
# What it removes:
#   - the k3s cluster (via the k3s-uninstall.sh k3s itself drops in), which
#     takes every kuso workload, PVC, and the in-cluster registry with it
#   - /etc/kuso/github-app.{env,pem}  (plaintext GitHub App credentials —
#     these otherwise persist and are silently inherited by a re-install)
#   - the /etc/hosts entry for the in-cluster registry
#   - kuso's entries in /etc/rancher/k3s/registries.yaml (the file itself
#     when nothing else is in it)
#   - the k3s service drop-in that raises its CPU/IO weight
#   - /var/lib/kuso/buildkit, the build cache (unless --keep-cluster)
#
# What it does NOT touch (data-loss guard): nothing outside the above. If
# you installed onto a PRE-EXISTING k3s (KUSO_SKIP_K3S=1), pass
# --keep-cluster to leave k3s alone and only remove kuso's host files;
# the script then prints the commands that remove kuso from the cluster.
#
# Usage:
#   sudo hack/uninstall.sh [--keep-cluster] [--yes]

set -euo pipefail

KEEP_CLUSTER=0
ASSUME_YES=0
while [[ $# -gt 0 ]]; do
  case "$1" in
    --keep-cluster) KEEP_CLUSTER=1; shift ;;
    --yes|-y)       ASSUME_YES=1; shift ;;
    -h|--help)
      cat <<'USAGE'
kuso uninstaller. Reverses hack/install.sh.

  sudo hack/uninstall.sh            remove k3s + all kuso data + host files
  sudo hack/uninstall.sh --keep-cluster   keep k3s, remove only kuso host files
  sudo hack/uninstall.sh --yes            skip the confirmation prompt

DESTRUCTIVE: without --keep-cluster this deletes the k3s cluster and every
PVC on this host (databases, volumes). There is no undo.
USAGE
      exit 0 ;;
    *) printf 'unknown flag: %s\n' "$1" >&2; exit 2 ;;
  esac
done

log()  { printf '\033[1;36m==>\033[0m %s\n' "$*"; }
warn() { printf '\033[1;33m==>\033[0m %s\n' "$*"; }
die()  { printf '\033[1;31m==>\033[0m %s\n' "$*" >&2; exit 1; }

if [[ "$(id -u)" -ne 0 ]]; then
  die "must run as root (we touch /etc/rancher, /etc/hosts, /etc/kuso). Try: sudo $0"
fi

if [[ "$KEEP_CLUSTER" -eq 0 && "$ASSUME_YES" -eq 0 ]]; then
  warn "This DELETES the k3s cluster and every kuso PVC on this host (databases, volumes)."
  warn "There is no undo. Back up first: kuso backup + kuso project export-archive per project."
  printf 'Type "delete" to proceed: '
  read -r reply || die "no answer on stdin; pass --yes to skip the prompt"
  [[ "$reply" == "delete" ]] || die "aborted"
fi

if [[ "$KEEP_CLUSTER" -eq 0 ]]; then
  if [[ -x /usr/local/bin/k3s-uninstall.sh ]]; then
    log "running k3s-uninstall.sh (removes k3s + all cluster data)"
    /usr/local/bin/k3s-uninstall.sh || warn "k3s-uninstall.sh returned non-zero; continuing cleanup"
  else
    warn "k3s-uninstall.sh not found — k3s may not have been installed by us; skipping cluster teardown"
  fi
  if [[ -d /var/lib/kuso/buildkit ]]; then
    if [[ -x /usr/local/bin/k3s ]]; then
      warn "k3s is still installed, so the build cache may be in use: kept /var/lib/kuso/buildkit (up to 16 GB, contains app source)"
    else
      log "removing the build cache /var/lib/kuso/buildkit"
      rm -rf /var/lib/kuso/buildkit
      rmdir /var/lib/kuso 2>/dev/null || true
    fi
  fi
else
  log "--keep-cluster: leaving k3s in place"
fi

# Host files the installer wrote. Removed regardless of --keep-cluster: the
# GitHub App credentials in particular must not silently survive.
if [[ -e /etc/kuso/github-app.env || -e /etc/kuso/github-app.pem ]]; then
  log "removing /etc/kuso/github-app.{env,pem}"
  rm -f /etc/kuso/github-app.env /etc/kuso/github-app.pem
  rmdir /etc/kuso 2>/dev/null || true
fi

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

REG_FILE=/etc/rancher/k3s/registries.yaml
if [[ -f "$REG_FILE" ]]; then
  if ( umask 077; KUSO_REG_REMOVE=1 merge_registries "$REG_FILE" "kuso-registry.kuso.svc.cluster.local:5000" > "${REG_FILE}.new" ); then
    if grep -qvE '^ *(#.*)?$|^(mirrors|configs): *$' "${REG_FILE}.new"; then
      log "removing the kuso registry from ${REG_FILE} (other entries kept)"
      mv "${REG_FILE}.new" "$REG_FILE"
    else
      log "removing ${REG_FILE}"
      rm -f "$REG_FILE" "${REG_FILE}.new"
    fi
  else
    rm -f "${REG_FILE}.new"
    warn "${REG_FILE}: could not edit it; remove the kuso-registry entries by hand"
  fi
fi
rm -f /etc/rancher/k3s/kuso-registry-auth.env

if grep -q '\bkuso-registry\.kuso\.svc\.cluster\.local\b' /etc/hosts 2>/dev/null; then
  log "removing kuso-registry /etc/hosts entry"
  sed -i.kuso-uninstall.bak -E '/kuso-registry\.kuso\.svc\.cluster\.local/d' /etc/hosts
fi

if [[ -f /etc/systemd/system/k3s.service.d/10-resource-protection.conf || -f /etc/systemd/system/k3s.service.d/20-go-memory.conf ]]; then
  log "removing the k3s resource-protection and GC drop-ins (takes effect on the next k3s restart)"
  rm -f /etc/systemd/system/k3s.service.d/10-resource-protection.conf /etc/systemd/system/k3s.service.d/20-go-memory.conf
  rmdir /etc/systemd/system/k3s.service.d 2>/dev/null || true
  systemctl daemon-reload 2>/dev/null || true
fi

log "kuso host files removed."
cat <<'EOF'

Left in place, because they may be in use by more than kuso:
  - /usr/local/bin/helm: install.sh put it there when helm was missing.
    Remove it with `rm /usr/local/bin/helm` if nothing else uses it.
  - Nodes joined with Add Node carry their own kuso-registry entries in
    /etc/rancher/k3s/registries.yaml and /etc/hosts. Run this script with
    --keep-cluster on each of them to remove those, and
    /usr/local/bin/k3s-agent-uninstall.sh there to take the node out.
    A node that ran builds also has its build cache in
    /var/lib/kuso/buildkit (up to 16 GB, contains app source). Delete it
    once the node is out of the cluster.
EOF
if [[ "$KEEP_CLUSTER" -eq 1 ]]; then
  if [[ -d /var/lib/kuso/buildkit ]]; then
    warn "kept /var/lib/kuso/buildkit, the build cache (up to 16 GB, contains app source): delete it once kuso is out of the cluster."
  fi
  if [[ -f /etc/rancher/k3s/config.yaml.d/50-kuso-agent-token.yaml ]]; then
    warn "kept /etc/rancher/k3s/config.yaml.d/50-kuso-agent-token.yaml: the agent token of the k3s that install.sh set up, which k3s reads on start; remove it only together with k3s."
  fi
  cat <<'EOF'

To remove kuso from the cluster, in this order. The custom resources carry
helm finalizers, so they must go while the operator is still running.

  # 1. Every project and everything in it.
  for k in kusocrons kusoruns kusobuilds kusoenvironments kusoaddons kusoservices kusoprojects; do
    kubectl delete "$k.application.kuso.sislelabs.com" -A --all
  done

  # 2. Project namespaces kuso created, then its own two. Nothing else.
  kubectl get ns -o json | jq -r '.items[]
    | select(.metadata.annotations["kuso.sislelabs.com/namespace-created-by-kuso"] != null) | .metadata.name' \
    | xargs -r kubectl delete ns
  kubectl delete ns kuso-operator-system kuso

  # 3. Cluster-scoped leftovers.
  kubectl get validatingadmissionpolicybinding,validatingadmissionpolicy -o name | grep -E '/kuso-' | xargs -r kubectl delete
  kubectl get clusterrole,clusterrolebinding -o name | grep -E '/kuso-' | xargs -r kubectl delete
  kubectl get crd -o name | grep 'application\.kuso\.sislelabs\.com' | xargs -r kubectl delete
  kubectl delete priorityclass kuso-platform --ignore-not-found
  # The issuers kuso created; skip if your own ingresses use them.
  kubectl delete clusterissuer letsencrypt-staging letsencrypt-prod --ignore-not-found

Traefik, cert-manager and CloudNativePG may serve other workloads; they are left alone.
EOF
fi
