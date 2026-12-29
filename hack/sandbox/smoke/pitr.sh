# shellcheck shell=bash
# pitr: point-in-time recovery of a Postgres addon on the cluster. Archive to
# the sandbox MinIO, write, note the time, lose the data, restore to that
# time into a new addon, and compare.

PT=pt
pt_psql() {
  node_kubectl -n "$PT_NS" exec "${PT}-$1-0" -c postgres -- \
    sh -c 'psql -v ON_ERROR_STOP=1 -U kuso -d "$POSTGRES_DB" -tAc "$1"' _ "$2"
}
pt_ready() { pt_psql "$1" "SELECT 1" >/dev/null 2>&1 || return 1; }
pt_status() { "$K" addon-backup pitr status "$PT" "$1" -o json; }
pt_archiving() { pt_status db | jq -e '.state == "archiving" and (.windows | length > 0)' >/dev/null || return 1; }
# pt_covers <time>: the newest window reaches it.
pt_covers() { pt_status db | jq -e --arg t "$1" '[.windows[] | select((.to // .end) >= $t)] | length > 0' >/dev/null || return 1; }
pt_now() { pt_psql db "SELECT to_char(clock_timestamp() AT TIME ZONE 'UTC', 'YYYY-MM-DD\"T\"HH24:MI:SS\"Z\"')"; }
pt_restarts() { node_kubectl -n "$PT_NS" get pod "${PT}-db-0" -o jsonpath='{.metadata.uid}/{.status.containerStatuses[0].restartCount}'; }

pitr_main() {
  local target pod sum
  step "project ${PT}: postgres db with rows, archiving on"
  fresh_project "$PT"
  PT_NS="$(project_ns "$PT")"
  "$K" project addon add "$PT" db --kind postgres --version 16 >/dev/null
  require "db accepts queries" eventually 300 pt_ready db
  pt_psql db "CREATE TABLE orders (id int PRIMARY KEY, note text); INSERT INTO orders SELECT g, 'before base backup ' || g FROM generate_series(1, 5000) g" >/dev/null
  pod="$(pt_restarts)"
  "$K" addon-backup pitr enable "$PT" db >/dev/null
  if ! eventually 300 pt_archiving; then pt_status db >&2 || true; fail "archiving with a restorable window"; exit 1; fi
  pass "archiving with a restorable window"
  check "enabling did not restart the database" test "$(pt_restarts)" = "$pod"

  step "write, note the time, then lose the data"
  pt_psql db "INSERT INTO orders SELECT g, 'after base backup ' || g FROM generate_series(5001, 6000) g; UPDATE orders SET note = 'edited' WHERE id = 1" >/dev/null
  sum="$(pt_psql db "SELECT count(*) || ':' || md5(string_agg(id || note, ',' ORDER BY id)) FROM orders")"
  sleep 2; target="$(pt_now)"; sleep 2
  pt_psql db "DELETE FROM orders; INSERT INTO orders VALUES (9999, 'after the accident')" >/dev/null
  require "the archive reaches ${target}" eventually 300 pt_covers "$target"

  step "restore to ${target} into a new addon"
  if ! "$K" addon-backup pitr restore "$PT" db --to "$target" --into back --wait; then fail "pitr restore"; exit 1; fi
  pass "pitr restore"
  check "the copy holds exactly the rows of that moment" test "$(pt_psql back "SELECT count(*) || ':' || md5(string_agg(id || note, ',' ORDER BY id)) FROM orders")" = "$sum"
  check "the copy takes writes" pt_psql back "INSERT INTO orders VALUES (10000, 'new')"
  check "the source was not touched" test "$(pt_psql db "SELECT string_agg(id::text, ',') FROM orders")" = 9999
  check "the copy has its own password" bash -c '[[ -n "$1" && "$1" != "$2" ]]' _ \
    "$(node_kubectl -n "$PT_NS" get secret "${PT}-back-conn" -o jsonpath='{.data.POSTGRES_PASSWORD}')" \
    "$(node_kubectl -n "$PT_NS" get secret "${PT}-db-conn" -o jsonpath='{.data.POSTGRES_PASSWORD}')"
  check "a time before the first base backup is refused" \
    bash -c '! "$1" addon-backup pitr restore "$2" db --to 2020-01-01T00:00:00Z --into nope' _ "$K" "$PT"
}

pitr_cleanup() { delete_project "$PT"; }
