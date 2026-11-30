import { describe, expect, it } from "vitest";
import { canRollBack, canSwitch, upgradeSupported, upgradeTargets, type AddonUpgrade } from "./upgrade";

const u = (over: Partial<AddonUpgrade>): AddonUpgrade => ({
  phase: "copied",
  sourceAddon: "db",
  targetAddon: "db17",
  sourceVersion: "16",
  targetVersion: "17",
  busy: false,
  blockers: [],
  ...over,
});

describe("addon upgrade", () => {
  it("never offers a blocked or unfinished switch", () => {
    expect(canSwitch(u({}))).toBe(true);
    expect(canSwitch(u({ blockers: ["staging has its own copy"] }))).toBe(false);
    expect(canSwitch(u({ phase: "copying", busy: true }))).toBe(false);
    expect(canSwitch(u({ phase: "switched" }))).toBe(false);
  });
  it("offers a rollback only once services moved", () => {
    expect(canRollBack(u({ phase: "switched" }))).toBe(true);
    expect(canRollBack(u({ phase: "copied" }))).toBe(false);
  });
  it("offers the same or a newer major", () => {
    expect(upgradeTargets("17")).toEqual(["17", "18"]);
    expect(upgradeTargets("16.4")).toEqual(["16", "17", "18"]);
    expect(upgradeTargets(undefined)).toEqual(["16", "17", "18"]);
  });
  it("covers single-node Postgres kuso runs", () => {
    expect(upgradeSupported({ project: "p", kind: "postgres" }, undefined)).toBe(true);
    expect(upgradeSupported({ project: "p", kind: "postgres", ha: true }, undefined)).toBe(false);
    expect(upgradeSupported({ project: "p", kind: "postgres" }, "staging")).toBe(false);
    expect(upgradeSupported({ project: "p", kind: "redis" }, undefined)).toBe(false);
    expect(upgradeSupported({ project: "p", kind: "postgres", useInstanceAddon: "pg" }, undefined)).toBe(false);
  });
});
