import { describe, expect, it } from "vitest";
import { restoreDoneText } from "./BackupJobs";

describe("restoreDoneText", () => {
  it("says a Postgres restore may have kept what was made after the backup", () => {
    expect(restoreDoneText("postgres")).toMatch(/made after this backup are still there/);
  });
  it("stays short for kinds whose restore replaces everything", () => {
    expect(restoreDoneText("redis")).toBe("The data was loaded.");
  });
});
