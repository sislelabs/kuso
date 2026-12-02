import { describe, expect, it } from "vitest";
import { addonBadge, coverageDetail, volumeBadge } from "./backupBadges";

const row = { addon: "db", namespace: "p", covered: true, healthy: true };

describe("addonBadge", () => {
  // A scheduled database awaiting its first run is not the same as one
  // with no schedule at all: different badge, different fix.
  it("separates a pending first backup from no schedule", () => {
    expect(addonBadge({ ...row, unprotected: true })).toBe("first-pending");
    expect(addonBadge({ ...row, covered: false, unprotected: true })).toBe("unprotected");
    expect(addonBadge({ ...row, covered: false })).toBe("not-covered");
    expect(addonBadge({ ...row, covered: false, instanceShared: true })).toBe("via-instance");
    expect(addonBadge({ ...row, healthy: false })).toBe("overdue");
    expect(addonBadge({ ...row, healthy: false, unprotected: true })).toBe("overdue");
    expect(addonBadge(row)).toBe("on-schedule");
    expect(addonBadge({ ...row, covered: false, unsupported: true })).toBe("unsupported");
  });
});

describe("volumeBadge", () => {
  it("calls a scheduled volume with no success yet pending, not unbacked", () => {
    expect(volumeBadge({ scheduled: true, healthy: true, unprotected: true })).toBe("first-pending");
    expect(volumeBadge({ scheduled: false, healthy: true, unprotected: true })).toBe("unprotected");
    expect(volumeBadge({ scheduled: true, healthy: false, unprotected: false })).toBe("overdue");
    expect(volumeBadge({ scheduled: true, healthy: true, unprotected: false })).toBe("on-schedule");
  });
});

describe("coverageDetail", () => {
  it("drops the shouting prefix and capitalises", () => {
    expect(coverageDetail("UNPROTECTED: no backup schedule")).toBe("No backup schedule");
    expect(coverageDetail("pending first backup: created after x")).toBe("Pending first backup: created after x");
    expect(coverageDetail(undefined)).toBeUndefined();
  });
});
