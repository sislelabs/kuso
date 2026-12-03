import { describe, expect, it } from "vitest";
import { trashItemName, type TrashItem } from "./api";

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
