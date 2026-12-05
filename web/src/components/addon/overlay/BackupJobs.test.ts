import { describe, expect, it } from "vitest";
import { restoreDoneText } from "./BackupJobs";

describe("restoreDoneText", () => {
  it("says a Postgres merge restore kept what was made after the backup", () => {
    expect(restoreDoneText("postgres", true)).toMatch(/made after this backup are still there/);
  });
  // r9h UX-5: "If Merge was ticked" showed after a restore the page knew
  // was a replace.
  it("doesn't hedge when the page knows the restore replaced everything", () => {
    expect(restoreDoneText("postgres", false)).not.toMatch(/still there|If /);
    expect(restoreDoneText("postgres", undefined)).toMatch(/merge/i);
  });
  it("stays short for kinds whose restore replaces everything", () => {
    expect(restoreDoneText("redis", undefined)).toBe("The data was loaded.");
  });
});
