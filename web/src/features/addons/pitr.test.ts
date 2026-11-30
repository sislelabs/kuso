import { describe, expect, it } from "vitest";
import { fromLocalInput, inWindows, toLocalInput, utcText, windowBounds, type PitrWindow } from "./pitr";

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
