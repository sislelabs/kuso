#!/bin/bash
# Put the kuso-registry credential on ONE existing k3s node (step 3 of the
# staged registry-auth rollout, see deploy/registry.yaml). Run as root on
# the node; feed the password on stdin so it stays out of shell history
# and `ps`:
#
#   scp hack/registry-auth-node.sh root@<node>:/tmp/
#   kubectl -n kuso get secret kuso-registry-auth -o jsonpath='{.data.password}' \
#     | base64 -d | ssh root@<node> bash /tmp/registry-auth-node.sh
#
# Merges the same mirror/TLS block install.sh and the node join write, plus
# the credential and the marker line the server's probe looks for, into
# /etc/rancher/k3s/registries.yaml (other registries in it are kept), then
# restarts k3s (control plane) or k3s-agent so containerd reloads it. Pods
# keep running across a k3s restart; do one node at a time anyway and check
# for crashloops after (memory: an agent restart once orphaned buildkitd).
set -euo pipefail

HOST="${KUSO_REGISTRY_HOST:-kuso-registry.kuso.svc.cluster.local:5000}"
USER_NAME="${KUSO_REGISTRY_USER:-kuso}"
FILE=/etc/rancher/k3s/registries.yaml

[ "$(id -u)" = 0 ] || { echo "run as root" >&2; exit 1; }
IFS= read -r PASS || true
[ -n "${PASS:-}" ] || { echo "no password on stdin" >&2; exit 1; }
case "$PASS" in *[!0-9a-f]*) echo "password must be the hex value from kuso-registry-auth" >&2; exit 1 ;; esac

# Same text as in hack/install.sh.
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

MARKER=$(printf '%s' "$USER_NAME:$PASS" | sha256sum | cut -c1-16)
mkdir -p /etc/rancher/k3s
if ! ( umask 077; merge_registries "$FILE" "$HOST" "$USER_NAME" "$PASS" > "$FILE.new" ); then
  rm -f "$FILE.new"
  echo "$FILE has a layout this script can't extend (inline mappings or tabs). Rewrite its mirrors: and configs: sections in block style and re-run; nothing was changed." >&2
  exit 1
fi
if [ -f "$FILE" ]; then cp -p "$FILE" "$FILE.bak.$(date +%s)"; fi
mv "$FILE.new" "$FILE"
chmod 600 "$FILE"

if systemctl is-active --quiet k3s; then
  systemctl restart k3s
elif systemctl is-active --quiet k3s-agent; then
  systemctl restart k3s-agent
else
  echo "neither k3s nor k3s-agent is active; restart it yourself" >&2
  exit 1
fi
echo "registries.yaml updated (marker $MARKER); k3s restarted"
