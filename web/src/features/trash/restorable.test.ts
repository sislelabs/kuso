import { describe, expect, it } from "vitest";
import { binItemId, canRestore, roleIn, timeLeft } from "./restorable";

describe("canRestore", () => {
  it("lets an editor restore a service but not a whole project or its data", () => {
    expect(canRestore({ kind: "service", purgeData: false }, "editor")).toBe(true);
    expect(canRestore({ kind: "project", purgeData: false }, "editor")).toBe(false);
    expect(canRestore({ kind: "addon", purgeData: true }, "editor")).toBe(false);
    expect(canRestore({ kind: "project", purgeData: true }, "admin")).toBe(true);
    expect(canRestore({ kind: "service", purgeData: false }, "viewer")).toBe(false);
    expect(canRestore({ kind: "service", purgeData: false }, "")).toBe(false);
  });

  it("reads an instance admin as every project's admin", () => {
    expect(roleIn({ adminAll: true, projectRoles: {} }, "shop")).toBe("admin");
    expect(roleIn({ adminAll: false, projectRoles: { shop: "editor" } }, "shop")).toBe("editor");
    expect(roleIn({ adminAll: false, projectRoles: {} }, "shop")).toBe("");
    expect(roleIn(undefined, "shop")).toBe("");
  });
});

describe("timeLeft", () => {
  const now = Date.parse("2026-12-03T12:00:00Z");
  it("says how long until the bin deletes it", () => {
    expect(timeLeft("2026-12-03T17:30:00Z", now)).toBe("5 h left");
    expect(timeLeft("2026-12-06T12:00:00Z", now)).toBe("3 d left");
    expect(timeLeft("2026-12-03T12:20:00Z", now)).toBe("under an hour left");
    expect(timeLeft("2026-12-03T11:00:00Z", now)).toBe("being deleted");
  });
});

describe("binItemId", () => {
  it("reads the bin item off an object in the recycle bin", () => {
    expect(binItemId({ annotations: { "kuso.sislelabs.com/in-bin": "tr_1" } })).toBe("tr_1");
    expect(binItemId({ annotations: { "kuso.sislelabs.com/promoted-at": "x" } })).toBe("");
    expect(binItemId(undefined)).toBe("");
  });
});
