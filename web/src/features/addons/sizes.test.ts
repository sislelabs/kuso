import { describe, expect, it } from "vitest";
import { addonSizesFor, isAddonSize } from "./sizes";

describe("addonSizesFor", () => {
  it("offers tiny for engines that idle small", () => {
    expect(addonSizesFor("postgres")).toEqual(["tiny", "small", "medium", "large"]);
    expect(addonSizesFor("Redis")).toContain("tiny");
  });

  it("hides tiny for engines the server refuses it for", () => {
    for (const kind of ["clickhouse", "redpanda", "mysql", "mongodb", "rabbitmq", "s3"]) {
      expect(addonSizesFor(kind)).toEqual(["small", "medium", "large"]);
    }
  });

  it("keeps the current size listed", () => {
    expect(addonSizesFor("mysql", "tiny")).toContain("tiny");
  });
});

describe("isAddonSize", () => {
  it("accepts only known sizes", () => {
    expect(isAddonSize("tiny")).toBe(true);
    expect(isAddonSize("xl")).toBe(false);
  });
});
