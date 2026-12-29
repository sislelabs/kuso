import { describe, expect, it } from "vitest";
import { filterBranches, nextActive } from "./branchOptions";

const names = ["main", "develop", "feature/main-nav", "release/1.2", "hotfix-main", "Maintenance"];

describe("filterBranches", () => {

  it("puts prefix matches before inner matches, case-insensitively", () => {
    expect(filterBranches(names, "MAIN").shown).toEqual(["main", "Maintenance", "feature/main-nav", "hotfix-main"]);
  });

  it("returns nothing for a name the remote doesn't have", () => {
    expect(filterBranches(names, "nope")).toEqual({ shown: [], more: 0 });
  });
});

describe("nextActive", () => {
  it("starts at the first or last option and wraps", () => {
    expect(nextActive(-1, 3, "ArrowDown")).toBe(0);
    expect(nextActive(-1, 3, "ArrowUp")).toBe(2);
    expect(nextActive(2, 3, "ArrowDown")).toBe(0);
    expect(nextActive(0, 3, "ArrowUp")).toBe(2);
    expect(nextActive(0, 0, "ArrowDown")).toBe(-1);
  });
});
