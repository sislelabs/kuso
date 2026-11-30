import { describe, expect, it } from "vitest";
import { refIssue } from "./refIssue";

const names = { services: new Set(["web"]), addons: new Set(["db", "shop-db"]), serviceKeys: new Set(["URL", "HOST"]) };

describe("refIssue", () => {
  it("names an unknown target", () => {
    expect(refIssue("${{ nope.URL }}", names)).toContain("called nope");
  });
  it("accepts services, addons and plain values", () => {
    for (const v of ["${{ web.URL }}", "${{db.DATABASE_URL}}", "${{ shop-db.X }}", "plain", "$HOME", ""]) expect(refIssue(v, names)).toBeNull();
  });
  it("names a key a service doesn't have", () => {
    expect(refIssue("${{ web.PASSWORD }}", names)).toContain("has no PASSWORD");
  });
  it("refuses a reference inside other text", () => {
    expect(refIssue("http://${{ web.HOST }}/x", names)).toContain("whole value");
  });
  it("says nothing until the names are known", () => {
    expect(refIssue("${{ nope.URL }}", undefined)).toBeNull();
  });
});
