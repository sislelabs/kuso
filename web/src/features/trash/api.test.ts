import { describe, expect, it } from "vitest";
import { binnedItem, trashItemName, usedByText, type TrashItem } from "./api";

const item = (over: Partial<TrashItem>): TrashItem => ({
  id: "i",
  kind: "environment",
  project: "shop",
  name: "shop-web-staging-production",
  purgeData: false,
  deletedBy: "u",
  deletedAt: "",
  purgeAt: "",
  restore: "",
  ...over,
});

describe("trashItemName", () => {
  it("shows an env group copy's label, not its CR name", () => {
    expect(trashItemName(item({ label: "web · staging" }))).toBe("web · staging");
  });
  it("falls back to the name, and to the project for a project", () => {
    expect(trashItemName(item({}))).toBe("shop-web-staging-production");
    expect(trashItemName(item({ kind: "project", name: "x" }))).toBe("shop");
  });
});

describe("binnedItem", () => {
  it("reads the bin entry a delete answers with", () => {
    const res = { inBin: true, item: item({ id: "t1", purgeAt: "2026-12-07T10:00:00Z" }), message: "in the bin" };
    expect(binnedItem(res)).toEqual({ id: "t1", project: "shop", purgeAt: "2026-12-07T10:00:00Z" });
  });
  it("is null when the delete was for good", () => {
    expect(binnedItem(undefined)).toBeNull();
    expect(binnedItem({ warnings: [] })).toBeNull();
    expect(binnedItem({ inBin: true })).toBeNull();
    expect(binnedItem({ inBin: true, item: { id: 1 } })).toBeNull();
  });
});

describe("usedByText", () => {
  it("names who still uses a deleted service's address", () => {
    const res = { inBin: false, message: "…", references: [{ kind: "service", name: "web", vars: ["API_URL", "WS_URL"] }, { kind: "cron", name: "ping", vars: [] }] };
    expect(usedByText(res)).toBe("service web (API_URL, WS_URL), cron ping");
    expect(binnedItem(res)).toBeNull();
  });
  it("is empty for an older server, a 204 and no references", () => {
    expect(usedByText(undefined)).toBe("");
    expect(usedByText({ inBin: true, item: {} })).toBe("");
    expect(usedByText({ references: [] })).toBe("");
  });
});
