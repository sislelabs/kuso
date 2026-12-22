#!/usr/bin/env bash
#
# kubectl wrapper for the incident agent. The agent's allowlist permits
# `kubectl get/describe/logs/...`, and it reads text attackers can write.
# kubectl flags can send the ServiceAccount bearer to another server
# (--server, or -As<url> in a short cluster), fetch or print any file or
# URL (-f, -k, -o jsonpath-file=) and more, so only the read-only verbs
# and the flags listed here pass. The real binary lives outside PATH.
#
# A kubeconfig can name an exec plugin and a kuberc can preset flags such as
# --server, and the agent's user owns $HOME. So neither is read: the config
# is /dev/null, which leaves kubectl with the pod's in-cluster config (its
# ServiceAccount), and HOME does not exist.
set -euo pipefail

real="${KUSO_KUBECTL_REAL:-/usr/local/libexec/kuso-agent/kubectl}"
export KUBECONFIG=/dev/null KUBERC=off KUBECTL_KUBERC=false HOME=/nonexistent
unset KUBECACHEDIR

refuse() {
  echo "kubectl: $1 is not allowed in the incident agent" >&2
  exit 2
}

case "${1:-}" in
  get|describe|logs|top|events) ;;
  *) refuse "'${1:-}' as the first argument (use get, describe, logs, top or events)" ;;
esac

check_output() {
  case "$1" in
    json|yaml|kyaml|wide|name|jsonpath=*|jsonpath-as-json=*|custom-columns=*|go-template=*) ;;
    *) refuse "output format '${1%%=*}'" ;;
  esac
}

# Every argument that starts with a dash is checked, also after "--" and
# where it could be another flag's value: kubectl would read
# `-n -- --server=x` as a namespace called "--" and then the flag.
prev=""
for arg in "${@:2}"; do
  case "$prev" in -o|--output) check_output "$arg" ;; esac
  prev="$arg"
  case "$arg" in
    -o=*) check_output "${arg#-o=}" ;;
    -o?*) check_output "${arg#-o}" ;;
    --output=*) check_output "${arg#--output=}" ;;
    -o|--output|\
    -A|--all-namespaces|--all-namespaces=*|-n*|--namespace|--namespace=*|\
    -l*|--selector|--selector=*|--field-selector|--field-selector=*|\
    -L*|--label-columns|--label-columns=*|--show-labels|--show-kind|--show-managed-fields|\
    --no-headers|--no-headers=*|--sort-by|--sort-by=*|--ignore-not-found|--chunk-size=*|\
    --show-events|--show-events=*|--for|--for=*|--types|--types=*|\
    -c*|--container|--container=*|--containers|--all-containers|--all-containers=*|--all-pods|\
    -p|--previous|--previous=*|--tail|--tail=*|--since|--since=*|--since-time|--since-time=*|\
    --timestamps|--timestamps=*|--prefix|--limit-bytes|--limit-bytes=*|--max-log-requests=*|\
    --request-timeout|--request-timeout=*|-h|--help) ;;
    -*) refuse "flag ${arg%%=*}" ;;
  esac
done

exec "$real" "$@"
