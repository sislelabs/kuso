import { describe, expect, it } from "vitest";
import { cases, casesOf } from "@/test/cases";
import { nextRuns, parseCron } from "./cron-next";

// Expected runs come from the server's cronsched package.
describe("nextRuns", () => {
  const from = new Date("2026-12-28T10:00:00Z");
  it("gives the next three runs", () => casesOf([
    ["0/15 * * * *", ["2026-12-28T10:15", "2026-12-28T10:30", "2026-12-28T10:45"]],
    ["*/45 * * * *", ["2026-12-28T10:45", "2026-12-28T11:00", "2026-12-28T11:45"]],
    ["0 0 * * MON", ["2027-01-04T00:00", "2027-01-11T00:00", "2027-01-18T00:00"]],
    ["0 0 * * 7", ["2027-01-03T00:00", "2027-01-10T00:00", "2027-01-17T00:00"]],
    ["0 0 1,15 * 5", ["2027-01-01T00:00", "2027-01-08T00:00", "2027-01-15T00:00"]],
    ["@daily", ["2026-12-29T00:00", "2026-12-30T00:00", "2026-12-31T00:00"]],
    ["0 3 29 2 *", ["2028-02-29T03:00", "2032-02-29T03:00"]],
  ], (expr, want) => {
    expect(nextRuns(expr, 3, from).map((d) => d.toISOString().slice(0, 16))).toEqual(want);
  }));

  it("refuses", () => cases(["", "* * * *", "60 * * * *", "0 0 * * 8", "0 0 * 13 *", "*/0 * * * *", "5-1 * * * *", "@reboot"], (expr) => {
    expect(parseCron(expr)).toBeNull();
  }));
});
