import { describe, expect, it } from "vitest";
import { sleepConflict, sleepsWhenIdle, toggleSleep } from "./sleepScale";
import { buildServicePatch } from "./buildServicePatch";
import { fromSvc } from "./_primitives";

describe("sleep and scale are one control", () => {
  it("reads min 0 and the sleep switch as the same thing", () => {
    expect(sleepsWhenIdle({ scaleMin: "0", sleepEnabled: false })).toBe(true);
    expect(sleepsWhenIdle({ scaleMin: "1", sleepEnabled: true })).toBe(true);
    expect(sleepsWhenIdle({ scaleMin: "2", sleepEnabled: false })).toBe(false);
  });

  it("turning sleep on drops a multi-instance floor to the one it wakes with", () => {
    expect(toggleSleep({ scaleMin: "3", sleepEnabled: false }, true)).toEqual({ scaleMin: "1", sleepEnabled: true });
    expect(toggleSleep({ scaleMin: "0", sleepEnabled: false }, false)).toEqual({ scaleMin: "1", sleepEnabled: false });
  });

  it("flags sleep with two or more always-on instances", () => {
    expect(sleepConflict({ scaleMin: "2", sleepEnabled: true })).toBe(true);
    expect(sleepConflict({ scaleMin: "1", sleepEnabled: true })).toBe(false);
  });

  it("refuses to stage-deploy sleep with min >= 2", () => {
    const base = fromSvc(undefined);
    const res = buildServicePatch({ ...base, scaleMin: "2", sleepEnabled: true }, base, {});
    expect("error" in res && res.error).toMatch(/sleep/i);
  });
});
