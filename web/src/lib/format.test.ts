import { describe, expect, it } from "vitest";
import { formatCpu, formatCpuOf, formatLatency, relativeTime } from "./format";

const now = Date.parse("2026-10-01T12:00:00Z");
const at = (offsetSec: number) => new Date(now + offsetSec * 1000).toISOString();

describe("relativeTime", () => {
  it("renders the past as 'ago'", () => {
    expect(relativeTime(at(-30), now)).toBe("30s ago");
    expect(relativeTime(at(-3 * 3600), now)).toBe("3h ago");
  });

  it("renders the future as 'in …', never a negative 'ago'", () => {
    expect(relativeTime(at(7 * 86400), now)).toBe("in 7d");
    expect(relativeTime(at(90 * 60), now)).toBe("in 1h");
    expect(relativeTime(at(48 * 3600 - 60), now)).toBe("in 47h");
    expect(relativeTime(at(-(48 * 3600 - 60)), now)).toBe("1d ago");
  });

  it("treats small clock skew as just now", () => {
    expect(relativeTime(at(3), now)).toBe("just now");
    expect(relativeTime(at(-2), now)).toBe("just now");
  });
});

describe("formatCpu", () => {
  it("always speaks in cores", () => {
    expect(formatCpu(0)).toBe("<0.01 cores");
    expect(formatCpu(0.4)).toBe("<0.01 cores");
    expect(formatCpu(30)).toBe("0.03 cores");
    expect(formatCpu(250.4)).toBe("0.25 cores");
    expect(formatCpu(1000)).toBe("1 core");
    expect(formatCpu(1340)).toBe("1.3 cores");
    expect(formatCpu(12_400)).toBe("12 cores");
  });
});

describe("formatCpuOf", () => {
  it("states both numbers in the total's unit, once", () => {
    expect(formatCpuOf(226, 11_000)).toBe("0.23 of 11 cores");
    expect(formatCpuOf(8_100, 24_000)).toBe("8.1 of 24 cores");
    expect(formatCpuOf(0.4, 2_000)).toBe("<0.01 of 2 cores");
    expect(formatCpuOf(1_000, 1_000)).toBe("1 of 1 core");
    expect(formatCpuOf(120, 500)).toBe("0.12 of 0.5 cores");
    expect(formatCpuOf(226, 0)).toBe("0.23 cores");
  });
});

describe("formatLatency", () => {
  it("reads ms then s", () => {
    expect(formatLatency(1)).toBe("1 ms");
    expect(formatLatency(4.6)).toBe("5 ms");
    expect(formatLatency(1200)).toBe("1.2 s");
  });
});
