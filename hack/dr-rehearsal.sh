#!/usr/bin/env bash
# Rehearse Path C of docs/BACKUP_RESTORE.md: lose the whole cluster, rebuild it
# from the state archive and its key, and restore an addon and an
# instance-shared database from the bucket.
#
# Everything runs in throwaway containers (two k3s API servers, Postgres,
# MinIO) and is removed afterwards. No cluster you have is touched. The
# operator and the kubelet are stood in for, so this does not test charts or
# scheduling; see TestDisasterRecovery_Docker.
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/../server-go"
KUSO_TEST_DOCKER=1 exec go test ./internal/clusterstate -run '^TestDisasterRecovery_Docker$' -count=1 -v -timeout 15m
