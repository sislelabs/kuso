import { describe, expect, it } from "vitest";
import { ApiError } from "@/lib/api-client";
import { fleetErrors } from "./errors";

const svc = { occurrences: 2, groups: 1, lastSeen: "2026-01-01T00:00:00Z" };

describe("fleetErrors", () => {
  it("keeps projects that couldn't be read out of the counts and names them", () => {
    const f = fleetErrors({ since: "s", projects: { a: { web: svc }, b: {} }, failed: ["c"] }, null);
    expect([...f.byProject.keys()]).toEqual(["a", "b"]);
    expect(f.byProject.get("a")).toEqual({ since: "s", services: { web: svc } });
    expect(f.failed).toEqual(["c"]);
    expect(f.stale).toBe(false);
  });

  it("keeps the last counts but marks them stale when a refresh fails", () => {
    const f = fleetErrors({ since: "s", projects: { a: {} }, failed: [] }, new ApiError(503, null, "server busy"));
    expect(f.byProject.has("a")).toBe(true);
    expect(f).toMatchObject({ stale: true, unavailable: false });
  });

  it("is unavailable, not empty, on a server without the endpoint", () => {
    expect(fleetErrors(undefined, new ApiError(404, null, "nope"))).toMatchObject({ unavailable: true, stale: false });
  });
});
