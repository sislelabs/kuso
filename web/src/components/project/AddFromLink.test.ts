import { readFileSync } from "node:fs";
import path from "node:path";
import { describe, expect, it } from "vitest";
import { addKind, mayOpenAdd } from "./AddFromLink";

describe("AddFromLink", () => {
  it("reads only the kinds the palette links to", () => {
    expect([addKind("addon"), addKind("cron"), addKind("service"), addKind(null)]).toEqual(["addon", "cron", null, null]);
  });

  it("opens for who may add, and for an editor who can request an addon", () => {
    expect(mayOpenAdd("cron", "admin", true)).toBe(true);
    expect(mayOpenAdd("addon", "viewer", false)).toBe(false);
    expect(mayOpenAdd("addon", "editor", false)).toBe(true);
    expect(mayOpenAdd("cron", "editor", false)).toBe(false);
  });

  // It lived in the canvas, so list view, phones and empty projects ignored it.
  it("is on the project page beside the views, and in its empty state", () => {
    const view = readFileSync(path.resolve(__dirname, "../../app/(app)/projects/[project]/view.tsx"), "utf8");
    const empty = view.slice(view.indexOf("<EmptyProjectState"), view.indexOf("// Settings and Logs skip the peek"));
    const main = view.slice(view.indexOf("// Settings and Logs skip the peek"), view.indexOf("<div ref={surfaceRef}"));
    expect(empty).toContain("<AddFromLink ");
    expect(main).toContain("<AddFromLink ");
  });
});
