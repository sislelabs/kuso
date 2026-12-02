import { describe, expect, it } from "vitest";
import { costSettings, parseRate } from "./CostRatesSection";

describe("costSettings", () => {
  it("writes the monthly prices and keeps the usage page's hourly ones in step", () => {
    expect(costSettings({ cpu: 7.3, mem: 3.65, disk: 0.1, currency: "EUR" })).toEqual({
      cpuPerMonth: 7.3,
      memGBPerMonth: 3.65,
      diskGBPerMonth: 0.1,
      cpuPerHour: 0.01,
      memGBPerHour: 0.005,
      currency: "EUR",
    });
  });
});

describe("parseRate", () => {
  it("reads decimals and treats blank as zero", () => {
    expect(parseRate("0.04")).toBe(0.04);
    expect(parseRate(".5")).toBe(0.5);
    expect(parseRate(" ")).toBe(0);
  });
  it("rejects anything that isn't a non-negative number", () => {
    expect(parseRate("-1")).toBeNull();
    expect(parseRate("1e3")).toBeNull();
    expect(parseRate("abc")).toBeNull();
  });
});
