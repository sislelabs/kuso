import { afterEach, describe, expect, it } from "vitest";
import { fromLocalInput, inWindows, localInstants, toLocalInput, utcText, windowBounds, type PitrWindow } from "./pitr";

const w = (start: string, end: string): PitrWindow => ({ generation: "g", start, end });

describe("pitr window", () => {
  const windows = [w("2026-11-01T00:00:00.5Z", "2026-11-02T00:00:00.9Z"), w("2026-11-03T00:00:00Z", "2026-11-04T00:00:00Z")];
  it("only offers whole seconds that are inside the window", () => {
    const b = windowBounds(windows[0]);
    expect(b.min.toISOString()).toBe("2026-11-01T00:00:01.000Z");
    expect(b.max.toISOString()).toBe("2026-11-02T00:00:00.000Z");
  });
  it("does not accept a time in the gap between two windows", () => {
    expect(inWindows(new Date("2026-11-01T12:00:00Z"), windows)).toBe(true);
    expect(inWindows(new Date("2026-11-02T12:00:00Z"), windows)).toBe(false);
    expect(inWindows(new Date("2026-11-03T12:00:00Z"), windows)).toBe(true);
    expect(inWindows(new Date("2026-11-01T00:00:00Z"), windows)).toBe(false);
  });
});

describe("local input", () => {
  it("round-trips a time through the browser's zone", () => {
    const d = new Date("2026-11-30T14:32:07Z");
    expect(fromLocalInput(toLocalInput(d))?.getTime()).toBe(d.getTime());
    expect(utcText(d)).toBe("2026-11-30 14:32:07 UTC");
  });
  it("treats an empty or partial value as no time", () => {
    expect(fromLocalInput("")).toBeNull();
    expect(fromLocalInput("nonsense")).toBeNull();
  });
});

describe("localInstants", () => {
  const tz = process.env.TZ;
  afterEach(() => {
    process.env.TZ = tz;
  });

  it("offers both instants of the hour repeated when clocks go back", () => {
    process.env.TZ = "Europe/Sofia";
    // 2026-10-25: 04:00 EEST becomes 03:00 EET, so 03:30 happens twice.
    expect(localInstants("2026-10-25T03:30:00").map((d) => d.toISOString())).toEqual([
      "2026-10-25T00:30:00.000Z",
      "2026-10-25T01:30:00.000Z",
    ]);
  });

  it("gives one instant for an ordinary time", () => {
    process.env.TZ = "Europe/Sofia";
    expect(localInstants("2026-10-25T05:30:00").map((d) => d.toISOString())).toEqual(["2026-10-25T03:30:00.000Z"]);
    expect(localInstants("2026-07-01T12:00:00").map((d) => d.toISOString())).toEqual(["2026-07-01T09:00:00.000Z"]);
    expect(localInstants("")).toEqual([]);
  });

  it("still gives an instant for a time skipped when clocks go forward", () => {
    process.env.TZ = "Europe/Sofia";
    expect(localInstants("2026-03-29T03:30:00")).toHaveLength(1);
  });
});
