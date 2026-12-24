# shellcheck shell=dash
# Prepares a node for the k3s agent install. POSIX sh: it runs under dash,
# bash or busybox ash. Embedded in the bootstrap script and fed to `sh -s`
# by the SSH join; both define log() first.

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

# wire_registry HOST IP [USER PASS]: let this node pull build images from the
# in-cluster registry. It is plain HTTP on a ClusterIP, and containerd
# resolves its name on the host, which has no cluster DNS.
wire_registry() {
  local host="$1" ip="$2" user="${3:-}" pass="${4:-}" name file new
  if [ -z "$host" ] || [ -z "$ip" ]; then
    log "WARNING: no registry advertised by the control plane; this node can't pull build images until it is wired (docs/NODE_BOOTSTRAP.md)"
    return 0
  fi
  log "wiring in-cluster registry $host ($ip)"

  name="${host%%:*}"
  new=$(awk -v ip="$ip" -v name="$name" '
    {
      text = $0; sub(/#.*/, "", text)
      n = split(text, f, " "); rest = ""; hit = 0
      for (i = 2; i <= n; i++) { if (f[i] == name) hit = 1; else rest = rest " " f[i] }
      if (!hit) { print; next }
      if (rest != "") print f[1] rest
      if (!done) print ip " " name
      done = 1
    }
    END { if (!done) print ip " " name }' /etc/hosts)
  if [ "$new" != "$(cat /etc/hosts)" ]; then
    printf '%s\n' "$new" > /etc/hosts
  fi

  file=/etc/rancher/k3s/registries.yaml
  mkdir -p /etc/rancher/k3s
  rm -f "$file.new"
  if [ -f "$file" ]; then
    cp -p "$file" "$file.new"
  else
    ( umask 077; : > "$file.new" )
  fi
  if [ -n "$pass" ]; then chmod go-rwx "$file.new"; fi
  if ! merge_registries "$file" "$host" "$user" "$pass" > "$file.new"; then
    rm -f "$file.new"
    log "ERROR: $file has a layout kuso can't extend (inline mappings or tabs). Rewrite its mirrors: and configs: sections in block style and join again; the file was not changed."
    return 1
  fi
  if [ -f "$file" ]; then
    if [ "$(cat "$file")" = "$(cat "$file.new")" ]; then
      mv "$file.new" "$file"
      return 0
    fi
    cp -p "$file" "$file.bak.$(date +%s)"
  fi
  mv "$file.new" "$file"
  if command -v systemctl >/dev/null 2>&1 && systemctl is-active --quiet k3s-agent; then
    log "k3s-agent already runs here; if the installer doesn't restart it, run: systemctl restart k3s-agent"
  fi
}

# Distro defaults (max_user_instances=128) run out at around 30 pods, and
# config reloaders then fail with "too many open files". install.sh sets the
# same on the control plane.
tune_inotify() {
  log "tuning kernel limits (fs.inotify) for k3s + many pods"
  mkdir -p /etc/sysctl.d
  printf 'fs.inotify.max_user_instances = 8192\nfs.inotify.max_user_watches = 524288\n' \
    > /etc/sysctl.d/99-kuso-inotify.conf
  sysctl -p /etc/sysctl.d/99-kuso-inotify.conf >/dev/null 2>&1 || true
}
