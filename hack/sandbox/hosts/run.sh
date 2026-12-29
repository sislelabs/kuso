#!/usr/bin/env bash
#
# Suites that need real servers: the installer, a joining node and the
# updater, on systemd containers. See ../README.md, "Hosts".
#
#   run.sh install    hack/install.sh from the working tree on an empty server,
#                     TLS certificates over ACME, a second run of the script
#   run.sh join       the same, then a second server joins with the command
#                     `kuso node add-token` prints, and is removed again
#   run.sh upgrade    the last release, with data on it, updated to the
#                     working tree; a release that can't start is rolled back
#   run.sh down       delete the containers, volumes and images
#
# KEEP=1 leaves the servers running afterwards.
set -euo pipefail
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

[[ $# -gt 0 ]] || set -- install
if [[ "$1" == down ]]; then
  outside="$STATE_DIR"
  hosts_compose down -v --remove-orphans >/dev/null 2>&1 || true
  docker images --format '{{.Repository}}:{{.Tag}}' | grep -E "^(kuso-hosts/|${KUSO_HOSTS_NAME}-server:)" | xargs docker rmi >/dev/null 2>&1 || true
  rm -rf "$outside"
  exit 0
fi
command -v jq >/dev/null || die "jq is required"
python3 -c 'import yaml' 2>/dev/null || die "python3 with PyYAML is required (release.sh uses it)"
disk_guard
for s in "$@"; do
  [[ -f "${GROUP_DIR}/${s}.sh" ]] || die "unknown suite: ${s} (have: install join upgrade)"
done
outside_up
for s in "$@"; do run_group "$s"; done
[[ "${KEEP:-0}" == 1 ]] || hosts_compose rm -sfv host1 host2 >/dev/null 2>&1 || true
summary
