#!/usr/bin/env python3
"""Splits the lines of stdin over CI jobs: shard.py <i>/<n> prints the i-th part.

Every line lands in exactly one part. The heaviest go first, each to the part
with the least work so far; a line without a weight counts as light, so a
stale or missing weight only costs balance.
"""
import sys

# Seconds on a runner, roughly: the test binary's link plus its run.
WEIGHTS = {
    # packages
    "kuso/server/internal/http": 40, "kuso/server/internal/kube": 40, "kuso/server/internal/http/handlers": 30,
    "kuso/server/internal/db": 25, "kuso/cmd/kusoCli": 20, "kuso/server/internal/projects": 15,
    "kuso/server/internal/github": 12, "kuso/server/internal/buildcontroller": 12, "kuso/server/internal/backup": 10,
    "kuso/server/internal/addons": 10, "kuso/server/internal/scaletest": 10, "github.com/sislelabs/kuso/mcp/internal/tools": 10,
    "kuso/server/internal/vulnscan": 8, "kuso/server/internal/incidents": 8, "kuso/server/internal/notify": 8,
    "kuso/server/cmd/kuso-server": 8, "kuso/server/internal/errorscan": 6, "kuso/server/internal/alerts": 6,
    "kuso/server/internal/builds": 6, "kuso/server/internal/previewdb": 6, "kuso/server/internal/audit": 5,
    "kuso/server/internal/nodejoin": 5, "kuso/server/internal/updater": 5, "kuso/server/internal/activator": 5,
    # docker tests, with the seconds of all their subtests together
    "TestControlPlaneRestore_EveryGeneration_Docker": 200, "TestPITR_Gaps_Docker": 240, "TestVolumeBackup_RoundTrip_Docker": 150,
    "TestDisasterRecovery_Docker": 115, "TestPITR_Prune_Docker": 90, "TestVolumeBackup_ChangingAndFailing_Docker": 85,
    "TestRedisBackupRestore_Docker": 100, "TestPITR_RoundTrip_Docker": 240, "TestPITR_IdleTargetSourceMovesOn_Docker": 70,
    "TestPITR_FailsLoudly_Docker": 60, "TestControlPlaneBackupRestore_Docker": 100, "TestVolumeRestore_RefusesAndLeavesVolume_Docker": 50,
    "TestVolumeRestore_ArchiveEscapes_Docker": 50, "TestPITR_RaisedMaxConnections_Docker": 45, "TestVolumeBackup_Prune_Docker": 60,
    "TestMongoBackupRestore_Docker": 80, "TestContextCheck_Docker": 35, "TestPITRCleanup_Docker": 35,
    "TestS3Snapshot_Docker": 80, "TestPITR_RecreatedDatabase_Docker": 35, "TestStaticRuntime_ServesWithoutPrivileges_Docker": 30,
    "TestMySQLBackupRestore_Docker": 30, "TestPostgresBackupRestore_Docker": 30, "TestRunMigrationsXact_ThroughTransactionPooler_Docker": 30,
    "TestUpgradeScript_Docker": 25, "TestPITR_BucketChange_Docker": 25, "TestPostgresRestoreReplace_Docker": 25, "TestSourcePolicy_Docker": 25,
    "TestRestoreDrill_RoundTrip_Docker": 20, "TestSeedScript_AppRoleClone_Docker": 20, "TestRoleTimeouts_ThroughTransactionPooler_Docker": 20,
    "TestBuildRunNetwork_Docker": 20, "TestForeignImageCheck_Docker": 20, "TestEngineBackupRestore_Docker": 250,
    "TestRotateRabbitMQ_Docker": 90, "TestRotateMySQL_Docker": 90, "TestRotatePostgres_Docker": 80, "TestHardenRole_Docker": 100,
    "TestPITR_FromHA_Docker": 50,
}


def weight(line):
    """Docker tests come as "<package dir> <test>"."""
    return WEIGHTS.get(line.split(" ")[-1], 10 if line.endswith("_Docker") else 2)


def main():
    part, of = (int(x) for x in sys.argv[1].split("/"))
    if not 1 <= part <= of:
        sys.exit(f"no part {part} of {of}")
    load, mine = [0.0] * of, []
    for line in sorted(set(sys.stdin.read().split("\n")) - {""}, key=lambda s: (-weight(s), s)):
        i = load.index(min(load))
        load[i] += weight(line)
        if i == part - 1:
            mine.append(line)
    print("\n".join(mine))


main()
