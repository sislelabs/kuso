// One phrasing of addon backup coverage for every surface that counts it
// (settings overview tile, Backups page). The denominator is always every
// addon row GET /api/admin/backup-health returns — all addon CRs across
// projects, external and instance-shared ones included — so two surfaces
// can't quote different totals for the same fact.

import { addonBadge, volumeBadge, type VolumeCoverageLike } from "@/components/settings/backupBadges";
import { plural } from "@/lib/format";

export interface AddonBackupRowLike {
  covered: boolean;
  healthy: boolean;
  // A cache, an environment copy or an addon marked as needing no backup:
  // not counted anywhere.
  exempt?: boolean;
}

export interface AddonBackupCoverage {
  total: number;
  // Has a backup CronJob kuso actually runs (directly or via the
  // instance addon that dumps its database).
  covered: number;
  uncovered: number;
  // Covered, but the latest runs aren't succeeding.
  failing: number;
}

export function summarizeAddonBackups(all: ReadonlyArray<AddonBackupRowLike>): AddonBackupCoverage {
  const rows = all.filter((r) => !r.exempt);
  let covered = 0;
  let failing = 0;
  for (const r of rows) {
    if (!r.covered) continue;
    covered++;
    if (!r.healthy) failing++;
  }
  return { total: rows.length, covered, uncovered: rows.length - covered, failing };
}

const addons = (n: number) => (n === 1 ? "addon" : "addons");

// "24 of 59 addons have no scheduled backup" / "All 3 addons have a
// scheduled backup".
export function addonBackupCoverageText(c: AddonBackupCoverage): string {
  if (c.total === 0) return "No addons to back up";
  if (c.uncovered === 0) return c.total === 1 ? "The 1 addon has a scheduled backup" : `All ${c.total} addons have a scheduled backup`;
  return `${c.uncovered} of ${c.total} ${addons(c.total)} ${c.uncovered === 1 ? "has" : "have"} no scheduled backup`;
}

// "2 of 35 scheduled addon backups failing"; undefined when none fail.
export function addonBackupFailingText(c: AddonBackupCoverage): string | undefined {
  if (c.failing === 0) return undefined;
  return `${c.failing} of ${c.covered} scheduled addon ${c.covered === 1 ? "backup" : "backups"} failing`;
}

// The parts of GET /api/admin/backup-health the verdict reads.
export interface BackupHealthLike {
  backup: { healthy: boolean; detail?: string };
  addonBackups?: ReadonlyArray<AddonBackupRowLike & { unprotected?: boolean }>;
  addonBackupsComplete?: boolean;
  serviceVolumes?: ReadonlyArray<{ exempt?: boolean; items?: ReadonlyArray<VolumeCoverageLike> }>;
  serviceVolumesComplete?: boolean;
  backupKeysUnexported?: string[];
  backupKeys?: { healthy: boolean; overdue: string[]; controlPlaneOverdue?: boolean } | null;
  // Not enabled counts as healthy: it is a choice.
  registryBackup?: { healthy: boolean } | null;
}

export interface BackupVerdict {
  // Green: everything is covered, its last run landed and it can be restored.
  good: boolean;
  tone: "success" | "warning" | "danger";
  // What is covered and what isn't, joined with " · ".
  headline: string;
  coverage: AddonBackupCoverage;
  // Every addon and volume was read; otherwise the counts are a lower bound.
  complete: boolean;
  controlPlaneHealthy: boolean;
  volumesOpen: number;
  volumesFailing: number;
  firstPending: number;
  // Keys that exist only in this cluster: past the grace period, or new.
  keys: "exported" | "new" | "overdue";
}

// backupVerdict is the one answer to "are backups OK?" for the Backups page,
// its Settings tile, Home and Insights.
export function backupVerdict(h: BackupHealthLike, s3: "yes" | "no" | "unknown" = "unknown"): BackupVerdict {
  const volumes = (h.serviceVolumes ?? []).filter((v) => !v.exempt);
  const items = volumes.flatMap((v) => v.items ?? []);
  const coverage = summarizeAddonBackups(h.addonBackups ?? []);
  const volumesOpen = volumes.filter((v) => !v.items?.length).length + items.filter((v) => !v.scheduled).length;
  const volumesFailing = items.filter((v) => v.scheduled && !v.healthy).length;
  const firstPending =
    (h.addonBackups ?? []).filter((a) => !a.exempt && addonBadge(a) === "first-pending").length +
    items.filter((v) => volumeBadge(v) === "first-pending").length;
  const complete = h.addonBackupsComplete !== false && h.serviceVolumesComplete !== false;
  const controlPlaneHealthy = h.backup.healthy;
  const keys = h.backupKeys && !h.backupKeys.healthy ? "overdue" : h.backupKeysUnexported?.length ? "new" : "exported";

  const registryFailing = h.registryBackup?.healthy === false;

  const parts: string[] = [];
  if (!controlPlaneHealthy) parts.push("Control-plane backup isn't healthy");
  parts.push(addonBackupCoverageText(coverage));
  if (volumesOpen > 0) parts.push(`${plural(volumesOpen, "volume")} not backed up`);
  if (volumesFailing > 0) parts.push(`${plural(volumesFailing, "volume backup")} failing`);
  if (coverage.failing > 0) parts.push(`${coverage.failing} overdue`);
  if (registryFailing) parts.push("Registry backup failing");
  if (firstPending > 0) parts.push(`${firstPending} waiting for a first backup`);

  const broken = !controlPlaneHealthy || coverage.failing > 0 || volumesFailing > 0 || registryFailing || keys === "overdue";
  const good = !broken && complete && s3 !== "no" && coverage.uncovered === 0 && volumesOpen === 0 && firstPending === 0 && keys === "exported";
  return {
    good,
    tone: broken ? "danger" : good ? "success" : "warning",
    headline: parts.join(" · "),
    coverage,
    complete,
    controlPlaneHealthy,
    volumesOpen,
    volumesFailing,
    firstPending,
    keys,
  };
}
