import { describe, expect, it } from "vitest";
import { isPreRestoreBackup, jobsToShow, preRestoreNote, type BackupJob } from "./backups";

const job = (j: Partial<BackupJob> & { name: string }): BackupJob => ({ kind: "backup", phase: "Succeeded", ...j });

describe("jobsToShow", () => {
  it("keeps a failed restore on screen, and what is running", () => {
    const jobs = [
      job({ name: "b-run", phase: "Running" }),
      job({ name: "r-failed", kind: "restore", phase: "Failed" }),
      job({ name: "r-old", kind: "restore" }),
      job({ name: "b-old", phase: "Failed" }),
      job({ name: "drill", kind: "drill", phase: "Failed" }),
    ];
    expect(jobsToShow(jobs).map((j) => j.name)).toEqual(["b-run", "r-failed"]);
  });
  it("shows the newest backup only when it failed", () => {
    expect(jobsToShow([job({ name: "b", phase: "Failed" })])).toHaveLength(1);
    expect(jobsToShow([job({ name: "b" }), job({ name: "older", phase: "Failed" })])).toHaveLength(0);
  });
});

it("labels the backup taken right before a restore", () => {
  const jobs = [
    job({ name: "db-backup-pre-1", trigger: "pre-restore", startedAt: "2026-11-30T10:00:00Z", finishedAt: "2026-11-30T10:00:20Z" }),
  ];
  expect(isPreRestoreBackup("2026-11-30T10:00:15Z", jobs)).toBe(true);
  expect(isPreRestoreBackup("2026-11-30T09:00:00Z", jobs)).toBe(false);
  expect(isPreRestoreBackup(undefined, jobs)).toBe(false);
});

it("a pre-restore dump names the restore it was taken before", () => {
  expect(preRestoreNote({ kind: "pre-restore", restoredKey: "shop/db/2026-11-30T10-00-00Z.sql.gz", restoredBy: "ana" })).toBe(
    "Before restore of 2026-11-30T10-00-00Z.sql.gz by ana",
  );
  expect(preRestoreNote({ kind: "pre-restore" })).toBe("Before restore");
  expect(preRestoreNote({})).toBeUndefined();
});
