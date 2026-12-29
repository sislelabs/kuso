# shellcheck shell=bash
# join: a second empty server joins with the command `kuso node add-token`
# prints, builds and runs an app, and is removed again.

JOIN_REPO="https://github.com/ivo9999/kuso-demo-todo-api"

join_ready() { node_kubectl get node worker --no-headers 2>/dev/null | grep -q ' Ready '; }
join_label() { node_kubectl get node worker -o "jsonpath={.metadata.labels.kuso\\.sislelabs\\.com/$1}"; }
join_pending() { hk node pending -o json | jq -e '(.tokens // .) | length == 1' >/dev/null; }
join_on_worker() {
  local pods
  pods="$(node_kubectl -n kuso-demo get pods -l app.kubernetes.io/instance=demo-api-production -o jsonpath='{range .items[*]}{.spec.nodeName} {.status.phase}{"\n"}{end}')"
  grep -q '^worker Running$' <<<"$pods"
}

join_main() {
  local cmd bad
  source "${GROUP_DIR}/install.sh"
  hosts_install
  hk_login "$(admin_password)"
  # The database goes in while there is only one node to put it on.
  hk project create demo --repo "$JOIN_REPO" --branch main >/dev/null
  hk project addon add demo db --kind postgres --version 16 >/dev/null
  require "a database on the first server" eventually 300 hosts_db_ready

  step "kuso node add-token"
  eventually 60 https_ok "$DOMAIN" /healthz || true
  cmd="$(hk node add-token --name worker --region eu --label tier=premium -o json | jq -r .oneLiner)"
  printf '    %s\n' "$cmd"
  check "the command pins the certificate's key" grep -q -- "--pinnedpubkey 'sha256//" <<<"$cmd"
  boot_host 2
  bad="$(sed -E "s#sha256//[^']{4}#sha256//AAAA#g" <<<"$cmd")"
  on2 sh -c "$bad" > "${STATE_DIR}/join-bad.log" 2>&1 || true
  check "with another key nothing is run" bash -c '! docker exec "$1" test -e /usr/local/bin/k3s' _ "$HOST2"
  check "and the token is still unused" join_pending

  step "run it on the second server"
  if ! on2 sh -c "$cmd" > "${STATE_DIR}/join.log" 2>&1; then
    tail -30 "${STATE_DIR}/join.log" >&2
    fail "the join command finishes"; exit 1
  fi
  grep -q 'done\.' "${STATE_DIR}/join.log" || { tail -30 "${STATE_DIR}/join.log" >&2; fail "the join command finishes"; exit 1; }
  pass "the join command finishes"
  require "node worker is Ready" eventually 120 join_ready
  check "it has the labels asked for" test "$(join_label region)/$(join_label tier)" = eu/premium
  check "it runs the server's k3s version" test "$(node_kubectl get nodes -o jsonpath='{.items[*].status.nodeInfo.kubeletVersion}' | tr ' ' '\n' | sort -u | wc -l | tr -d ' ')" = 1
  check "no cluster secret was printed" bash -c '! grep -qF "$(docker exec "$1" cat /var/lib/rancher/k3s/server/node-token)" "$2"' _ "$NODE" "${STATE_DIR}/join.log"
  check "the mirrors already in registries.yaml are kept" on2 grep -q mirror.gcr.io /etc/rancher/k3s/registries.yaml
  on2 sh -c "$cmd" > "${STATE_DIR}/join-again.log" 2>&1 || true
  check "the command works once" grep -q '410' "${STATE_DIR}/join-again.log"
  check "every pod settles" eventually 300 all_settled
  unsettled

  step "build an app and run it on the new node"
  hk service add demo api --runtime dockerfile --port 8080 --no-build >/dev/null
  hk env set demo api 'DATABASE_URL=${{ db.DATABASE_URL }}' MIGRATE_ON_BOOT=1 >/dev/null
  hk service placement set demo api --node worker >/dev/null
  if hk build trigger demo api --follow; then pass "the build succeeds"; else hk build why demo api >&2 || true; fail "the build succeeds"; fi
  check "its pod runs on worker, from the in-cluster registry" eventually 240 join_on_worker
  check "pods on worker reach cluster DNS and services" eventually 60 join_overlay

  step "kuso node remove worker"
  check "a dry run changes nothing" bash -c '"${@:2}" node remove worker --dry-run && docker exec "$1" kubectl get node worker' _ "$NODE" docker exec -i "$NODE" kuso
  hk service placement clear demo api >/dev/null
  # The caches kuso keeps for itself must not get in the way.
  node_kubectl get pvc -A -o json | jq -r '.items[] | select(.metadata.annotations["volume.kubernetes.io/selected-node"] == "worker") | "    on worker: \(.metadata.namespace)/\(.metadata.name)"'
  hk node remove worker --yes > "${STATE_DIR}/node-remove.log" 2>&1 || true
  sed 's/^/    /' "${STATE_DIR}/node-remove.log"
  check "the node is gone" bash -c '! docker exec "$1" kubectl get node worker' _ "$NODE"
  check "no volume claim still points at it" eventually 60 join_no_claims
  check "the app runs on the node that is left" eventually 240 deploy_ready kuso-demo demo-api-production
}

join_overlay() {
  local pod
  pod="$(node_kubectl -n kuso-demo get pods -l app.kubernetes.io/instance=demo-api-production --field-selector=status.phase=Running -o jsonpath='{.items[0].metadata.name}')"
  node_kubectl -n kuso-demo exec "$pod" -- sh -c 'nslookup kuso-server.kuso.svc.cluster.local || getent hosts kuso-server.kuso.svc.cluster.local'
}
join_no_claims() {
  node_kubectl get pvc -A -o json | jq -e '[.items[] | select(.metadata.annotations["volume.kubernetes.io/selected-node"] == "worker")] | length == 0' >/dev/null
}
