import { describe, expect, it } from "vitest";
import { nightlySchedule } from "./nightly-schedule";

describe("nightlySchedule", () => {
  it("is stable per key and spread over the window", () => {
    const all = Array.from({ length: 200 }, (_, i) => nightlySchedule(`p${i}/db`, 3));
    expect(nightlySchedule("p1/db", 3)).toBe(all[1]);
    for (const s of all) expect(s).toMatch(/^([0-9]|[1-5][0-9]) [34] \* \* \*$/);
    expect(new Set(all).size).toBeGreaterThan(80);
    expect(nightlySchedule("v", 2, 60)).toMatch(/^\d+ 2 \* \* \*$/);
  });
});
