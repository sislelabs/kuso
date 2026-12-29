import { describe, expect, it } from "vitest";
import { isBusy, runLine, type RegistryBackup, type RegistryRun } from "./api";

const run: RegistryRun = { state: "succeeded", startedAt: "2026-12-01T02:30:00Z", images: 2, imagesTotal: 2, uploaded: 1, uploadedBytes: 5, reused: 6 };
const base: RegistryBackup = { enabled: true, schedule: "30 2 * * *", retentionDays: 14, storageConfigured: true, health: { healthy: true, detail: "" } };

describe("registry backup", () => {
  it("is busy from the request until the run has ended", () => {
    expect(isBusy({ ...base, request: { kind: "backup" } })).toBe(true);
    expect(isBusy({ ...base, restore: { ...run, state: "running" } })).toBe(true);
    expect(isBusy({ ...base, backup: run })).toBe(false);
  });
  it("says what a run moved", () => {
    const size = (n: number) => `${n} B`;
    expect(runLine("backup", run, size)).toBe("2 images, 1 layer uploaded (5 B)");
    expect(runLine("backup", { ...run, uploaded: 0 }, size)).toBe("2 images, nothing new to copy");
    expect(runLine("restore", { ...run, state: "failed", error: "bucket is gone" }, size)).toBe("bucket is gone");
  });
});
