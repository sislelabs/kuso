# shellcheck shell=bash
# upgrade: the last published release with an app and data on it, updated by
# the real updater Job. First to a release whose server never becomes ready,
# which must be rolled back, then to the working tree.
#
# On amd64 the starting point is the published release, images included. They
# do not run on arm64, so there it is rebuilt from its git tag.

up_psql() { node_kubectl -n kuso-demo exec demo-db-0 -c postgres -- sh -c 'psql -U kuso -d "$POSTGRES_DB" -tAc "$1"' _ "$1"; }
# psql exits 2 while the server starts, which `eventually` takes as final.
up_db_ready() { up_psql 'SELECT 1' || return 1; }
up_rows() { up_psql "SELECT count(*) || ':' || md5(string_agg(id || note, ',' ORDER BY id)) FROM orders"; }
up_redis() { node_kubectl -n kuso-demo exec demo-cache-0 -- sh -c 'redis-cli -a "$REDIS_PASSWORD" --no-auth-warning "$@"' _ "$@"; }
up_app_pods() {
  node_kubectl -n kuso-demo get pods -o json \
    | jq -r '.items[] | select(.status.phase == "Running" and (.metadata.ownerReferences[0].kind != "Job")) | "\(.metadata.name) \(.metadata.uid) \([.status.containerStatuses[].restartCount] | add)"' | sort
}
up_image() { node_kubectl -n "$1" get deploy "$2" -o jsonpath="{.spec.template.spec.containers[?(@.name==\"$3\")].image}"; }
up_cron_released() {
  node_kubectl -n kuso-demo get cronjob -o json | jq -e '.items | length > 0 and all(.spec.timeZone == "UTC")' >/dev/null \
    && node_kubectl -n kuso-demo get kusocrons.application.kuso.sislelabs.com -o json \
      | jq -e 'all(.items[]; any(.status.conditions[]?; (.type == "ReleaseFailed" or .type == "Irreconcilable") and .status == "True") | not)' >/dev/null
}
# up_cron_ran <time>: a run started after it has finished.
up_cron_ran() {
  node_kubectl -n kuso-demo get jobs -o json | jq -e --arg t "$1" '[.items[] | select(.metadata.creationTimestamp > $t and (.status.succeeded // 0) > 0)] | length > 0' >/dev/null
}
up_no_update_job() {
  node_kubectl -n kuso get jobs -o json \
    | jq -e '[.items[] | select((.metadata.name | startswith("kuso-update-")) and (.status.succeeded // 0) == 0 and (.status.failed // 0) == 0)] | length == 0'
}
up_one_server() {
  [[ "$(node_kubectl -n kuso get pods -l app.kubernetes.io/name=kuso-server --no-headers | wc -l | tr -d ' ')" == 1 ]]
}
up_customised() {
  [[ "$(node_kubectl -n kuso get deploy kuso-registry -o jsonpath='{.spec.template.spec.containers[?(@.name=="registry")].resources.limits.memory}')" == 777Mi ]] \
    && [[ "$(node_kubectl -n kuso get deploy kuso-activator -o jsonpath='{.spec.template.spec.containers[0].env[?(@.name=="MINE")].value}')" == yes ]]
}

# up_checks <what>: everything a user had is as it was.
up_checks() {
  local pods
  check "the CLI is still logged in after $1" eventually 60 hk get projects
  check "the admin password still logs in after $1" hk_login "$UP_PW"
  check "the other user still logs in after $1" hosts_login_as dev dev-password-1
  check "postgres rows are intact after $1" test "$(up_rows)" = "$UP_ROWS"
  check "redis data is intact after $1" test "$(up_redis GET kept)" = yes
  check "the env variable is intact after $1" bash -c 'docker exec "$1" kuso env list demo web -o json | grep -q GREETING' _ "$NODE"
  check "changes an admin made to kuso's own deployments are intact after $1" up_customised
  pods="$(up_app_pods)"
  if [[ "$pods" == "$UP_PODS" ]]; then pass "no app or addon pod restarted during $1"
  else fail "no app or addon pod restarted during $1"; diff <(echo "$UP_PODS") <(echo "$pods") >&2 || true; fi
}
hosts_login_as() {
  on1 curl -fsS -o /dev/null -H 'Content-Type: application/json' -d "{\"username\":\"$1\",\"password\":\"$2\"}" "https://${DOMAIN}/api/auth/login"
}
# up_watch: one request a second to the app, failures to a file.
up_watch() {
  on1 sh -c ': > /tmp/watch; while [ ! -e /tmp/watch.stop ]; do curl -fsS --max-time 5 -o /dev/null "https://$1/" 2>/dev/null && echo ok >> /tmp/watch || echo fail >> /tmp/watch; sleep 1; done' _ "web.demo.${DOMAIN}" &
}

upgrade_main() {
  local rebuilt=1 pub out="${STATE_DIR}/upgrade-install.log" failed up_since
  if [[ "${KUSO_HOSTS_REBUILD_PREVIOUS:-}" == 1 || "$DOCKER_ARCH" != amd64 ]]; then need_release "$PREV" "$PREV" ok; else
    rebuilt=0
    rm -rf "${STATE_DIR}/www/releases/${PREV}"
  fi
  need_release "$BROKEN" worktree broken
  need_release "$CANDIDATE" worktree ok

  step "install ${PREV} ($([[ $rebuilt == 1 ]] && echo "rebuilt from its tag" || echo "the published release"))"
  boot_host 1
  cluster_dns api.github.com github.com
  trust_acme
  if ! run_installer "$PREV" > "$out" 2>&1; then
    tail -40 "$out" >&2; unsettled >&2
    fail "${PREV} installs"; exit 1
  fi
  pass "${PREV} installs"
  install_cli
  UP_PW="$(admin_password)"
  require "admin logs in" eventually 120 hk_login "$UP_PW"

  step "an app, a postgres, a redis, a second user"
  hk project create demo >/dev/null
  hk project addon add demo db --kind postgres --version 16 >/dev/null
  hk project addon add demo cache --kind redis >/dev/null
  hk service add demo web --runtime image --image-repo nginxinc/nginx-unprivileged --image-tag alpine --port 8080 >/dev/null
  hk env set demo web GREETING=hello >/dev/null
  hk cron add demo web --name tick --schedule '* * * * *' --cmd date >/dev/null
  hk user create --username dev --email dev@e2e.kusotest --password dev-password-1 >/dev/null
  require "the app answers over https" eventually 300 https_ok "web.demo.${DOMAIN}" /
  require "postgres is ready" eventually 300 up_db_ready
  up_psql "CREATE TABLE orders (id int PRIMARY KEY, note text); INSERT INTO orders SELECT g, 'order ' || g FROM generate_series(1, 20000) g" >/dev/null
  up_redis SET kept yes >/dev/null
  require "every pod settles" eventually 240 all_settled
  UP_ROWS="$(up_rows)"
  # What an admin may have changed by hand.
  node_kubectl -n kuso set resources deploy/kuso-registry -c registry --limits=memory=777Mi >/dev/null
  node_kubectl -n kuso set env deploy/kuso-activator MINE=yes >/dev/null
  node_kubectl -n kuso rollout status deploy/kuso-registry --timeout=180s >/dev/null

  step "let the old server see this run's releases"
  on1 sh -c 'kubectl -n kuso create configmap e2e-ca --from-file=ca.crt=/etc/ssl/certs/ca-certificates.crt >/dev/null'
  pub=()
  [[ "$rebuilt" == 1 ]] || pub=("KUSO_RELEASE_PUBLIC_KEY=$(openssl pkey -in "${STATE_DIR}/tls/release.pem" -pubout -outform DER | tail -c 32 | openssl base64 -A)" KUSO_RELEASE_PUBLIC_KEY_ROTATION=true)
  node_kubectl -n kuso patch deploy kuso-server --type=strategic -p '{"spec":{"template":{"spec":{"volumes":[{"name":"e2e-ca","configMap":{"name":"e2e-ca"}}],"containers":[{"name":"server","volumeMounts":[{"name":"e2e-ca","mountPath":"/e2e"}]}]}}}}' >/dev/null
  node_kubectl -n kuso set env deploy/kuso-server SSL_CERT_FILE=/e2e/ca.crt KUSO_UPDATE_CHANNEL=canary ${pub[@]+"${pub[@]}"} >/dev/null
  node_kubectl -n kuso rollout status deploy/kuso-server --timeout=300s >/dev/null
  # The old pod still answers for a moment, and never heard of the release.
  require "one kuso-server pod is left" eventually 120 up_one_server
  require "admin logs in again" eventually 120 hk_login "$UP_PW"
  UP_PODS="$(up_app_pods)"
  up_watch

  step "update to ${BROKEN}, whose server never becomes ready"
  offer "$BROKEN"
  if hk upgrade --yes --refresh > "${STATE_DIR}/upgrade-broken.log" 2>&1; then fail "kuso upgrade reports the failure"; else pass "kuso upgrade reports the failure"; fi
  sed 's/^/    /' "${STATE_DIR}/upgrade-broken.log" | tail -8
  require "it says it went back to ${PREV}" bash -c 'grep -q "reverted to" "$1" && grep -q "$2" "$1"' _ "${STATE_DIR}/upgrade-broken.log" "$PREV"
  check "kuso-server runs ${PREV} again" bash -c '[[ "$1" == *":$2"* ]]' _ "$(up_image kuso kuso-server server)" "$PREV"
  check "the operator was not touched" bash -c '[[ "$1" != *":$2"* ]]' _ "$(up_image kuso-operator-system kuso-operator-controller-manager manager)" "$BROKEN"
  up_checks "the rollback"

  step "update to ${CANDIDATE}, the working tree"
  # The Job is over a few seconds after it reported the failure; until then
  # kuso refuses another update.
  require "the failed update's Job is over" eventually 120 up_no_update_job
  offer "$CANDIDATE"
  if hk upgrade --yes --refresh > "${STATE_DIR}/upgrade.log" 2>&1; then pass "kuso upgrade finishes"; else
    tail -30 "${STATE_DIR}/upgrade.log" >&2
    fail "kuso upgrade finishes"; exit 1
  fi
  sed 's/^/    /' "${STATE_DIR}/upgrade.log" | tail -12
  check "kuso-server runs ${CANDIDATE}" bash -c '[[ "$1" == *":$2@sha256:"* ]]' _ "$(up_image kuso kuso-server server)" "$CANDIDATE"
  check "the activator runs ${CANDIDATE}" bash -c '[[ "$1" == *":$2@sha256:"* ]]' _ "$(up_image kuso kuso-activator activator)" "$CANDIDATE"
  check "the operator runs the new image" bash -c '[[ "$1" == *"@$2" ]]' _ "$(up_image kuso-operator-system kuso-operator-controller-manager manager)" \
    "$(jq -r '.components.operator.image' "${STATE_DIR}/www/releases/${CANDIDATE}/release.json" | sed 's/.*@//')"
  check "the API reports ${CANDIDATE}" bash -c 'docker exec "$1" kuso upgrade --check | grep -q "$2"' _ "$NODE" "$CANDIDATE"
  check "every platform piece could be updated" bash -c '! grep -q "could not be updated" "$1"' _ "${STATE_DIR}/upgrade.log"
  # The new operator looks at every release again; a pod it would replace is
  # replaced now, not at the next edit.
  eventually 300 all_settled || true
  sleep 60
  up_checks "the update"
  # Nothing is wrong with a release only until the operator renders it again.
  node_kubectl -n kuso-demo annotate kusocrons.application.kuso.sislelabs.com --all e2e/nudge="$(date +%s)" --overwrite >/dev/null
  check "the operator still applies crons" eventually 120 up_cron_released
  up_since="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
  check "a cron from before the update still runs" eventually 180 up_cron_ran "$up_since"

  on1 touch /tmp/watch.stop
  failed="$(on1 grep -c fail /tmp/watch || true)"
  if [[ "$failed" == 0 ]]; then pass "the app answered all $(on1 grep -c ok /tmp/watch) requests sent meanwhile"
  else fail "the app answered every request sent meanwhile (${failed} failed)"; fi

  step "the updated instance still works"
  hk service add demo later --runtime image --image-repo nginxinc/nginx-unprivileged --image-tag alpine --port 8080 >/dev/null
  check "a new service deploys" eventually 300 deploy_ready kuso-demo demo-later-production
  hk project addon add demo later-db --kind postgres --version 16 >/dev/null
  check "a new addon starts" eventually 300 bash -c '[[ "$(docker exec "$1" kubectl -n kuso-demo get pod demo-later-db-0 -o jsonpath="{.status.containerStatuses[0].ready}")" == true ]]' _ "$NODE"
}
