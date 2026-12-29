# shellcheck shell=bash
# failover: HA Postgres, Redis and NATS under continuous writes on three
# nodes. Kills the primaries' pods, then a whole node with the primaries on
# it, and checks how long writes stopped, that every acknowledged write is
# still there, and that `kuso node remove` rebuilds the lost replicas on a
# replacement node. The limits are the claims in docs/ADDON_HA.md.
#
# Needs KUSO_SANDBOX_AGENTS=2. FAILOVER_ROUNDS picks the node losses:
#   operator-up     the CloudNativePG operator runs on a surviving node
#   operator-lost   it dies with the primary
# (default: both).

FO=ha
FO_ADDONS=(pg rd nt)
# Seconds without an acknowledged write, per engine and event. A node loss
# is a cut cable, not a stop: nobody is told, so detection is included.
FO_POD_LIMIT_pg=60 FO_POD_LIMIT_rd=15 FO_POD_LIMIT_nt=15
FO_NODE_LIMIT_pg=120 FO_NODE_LIMIT_rd=45 FO_NODE_LIMIT_nt=30
FO_NODE_LIMIT_pg_operator_lost=240

# Each writer is a kuso worker service subscribed to its addon, so it takes
# the path an app does: conn Secret, NetworkPolicy, Service. It prints
# "ACK <n> <uptime>" for every write the engine confirmed. /proc/uptime is
# the Docker VM's, the same clock in every container.
# shellcheck disable=SC2016
FO_WRITER_pg='
export PGCONNECT_TIMEOUT=3; b=$(date +%s); i=0
until psql "$DATABASE_URL" -qc "CREATE TABLE IF NOT EXISTS w (n bigint PRIMARY KEY)" >/dev/null 2>&1; do sleep 1; done
while :; do i=$((i+1)); n=$((b*100000+i))
  if timeout 5 psql "$DATABASE_URL" -qc "INSERT INTO w VALUES ($n)" >/dev/null 2>&1; then r=ACK; else r=ERR; fi
  read -r up _ < /proc/uptime; echo "$r $n $up"; sleep 0.2
done'
# shellcheck disable=SC2016
FO_WRITER_rd='
b=$(date +%s); i=0
while :; do i=$((i+1)); n=$((b*100000+i))
  if [ "$(timeout 5 redis-cli -u "$REDIS_URL" --no-auth-warning SADD w "$n" 2>/dev/null)" = 1 ]; then r=ACK; else r=ERR; fi
  read -r up _ < /proc/uptime; echo "$r $n $up"; sleep 0.2
done'
# shellcheck disable=SC2016
FO_WRITER_nt='
b=$(date +%s); i=0
until timeout 10 nats --server "$NATS_URL" stream info W >/dev/null 2>&1; do
  timeout 10 nats --server "$NATS_URL" stream add W --subjects "w.>" --replicas 3 --storage file --defaults >/dev/null 2>&1; sleep 1
done
while :; do i=$((i+1)); n=$((b*100000+i))
  if timeout 5 nats --server "$NATS_URL" request "w.$n" x --timeout 3s --raw 2>/dev/null | grep -q "\"seq\""; then r=ACK; else r=ERR; fi
  read -r up _ < /proc/uptime; echo "$r $n $up"; sleep 0.2
done'
FO_IMAGE_pg="postgres 16-alpine" FO_IMAGE_rd="redis 7-alpine" FO_IMAGE_nt="natsio/nats-box 0.19.2"

fo_k() { node_kubectl -n "$FO_NS" "$@"; }
fo_uptime() { docker exec "$NODE" cut -d' ' -f1 /proc/uptime; }
fo_writer_pod() { env_pod "$FO_NS" "${FO}-w-$1-production"; }
fo_log() { fo_k logs "$(fo_writer_pod "$1")" -c app --tail=-1 2>/dev/null; }
fo_acks_since() { fo_log "$1" | awk -v t="$2" '$1 == "ACK" && $3 + 0 > t + 0' | wc -l | tr -d ' '; }
# fo_writing <addon> <uptime>: five writes in a row were confirmed after it.
fo_writing() { fo_log "$1" | awk -v t="$2" '$3 + 0 > t + 0' | tail -n 5 | awk '$1 == "ACK" { n++ } END { exit n == 5 ? 0 : 1 }'; }
# fo_gap <addon> <uptime>: the longest stretch without an ACK that ended
# after that moment.
fo_gap() {
  fo_log "$1" | awk -v t="$2" '$1 == "ACK" { if (prev != "" && $3 + 0 > t + 0 && $3 - prev > max) max = $3 - prev; prev = $3 } END { printf "%d\n", max + 0.999 }'
}

fo_master_pg() { fo_k get cluster.postgresql.cnpg.io "${FO}-pg" -o jsonpath='{.status.currentPrimary}'; }
fo_redis() { local pod="$1"; shift; fo_k exec "$pod" -c redis -- sh -c 'timeout 5 redis-cli -a "$REDIS_PASSWORD" --no-auth-warning "$@"' _ "$@"; }
fo_master_rd() {
  local i
  for i in 0 1 2; do
    [[ "$(fo_redis "${FO}-rd-$i" ROLE 2>/dev/null | head -n 1 | tr -d '\r')" == master ]] && { echo "${FO}-rd-$i"; return 0; }
  done
  return 1
}
fo_nats() { fo_k exec "$(fo_writer_pod nt)" -- sh -c 'timeout 20 nats --server "$NATS_URL" "$@"' _ "$@"; }
fo_master_nt() { fo_nats stream info W --json | jq -er '.cluster.leader'; }
fo_node_of() { fo_k get pod "$1" -o jsonpath='{.spec.nodeName}'; }

# fo_stored <addon>: every number the engine holds, one per line.
fo_stored() {
  case "$1" in
    pg) fo_k exec "$(fo_master_pg)" -c postgres -- psql -U postgres -d "$FO" -tAc "SELECT n FROM w" ;;
    rd) fo_redis "$(fo_master_rd)" SMEMBERS w ;;
    nt) fo_nats stream subjects W --names | sed -n 's/^ *w\.\([0-9]*\).*/\1/p' ;;
  esac | tr -d '\r '
}
# fo_lost <addon>: how many acknowledged writes are gone.
fo_lost() {
  local acked stored
  acked="$(fo_log "$1" | awk '$1 == "ACK" { print $2 }' | sort)"
  stored="$(fo_stored "$1" | sort)"
  [[ -n "$acked" && -n "$stored" ]] || { echo "unreadable"; return 0; }
  comm -23 <(echo "$acked") <(echo "$stored") | wc -l | tr -d ' '
}

fo_pg_healthy() { [[ "$(fo_k get cluster.postgresql.cnpg.io "${FO}-pg" -o jsonpath='{.status.readyInstances}')" == 3 ]]; }
# A Sentinel counts a dead peer toward the majority of a vote until it forgets
# it, up to 6 minutes later. Losing the next node before that takes a minute
# longer to recover from.
fo_rd_healthy() {
  local m p
  m="$(fo_master_rd)" || return 1
  for p in $(fo_k get pods -l "app.kubernetes.io/instance=${FO}-rd,kuso.sislelabs.com/component=sentinel" -o name); do
    [[ "$(fo_k exec "$p" -c sentinel -- sh -c 'redis-cli -p 26379 -a "$REDIS_PASSWORD" --no-auth-warning SENTINEL MASTER "$1"' _ "${FO}-rd" \
      | tr -d '\r' | awk 'f { print; exit } $0 == "num-other-sentinels" { f = 1 }')" == 2 ]] || return 1
  done
  [[ "$(fo_redis "$m" INFO replication | tr -d '\r' | grep -c 'state=online')" == 2 ]] \
    && [[ "$(fo_k get sts "${FO}-rd" -o jsonpath='{.status.readyReplicas}')" == 3 ]]
}
fo_nt_healthy() {
  [[ "$(fo_k get sts "${FO}-nt" -o jsonpath='{.status.readyReplicas}')" == 3 ]] \
    && fo_nats stream info W --json | jq -e '[.cluster.replicas[] | select(.current and (.offline // false | not))] | length == 2' >/dev/null
}
fo_healthy() { "fo_$1_healthy" 2>/dev/null; }
fo_spread() {
  local sel="app.kubernetes.io/instance=${FO}-$1"
  case "$1" in
    pg) sel="cnpg.io/cluster=${FO}-pg" ;;
    rd) sel+=",kuso.sislelabs.com/component=redis" ;;
  esac
  [[ "$(fo_k get pods -l "$sel" --field-selector=status.phase=Running -o jsonpath='{range .items[*]}{.spec.nodeName}{"\n"}{end}' | sort -u | wc -l | tr -d ' ')" == 3 ]]
}

# fo_ensure_cnpg: the operator version install.sh installs.
fo_ensure_cnpg() {
  local v sha tmp
  node_kubectl get crd clusters.postgresql.cnpg.io >/dev/null 2>&1 && return 0
  v="$(sed -nE 's/^CNPG_VERSION="\$\{KUSO_CNPG_VERSION:-([0-9.]+)\}"$/\1/p' "${REPO_ROOT}/hack/install.sh")"
  sha="$(sed -nE 's/^  CNPG_SHA256="([0-9a-f]{64})"$/\1/p' "${REPO_ROOT}/hack/install.sh")"
  [[ -n "$v" && -n "$sha" ]] || die "could not read the CloudNativePG pin from hack/install.sh"
  tmp="$(mktemp)"
  curl -fsSL --retry 3 -o "$tmp" "https://github.com/cloudnative-pg/cloudnative-pg/releases/download/v${v}/cnpg-${v}.yaml"
  [[ "$(openssl dgst -sha256 -r "$tmp" | cut -d' ' -f1)" == "$sha" ]] || die "cnpg-${v}.yaml does not match its pinned sha256"
  docker exec -i "$NODE" kubectl apply --server-side -f - < "$tmp" >/dev/null
  rm -f "$tmp"
  node_kubectl -n cnpg-system wait --for=condition=Available deploy/cnpg-controller-manager --timeout=300s >/dev/null
}
fo_operator_node() { node_kubectl -n cnpg-system get pods -l app.kubernetes.io/name=cloudnative-pg -o jsonpath='{.items[0].spec.nodeName}'; }
fo_operator_on() { [[ "$(fo_operator_node)" == "$1" ]]; }
# fo_move_operator <node>
fo_move_operator() {
  node_kubectl -n cnpg-system patch deploy cnpg-controller-manager --type=merge \
    -p "{\"spec\":{\"strategy\":{\"type\":\"Recreate\",\"rollingUpdate\":null},\"template\":{\"spec\":{\"affinity\":{\"nodeAffinity\":{\"preferredDuringSchedulingIgnoredDuringExecution\":[{\"weight\":100,\"preference\":{\"matchExpressions\":[{\"key\":\"kubernetes.io/hostname\",\"operator\":\"In\",\"values\":[\"$1\"]}]}}]}}}}}}" >/dev/null
  node_kubectl -n cnpg-system rollout status deploy/cnpg-controller-manager --timeout=180s >/dev/null
}

# fo_report <addon> <uptime> <limit> <what>: writes resumed, within the
# limit, with nothing acknowledged missing.
fo_report() {
  local a="$1" since="$2" limit="$3" what="$4" gap lost
  if ! eventually "$((limit + 240))" fo_writing "$a" "$since"; then
    fail "${a}: writes resume after ${what}"
    fo_k get pods -o wide >&2 || true
    return 0
  fi
  gap="$(fo_gap "$a" "$since")"
  if (( gap <= limit )); then pass "${a}: no confirmed write for ${gap}s after ${what} (limit ${limit}s)"
  else fail "${a}: no confirmed write for ${gap}s after ${what} (limit ${limit}s)"; fi
  lost="$(fo_lost "$a")"
  if [[ "$lost" == 0 ]]; then pass "${a}: every confirmed write survived ${what}"
  elif [[ "$a" != nt && "$what" == node* && "$lost" =~ ^[0-9]+$ ]] && (( lost <= 10 )); then
    pass "${a}: ${lost} confirmed writes lost with the node (asynchronous replication, at most the last 2s)"
  else fail "${a}: ${lost} confirmed writes lost after ${what}"; fi
}
fo_report_all() {
  local since="$1" kind="$2" what="$3" a limit pids=()
  for a in "${FO_ADDONS[@]}"; do
    limit="FO_${kind}_LIMIT_${a}"
    [[ "$a" == pg && "$what" == *operator* ]] && limit=FO_NODE_LIMIT_pg_operator_lost
    fo_report "$a" "$since" "${!limit}" "$what" & pids+=($!)
  done
  wait "${pids[@]}"
}
fo_wait_healthy() {
  local a pids=()
  for a in "${FO_ADDONS[@]}"; do
    check "${a}: three healthy replicas $1" eventually "${2:-480}" fo_healthy "$a" & pids+=($!)
  done
  wait "${pids[@]}"
}

# fo_masters_to <node>: move every primary there, through each engine's own
# switchover.
fo_masters_to() {
  local node="$1" i p
  p="$(fo_k get pods -l "cnpg.io/cluster=${FO}-pg" --field-selector="spec.nodeName=${node}" -o jsonpath='{.items[0].metadata.name}')"
  [[ "$(fo_master_pg)" == "$p" ]] || fo_k patch cluster.postgresql.cnpg.io "${FO}-pg" --subresource=status --type=merge \
    -p "{\"status\":{\"targetPrimary\":\"${p}\",\"phase\":\"Switchover in progress\"}}" >/dev/null
  for i in 0 1 2; do
    if [[ "$(fo_node_of "${FO}-rd-$i")" == "$node" && "$(fo_master_rd)" != "${FO}-rd-$i" ]]; then
      fo_redis "${FO}-rd-$i" CONFIG SET replica-priority 1 >/dev/null
      sleep 11 # Sentinel reads its replicas' priorities every 10s.
      # Stopping the master makes it hand over without losing a write; a bare
      # SENTINEL FAILOVER would drop about 2s of them.
      fo_k delete pod "$(fo_master_rd)" >/dev/null
    fi
    if [[ "$(fo_node_of "${FO}-nt-$i")" == "$node" && "$(fo_master_nt)" != "${FO}-nt-$i" ]]; then
      fo_nats stream cluster step-down W --preferred "${FO}-nt-$i" --force >/dev/null 2>&1 \
        || fo_nats stream cluster step-down W >/dev/null 2>&1 || true
    fi
  done
}
fo_masters_on() { [[ "$(fo_node_of "$(fo_master_pg)")" == "$1" && "$(fo_node_of "$(fo_master_rd)")" == "$1" ]]; }

fo_lose_node() {
  local round="$1" victim host up what="node loss" a
  host="$KUSO_SANDBOX_AGENT1_HOSTNAME"
  victim="${KUSO_SANDBOX_NAME}-agent1"
  step "${round}: put the primaries on ${host}, then cut its power"
  if [[ "$round" == operator-lost ]]; then
    fo_move_operator "$host"
    what="node loss with the CloudNativePG operator on it"
    require "the CloudNativePG operator runs on ${host}" eventually 60 fo_operator_on "$host"
  else
    fo_move_operator "$KUSO_SANDBOX_NAME"
  fi
  fo_masters_to "$host"
  require "the Postgres and Redis primaries run on ${host}" eventually 180 fo_masters_on "$host"
  fo_wait_healthy "before the node is lost"
  up="$(fo_uptime)"
  docker kill "$victim" >/dev/null
  fo_report_all "$up" NODE "$what"

  step "${round}: add a replacement node, then kuso node remove ${host}"
  # A new machine: empty disk, new name. Before the remove, as the command
  # advises: a replica rebuilt on two nodes would share one of them for good.
  check "with two nodes left, node remove advises to add one first" \
    bash -c '"$1" node remove "$2" --dry-run 2>&1 | grep -q "add the replacement node before"' _ "$K" "$host"
  docker rm -f -v "$victim" >/dev/null
  docker volume rm "${KUSO_SANDBOX_NAME}_k3s-agent1" >/dev/null
  export KUSO_SANDBOX_AGENT1_HOSTNAME="agent1-$(date +%s)"
  save_agents
  start_agent 1 2>/dev/null
  pass "replacement node ${KUSO_SANDBOX_AGENT1_HOSTNAME} joined"
  check "node remove names what it would lose" \
    bash -c '"$1" node remove "$2" --dry-run | grep -q "volume(s) store data only on"' _ "$K" "$host"
  check "node remove refuses without --accept-data-loss" bash -c '! "$1" node remove "$2" --yes --force' _ "$K" "$host"
  "$K" node remove "$host" --force --accept-data-loss --yes > "${STATE_DIR}/node-remove.log" 2>&1 || true
  sed 's/^/    /' "${STATE_DIR}/node-remove.log"
  check "node remove says which replicas it rebuilds" grep -q 'rebuilt on another node' "${STATE_DIR}/node-remove.log"
  check "the node is gone" bash -c '! docker exec "$1" kubectl get node "$2"' _ "$NODE" "$host"
  fo_wait_healthy "after the lost ones were rebuilt"
  for a in "${FO_ADDONS[@]}"; do check "${a}: one replica per node again" eventually 60 fo_spread "$a"; done
  for a in "${FO_ADDONS[@]}"; do check "${a}: still taking writes" eventually 30 fo_writing "$a" "$(fo_uptime)"; done
}

failover_main() {
  local a img repo tag script up round
  [[ "$KUSO_SANDBOX_AGENTS" == 2 ]] || die "failover needs three nodes: KUSO_SANDBOX_AGENTS=2 make sandbox-up"
  step "CloudNativePG, project ${FO}, HA postgres + redis + nats"
  fo_ensure_cnpg
  fresh_project "$FO"
  FO_NS="$(project_ns "$FO")"
  "$K" project addon add "$FO" pg --kind postgres --version 16 --ha >/dev/null
  "$K" project addon add "$FO" rd --kind redis --ha >/dev/null
  "$K" project addon add "$FO" nt --kind nats --ha >/dev/null
  for a in "${FO_ADDONS[@]}"; do
    img="FO_IMAGE_${a}"; read -r repo tag <<<"${!img}"
    script="FO_WRITER_${a}"
    "$K" service add "$FO" "w-$a" --runtime worker --max-replicas 1 --image-repo "$repo" --image-tag "$tag" \
      --command sh --command -c --command "${!script}" >/dev/null
    "$K" service placement set "$FO" "w-$a" --node "$KUSO_SANDBOX_NAME" >/dev/null
    "$K" project addon subscribe "$FO" "w-$a" "$a" >/dev/null
  done
  for a in "${FO_ADDONS[@]}"; do require "${a}: the writer's writes are confirmed" eventually 600 fo_writing "$a" 0; done
  fo_wait_healthy "on three nodes" 900 # first image pulls
  for a in "${FO_ADDONS[@]}"; do check "${a}: one replica per node" fo_spread "$a"; done

  step "kill the primaries' pods"
  up="$(fo_uptime)"
  fo_k delete pod "$(fo_master_pg)" --grace-period=0 --force >/dev/null 2>&1
  fo_k delete pod "$(fo_master_nt)" --grace-period=0 --force >/dev/null 2>&1
  # A normal delete: Redis promises a handover without a lost write for it.
  fo_k delete pod "$(fo_master_rd)" --wait=false >/dev/null
  sleep 5
  fo_report_all "$up" POD "the primary's pod was deleted"
  fo_wait_healthy "after the pods came back"

  for round in ${FAILOVER_ROUNDS:-operator-up operator-lost}; do fo_lose_node "$round"; done
}

failover_cleanup() { delete_project "$FO"; }
