import { describe, expect, it } from "vitest";
import { canRetryUpdate, isUpdateInFlight, updateHeadline } from "./updatePhase";

describe("isUpdateInFlight", () => {
  it("treats rollback outcomes as finished", () => {
    expect(isUpdateInFlight("rolled-back")).toBe(false);
    expect(isUpdateInFlight("rollback-failed")).toBe(false);
  });
});

describe("canRetryUpdate", () => {
  it("offers a retry when the server is current but the last update did not finish", () => {
    for (const p of ["failed", "rolled-back", "rollback-failed"]) expect(canRetryUpdate(false, p)).toBe(true);
  });
  it("offers none after success, while running, or when Update does it", () => {
    for (const p of [undefined, "", "done", "rolling-operator"]) expect(canRetryUpdate(false, p)).toBe(false);
    expect(canRetryUpdate(true, "failed")).toBe(false);
  });
});

describe("updateHeadline", () => {
  const now = Date.parse("2026-12-30T12:00:00Z");
  const v = { latest: "v0.63.1", canAutoUpgrade: false };
  it("says when the Update button appears during the release wait", () => {
    expect(updateHeadline({ ...v, waitUntil: "2026-12-31T11:11:00Z" }, now)).toBe("Update available: v0.63.1 (the Update button appears in 23 h)");
    expect(updateHeadline({ ...v, waitUntil: "2026-12-30T12:40:00Z" }, now)).toBe("Update available: v0.63.1 (the Update button appears in 40 min)");
    expect(updateHeadline({ ...v, waitUntil: "2026-12-30T11:00:00Z" }, now)).toMatch(/at the next check/);
  });
  it("asks for a manual upgrade only when something else blocks it", () => {
    expect(updateHeadline(v, now)).toBe("Update available: v0.63.1 (manual upgrade required)");
    expect(updateHeadline({ ...v, canAutoUpgrade: true }, now)).toBe("Update available: v0.63.1");
  });
});
