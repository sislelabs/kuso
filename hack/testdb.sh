#!/usr/bin/env bash
# Throwaway Postgres for the KUSO_TEST_PG_DSN-gated Go tests, safe to run
# from several git worktrees (and several invocations per worktree) at once.
#
#   hack/testdb.sh up                 start this worktree's session DB, print its DSN
#   hack/testdb.sh down               remove the session DB and any leftover run DBs
#   hack/testdb.sh status             show this worktree's containers
#   hack/testdb.sh all                go test ./... in every go.work module
#   hack/testdb.sh pkg <pkg>...       go test the given packages
#   hack/testdb.sh changed [base]     go test the packages touched since base (origin/main)
#
# Everything runs without -race, then the packages hack/ci/race-packages.sh
# lists run again with it. RACE=0 leaves the second pass out, RACE=only the
# first.
#
# Env: TEST_PG_PORT (preferred host port), TEST_PG_CONTAINER (session
# container name), RUN (-run regexp), ARGS (extra go test flags),
# TEST_TIMEOUT (go test -timeout, default 10m), TEST_PG_DOCKER=1 (always the
# container CI uses), TEST_PG_BIN (a Postgres bin directory).
#
# The server is a local Postgres 16 or newer when one is installed (a query
# through Docker Desktop's port forward takes 20 times as long), else a
# postgres:16-alpine container. Below, "container" means either.
#
# Each invocation gets its own database: on the session container when one
# is up (created and dropped around the run), otherwise on a fresh container
# removed on exit. Two runs never share a database, so the truncating tests
# cannot clobber each other. Within a run, go test -exec with
# server-go/cmd/pgtestexec gives every package's test binary its own database
# (<run db>_<pid>_<hex>), so packages run in parallel instead of under -p 1.
set -euo pipefail

ROOT=$(git rev-parse --show-toplevel)
SUM=$(printf '%s' "$ROOT" | cksum | cut -d' ' -f1)
SESSION=${TEST_PG_CONTAINER:-kuso-test-pg-$SUM}
BASE_PORT=${TEST_PG_PORT:-$((20000 + SUM % 10000))}
IMAGE=postgres:16-alpine
LABEL=kuso.test-pg.worktree
LOGDIR=$ROOT/.testlogs

say() { echo "==> $*" >&2; }

port_in_use() {
	(exec 3<>"/dev/tcp/127.0.0.1/$1") 2>/dev/null
}

# pg_bin prints the bin directory of a local Postgres to run, or nothing.
pg_bin() {
	[ "${TEST_PG_DOCKER:-}" = 1 ] && return 0
	local d v
	for d in "${TEST_PG_BIN:-}" "$(dirname "$(command -v initdb 2>/dev/null || echo /none/x)")" \
		/opt/homebrew/opt/postgresql@1[6-9]/bin /usr/local/opt/postgresql@1[6-9]/bin /usr/lib/postgresql/1[6-9]/bin; do
		[ -x "$d/initdb" ] && [ -x "$d/pg_ctl" ] && [ -x "$d/psql" ] || continue
		v=$("$d/postgres" --version | sed 's/[^0-9]*\([0-9]*\).*/\1/')
		[ "$v" -ge 16 ] || continue
		echo "$d"
		return 0
	done
}
PGBIN=$(pg_bin)

# A local server's data directory, port file and log.
native_dir() { echo "${TMPDIR:-/tmp}/$1"; }

running() {
	if [ -n "$PGBIN" ]; then
		"$PGBIN/pg_ctl" -D "$(native_dir "$1")/data" status >/dev/null 2>&1
		return
	fi
	[ "$(docker container inspect -f '{{.State.Running}}' "$1" 2>/dev/null)" = "true" ]
}

host_port() {
	if [ -n "$PGBIN" ]; then
		cat "$(native_dir "$1")/port"
		return
	fi
	docker port "$1" 5432/tcp | head -1 | sed 's/.*://'
}

remove() {
	if [ -n "$PGBIN" ]; then
		local dir
		dir=$(native_dir "${1:?server name}")
		[ -f "$dir/port" ] || return 0
		"$PGBIN/pg_ctl" -D "$dir/data" -m immediate stop >/dev/null 2>&1 || true
		rm -rf "$dir"
		return
	fi
	docker rm -fv "$1" >/dev/null 2>&1 || true
}

start_native() {
	local name=$1 port=$2 dir i p
	dir=$(native_dir "$name")
	mkdir -p "$dir"
	echo "$port" >"$dir/port"
	"$PGBIN/initdb" -D "$dir/data" -U kuso -A trust -E UTF8 --no-locale --no-sync >"$dir/log" 2>&1
	for i in $(seq 0 49); do
		p=$((port + i))
		port_in_use "$p" && continue
		echo "$p" >"$dir/port"
		if "$PGBIN/pg_ctl" -D "$dir/data" -l "$dir/log" -w -o "-p $p -c listen_addresses=127.0.0.1 -c unix_socket_directories= $PG_FLAGS" start >/dev/null 2>&1; then
			PGHOST=127.0.0.1 PGPORT=$p "$PGBIN/createdb" -U kuso kuso_test
			return 0
		fi
	done
	cat "$dir/log" >&2
	return 1
}

# Nothing here outlives a crash. 300 connections: every package at once.
PG_FLAGS="-c fsync=off -c synchronous_commit=off -c full_page_writes=off -c autovacuum=off -c max_connections=300 -c min_wal_size=32MB -c max_wal_size=256MB"

# start <name> <preferred port>: probes upward from the preferred port; a
# concurrent start that wins the same port makes docker run fail with
# "port is already allocated", which also moves us to the next one.
start() {
	local name=$1 port=$2 i
	if [ -n "$PGBIN" ]; then
		start_native "$name" "$port"
		return
	fi
	for i in $(seq 0 49); do
		local p=$((port + i))
		port_in_use "$p" && continue
		# shellcheck disable=SC2086
		if docker run -d --name "$name" --label "$LABEL=$ROOT" \
			-p "127.0.0.1:$p:5432" \
			-e POSTGRES_USER=kuso -e POSTGRES_PASSWORD=kuso -e POSTGRES_DB=kuso_test \
			"$IMAGE" $PG_FLAGS >/dev/null 2>&1; then
			wait_ready "$name"
			return 0
		fi
		remove "$name"
	done
	echo "no free host port in $port..$((port + 49))" >&2
	return 1
}

wait_ready() {
	local i
	for i in $(seq 1 60); do
		# 127.0.0.1, not the socket: the image's init phase runs a
		# socket-only server that it restarts before it is really ready.
		docker exec "$1" pg_isready -h 127.0.0.1 -U kuso -d kuso_test >/dev/null 2>&1 && return 0
		sleep 1
	done
	echo "postgres in $1 never became ready" >&2
	return 1
}

psql_in() {
	if [ -n "$PGBIN" ]; then
		"$PGBIN/psql" -h 127.0.0.1 -p "$(host_port "$1")" -v ON_ERROR_STOP=1 -qAt -U kuso -d kuso_test -c "$2"
		return
	fi
	docker exec "$1" psql -v ON_ERROR_STOP=1 -qAt -U kuso -d kuso_test -c "$2"
}

cmd_up() {
	if running "$SESSION"; then
		say "session DB already up"
	else
		remove "$SESSION"
		start "$SESSION" "$BASE_PORT"
	fi
	local p
	p=$(host_port "$SESSION")
	say "container $SESSION on 127.0.0.1:$p"
	echo "postgres://kuso:kuso@localhost:$p/kuso_test?sslmode=disable"
}

cmd_down() {
	if [ -n "$PGBIN" ]; then
		local d
		for d in "$(native_dir "$SESSION")" "$(native_dir "$SESSION")"-run-*; do
			[ -f "$d/port" ] || continue
			remove "$(basename "$d")"
			say "removed $d"
		done
		return 0
	fi
	local ids
	ids=$(docker ps -aq --filter "label=$LABEL=$ROOT")
	if [ -n "$ids" ]; then
		# shellcheck disable=SC2086
		docker rm -fv $ids >/dev/null
		say "removed $(echo "$ids" | wc -l | tr -d ' ') container(s)"
	else
		say "nothing to remove"
	fi
}

cmd_status() {
	if [ -n "$PGBIN" ]; then
		running "$SESSION" && echo "$SESSION up on 127.0.0.1:$(host_port "$SESSION")"
		return 0
	fi
	docker ps -a --filter "label=$LABEL=$ROOT" --format '{{.Names}}\t{{.Status}}\t{{.Ports}}'
}

# sweep_dead removes what a run that was killed outright left behind: its
# server, or on the session server its databases. Both carry its process id.
sweep_dead() {
	local n
	if [ -n "$PGBIN" ]; then
		for n in "$(native_dir "$SESSION")"-run-*; do
			[ -f "$n/port" ] || continue
			kill -0 "${n##*-run-}" 2>/dev/null || remove "$(basename "$n")"
		done
	else
		for n in $(docker ps -a --filter "label=$LABEL=$ROOT" --format '{{.Names}}'); do
			case "$n" in "$SESSION"-run-*) kill -0 "${n##*-run-}" 2>/dev/null || remove "$n" ;; esac
		done
	fi
	running "$SESSION" || return 0
	for n in $(psql_in "$SESSION" "SELECT datname FROM pg_database WHERE datname ~ '^kuso_test_[0-9]+_'"); do
		local pid=${n#kuso_test_}
		kill -0 "${pid%%_*}" 2>/dev/null || psql_in "$SESSION" "DROP DATABASE IF EXISTS \"$n\" WITH (FORCE)" >/dev/null 2>&1 || true
	done
}

# with_db <cmd...>: runs cmd with KUSO_TEST_PG_DSN pointing at a database
# private to this invocation, logging to .testlogs/.
# server/db/ephemeral are globals: the EXIT trap reads them after with_db
# has returned.
with_db() {
	local port rc=0
	sweep_dead
	ephemeral=0
	if running "$SESSION"; then
		server=$SESSION
		db="kuso_test_$$_$RANDOM"
	else
		server="$SESSION-run-$$"
		ephemeral=1
		db=kuso_test
	fi
	cleanup() {
		if [ "$ephemeral" = 1 ]; then
			remove "$server"
		else
			# pgtestexec drops its per-package databases itself; this also
			# catches the ones an interrupted run left behind.
			local d
			for d in $db $(psql_in "$server" "SELECT datname FROM pg_database WHERE datname LIKE '${db}\_%'" 2>/dev/null); do
				psql_in "$server" "DROP DATABASE IF EXISTS $d WITH (FORCE)" >/dev/null 2>&1 || true
			done
		fi
	}
	trap cleanup EXIT
	trap 'exit 130' INT TERM
	if [ "$ephemeral" = 1 ]; then
		start "$server" "$((BASE_PORT + 1))"
	else
		psql_in "$server" "CREATE DATABASE $db" >/dev/null
	fi
	port=$(host_port "$server")
	export KUSO_TEST_PG_DSN="postgres://kuso:kuso@localhost:$port/$db?sslmode=disable"
	mkdir -p "$LOGDIR"
	local log
	log="$LOGDIR/$(date +%Y%m%d-%H%M%S)-$$.log"
	say "postgres: container $server, 127.0.0.1:$port, database $db"
	say "log: $log"
	"$@" 2>&1 | tee "$log" || rc=$?
	say "postgres was: container $server, 127.0.0.1:$port, database $db ($([ "$ephemeral" = 1 ] && echo removed || echo dropped))"
	say "log: $log"
	return "$rc"
}

# build_exec: the go test -exec wrapper that gives each package's test
# binary its own database.
build_exec() {
	local dir=${TMPDIR:-/tmp}/kuso-pgtestexec-$SUM
	mkdir -p "$dir"
	(cd "$ROOT/server-go" && go build -o "$dir/pgtestexec" ./cmd/pgtestexec)
	PGTESTEXEC=$dir/pgtestexec
}

go_test_flags() {
	build_exec
	# At the default the garbage collector is a third of the HTTP sweeps.
	export GOGC=${GOGC:-400}
	GOFLAGS_EXTRA=(-timeout "${TEST_TIMEOUT:-10m}" -exec "$PGTESTEXEC")
	[ -n "${RUN:-}" ] && GOFLAGS_EXTRA+=(-run "$RUN")
	if [ -n "${ARGS:-}" ]; then
		# shellcheck disable=SC2206
		GOFLAGS_EXTRA+=($ARGS)
	fi
	return 0
}

# run_both <import path or pattern>...: without -race, then the concurrent
# packages with it. One go test each, so all modules share the parallelism.
run_both() {
	local rc=0 race
	cd "$ROOT"
	if [ "${RACE:-}" != only ]; then
		echo "==> go test ${GOFLAGS_EXTRA[*]}"
		go test "${GOFLAGS_EXTRA[@]}" "$@" || rc=1
	fi
	[ "${RACE:-}" != 0 ] || return "$rc"
	race=$(comm -12 <(go list "$@" | sort) <(hack/ci/race-packages.sh | sort))
	if [ -n "$race" ]; then
		echo "==> go test -race, $(echo "$race" | wc -l | tr -d ' ') packages with concurrency"
		# shellcheck disable=SC2086
		go test -race "${GOFLAGS_EXTRA[@]}" $race || rc=1
	fi
	return "$rc"
}

run_all() {
	# shellcheck disable=SC2046
	run_both $(go list -m -f '{{.Path}}/...')
}

# module_of <path>: the go.work module a path (relative to the repo root or
# absolute) lives in, or empty.
module_of() {
	local p=$1 m best=""
	case "$p" in /*) ;; *) p="$ROOT/${p#./}" ;; esac
	for m in $(go list -m -f '{{.Dir}}'); do
		case "$p/" in "$m"/*) [ ${#m} -gt ${#best} ] && best=$m ;; esac
	done
	echo "$best"
}

# run_pkgs <pkg>...: a package is either module-relative (./internal/x/...,
# resolved against MOD, default server-go) or repo-relative (server-go/...).
run_pkgs() {
	local pkg mod rel
	local -a paths=()
	for pkg in "$@"; do
		mod=$(module_of "$pkg")
		if [ -n "$mod" ] && [ "$mod" != "$ROOT" ]; then
			local abs=$pkg
			case "$abs" in /*) ;; *) abs="$ROOT/${abs#./}" ;; esac
			abs=${abs%/}
			if [ "$abs" = "$mod" ]; then
				rel=.
			else
				rel="./${abs#"$mod"/}"
			fi
		else
			mod="$ROOT/${MOD:-server-go}"
			rel=$pkg
		fi
		while read -r pkg; do paths+=("$pkg"); done < <(cd "$mod" && go list "$rel")
	done
	[ ${#paths[@]} -gt 0 ] || { echo "no packages match: $*" >&2; return 1; }
	run_both "${paths[@]}"
}

run_changed() {
	local base=${1:-origin/main} pkgs
	pkgs=$(python3 "$ROOT/hack/test-changed.py" "$base")
	if [ -z "$pkgs" ]; then
		say "no Go packages changed since $base"
		return 0
	fi
	say "packages changed since $base (plus in-module dependents):"
	echo "$pkgs" | sed 's/^/    /' >&2
	# shellcheck disable=SC2086
	run_pkgs $pkgs
}

case "${1:-}" in
up) cmd_up ;;
down) cmd_down ;;
status) cmd_status ;;
all) go_test_flags; with_db run_all ;;
pkg)
	shift
	[ $# -gt 0 ] || { echo "usage: $0 pkg <pkg>..." >&2; exit 2; }
	go_test_flags
	with_db run_pkgs "$@"
	;;
changed)
	shift
	go_test_flags
	with_db run_changed "$@"
	;;
*)
	sed -n '2,12p' "$0" >&2
	exit 2
	;;
esac
