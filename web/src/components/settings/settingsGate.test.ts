import { readdirSync } from "node:fs";
import path from "node:path";
import { describe, expect, it } from "vitest";
import { SETTINGS_NAV, settingsPageBlocked } from "./nav";

describe("settings pages", () => {
  it("are withheld without the permission their nav item names", () => {
    for (const item of SETTINGS_NAV) {
      const blocked = settingsPageBlocked(item.href, []);
      expect(blocked?.href, item.href).toBe(item.perm && item.href !== "/settings/activity" ? item.href : undefined);
      expect(settingsPageBlocked(`${item.href}/`, item.perm ? [item.perm] : [])).toBeUndefined();
    }
  });

  // A page with no nav item would never be withheld.
  it("all have a nav item", () => {
    const dir = path.resolve(__dirname, "../../app/(app)/settings");
    const pages = readdirSync(dir, { withFileTypes: true }).filter((d) => d.isDirectory() && readdirSync(path.join(dir, d.name)).includes("page.tsx"));
    const known = new Set(SETTINGS_NAV.map((i) => i.href));
    // Roles redirects to Groups.
    expect(pages.map((d) => `/settings/${d.name}`).filter((h) => !known.has(h) && h !== "/settings/roles")).toEqual([]);
  });
});
