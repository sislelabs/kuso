import { describe, expect, it } from "vitest";
import { labelMap, labelRows, rebaseLabels, withStored } from "./nodeLabels";

describe("rebaseLabels", () => {
  const was = { tier: "std", ssd: "", zone: "a" };
  // Here: tier changed, zone removed, gpu added. Elsewhere: region added,
  // ssd removed, zone changed.
  const rows = [{ key: "tier", value: "premium" }, { key: "ssd", value: "" }, { key: "gpu", value: "" }, { key: "", value: "" }];
  const now = { tier: "std", zone: "b", region: "eu" };

  it("keeps this user's edits and takes in everyone else's", () => {
    const out = rebaseLabels(rows, was, now);
    expect(labelMap(out)).toEqual({ tier: "premium", gpu: "", region: "eu" });
    expect(out).toContainEqual({ key: "", value: "" });
  });
  it("changes nothing on a node nobody else touched", () => {
    expect(rebaseLabels(rows, was, was)).toEqual(rows);
    expect(rebaseLabels(labelRows(was), was, now)).toEqual(labelRows(now));
  });
});

describe("withStored", () => {
  it("keeps a rule for a node that is gone, and marks it", () => {
    expect(withStored(["b", "a"], ["gone", "a", ""])).toEqual([
      { value: "a", missing: false },
      { value: "b", missing: false },
      { value: "gone", missing: true },
    ]);
  });
});
