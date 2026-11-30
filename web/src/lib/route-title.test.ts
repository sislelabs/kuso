import { readdirSync } from "node:fs";
import path from "node:path";
import { describe, expect, it } from "vitest";
import { SETTINGS_NAV } from "@/components/settings/nav";
import { SETTINGS_TITLES, routeTitle } from "./route-title";

// Every page.tsx under app/, as the URL it serves.
function routes(): string[] {
  const root = path.resolve(__dirname, "../app");
  return readdirSync(root, { recursive: true, encoding: "utf8" })
    .filter((f) => path.basename(f) === "page.tsx")
    .map((f) => {
      const segs = path
        .dirname(f)
        .split(path.sep)
        .filter((s) => s !== "." && !/^\(.*\)$/.test(s))
        .map((s) => s.replace(/^\[(.*)\]$/, "my-$1"));
      return `/${segs.join("/")}`;
    });
}

describe("routeTitle", () => {
  it("names every route in app/, each differently", () => {
    const titles = new Map<string, string>();
    const all = routes();
    expect(all.length).toBeGreaterThan(40);
    for (const r of all) {
      const t = routeTitle(r);
      expect(t, r).not.toBeNull();
      expect(titles.get(t ?? ""), `${r} shares its title`).toBeUndefined();
      titles.set(t ?? "", r);
    }
  });

  it("uses the settings nav's own titles", () => {
    expect(SETTINGS_TITLES).toEqual(Object.fromEntries(SETTINGS_NAV.map((it) => [it.href, it.title])));
  });

  it("leads with the most specific part", () => {
    expect(routeTitle("/projects/shop")).toBe("shop · kuso");
    expect(routeTitle("/projects/shop", "shop-api")).toBe("api · shop · kuso");
    expect(routeTitle("/projects/shop/services/shop-api/")).toBe("api · shop · kuso");
    expect(routeTitle("/settings/nodes")).toBe("Nodes · Settings · kuso");
    expect(routeTitle("/")).toBe("kuso");
    expect(routeTitle("/nope/really")).toBeNull();
    expect(routeTitle("/settings/nope")).toBeNull();
  });
});
