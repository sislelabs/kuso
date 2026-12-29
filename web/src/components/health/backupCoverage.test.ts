import { describe, expect, it } from "vitest";
import { addonBackupCoverageText, addonBackupFailingText, backupVerdict, summarizeAddonBackups } from "./backupCoverage";

const row = (covered: boolean, healthy = true) => ({ covered, healthy });

describe("summarizeAddonBackups", () => {
  it("counts every row in the denominator and failing only among covered", () => {
    // An uncovered row is healthy=true server-side, but even an unhealthy
    // uncovered one (tenant schedule that never runs) is a gap, not a failure.
    const c = summarizeAddonBackups([row(true), row(true, false), row(false), row(false, false)]);
    expect(c).toEqual({ total: 4, covered: 2, uncovered: 2, failing: 1 });
    expect(addonBackupCoverageText(c)).toBe("2 of 4 addons have no scheduled backup");
    expect(addonBackupFailingText(c)).toBe("1 of 2 scheduled addon backups failing");
  });

  it("leaves exempt rows out of every count", () => {
    const c = summarizeAddonBackups([row(true), { covered: false, healthy: true, exempt: true }]);
    expect(c).toEqual({ total: 1, covered: 1, uncovered: 0, failing: 0 });
    expect(addonBackupCoverageText(c)).toBe("The 1 addon has a scheduled backup");
  });

  it("reads naturally at the edges", () => {
    expect(addonBackupCoverageText(summarizeAddonBackups([]))).toBe("No addons to back up");
    expect(addonBackupCoverageText(summarizeAddonBackups([row(true), row(true)]))).toBe(
      "All 2 addons have a scheduled backup",
    );
    expect(addonBackupCoverageText(summarizeAddonBackups([row(false)]))).toBe("1 of 1 addon has no scheduled backup");
    expect(addonBackupFailingText(summarizeAddonBackups([row(true)]))).toBeUndefined();
  });
});

describe("backupVerdict", () => {
  const ok = { backup: { healthy: true }, addonBackups: [row(true)], backupKeys: { healthy: true, overdue: [] } };
  const volume = (healthy: boolean) => ({ items: [{ scheduled: true, healthy, unprotected: false }] });

  it("is green only when addons, volumes, keys and the control plane all are", () => {
    expect(backupVerdict({ ...ok, serviceVolumes: [volume(true)] })).toMatchObject({ good: true, tone: "success" });
    expect(backupVerdict({ ...ok, serviceVolumes: [volume(false)] })).toMatchObject({
      tone: "danger",
      headline: "The 1 addon has a scheduled backup · 1 volume backup failing",
    });
    expect(backupVerdict({ ...ok, backupKeys: { healthy: false, overdue: ["k"] } })).toMatchObject({ tone: "danger", keys: "overdue" });
    expect(backupVerdict({ ...ok, backup: { healthy: false } }).tone).toBe("danger");
    expect(backupVerdict({ ...ok, registryBackup: { healthy: false } })).toMatchObject({
      tone: "danger",
      headline: "The 1 addon has a scheduled backup · Registry backup failing",
    });
    expect(backupVerdict({ ...ok, serviceVolumesComplete: false })).toMatchObject({ tone: "warning", complete: false });
    expect(backupVerdict(ok, "no").good).toBe(false);
  });
});
