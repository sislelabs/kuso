#!/usr/bin/env bash
# One CI job's part of the Go tests.
#
#   hack/ci/go-test.sh plain 1/3   every package with tests, without -race
#   hack/ci/go-test.sh race 2/2    the concurrent packages, with -race
#   hack/ci/go-test.sh docker 1/4  the *_Docker tests, which run real images
#   hack/ci/go-test.sh postgres    start the server the first two need
#
# `make test-db` and `make test-docker` run the same tests unsplit.
set -euo pipefail
cd "$(dirname "$0")/../.."

name=kuso-ci-postgres
dsn="postgres://kuso:kuso@127.0.0.1:5432/kuso_test?sslmode=disable"

start_postgres() {
  # Nothing here outlives the job, so nothing waits for the disk.
  docker run -d --name "$name" -p 127.0.0.1:5432:5432 \
    -e POSTGRES_USER=kuso -e POSTGRES_PASSWORD=kuso -e POSTGRES_DB=kuso_test postgres:16-alpine \
    -c fsync=off -c synchronous_commit=off -c full_page_writes=off -c autovacuum=off -c max_connections=300
}

wait_postgres() {
  for _ in $(seq 120); do
    # 127.0.0.1: the image's init phase has a socket-only server.
    if docker exec "$name" pg_isready -q -h 127.0.0.1 -U kuso -d kuso_test; then return; fi
    sleep 0.5
  done
  docker logs "$name" >&2 || true
  echo "postgres never became ready" >&2
  return 1
}

part() {
  local list
  list=$(cat)
  # An empty list would make go test run nothing and pass.
  [[ -n "$list" ]] || { echo "no tests found for $mode" >&2; exit 1; }
  python3 hack/ci/shard.py "$1" <<<"$list"
}

mode=${1:?plain, race, docker or postgres}
export GOGC=400
case "$mode" in
  postgres) start_postgres ;;
  plain | race)
    if [[ "$mode" == plain ]]; then
      # shellcheck disable=SC2046
      pkgs=$(go list -f '{{if or .TestGoFiles .XTestGoFiles}}{{.ImportPath}}{{end}}' $(go list -m -f '{{.Path}}/...') | part "$2")
      flags=()
    else
      pkgs=$(hack/ci/race-packages.sh | part "$2")
      flags=(-race)
    fi
    exe="$(mktemp -d)/pgtestexec"
    (cd server-go && go build -o "$exe" ./cmd/pgtestexec)
    wait_postgres
    # The vet job covers what go test would vet again.
    # shellcheck disable=SC2086
    KUSO_TEST_PG_DSN="$dsn" go test -count=1 -vet=off ${flags[@]+"${flags[@]}"} -timeout 10m -exec "$exe" $pkgs
    ;;
  docker)
    cd server-go
    all=$(grep -rnoE '^func Test[A-Za-z0-9_]+_Docker\(' --include='*_test.go' . | sed -E 's#^\./(.*)/[^/]+:[0-9]+:func (.*)\($#./\1 \2#') \
      || { echo "no *_Docker tests found" >&2; exit 1; }
    mine=$(cd .. && part "${2:-1/1}" <<<"$all")
    tests=$(awk '{ print $2 }' <<<"$mine" | paste -sd '|' -)
    # A container test mostly waits, so more of them than cores.
    # shellcheck disable=SC2046
    KUSO_TEST_DOCKER=1 go test -count=1 -vet=off -timeout 20m -parallel 8 -run "^($tests)\$" $(awk '{ print $1 }' <<<"$mine" | sort -u)
    ;;
  *) echo "unknown mode $mode" >&2; exit 2 ;;
esac
