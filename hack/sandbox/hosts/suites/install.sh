# shellcheck shell=bash
# install: the working tree's install.sh on an empty server, --le-staging
# first (which moves on to the production issuer by itself), then the script
# again with no flags. Join builds on it.

# hosts_install: also run by the join suite. Leaves a logged-in CLI on host1.
hosts_install() {
  need_release "$CANDIDATE" worktree ok
  step "an empty Ubuntu server, install.sh ${CANDIDATE} --le-staging"
  boot_host 1
  cluster_dns
  trust_acme
  local out="${STATE_DIR}/install.log" t=$SECONDS
  if ! run_installer "$CANDIDATE" --le-staging > "$out" 2>&1; then
    tail -40 "$out" >&2; unsettled >&2
    fail "install.sh finishes"; exit 1
  fi
  pass "install.sh finishes ($((SECONDS - t))s)"
  install_cli
}

install_main() {
  local pw out="${STATE_DIR}/install.log" before secrets
  hosts_install
  check "it found the server's address and checked DNS" grep -q "DNS check OK (${DOMAIN}" "$out"
  check "it verified the signed release" grep -q "release ${CANDIDATE} verified" "$out"
  check "no warnings" bash -c '! grep -E "1;33m==>" "$1" | grep -vE "unsupported CPU|LE staging"' _ "$out"
  check "every pod settles" eventually 240 all_settled
  unsettled

  step "TLS"
  check "the staging certificate moved on to production by itself" grep -q 'LE prod cert active' "$out"
  check "kuso-server-tls is issued by letsencrypt-prod" test \
    "$(node_kubectl -n kuso get certificate kuso-server-tls -o jsonpath='{.spec.issuerRef.name}')" = letsencrypt-prod
  check "https://${DOMAIN} is trusted" eventually 60 https_ok "$DOMAIN" /healthz
  check "http redirects to https" test "$(on1 curl -s -o /dev/null -w '%{http_code} %{redirect_url}' "http://${DOMAIN}/x")" = "301 https://${DOMAIN}/x"

  step "log in, deploy an app with a database"
  pw="$(sed -nE 's/^  Password:  ([A-Za-z0-9]+)$/\1/p' "$out")"
  require "the printed admin password logs in" hk_login "$pw"
  hk project create demo >/dev/null
  hk project addon add demo db --kind postgres --version 16 >/dev/null
  hk service add demo web --runtime image --image-repo nginxinc/nginx-unprivileged --image-tag alpine --port 8080 >/dev/null
  check "its page is served over a trusted certificate" eventually 300 https_ok "web.demo.${DOMAIN}" /
  check "its database is ready" eventually 300 hosts_db_ready

  step "run install.sh again, no flags"
  eventually 240 all_settled || true
  before="$(node_kubectl get pods -A -o json | jq -r '.items[] | select(.status.phase == "Running") | "\(.metadata.namespace)/\(.metadata.name) \(.metadata.uid) \([.status.containerStatuses[].restartCount] | add)"' | sort)"
  secrets="$(hosts_secrets)"
  if ! run_installer "$CANDIDATE" > "${STATE_DIR}/reinstall.log" 2>&1; then
    tail -40 "${STATE_DIR}/reinstall.log" >&2
    fail "the second run finishes"; exit 1
  fi
  pass "the second run finishes"
  check "every pod settles" eventually 240 all_settled
  local after
  after="$(node_kubectl get pods -A -o json | jq -r '.items[] | select(.status.phase == "Running") | "\(.metadata.namespace)/\(.metadata.name) \(.metadata.uid) \([.status.containerStatuses[].restartCount] | add)"' | sort)"
  if [[ "$before" == "$after" ]]; then pass "no pod was replaced or restarted"
  else fail "no pod was replaced or restarted"; diff <(echo "$before") <(echo "$after") >&2 || true; fi
  check "no password, key or certificate changed" test "$(hosts_secrets)" = "$secrets"
  check "the admin password still logs in" hk_login "$pw"
  check "a third run with KUSO_ADMIN_PASSWORD changes the password" hosts_reset_password "$pw"
}

hosts_db_ready() { [[ "$(node_kubectl -n kuso-demo get pod demo-db-0 -o jsonpath='{.status.containerStatuses[0].ready}')" == true ]]; }
hosts_secrets() {
  node_kubectl -n kuso get secrets -o json | jq -S '[.items[] | select(.type != "helm.sh/release.v1") | {(.metadata.name): .data}] | add' | shasum
}
hosts_reset_password() {
  docker exec -i -e KUSO_ADMIN_PASSWORD=another-password-1 -e KUSO_SKIP_ARCH_CHECK=1 "$NODE" \
    bash -s -- --domain "$DOMAIN" --email ops@e2e.kusotest < "${STATE_DIR}/www/releases/${CANDIDATE}/install.sh" || return 1
  hk_login another-password-1 && ! hk_login "$1"
}
