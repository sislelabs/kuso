import { describe, expect, it } from "vitest";
import { canRetryUpdate, isUpdateInFlight } from "./updatePhase";

describe("isUpdateInFlight", () => {
  it("treats rollback outcomes as finished", () => {
    expect(isUpdateInFlight("rolled-back")).toBe(false);
    expect(isUpdateInFlight("rollback-failed")).toBe(false);
  });
  it("treats idle, done and failed as finished", () => {
    for (const p of [undefined, "", "done", "failed"]) expect(isUpdateInFlight(p)).toBe(false);
  });
  it("treats other phases as in flight", () => {
    expect(isUpdateInFlight("pulling")).toBe(true);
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
